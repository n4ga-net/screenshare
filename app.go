package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"html/template"
	"image"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"
)

type app struct {
	cfg       Config
	log       *slog.Logger
	now       func() time.Time
	store     *Store
	lk        *liveKit
	ips       *clientIPResolver
	joinLim   *failLimiter
	adminLim  *failLimiter
	roomLim   *rateLimiter
	adminSess *adminSessions
	tmpl      *template.Template
	brand     *Branding
	qrLogo    image.Image // middle of QR codes; nil for none
	index     []byte      // the rendered public page

	adminUserHash [32]byte
	adminPassHash [32]byte
}

func newApp(cfg Config, log *slog.Logger, now func() time.Time) (*app, error) {
	store, err := OpenStore(cfg.DataDir, now)
	if err != nil {
		return nil, err
	}
	tmpl, err := parseAdminTemplates()
	if err != nil {
		return nil, err
	}
	brand, err := loadBranding(cfg.BrandingDir, cfg.SiteName)
	if err != nil {
		return nil, err
	}
	index, err := renderPublicIndex(brand)
	if err != nil {
		return nil, err
	}
	return &app{
		cfg:           cfg,
		log:           log,
		now:           now,
		store:         store,
		lk:            newLiveKit(cfg.LiveKitURL, cfg.LiveKitKey, cfg.LiveKitSecret),
		ips:           &clientIPResolver{trusted: cfg.TrustedProxies, cloudflare: cfg.CloudflareIPs},
		joinLim:       newFailLimiter(15*time.Minute, 10, 300),
		adminLim:      newFailLimiter(15*time.Minute, 10, 50),
		roomLim:       newRateLimiter(joinRate, joinBurst),
		adminSess:     newAdminSessions(),
		tmpl:          tmpl,
		brand:         brand,
		qrLogo:        qrLogo(brand),
		index:         index,
		adminUserHash: sha256.Sum256([]byte(cfg.AdminUser)),
		adminPassHash: sha256.Sum256([]byte(cfg.AdminPassword)),
	}, nil
}

// Joins per session: joinBurst at once, then joinRate a second.
const (
	joinRate  = 1
	joinBurst = 30
)

// runJanitor closes the LiveKit rooms of sessions that ended (expired, or
// ended by the admin while LiveKit was unreachable), forgets old records,
// and prunes the limiters.
func (a *app) runJanitor(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		a.closeEnded(ctx)
		now := a.now()
		if err := a.store.Cleanup(a.cfg.Retention); err != nil {
			a.log.Error("cleanup", "err", err)
		}
		a.joinLim.Prune(now)
		a.adminLim.Prune(now)
		a.roomLim.Prune(now)
		a.adminSess.Prune(now)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *app) closeEnded(ctx context.Context) {
	for _, s := range a.store.ToClose(a.now()) {
		a.closeRoom(ctx, s)
	}
}

// closeRoom deletes an ended session's LiveKit room, which disconnects
// everyone in it, and records that it's done.
func (a *app) closeRoom(ctx context.Context, s Session) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.lk.deleteRoom(cctx, s.RoomName()); err != nil {
		a.log.Warn("closing the room of an ended session; will retry", "session", s.ID, "err", err)
		return
	}
	if err := a.store.MarkClosed(s.ID); err != nil {
		a.log.Error("saving state", "err", err)
		return
	}
	a.log.Info("session closed", "session", s.ID, "label", s.Label)
}

func newServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// The /rtc WebSocket clears these for its own connection (rtcProxy).
		ReadTimeout:    30 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 16 * kib,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// securityHeaders sets headers that keep the pages from being framed,
// sniffed, cached, or loading anything not served by this app.
func securityHeaders(next http.Handler, csp, permissions string, hsts bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", permissions)
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cache-Control", "no-store")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, "ok\n")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decodeJSON reads a small JSON body into v, rejecting anything else. A JSON
// content type also means a cross-site form can't send it.
func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "expected application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	return true
}
