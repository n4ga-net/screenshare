package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodes(t *testing.T) {
	c := generateCode()
	if len(c) != codeLen {
		t.Fatalf("code %q", c)
	}
	f := formatCode(c)
	if len(f) != codeLen+3 || strings.Count(f, "-") != 3 {
		t.Errorf("formatted %q", f)
	}
	if n, ok := normalizeCode(" " + strings.ToLower(f) + " "); !ok || n != c {
		t.Errorf("normalize(%q) = %q %v", f, n, ok)
	}
	if n, ok := normalizeCode("oooo-iiii-llll-0000"); !ok || n != "0000111111110000" {
		t.Errorf("look-alikes: %q %v", n, ok)
	}
	for _, bad := range []string{"", "ABCD", "UUUU-UUUU-UUUU-UUUU", "ÅAAA-AAAA-AAAA-AAAA", strings.Repeat("A", 65)} {
		if _, ok := normalizeCode(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"Alice":                 "Alice",
		"  Bob   Smith  ":       "Bob Smith",
		"Eve\u202eevil":         "Eveevil",
		"Tab\tand\nnewline":     "Tab and newline",
		"Zero\u200bwidth":       "Zerowidth",
		strings.Repeat("é", 40): strings.Repeat("é", 40),
	} {
		if got, ok := cleanName(in); !ok || got != want {
			t.Errorf("cleanName(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "   ", "\u202e", strings.Repeat("a", 41), "\xff"} {
		if got, ok := cleanName(bad); ok {
			t.Errorf("cleanName(%q) = %q, want refused", bad, got)
		}
	}
}

func TestConfigErrors(t *testing.T) {
	dir := t.TempDir()
	short := writeFile(t, dir, "short", "too short")
	env := map[string]string{
		"SCREENSHARE_ADMIN_PASSWORD_FILE":     short,
		"SCREENSHARE_LIVEKIT_API_SECRET_FILE": short,
		"SCREENSHARE_LIVEKIT_URL":             "ftp://livekit",
		"SCREENSHARE_PUBLIC_URL":              "https://x.example.com/path",
		"SCREENSHARE_DEFAULT_TTL":             "200h",
	}
	_, err := loadConfig(func(k string) string { return env[k] })
	if err == nil {
		t.Fatal("bad config accepted")
	}
	for _, want := range []string{"admin password", "LiveKit API secret", "SCREENSHARE_LIVEKIT_API_KEY", "SCREENSHARE_LIVEKIT_URL", "SCREENSHARE_PUBLIC_URL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error doesn't mention %s: %v", want, err)
		}
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg := testConfig(t, t.TempDir(), "http://livekit.screenshare.svc:7880/")
	if cfg.DefaultTTL != 4*time.Hour || cfg.MaxTTL != 7*24*time.Hour {
		t.Errorf("TTLs %v %v", cfg.DefaultTTL, cfg.MaxTTL)
	}
	if cfg.LiveKitURL != "http://livekit.screenshare.svc:7880" {
		t.Errorf("LiveKit URL %q", cfg.LiveKitURL)
	}
	if cfg.DefaultParticipants != 10 || cfg.MaxParticipants != 25 {
		t.Errorf("participants %d %d", cfg.DefaultParticipants, cfg.MaxParticipants)
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Hour: "1 hour", 4 * time.Hour: "4 hours", 24 * time.Hour: "1 day",
		168 * time.Hour: "7 days", 90 * time.Minute: "90 minutes",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestParticipantSharing(t *testing.T) {
	for src, want := range map[string]bool{`"SCREEN_SHARE"`: true, `3`: true, `"CAMERA"`: false, `"SCREEN_SHARE_AUDIO"`: false} {
		p := participant{Tracks: []trackInfo{{Source: []byte(src)}}}
		if p.Sharing() != want {
			t.Errorf("source %s: sharing %v", src, !want)
		}
	}
}

// Sessions saved before 0.4.0 have a label and only the code's hash.
func TestOldSessionsLoad(t *testing.T) {
	dir := t.TempDir()
	old := `{"version":1,"sessions":[{"id":"0123456789abcdef","codeHash":"` + hashCode("AAAABBBBCCCCDDDD") +
		`","label":"Game night","createdAt":"2026-12-12T18:00:00Z","expiresAt":"2026-12-12T22:00:00Z","maxParticipants":6}]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(dir, func() time.Time { return time.Date(2026, 12, 12, 19, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	s, ok := st.Lookup("AAAABBBBCCCCDDDD")
	if !ok || s.Code != "" || s.Name() != "Game night" {
		t.Fatalf("old session: %+v %v", s, ok)
	}
	if _, n, _ := st.Create(time.Hour, 5, false); n.Name() != n.ID || n.Code == "" {
		t.Fatalf("new session: %+v", n)
	}
}
