package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testKey    = "APItestkey"
	testSecret = "0123456789abcdef0123456789abcdef-secret"
	testPass   = "correct horse battery staple"
)

// fakeLiveKit stands in for LiveKit's HTTP port: it records room API calls
// (checking their tokens) and answers /rtc like the real thing would.
type fakeLiveKit struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	calls []fakeCall
	rtc   []*http.Request
	fail  bool
}

type fakeCall struct {
	Method string
	Body   map[string]any
	Claims tokenClaims
}

func newFakeLiveKit(t *testing.T) *fakeLiveKit {
	f := &fakeLiveKit{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /twirp/livekit.RoomService/{method}", func(w http.ResponseWriter, r *http.Request) {
		claims := verifyToken(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.calls = append(f.calls, fakeCall{r.PathValue("method"), body, claims})
		fail := f.fail
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"code":"unavailable","msg":"down"}`)
			return
		}
		switch r.PathValue("method") {
		case "ListParticipants":
			io.WriteString(w, `{"participants":[{"identity":"a","name":"Alice","tracks":[{"source":"SCREEN_SHARE"}]},{"identity":"b","name":"Bob","tracks":[]}]}`)
		case "DeleteRoom":
			if body["room"] == "screenshare-gone" {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"code":"not_found","msg":"room not found"}`)
				return
			}
			io.WriteString(w, `{}`)
		default:
			io.WriteString(w, `{}`)
		}
	})
	rtc := func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.rtc = append(f.rtc, r.Clone(r.Context()))
		f.mu.Unlock()
		if r.Header.Get("Upgrade") != "websocket" {
			io.WriteString(w, "success")
			return
		}
		// A stand-in for the signalling WebSocket: switch protocols, then
		// echo whatever arrives.
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		io.Copy(conn, brw)
	}
	mux.HandleFunc("/rtc", rtc)
	mux.HandleFunc("/rtc/", rtc)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeLiveKit) setFail(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = v
}

func (f *fakeLiveKit) callsTo(method string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func verifyToken(t *testing.T, tok string) tokenClaims {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q isn't a JWT", tok)
	}
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if !hmac.Equal(sig, mac.Sum(nil)) {
		t.Fatal("token signature doesn't verify")
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(hdr) != `{"alg":"HS256","typ":"JWT"}` {
		t.Fatalf("token header %s", hdr)
	}
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c tokenClaims
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	if c.Issuer != testKey {
		t.Fatalf("token issuer %q", c.Issuer)
	}
	return c
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testEnv struct {
	a      *app
	lk     *fakeLiveKit
	clock  *clock
	public *httptest.Server
	admin  *httptest.Server
	dir    string
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testConfig(t *testing.T, dir, lkURL string) Config {
	t.Helper()
	env := map[string]string{
		"SCREENSHARE_DATA_DIR":                dir,
		"SCREENSHARE_ADMIN_USER":              "admin",
		"SCREENSHARE_ADMIN_PASSWORD_FILE":     writeFile(t, dir, "pass", testPass+"\n"),
		"SCREENSHARE_LIVEKIT_URL":             lkURL,
		"SCREENSHARE_LIVEKIT_API_KEY":         testKey,
		"SCREENSHARE_LIVEKIT_API_SECRET_FILE": writeFile(t, dir, "secret", testSecret+"\n"),
		"SCREENSHARE_PUBLIC_URL":              "https://screenshare.example.com",
	}
	cfg, err := loadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	lk := newFakeLiveKit(t)
	c := &clock{t: time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)}
	a, err := newApp(testConfig(t, dir, lk.srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)), c.Now)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{a: a, lk: lk, clock: c, dir: dir}
	e.public = httptest.NewServer(a.publicHandler())
	e.admin = httptest.NewTLSServer(a.adminHandler())
	t.Cleanup(e.public.Close)
	t.Cleanup(e.admin.Close)
	return e
}

func (e *testEnv) join(t *testing.T, code, name string) (*http.Response, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(joinRequest{Code: code, Name: name})
	res, err := http.Post(e.public.URL+"/api/join", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	json.NewDecoder(res.Body).Decode(&out)
	return res, out
}

func TestJoin(t *testing.T) {
	e := newTestEnv(t)
	code, s, err := e.a.store.Create(4*time.Hour, 8, false)
	if err != nil {
		t.Fatal(err)
	}
	// Typed with dashes and in lower case, as someone might read it out.
	res, out := e.join(t, strings.ToLower(formatCode(code)), "  Alice \u202e Smith ")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("join: %d %v", res.StatusCode, out)
	}
	if out["label"] != s.ID { // sessions go by their ID
		t.Errorf("label %v", out["label"])
	}
	c := verifyToken(t, out["token"].(string))
	if c.Name != "Alice Smith" {
		t.Errorf("name %q: the override character should be gone", c.Name)
	}
	if c.Video.Room != s.RoomName() || !c.Video.RoomJoin {
		t.Errorf("grant %+v", c.Video)
	}
	if c.Expires != s.ExpiresAt.Unix() {
		t.Errorf("token expires %d, session %d", c.Expires, s.ExpiresAt.Unix())
	}
	if c.Video.RoomCreate || c.Video.RoomAdmin || c.Video.RoomList {
		t.Errorf("join token has admin grants: %+v", c.Video)
	}
	if got := strings.Join(c.Video.CanPublishSources, ","); got != "screen_share,screen_share_audio" {
		t.Errorf("sources %q", got)
	}
	if c.Video.CanPublishData == nil || *c.Video.CanPublishData {
		t.Error("canPublishData should be false")
	}
	creates := e.lk.callsTo("CreateRoom")
	if len(creates) != 1 || creates[0].Body["name"] != s.RoomName() || creates[0].Body["max_participants"] != float64(8) {
		t.Fatalf("CreateRoom calls %+v", creates)
	}
	if !creates[0].Claims.Video.RoomCreate {
		t.Error("CreateRoom token lacks roomCreate")
	}
}

func TestJoinRefusals(t *testing.T) {
	e := newTestEnv(t)
	code, s, _ := e.a.store.Create(time.Hour, 5, false)

	if res, _ := e.join(t, code, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("empty name: %d", res.StatusCode)
	}
	if res, _ := e.join(t, code, strings.Repeat("a", 41)); res.StatusCode != http.StatusBadRequest {
		t.Errorf("long name: %d", res.StatusCode)
	}

	e.a.store.End(s.ID)
	if res, _ := e.join(t, code, "Bob"); res.StatusCode != http.StatusGone {
		t.Errorf("ended: %d", res.StatusCode)
	}
	code2, _, _ := e.a.store.Create(time.Hour, 5, false)
	e.clock.Add(time.Hour)
	if res, _ := e.join(t, code2, "Bob"); res.StatusCode != http.StatusGone {
		t.Errorf("expired: %d", res.StatusCode)
	}

	for i := 0; i < 10; i++ {
		if res, _ := e.join(t, "AAAA-AAAA-AAAA-AAAA", "Bob"); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d", i, res.StatusCode)
		}
	}
	res, _ := e.join(t, "AAAA-AAAA-AAAA-AAAA", "Bob")
	if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Errorf("11th wrong code: %d", res.StatusCode)
	}
	if n := len(e.lk.callsTo("CreateRoom")); n != 0 {
		t.Errorf("%d rooms created for refused joins", n)
	}
}

func TestJoinLiveKitDown(t *testing.T) {
	e := newTestEnv(t)
	code, _, _ := e.a.store.Create(time.Hour, 5, false)
	e.lk.setFail(true)
	if res, _ := e.join(t, code, "Bob"); res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("LiveKit down: %d", res.StatusCode)
	}
}

func TestJoinCrossOrigin(t *testing.T) {
	e := newTestEnv(t)
	req, _ := http.NewRequest("POST", e.public.URL+"/api/join", strings.NewReader(`{"code":"x","name":"y"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site join: %d", res.StatusCode)
	}
}

func TestPublicPage(t *testing.T) {
	e := newTestEnv(t)
	res, err := http.Get(e.public.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), `<script src="/app.js" defer>`) {
		t.Error("page lacks app.js")
	}
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP %q", csp)
	}
	if pp := res.Header.Get("Permissions-Policy"); !strings.Contains(pp, "display-capture=(self)") || !strings.Contains(pp, "microphone=()") {
		t.Errorf("Permissions-Policy %q", pp)
	}
	// Admin pages aren't on the public port.
	res, _ = http.Get(e.public.URL + "/login")
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("/login on the public port: %d", res.StatusCode)
	}
}

func TestRTCProxy(t *testing.T) {
	e := newTestEnv(t)
	req, _ := http.NewRequest("GET", e.public.URL+"/rtc/v1/validate?access_token=abc", nil)
	req.Header.Set("Cookie", "secret=1")
	req.Header.Set("X-Forwarded-For", "6.6.6.6")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(b) != "success" {
		t.Fatalf("validate: %d %q", res.StatusCode, b)
	}
	e.lk.mu.Lock()
	got := e.lk.rtc[0]
	e.lk.mu.Unlock()
	if got.URL.Path != "/rtc/v1/validate" || got.URL.Query().Get("access_token") != "abc" {
		t.Errorf("forwarded as %s", got.URL)
	}
	if got.Header.Get("Cookie") != "" {
		t.Error("cookie forwarded")
	}
	if xff := got.Header.Get("X-Forwarded-For"); xff != "127.0.0.1" {
		t.Errorf("X-Forwarded-For %q: the client's own header must not be trusted", xff)
	}

	// The room API is never reachable through the public port.
	for _, p := range []string{"/twirp/livekit.RoomService/ListRooms", "/rtcx", "/"} {
		res, _ := http.Post(e.public.URL+p, "application/json", strings.NewReader("{}"))
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d", p, res.StatusCode)
		}
	}
	if n := len(e.lk.callsTo("ListRooms")); n != 0 {
		t.Error("ListRooms reached LiveKit")
	}
}

// The signalling WebSocket outlives the server's read and write timeouts.
func TestRTCWebSocket(t *testing.T) {
	e := newTestEnv(t)
	e.public.Close()
	srv := newServer("", e.a.publicHandler(), e.a.log)
	srv.ReadTimeout, srv.WriteTimeout = 200*time.Millisecond, 200*time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET /rtc/v1?access_token=abc HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %d", res.StatusCode)
	}
	time.Sleep(400 * time.Millisecond) // past both timeouts
	io.WriteString(conn, "ping")
	buf := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo after the timeouts: %q %v", buf, err)
	}
}

func adminClient(t *testing.T, e *testEnv) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := e.admin.Client()
	c.Jar = jar
	res, err := c.PostForm(e.admin.URL+"/login", url.Values{"username": {"admin"}, "password": {testPass}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Request.URL.Path != "/" {
		t.Fatalf("sign-in ended at %d %s", res.StatusCode, res.Request.URL.Path)
	}
	return c
}

func TestAdmin(t *testing.T) {
	e := newTestEnv(t)

	// Signed out, everything sends you to the sign-in page.
	res, _ := e.admin.Client().Get(e.admin.URL + "/")
	res.Body.Close()
	if res.Request.URL.Path != "/login" {
		t.Fatalf("signed out: ended at %s", res.Request.URL.Path)
	}
	res, _ = e.admin.Client().PostForm(e.admin.URL+"/sessions", url.Values{"ttl": {"1"}, "ttl_unit": {"h"}, "participants": {"5"}})
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed-out create: %d", res.StatusCode)
	}
	res, _ = e.admin.Client().PostForm(e.admin.URL+"/login", url.Values{"username": {"admin"}, "password": {"wrong"}})
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", res.StatusCode)
	}

	c := adminClient(t, e)
	res, err := c.PostForm(e.admin.URL+"/sessions", url.Values{"ttl": {"4"}, "ttl_unit": {"h"}, "participants": {"6"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	page := string(b)
	if res.StatusCode != http.StatusOK || !strings.Contains(page, "Session created") ||
		!strings.Contains(page, "https://screenshare.example.com/#") || !strings.Contains(page, `<svg class="qr-code"`) {
		t.Fatalf("created page: %d\n%s", res.StatusCode, page)
	}
	sessions := e.a.store.List()
	if len(sessions) != 1 || sessions[0].MaxParticipants != 6 || sessions[0].ExpiresAt.Sub(sessions[0].CreatedAt) != 4*time.Hour {
		t.Fatalf("sessions %+v", sessions)
	}
	s := sessions[0]
	i := strings.Index(page, "https://screenshare.example.com/#")
	code := page[i+len("https://screenshare.example.com/#") : i+len("https://screenshare.example.com/#")+codeLen]
	if got, ok := e.a.store.Lookup(code); !ok || got.ID != s.ID {
		t.Fatalf("the link's code %q doesn't open the session", code)
	}

	if res.Request.URL.Path != "/sessions/"+s.ID {
		t.Errorf("created page is at %s", res.Request.URL.Path)
	}

	// The code can be shown again while the session is open.
	res, _ = c.Get(e.admin.URL + "/sessions/" + s.ID)
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(b), "https://screenshare.example.com/#"+code) ||
		!strings.Contains(string(b), formatCode(code)) || strings.Contains(string(b), "Session created") {
		t.Errorf("session page: %d\n%s", res.StatusCode, b)
	}
	res, _ = c.Get(e.admin.URL + "/")
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), `href="/sessions/`+s.ID+`"`) {
		t.Errorf("index has no link to the session's code:\n%s", b)
	}

	// An open session can't be removed from the history.
	res, _ = c.PostForm(e.admin.URL+"/sessions/"+s.ID+"/remove", nil)
	res.Body.Close()
	if _, ok := e.a.store.Get(s.ID); !ok || res.StatusCode != http.StatusConflict {
		t.Errorf("removing an open session: %d", res.StatusCode)
	}

	// Too long, too many people.
	for _, f := range []url.Values{
		{"ttl": {"8"}, "ttl_unit": {"d"}, "participants": {"6"}},
		{"ttl": {"1"}, "ttl_unit": {"h"}, "participants": {"26"}},
	} {
		res, _ := c.PostForm(e.admin.URL+"/sessions", f)
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%v: %d", f, res.StatusCode)
		}
	}

	// The index lists who's in the room.
	res, _ = c.Get(e.admin.URL + "/")
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), "Alice") || !strings.Contains(string(b), `class="sharing"`) {
		t.Errorf("index doesn't show the participants:\n%s", b)
	}

	// Ending it deletes the room and stops the code working.
	res, _ = c.PostForm(e.admin.URL+"/sessions/"+s.ID+"/end", nil)
	res.Body.Close()
	if dels := e.lk.callsTo("DeleteRoom"); len(dels) != 1 || dels[0].Body["room"] != s.RoomName() {
		t.Fatalf("DeleteRoom calls %+v", dels)
	}
	if got, _ := e.a.store.Get(s.ID); !got.Closed || got.Active(e.clock.Now()) {
		t.Errorf("after ending: %+v", got)
	}
	if res, _ := e.join(t, code, "Bob"); res.StatusCode != http.StatusGone {
		t.Errorf("join after ending: %d", res.StatusCode)
	}
	// Its page now goes back to the list.
	res, _ = c.Get(e.admin.URL + "/sessions/" + s.ID)
	res.Body.Close()
	if res.Request.URL.Path != "/" {
		t.Errorf("ended session's page ended at %s", res.Request.URL.Path)
	}

	// Ended sessions can be removed from the history, one or all at once.
	res, _ = c.PostForm(e.admin.URL+"/sessions/"+s.ID+"/remove", nil)
	res.Body.Close()
	if _, ok := e.a.store.Get(s.ID); ok || res.Request.URL.Path != "/" {
		t.Errorf("removing an ended session: %d %s", res.StatusCode, res.Request.URL.Path)
	}
	_, s2, _ := e.a.store.Create(time.Hour, 5, false)
	_, s3, _ := e.a.store.Create(time.Hour, 5, false)
	_, open, _ := e.a.store.Create(2*time.Hour, 5, false)
	e.clock.Add(time.Hour)
	e.a.closeEnded(t.Context())
	c = adminClient(t, e) // an hour idle signs the admin out
	res, _ = c.PostForm(e.admin.URL+"/sessions/remove-ended", nil)
	res.Body.Close()
	for _, id := range []string{s2.ID, s3.ID} {
		if _, ok := e.a.store.Get(id); ok {
			t.Errorf("remove-ended kept %s", id)
		}
	}
	if _, ok := e.a.store.Get(open.ID); !ok {
		t.Error("remove-ended removed an open session")
	}
}

func TestJanitorClosesExpired(t *testing.T) {
	e := newTestEnv(t)
	_, s, _ := e.a.store.Create(time.Hour, 5, false)
	ctx := t.Context()
	e.a.closeEnded(ctx)
	if n := len(e.lk.callsTo("DeleteRoom")); n != 0 {
		t.Fatalf("closed an open session")
	}

	e.clock.Add(time.Hour)
	e.lk.setFail(true)
	e.a.closeEnded(ctx)
	if got, _ := e.a.store.Get(s.ID); got.Closed {
		t.Fatal("marked closed though LiveKit failed")
	}
	e.lk.setFail(false)
	e.a.closeEnded(ctx)
	if got, _ := e.a.store.Get(s.ID); !got.Closed {
		t.Fatal("not closed once LiveKit was back")
	}

	e.clock.Add(31 * 24 * time.Hour)
	e.a.store.Cleanup(e.a.cfg.Retention)
	if _, ok := e.a.store.Get(s.ID); ok {
		t.Error("old session kept past retention")
	}
}

func TestDeleteMissingRoom(t *testing.T) {
	e := newTestEnv(t)
	if err := e.a.lk.deleteRoom(t.Context(), "screenshare-gone"); err != nil {
		t.Errorf("deleting a room that's gone: %v", err)
	}
}

func TestStorePersists(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC) }
	s1, err := OpenStore(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	code, sess, _ := s1.Create(time.Hour, 5, true)
	s1.End(sess.ID)
	b, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if !strings.Contains(string(b), code) {
		t.Fatal("state.json doesn't keep the code, so the admin page can't show it again")
	}
	if fi, err := os.Stat(filepath.Join(dir, "state.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state.json mode %v %v", fi.Mode(), err)
	}
	s2, err := OpenStore(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.Lookup(code)
	if !ok || got.ID != sess.ID || got.EndedAt == nil || got.E2EEKey != sess.E2EEKey || !got.Encrypted() {
		t.Fatalf("after reopening: %+v %v", got, ok)
	}
}

func TestThirdPartyNotices(t *testing.T) {
	e := newTestEnv(t)
	res, err := http.Get(e.public.URL + "/third-party-notices.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") ||
		!strings.Contains(string(b), "MIT") {
		t.Fatalf("notices: %d %q\n%s", res.StatusCode, res.Header.Get("Content-Type"), b)
	}
}

func TestAdminE2EE(t *testing.T) {
	e := newTestEnv(t)
	c := adminClient(t, e)

	// The new-session form has encryption on by default.
	res, _ := c.Get(e.admin.URL + "/")
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), `name="e2ee" type="checkbox" checked`) {
		t.Fatalf("encryption isn't on by default:\n%s", b)
	}

	res, err := c.PostForm(e.admin.URL+"/sessions", url.Values{"ttl": {"1"}, "ttl_unit": {"h"}, "participants": {"4"}, "e2ee": {"on"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	s := e.a.store.List()[0]
	if !s.Encrypted() || len(s.E2EEKey) != e2eeKeyLen {
		t.Fatalf("session key %q", s.E2EEKey)
	}
	page := string(b)
	if !strings.Contains(page, "https://screenshare.example.com/#"+s.Code+"."+s.E2EEKey) ||
		!strings.Contains(page, formatCode(s.Code)+"."+formatCode(s.E2EEKey)) || !strings.Contains(page, "End-to-end encrypted") {
		t.Fatalf("session page lacks the key:\n%s", page)
	}
	res, _ = c.Get(e.admin.URL + "/")
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), `class="tag" title="End-to-end encrypted"`) {
		t.Error("the list doesn't mark the session as encrypted")
	}

	// Joining tells the page to encrypt, but never sends the key.
	res, out := e.join(t, s.Code, "Bob")
	if res.StatusCode != http.StatusOK || out["e2ee"] != true {
		t.Fatalf("join: %d %v", res.StatusCode, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), s.E2EEKey) {
		t.Fatal("the join response contains the key")
	}
	for _, call := range e.lk.calls {
		if strings.Contains(fmt.Sprint(call.Body), s.E2EEKey) {
			t.Fatalf("LiveKit got the key: %+v", call)
		}
	}

	// Unticked, the session isn't encrypted and the link has no key.
	res, _ = c.PostForm(e.admin.URL+"/sessions", url.Values{"ttl": {"1"}, "ttl_unit": {"h"}, "participants": {"4"}})
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	var plain Session
	for _, x := range e.a.store.List() {
		if x.ID != s.ID {
			plain = x
		}
	}
	if plain.Encrypted() || !strings.Contains(string(b), "https://screenshare.example.com/#"+plain.Code+"<") {
		t.Fatalf("unencrypted session %+v", plain)
	}
	if _, out := e.join(t, plain.Code, "Carol"); out["e2ee"] != nil {
		t.Errorf("unencrypted join says e2ee: %v", out)
	}

	// The page may start the encryption worker.
	res, _ = e.public.Client().Get(e.public.URL + "/")
	res.Body.Close()
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "worker-src 'self'") {
		t.Error("CSP doesn't allow the encryption worker")
	}
}
