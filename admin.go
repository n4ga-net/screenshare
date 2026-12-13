package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/admin
var adminFiles embed.FS

// img-src allows data: for the QR code's logo and download, which are
// embedded in the page.
const adminCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

const adminPermissions = "camera=(), microphone=(), display-capture=(), geolocation=(), payment=(), usb=()"

func parseAdminTemplates() (*template.Template, error) {
	return template.New("").Funcs(template.FuncMap{
		"when":     formatWhen,
		"duration": humanDuration,
	}).ParseFS(adminFiles, "web/admin/*.html")
}

// adminHandler serves the admin pages. They must only be reachable from the
// internal network. Everything but the sign-in page, its stylesheet and
// branding needs a signed-in session, and no form can be posted from another
// site.
func (a *app) adminHandler() http.Handler {
	static, err := fs.Sub(adminFiles, "web/admin")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.adminIndex)
	mux.HandleFunc("POST /sessions", a.adminCreate)
	mux.HandleFunc("GET /sessions/{id}", a.adminSession)
	mux.HandleFunc("POST /sessions/{id}/end", a.adminEnd)
	mux.HandleFunc("POST /sessions/{id}/remove", a.adminRemove)
	mux.HandleFunc("POST /sessions/remove-ended", a.adminRemoveEnded)

	outer := http.NewServeMux()
	outer.HandleFunc("GET /healthz", healthz)
	outer.Handle("GET /admin.css", serveFile(static, "admin.css", "text/css; charset=utf-8"))
	outer.Handle("GET /admin.js", serveFile(static, "admin.js", "text/javascript; charset=utf-8"))
	a.brand.register(outer)
	outer.HandleFunc("GET /login", a.adminLoginPage)
	outer.HandleFunc("POST /login", a.adminLogin)
	outer.HandleFunc("POST /logout", a.adminLogout)
	outer.Handle("/", a.requireAdmin(mux))
	return securityHeaders(http.NewCrossOriginProtection().Handler(outer), adminCSP, adminPermissions, false)
}

// requireAdmin lets a request through only with a live admin session. Pages
// send the browser to the sign-in form; anything else gets 401.
func (a *app) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ck, err := r.Cookie(adminCookie); err == nil && a.adminSess.Valid(ck.Value, a.now()) {
			next.ServeHTTP(w, r)
			return
		}
		clearAdminCookie(w)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.Error(w, "signed out: sign in again", http.StatusUnauthorized)
	})
}

func setAdminCookie(w http.ResponseWriter, tok string) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: tok, Path: "/", MaxAge: int(adminMaxAge.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func clearAdminCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: "", Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

type loginPage struct {
	Brand *Branding
	Error string
	User  string
}

func (a *app) adminLoginPage(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(adminCookie); err == nil && a.adminSess.Valid(ck.Value, a.now()) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.render(w, http.StatusOK, "login.html", loginPage{Brand: a.brand})
}

// adminLogin checks the username and password (in constant time, and
// limited per client like wrong codes) and starts a session.
func (a *app) adminLogin(w http.ResponseWriter, r *http.Request) {
	now := a.now()
	ip := a.ips.ClientIP(r)
	if ok, wait, first := a.adminLim.Allow(ip, now); !ok {
		if first {
			a.log.Warn("admin sign-in refused: too many failures", "ip", ip)
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		a.render(w, http.StatusTooManyRequests, "login.html", loginPage{Brand: a.brand,
			Error: fmt.Sprintf("Too many failed sign-ins. Try again in %d minutes.", int(math.Ceil(wait.Minutes())))})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4*kib)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	user, pass := r.PostForm.Get("username"), r.PostForm.Get("password")
	u := sha256.Sum256([]byte(user))
	p := sha256.Sum256([]byte(pass))
	userOK := subtle.ConstantTimeCompare(u[:], a.adminUserHash[:])
	passOK := subtle.ConstantTimeCompare(p[:], a.adminPassHash[:])
	if userOK&passOK != 1 {
		if a.adminLim.Fail(ip, now) {
			a.log.Warn("many failed admin sign-ins from many addresses")
		}
		a.log.Warn("admin sign-in failed", "ip", ip)
		a.render(w, http.StatusUnauthorized, "login.html", loginPage{Brand: a.brand,
			Error: "Wrong username or password.", User: user})
		return
	}
	if ck, err := r.Cookie(adminCookie); err == nil {
		a.adminSess.Delete(ck.Value) // never keep a session from before sign-in
	}
	setAdminCookie(w, a.adminSess.Create(now))
	a.log.Info("admin signed in", "ip", ip)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) adminLogout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(adminCookie); err == nil {
		a.adminSess.Delete(ck.Value)
	}
	clearAdminCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

type sessionForm struct {
	TTL          string
	TTLUnit      string
	Participants string
	E2EE         bool
}

type sessionView struct {
	Session
	Status string
	// Who's in the room now; only looked up for active sessions.
	People     []participant
	PeopleErr  bool
	PeopleSeen bool
}

type indexPage struct {
	Brand           *Branding
	Error           string
	Form            sessionForm
	Active          []sessionView
	Ended           []sessionView
	MaxTTL          string
	MaxParticipants int
	HasLinks        bool
}

func (a *app) defaultForm() sessionForm {
	f := sessionForm{TTLUnit: "h", Participants: strconv.Itoa(a.cfg.DefaultParticipants), E2EE: true}
	switch d := a.cfg.DefaultTTL; {
	case d%(24*time.Hour) == 0:
		f.TTL, f.TTLUnit = strconv.Itoa(int(d/(24*time.Hour))), "d"
	case d%time.Hour == 0:
		f.TTL = strconv.Itoa(int(d / time.Hour))
	default:
		f.TTL, f.TTLUnit = strconv.Itoa(max(1, int(d/time.Minute))), "m"
	}
	return f
}

func (a *app) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := a.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		a.log.Error("rendering admin page", "template", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

func (a *app) indexData(ctx context.Context, form sessionForm, errMsg string) indexPage {
	p := indexPage{
		Brand: a.brand, Error: errMsg, Form: form,
		MaxTTL: humanDuration(a.cfg.MaxTTL), MaxParticipants: a.cfg.MaxParticipants,
		HasLinks: a.cfg.PublicURL != "",
	}
	now := a.now()
	for _, s := range a.store.List() {
		v := sessionView{Session: s}
		switch {
		case s.EndedAt != nil && s.EndedAt.Before(s.ExpiresAt):
			v.Status = "ended"
		case !now.Before(s.ExpiresAt):
			v.Status = "expired"
		default:
			v.Status = "active"
		}
		if v.Status == "active" {
			p.Active = append(p.Active, v)
		} else {
			p.Ended = append(p.Ended, v)
		}
	}
	// Ask LiveKit who's in each open room, all at once, but don't let a
	// slow server hold the page up.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range p.Active {
		v := &p.Active[i]
		wg.Go(func() {
			people, err := a.lk.listParticipants(ctx, v.RoomName())
			v.People, v.PeopleErr, v.PeopleSeen = people, err != nil, true
			if err != nil {
				a.log.Warn("listing participants", "session", v.ID, "err", err)
			}
		})
	}
	wg.Wait()
	return p
}

func (a *app) adminIndex(w http.ResponseWriter, r *http.Request) {
	a.render(w, http.StatusOK, "index.html", a.indexData(r.Context(), a.defaultForm(), ""))
}

func (a *app) adminCreate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8*kib)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	f := sessionForm{
		TTL:          strings.TrimSpace(r.PostForm.Get("ttl")),
		TTLUnit:      r.PostForm.Get("ttl_unit"),
		Participants: strings.TrimSpace(r.PostForm.Get("participants")),
		E2EE:         r.PostForm.Get("e2ee") != "",
	}
	ttl, participants, err := a.parseSessionForm(f)
	if err != nil {
		a.render(w, http.StatusBadRequest, "index.html", a.indexData(r.Context(), f, err.Error()))
		return
	}
	_, s, err := a.store.Create(ttl, participants, f.E2EE)
	if err != nil {
		a.log.Error("creating session", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	a.log.Info("session created", "session", s.ID, "expires", s.ExpiresAt, "maxParticipants", s.MaxParticipants, "e2ee", s.Encrypted())
	http.Redirect(w, r, "/sessions/"+s.ID+"?new=1", http.StatusSeeOther)
}

// adminSession shows an open session's link, QR code and code, right after
// it's made or any time later. Ended sessions go back to the list.
func (a *app) adminSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s, ok := a.store.Get(id)
	if !isHexID(id, 8) || !ok {
		http.NotFound(w, r)
		return
	}
	if !s.Active(a.now()) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	page := struct {
		Brand   *Branding
		New     bool
		Code    string
		Link    string
		QR      *qrImages
		Session Session
	}{Brand: a.brand, New: r.URL.Query().Get("new") == "1", Session: s}
	if s.Code != "" {
		page.Code = formatCode(s.Code)
		if s.Encrypted() {
			page.Code += "." + formatCode(s.E2EEKey)
		}
		page.Link = a.sessionLink(s.Code, s.E2EEKey)
	}
	if page.Link != "" {
		var err error
		if page.QR, err = makeQRImages(page.Link, a.qr); err != nil {
			a.log.Error("making QR code", "session", s.ID, "err", err) // the page still works without it
		}
	}
	a.render(w, http.StatusOK, "session.html", page)
}

func (a *app) parseSessionForm(f sessionForm) (time.Duration, int, error) {
	n, err := strconv.ParseInt(f.TTL, 10, 64)
	if err != nil || n < 1 || n > 1000000 {
		return 0, 0, fmt.Errorf("enter how long the session stays open as a whole number")
	}
	var ttl time.Duration
	switch f.TTLUnit {
	case "m":
		ttl = time.Duration(n) * time.Minute
	case "h":
		ttl = time.Duration(n) * time.Hour
	case "d":
		ttl = time.Duration(n) * 24 * time.Hour
	default:
		return 0, 0, fmt.Errorf("unknown time unit")
	}
	if ttl > a.cfg.MaxTTL {
		return 0, 0, fmt.Errorf("a session can stay open for at most %s", humanDuration(a.cfg.MaxTTL))
	}
	p, err := strconv.Atoi(f.Participants)
	if err != nil || p < 2 || p > a.cfg.MaxParticipants {
		return 0, 0, fmt.Errorf("max people must be between 2 and %d", a.cfg.MaxParticipants)
	}
	return ttl, p, nil
}

// adminEnd ends a session now: nobody new can join, and deleting its
// LiveKit room disconnects everyone in it. If LiveKit can't be reached,
// the janitor keeps trying.
func (a *app) adminEnd(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isHexID(id, 8) {
		http.NotFound(w, r)
		return
	}
	s, err := a.store.End(id)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		a.log.Error("ending session", "session", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	a.log.Info("session ended by the admin", "session", id)
	a.closeRoom(r.Context(), s)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// adminRemove takes an ended session out of the history. If its LiveKit
// room hasn't been deleted yet, that's tried first.
func (a *app) adminRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s, ok := a.store.Get(id)
	if !isHexID(id, 8) || !ok {
		http.NotFound(w, r)
		return
	}
	if !s.Closed && !s.Active(a.now()) {
		a.closeRoom(r.Context(), s)
	}
	switch err := a.store.Remove(id); err {
	case nil:
		a.log.Info("session removed from the history", "session", id)
	case errNotFound:
	case errOpen:
		a.render(w, http.StatusConflict, "index.html", a.indexData(r.Context(), a.defaultForm(),
			"That session is still open, or LiveKit hasn't confirmed its room is gone yet. Try again in a minute."))
		return
	default:
		a.log.Error("removing session", "session", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// adminRemoveEnded clears every ended session whose room is gone from the
// history.
func (a *app) adminRemoveEnded(w http.ResponseWriter, r *http.Request) {
	n, err := a.store.RemoveEnded()
	if err != nil {
		a.log.Error("removing ended sessions", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	a.log.Info("ended sessions removed from the history", "count", n)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func formatWhen(v any) string {
	switch t := v.(type) {
	case time.Time:
		return t.Local().Format("2006-01-02 15:04 MST")
	case *time.Time:
		if t != nil {
			return t.Local().Format("2006-01-02 15:04 MST")
		}
	}
	return ""
}

func humanDuration(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		if d == 24*time.Hour {
			return "1 day"
		}
		return fmt.Sprintf("%d days", d/(24*time.Hour))
	case d%time.Hour == 0:
		if d == time.Hour {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}

// sessionLink opens the join page with the code already filled in. The
// code goes in the fragment, which browsers never send to a server, so it
// stays out of proxy, Cloudflare and access logs; the page reads it and
// removes it from the address bar. It's written without dashes to keep the
// link short enough for a QR code with the logo in the middle. An encrypted
// session's key follows the code after a dot, so it never reaches a server
// either: the page sends only the code to /api/join.
func (a *app) sessionLink(code, key string) string {
	if a.cfg.PublicURL == "" {
		return ""
	}
	if key != "" {
		return a.cfg.PublicURL + "/#" + code + "." + key
	}
	return a.cfg.PublicURL + "/#" + code
}
