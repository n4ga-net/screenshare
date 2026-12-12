package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	kib = 1 << 10
	mib = 1 << 20
)

// Config is read from SCREENSHARE_* environment variables (see README.md).
type Config struct {
	PublicAddr          string
	AdminAddr           string
	DataDir             string
	AdminUser           string
	AdminPassword       string
	TrustedProxies      []netip.Prefix
	CloudflareIPs       []netip.Prefix
	DefaultTTL          time.Duration
	MaxTTL              time.Duration
	DefaultParticipants int
	MaxParticipants     int
	BrandingDir         string
	SiteName            string
	PublicURL           string // where people open the join page; "" means no links

	LiveKitURL    string // LiveKit's HTTP address inside the cluster, like http://livekit:7880
	LiveKitKey    string
	LiveKitSecret string

	// Fixed, not configurable.
	ParticipantsCap int           // highest max-participants an admin can set
	Retention       time.Duration // records of ended sessions are kept this long
}

const (
	minAdminPassword = 16
	// LiveKit refuses API secrets shorter than this.
	minLiveKitSecret = 32
)

func loadConfig(getenv func(string) string) (Config, error) {
	c := Config{
		PublicAddr:      envOr(getenv, "SCREENSHARE_PUBLIC_ADDR", ":8080"),
		AdminAddr:       envOr(getenv, "SCREENSHARE_ADMIN_ADDR", ":8081"),
		DataDir:         envOr(getenv, "SCREENSHARE_DATA_DIR", "/data"),
		AdminUser:       envOr(getenv, "SCREENSHARE_ADMIN_USER", "admin"),
		BrandingDir:     getenv("SCREENSHARE_BRANDING_DIR"),
		SiteName:        strings.TrimSpace(getenv("SCREENSHARE_SITE_NAME")),
		LiveKitKey:      strings.TrimSpace(getenv("SCREENSHARE_LIVEKIT_API_KEY")),
		ParticipantsCap: 100,
		Retention:       30 * 24 * time.Hour,
	}
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}

	var err error
	c.AdminPassword, err = readSecretFile(getenv, "SCREENSHARE_ADMIN_PASSWORD_FILE", "the admin password", minAdminPassword)
	add(err)
	if c.AdminUser == "" {
		add(errors.New("SCREENSHARE_ADMIN_USER must not be empty"))
	}
	c.LiveKitSecret, err = readSecretFile(getenv, "SCREENSHARE_LIVEKIT_API_SECRET_FILE", "the LiveKit API secret", minLiveKitSecret)
	add(err)
	if c.LiveKitKey == "" {
		add(errors.New("SCREENSHARE_LIVEKIT_API_KEY is required"))
	}
	c.LiveKitURL, err = parseLiveKitURL(getenv("SCREENSHARE_LIVEKIT_URL"))
	add(err)

	if utf8.RuneCountInString(c.SiteName) > 64 || strings.ContainsFunc(c.SiteName, unicode.IsControl) {
		add(errors.New("SCREENSHARE_SITE_NAME must be at most 64 characters with no control characters"))
	}

	c.PublicURL, err = parsePublicURL(getenv("SCREENSHARE_PUBLIC_URL"))
	add(err)
	c.TrustedProxies, err = parsePrefixes("SCREENSHARE_TRUSTED_PROXIES", getenv("SCREENSHARE_TRUSTED_PROXIES"))
	add(err)
	c.CloudflareIPs, err = parsePrefixes("SCREENSHARE_CLOUDFLARE_IPS", getenv("SCREENSHARE_CLOUDFLARE_IPS"))
	add(err)

	c.DefaultTTL, err = parseDuration(getenv, "SCREENSHARE_DEFAULT_TTL", "4h")
	add(err)
	c.MaxTTL, err = parseDuration(getenv, "SCREENSHARE_MAX_TTL", "168h")
	add(err)
	c.DefaultParticipants, err = parseInt(getenv, "SCREENSHARE_DEFAULT_PARTICIPANTS", 10)
	add(err)
	c.MaxParticipants, err = parseInt(getenv, "SCREENSHARE_MAX_PARTICIPANTS", 25)
	add(err)

	if len(errs) == 0 {
		if c.MaxTTL < time.Minute || c.DefaultTTL < time.Minute || c.DefaultTTL > c.MaxTTL {
			add(errors.New("SCREENSHARE_DEFAULT_TTL must be at least a minute and no longer than SCREENSHARE_MAX_TTL"))
		}
		if c.MaxParticipants < 2 || c.MaxParticipants > c.ParticipantsCap {
			add(fmt.Errorf("SCREENSHARE_MAX_PARTICIPANTS must be between 2 and %d", c.ParticipantsCap))
		} else if c.DefaultParticipants < 2 || c.DefaultParticipants > c.MaxParticipants {
			add(errors.New("SCREENSHARE_DEFAULT_PARTICIPANTS must be between 2 and SCREENSHARE_MAX_PARTICIPANTS"))
		}
	}
	return c, errors.Join(errs...)
}

// readSecretFile reads a secret from the file named by key, without its
// trailing newline, and checks its length.
func readSecretFile(getenv func(string) string, key, what string, minLen int) (string, error) {
	f := getenv(key)
	if f == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", what, err)
	}
	s := strings.TrimRight(string(b), "\r\n")
	if len(s) < minLen {
		return "", fmt.Errorf("%s must be at least %d characters", what, minLen)
	}
	return s, nil
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}

func parseDuration(getenv func(string) string, key, def string) (time.Duration, error) {
	d, err := time.ParseDuration(envOr(getenv, key, def))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func parseInt(getenv func(string) string, key string, def int) (int, error) {
	v := getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

// parsePrefixes reads a comma- or space-separated list of IPs and CIDRs.
func parsePrefixes(key, v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not an IP address or CIDR", key, f)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// parsePublicURL checks SCREENSHARE_PUBLIC_URL: the join page's address as
// people reach it, like https://screenshare.example.com. The admin page
// builds each session's link from it.
func parsePublicURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(s, "#") ||
		(u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("SCREENSHARE_PUBLIC_URL must be like https://screenshare.example.com, got %q", s)
	}
	return u.Scheme + "://" + u.Host, nil
}

// parseLiveKitURL checks SCREENSHARE_LIVEKIT_URL: LiveKit's own HTTP port,
// which the app calls for its room API and forwards /rtc to.
func parseLiveKitURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("SCREENSHARE_LIVEKIT_URL is required")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("SCREENSHARE_LIVEKIT_URL must be like http://livekit:7880, got %q", s)
	}
	return u.Scheme + "://" + u.Host, nil
}
