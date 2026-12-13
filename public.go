package main

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"
)

//go:embed web/public
var publicFiles embed.FS

// The LiveKit browser client, put in web/vendor by the image build (see the
// Dockerfile); a plain `go build` has only the README there.
//
//go:embed web/vendor
var vendorFiles embed.FS

// thirdPartyNotices holds the licence texts of the code this app ships
// (Go, its modules, and the LiveKit client every visitor's browser gets).
// The image build generates it; the committed file is a placeholder.
//
//go:embed web/notices/THIRD_PARTY_NOTICES.txt
var thirdPartyNotices []byte

var livekitClientJS, _ = vendorFiles.ReadFile("web/vendor/livekit-client.umd.js")

// The client's end-to-end encryption worker, which encrypts and decrypts
// every media frame off the page's main thread.
var livekitE2EEWorkerJS, _ = vendorFiles.ReadFile("web/vendor/livekit-client.e2ee.worker.js")

// connect-src 'self' covers the same-origin wss:// signalling socket.
// media-src lets the page play the MediaStreams LiveKit hands it, and
// worker-src the end-to-end encryption worker.
const publicCSP = "default-src 'none'; script-src 'self'; worker-src 'self'; style-src 'self'; img-src 'self'; " +
	"connect-src 'self'; media-src 'self' blob: mediastream:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Screen capture and fullscreen from this page only; no camera, microphone
// or anything else.
const publicPermissions = "display-capture=(self), fullscreen=(self), autoplay=(self), " +
	"camera=(), microphone=(), geolocation=(), payment=(), usb=()"

// publicHandler serves the internet-facing side: the join page, the join
// API, and LiveKit's /rtc signalling. Nothing here can create, list or end
// sessions, and LiveKit's room API is never forwarded.
func (a *app) publicHandler() http.Handler {
	static, err := fs.Sub(publicFiles, "web/public")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", serveBytes(a.index, "text/html; charset=utf-8"))
	mux.Handle("GET /app.js", serveFile(static, "app.js", "text/javascript; charset=utf-8"))
	mux.Handle("GET /app.css", serveFile(static, "app.css", "text/css; charset=utf-8"))
	if len(livekitClientJS) > 0 {
		mux.Handle("GET /livekit-client.js", serveBytes(livekitClientJS, "text/javascript; charset=utf-8"))
	}
	if len(livekitE2EEWorkerJS) > 0 {
		mux.Handle("GET /livekit-e2ee-worker.js", serveBytes(livekitE2EEWorkerJS, "text/javascript; charset=utf-8"))
	}
	a.brand.register(mux)
	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("GET /third-party-notices.txt", serveBytes(thirdPartyNotices, "text/plain; charset=utf-8"))
	mux.HandleFunc("POST /api/join", a.handleJoin)
	rtc := a.rtcProxy()
	mux.Handle("GET /rtc", rtc)
	mux.Handle("GET /rtc/", rtc)
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux), publicCSP, publicPermissions, true)
}

// renderPublicIndex fills in the branding once, at start.
func renderPublicIndex(brand *Branding) ([]byte, error) {
	t, err := template.ParseFS(publicFiles, "web/public/index.tmpl.html")
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, struct{ Brand *Branding }{brand}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func serveFile(fsys fs.FS, name, ctype string) http.Handler {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		panic(err)
	}
	return serveBytes(b, ctype)
}

func serveBytes(b []byte, ctype string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ctype)
		w.Write(b)
	})
}

type joinRequest struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type joinResponse struct {
	Token     string    `json:"token"`
	Label     string    `json:"label"`
	ExpiresAt time.Time `json:"expiresAt"`
	// E2EE tells the page the media is end-to-end encrypted, with the key
	// from the link; the key itself is never sent here.
	E2EE bool `json:"e2ee,omitempty"`
}

// handleJoin swaps a session's code and a display name for a LiveKit token.
// Wrong codes are limited per client like filedrop's; joins per session are
// rate limited so a leaked link can't keep LiveKit busy.
func (a *app) handleJoin(w http.ResponseWriter, r *http.Request) {
	now := a.now()
	ip := a.ips.ClientIP(r)
	if ok, wait, first := a.joinLim.Allow(ip, now); !ok {
		if first {
			a.log.Warn("join refused: too many wrong codes", "ip", ip)
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "Too many wrong codes. Try again later.")
		return
	}
	var req joinRequest
	if !decodeJSON(w, r, 2*kib, &req) {
		return
	}
	code, ok := normalizeCode(req.Code)
	var s Session
	if ok {
		s, ok = a.store.Lookup(code)
	}
	if !ok {
		if a.joinLim.Fail(ip, now) {
			a.log.Warn("many wrong codes from many addresses")
		}
		a.log.Info("join with a wrong code", "ip", ip)
		writeError(w, http.StatusUnauthorized, "That code or link doesn't work.")
		return
	}
	if !s.Active(now) {
		writeError(w, http.StatusGone, "This session has ended.")
		return
	}
	name, ok := cleanName(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "Enter a name of up to 40 characters.")
		return
	}
	if ok, wait, warn := a.roomLim.Take(s.ID, now); !ok {
		if warn {
			a.log.Warn("joins rate limited", "session", s.ID)
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "Too many people joining at once. Try again in a moment.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := a.lk.createRoom(ctx, s); err != nil {
		a.log.Error("creating the LiveKit room", "session", s.ID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "The screen-sharing server isn't answering. Try again soon.")
		return
	}
	identity := randomHex(8)
	tok, err := a.lk.joinToken(s, identity, name, now)
	if err != nil {
		a.log.Error("signing a token", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	a.log.Info("joined", "session", s.ID, "identity", identity, "name", name, "ip", ip)
	writeJSON(w, http.StatusOK, joinResponse{Token: tok, Label: s.Name(), ExpiresAt: s.ExpiresAt, E2EE: s.Encrypted()})
}

// rtcProxy forwards LiveKit's signalling (/rtc, /rtc/v1 and their
// /validate checks, which the browser opens on this page's own origin) to
// LiveKit's HTTP port. Only these paths are forwarded: LiveKit's room API
// (/twirp) stays inside the cluster. LiveKit checks the access token itself.
// The browser's cookies aren't passed on, and LiveKit gets the client
// address this app resolved, not a header the client sent.
func (a *app) rtcProxy() http.Handler {
	target, err := url.Parse(a.cfg.LiveKitURL)
	if err != nil {
		panic(err) // checked by loadConfig
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Forwarded")
			pr.Out.Header.Set("X-Forwarded-For", a.ips.ClientIP(pr.In).String())
		},
		ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelWarn),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The signalling WebSocket stays open for the whole call, so it
		// can't keep the server's read and write timeouts.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		rp.ServeHTTP(w, r)
	})
}
