package main

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/netip"
	"sync"
	"time"
)

// failLimiter counts failures (wrong codes, wrong admin passwords) per
// client in fixed windows. Once a client reaches perKey failures, its
// attempts are refused until its window ends. IPv6 clients are counted per
// /64, since one host usually has a whole /64 to rotate through.
//
// There is deliberately no limit across all clients: it would let anyone
// lock everyone out by sending a few hundred wrong codes. Codes carry 80
// random bits, so guessing is hopeless anyway; the per-client limit keeps the
// logs quiet, and a total above alertAt in one window is reported once so a
// spread-out attempt is still noticed.
//
// At most maxKeys clients are tracked. When that many are active, new ones
// go uncounted rather than refused, so filling the table can't lock anyone
// out, and memory stays bounded.
type failLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	perKey  int
	alertAt int
	maxKeys int
	keys    map[netip.Prefix]*fixedWindow
	all     fixedWindow
}

type fixedWindow struct {
	start   time.Time
	count   int
	flagged bool // refusal (or alert) already reported in this window
}

func (w *fixedWindow) current(now time.Time, d time.Duration) int {
	if now.Sub(w.start) >= d {
		w.start, w.count, w.flagged = now, 0, false
	}
	return w.count
}

func newFailLimiter(window time.Duration, perKey, alertAt int) *failLimiter {
	return &failLimiter{
		window: window, perKey: perKey, alertAt: alertAt, maxKeys: 100000,
		keys: map[netip.Prefix]*fixedWindow{},
	}
}

func limiterKey(ip netip.Addr) netip.Prefix {
	switch {
	case !ip.IsValid():
		return netip.Prefix{}
	case ip.Is4():
		return netip.PrefixFrom(ip, 32)
	default:
		p, _ := ip.Prefix(64)
		return p
	}
}

// Allow reports whether ip may try now. If not, it also says how long until
// it may, and whether this is the first refusal in the window (so callers log
// one line per client per window, not one per request).
func (l *failLimiter) Allow(ip netip.Addr, now time.Time) (ok bool, wait time.Duration, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.keys[limiterKey(ip)]
	if w == nil || w.current(now, l.window) < l.perKey {
		return true, 0, false
	}
	first = !w.flagged
	w.flagged = true
	return false, w.start.Add(l.window).Sub(now), first
}

// Fail records a failure from ip. It reports true once per window when the
// total from all clients reaches alertAt.
func (l *failLimiter) Fail(ip netip.Addr, now time.Time) (alert bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all.current(now, l.window)
	l.all.count++
	if l.all.count >= l.alertAt && !l.all.flagged {
		l.all.flagged, alert = true, true
	}
	k := limiterKey(ip)
	w := l.keys[k]
	if w == nil {
		if len(l.keys) >= l.maxKeys {
			l.pruneLocked(now)
			if len(l.keys) >= l.maxKeys {
				return alert
			}
		}
		w = &fixedWindow{start: now}
		l.keys[k] = w
	}
	w.current(now, l.window)
	w.count++
	return alert
}

func (l *failLimiter) Prune(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
}

func (l *failLimiter) pruneLocked(now time.Time) {
	for k, w := range l.keys {
		if now.Sub(w.start) >= l.window {
			delete(l.keys, k)
		}
	}
}

// rateLimiter is a token bucket per key; joins use one per session, so a
// leaked link can't make the app hammer LiveKit's API with room requests.
type rateLimiter struct {
	mu    sync.Mutex
	rate  float64 // tokens added per second
	burst float64
	m     map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
	warned time.Time
}

func newRateLimiter(rate, burst float64) *rateLimiter {
	return &rateLimiter{rate: rate, burst: burst, m: map[string]*tokenBucket{}}
}

// Take spends a token for key. If there's none, it says how long until there
// is, and whether to log it (at most once a minute per key).
func (l *rateLimiter) Take(key string, now time.Time) (ok bool, wait time.Duration, warn bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.m[key]
	if b == nil {
		b = &tokenBucket{tokens: l.burst, last: now}
		l.m[key] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(l.burst, b.tokens+el*l.rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0, false
	}
	if now.Sub(b.warned) >= time.Minute {
		b.warned, warn = now, true
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second)), warn
}

// Prune forgets buckets that have filled up again; a new one starts full.
// Keys are session IDs, so there are never more than there are sessions.
func (l *rateLimiter) Prune(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, b := range l.m {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.m, k)
		}
	}
}

func tokenKey(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}
