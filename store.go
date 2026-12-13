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

// A Session is one screen-sharing room and the code that opens it. Joins
// look the code up by its hash; the code itself is kept too, so the admin
// page can show it again while the session is open.
type Session struct {
	ID       string `json:"id"` // 16 hex characters; also names the LiveKit room
	CodeHash string `json:"codeHash"`
	// Code is the code without dashes. Sessions made before 0.4.0 only have
	// the hash.
	Code string `json:"code,omitempty"`
	// Label is from sessions made before 0.4.0; new ones go by their ID.
	Label           string     `json:"label,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"` // ended early by the admin
	MaxParticipants int        `json:"maxParticipants"`
	// Closed is set once the LiveKit room has been deleted after the session
	// ended, which disconnects everyone still in it.
	Closed bool `json:"closed,omitempty"`
	// E2EEKey is the end-to-end encryption key for the media, for sessions
	// made with encryption on (the default since 0.6.0). It travels only in
	// the link's fragment and the admin page: never to LiveKit, and never
	// over the public port.
	E2EEKey string `json:"e2eeKey,omitempty"`
}

// Encrypted reports whether the session's media is end-to-end encrypted.
func (s Session) Encrypted() bool { return s.E2EEKey != "" }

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

// Name is what pages call the session: its ID, or the label it was given
// before 0.4.0.
func (s Session) Name() string {
	if s.Label != "" {
		return s.Label
	}
	return s.ID
}

// RoomName is the session's room in LiveKit.
func (s Session) RoomName() string { return "screenshare-" + s.ID }

var (
	errNotFound = errors.New("not found")
	errOpen     = errors.New("session still open")
)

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

// Create makes a session and returns its code (without dashes).
func (s *Store) Create(ttl time.Duration, maxParticipants int, e2ee bool) (string, Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	code := generateCode()
	for s.byHash[hashCode(code)] != "" {
		code = generateCode()
	}
	id := randomHex(8)
	for s.sessions[id] != nil {
		id = randomHex(8)
	}
	sess := &Session{
		ID:              id,
		CodeHash:        hashCode(code),
		Code:            code,
		CreatedAt:       now.UTC().Truncate(time.Second),
		ExpiresAt:       now.Add(ttl).UTC().Truncate(time.Second),
		MaxParticipants: maxParticipants,
	}
	if e2ee {
		sess.E2EEKey = generateE2EEKey()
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

// Remove forgets an ended session whose LiveKit room is gone, taking it
// out of the admin page's history.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return errNotFound
	}
	if sess.Active(s.now()) || !sess.Closed {
		return errOpen
	}
	delete(s.sessions, id)
	delete(s.byHash, sess.CodeHash)
	if err := s.saveLocked(); err != nil {
		s.sessions[id] = sess
		s.byHash[sess.CodeHash] = id
		return err
	}
	return nil
}

// RemoveEnded forgets every ended session whose LiveKit room is gone and
// returns how many it removed.
func (s *Store) RemoveEnded() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	removed := map[string]*Session{}
	for id, sess := range s.sessions {
		if sess.Closed && !sess.Active(now) {
			removed[id] = sess
			delete(s.sessions, id)
			delete(s.byHash, sess.CodeHash)
		}
	}
	if len(removed) == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		for id, sess := range removed {
			s.sessions[id] = sess
			s.byHash[sess.CodeHash] = id
		}
		return 0, err
	}
	return len(removed), nil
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
