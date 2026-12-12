package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// A Session is one screen-sharing room and the code that opens it. Only a
// hash of the code is kept.
type Session struct {
	ID              string     `json:"id"` // 16 hex characters; also names the LiveKit room
	CodeHash        string     `json:"codeHash"`
	Label           string     `json:"label"`
	CreatedAt       time.Time  `json:"createdAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"` // ended early by the admin
	MaxParticipants int        `json:"maxParticipants"`
	// Closed is set once the LiveKit room has been deleted after the session
	// ended, which disconnects everyone still in it.
	Closed bool `json:"closed,omitempty"`
}

// Active reports whether people can still join.
func (s Session) Active(now time.Time) bool {
	return s.EndedAt == nil && now.Before(s.ExpiresAt)
}

// EndTime is when the session stopped (or will stop) taking people.
func (s Session) EndTime() time.Time {
	if s.EndedAt != nil && s.EndedAt.Before(s.ExpiresAt) {
		return *s.EndedAt
	}
	return s.ExpiresAt
}

// RoomName is the session's room in LiveKit.
func (s Session) RoomName() string { return "screenshare-" + s.ID }

const maxLabelRunes = 60

var errNotFound = errors.New("not found")

// Store keeps the sessions in memory and in state.json in the data
// directory, rewritten (and synced) on every change. It's small: one record
// per session, and ended ones are dropped after the retention period.
type Store struct {
	mu       sync.Mutex
	path     string
	now      func() time.Time
	sessions map[string]*Session
	byHash   map[string]string
}

type stateFile struct {
	Version  int        `json:"version"`
	Sessions []*Session `json:"sessions"`
}

func OpenStore(dir string, now func() time.Time) (*Store, error) {
	s := &Store{
		path:     filepath.Join(dir, "state.json"),
		now:      now,
		sessions: map[string]*Session{},
		byHash:   map[string]string{},
	}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, s.saveLocked() // fails early if the directory isn't writable
	}
	if err != nil {
		return nil, err
	}
	var st stateFile
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("reading %s: %w", s.path, err)
	}
	if st.Version != 1 {
		return nil, fmt.Errorf("%s has unknown version %d", s.path, st.Version)
	}
	for _, sess := range st.Sessions {
		if !isHexID(sess.ID, 8) || sess.CodeHash == "" {
			return nil, fmt.Errorf("%s has a broken session record", s.path)
		}
		s.sessions[sess.ID] = sess
		s.byHash[sess.CodeHash] = sess.ID
	}
	return s, nil
}

// Create makes a session and returns its code (without dashes), which is
// never stored.
func (s *Store) Create(label string, ttl time.Duration, maxParticipants int) (string, Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	code := generateCode()
	id := randomHex(8)
	for s.sessions[id] != nil {
		id = randomHex(8)
	}
	sess := &Session{
		ID:              id,
		CodeHash:        hashCode(code),
		Label:           label,
		CreatedAt:       now.UTC().Truncate(time.Second),
		ExpiresAt:       now.Add(ttl).UTC().Truncate(time.Second),
		MaxParticipants: maxParticipants,
	}
	s.sessions[id] = sess
	s.byHash[sess.CodeHash] = id
	if err := s.saveLocked(); err != nil {
		delete(s.sessions, id)
		delete(s.byHash, sess.CodeHash)
		return "", Session{}, err
	}
	return code, *sess, nil
}

// Lookup finds the session for a normalized code, ended or not.
func (s *Store) Lookup(code string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byHash[hashCode(code)]
	if !ok {
		return Session{}, false
	}
	return *s.sessions[id], true
}

func (s *Store) Get(id string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *sess, true
}

// End stops a session from taking anyone new. The caller then deletes its
// LiveKit room; the janitor retries if that fails.
func (s *Store) End(id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return Session{}, errNotFound
	}
	if sess.EndedAt == nil {
		t := s.now().UTC().Truncate(time.Second)
		sess.EndedAt = &t
		if err := s.saveLocked(); err != nil {
			sess.EndedAt = nil
			return Session{}, err
		}
	}
	return *sess, nil
}

// MarkClosed records that a session's LiveKit room is gone.
func (s *Store) MarkClosed(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok || sess.Closed {
		return nil
	}
	sess.Closed = true
	if err := s.saveLocked(); err != nil {
		sess.Closed = false
		return err
	}
	return nil
}

// List returns all sessions, newest first.
func (s *Store) List() []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, *sess)
	}
	slices.SortFunc(out, func(a, b Session) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// ToClose lists ended sessions whose LiveKit room hasn't been deleted yet.
func (s *Store) ToClose(now time.Time) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Session
	for _, sess := range s.sessions {
		if !sess.Closed && !sess.Active(now) {
			out = append(out, *sess)
		}
	}
	return out
}

// Cleanup forgets closed sessions that ended more than retention ago.
func (s *Store) Cleanup(retention time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	changed := false
	for id, sess := range s.sessions {
		if sess.Closed && now.Sub(sess.EndTime()) > retention {
			delete(s.sessions, id)
			delete(s.byHash, sess.CodeHash)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

// saveLocked writes state.json atomically: a synced temporary file renamed
// over the old one.
func (s *Store) saveLocked() error {
	st := stateFile{Version: 1, Sessions: make([]*Session, 0, len(s.sessions))}
	for _, sess := range s.sessions {
		st.Sessions = append(st.Sessions, sess)
	}
	slices.SortFunc(st.Sessions, func(a, b *Session) int { return strings.Compare(a.ID, b.ID) })
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(s.path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// cleanLabel checks an admin-typed label.
func cleanLabel(in string) (string, bool) {
	l := strings.TrimSpace(in)
	if l == "" || !utf8.ValidString(l) || utf8.RuneCountInString(l) > maxLabelRunes ||
		strings.ContainsFunc(l, unicode.IsControl) {
		return "", false
	}
	return l, true
}

const maxNameRunes = 40

// cleanName turns a typed display name into one safe to show others: no
// control or invisible formatting characters (like a right-to-left
// override), runs of spaces collapsed, at most maxNameRunes characters.
// Pages only ever show it as text.
func cleanName(in string) (string, bool) {
	if !utf8.ValidString(in) || len(in) > 1024 {
		return "", false
	}
	var b strings.Builder
	space := false
	for _, r := range in {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == utf8.RuneError:
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	n := b.String()
	if n == "" || utf8.RuneCountInString(n) > maxNameRunes {
		return "", false
	}
	return n, true
}
