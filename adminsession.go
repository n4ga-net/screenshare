package main

import (
	"crypto/rand"
	"sync"
	"time"
)

const (
	adminCookie = "__Host-screenshare-admin"
	// An admin session ends after adminIdle without a request, and after
	// adminMaxAge however busy it is.
	adminIdle   = time.Hour
	adminMaxAge = 12 * time.Hour
	// More sign-ins than this drop the oldest session; it's one admin.
	maxAdminSessions = 20
)

// adminSessions holds signed-in admin browsers. Only a hash of each token
// is kept, and they live in memory, so a restart signs the admin out.
type adminSessions struct {
	mu sync.Mutex
	m  map[string]*adminSession
}

type adminSession struct {
	created, lastSeen time.Time
}

func newAdminSessions() *adminSessions {
	return &adminSessions{m: map[string]*adminSession{}}
}

func (s *adminSessions) Create(now time.Time) string {
	tok := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	for len(s.m) >= maxAdminSessions {
		var oldest string
		for k, e := range s.m {
			if oldest == "" || e.created.Before(s.m[oldest].created) {
				oldest = k
			}
		}
		delete(s.m, oldest)
	}
	s.m[tokenKey(tok)] = &adminSession{created: now, lastSeen: now}
	return tok
}

// Valid reports whether tok is a live session, and counts this as activity.
func (s *adminSessions) Valid(tok string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := tokenKey(tok)
	e := s.m[k]
	if e == nil {
		return false
	}
	if !adminSessionLive(e, now) {
		delete(s.m, k)
		return false
	}
	e.lastSeen = now
	return true
}

func (s *adminSessions) Delete(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, tokenKey(tok))
}

func (s *adminSessions) Prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
}

func (s *adminSessions) pruneLocked(now time.Time) {
	for k, e := range s.m {
		if !adminSessionLive(e, now) {
			delete(s.m, k)
		}
	}
}

func adminSessionLive(e *adminSession, now time.Time) bool {
	return now.Sub(e.lastSeen) < adminIdle && now.Sub(e.created) < adminMaxAge
}
