package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// liveKit talks to the LiveKit server: it signs access tokens (HS256 JWTs
// with LiveKit's grant claims) and calls its Twirp room API. LiveKit's API
// port is only reachable inside the cluster; browsers reach its /rtc
// signalling path through the app's public port (see rtcProxy).
type liveKit struct {
	base   string // like http://livekit:7880
	key    string
	secret []byte
	client *http.Client
}

func newLiveKit(base, key, secret string) *liveKit {
	return &liveKit{base: base, key: key, secret: []byte(secret), client: &http.Client{Timeout: 10 * time.Second}}
}

// videoGrant is LiveKit's "video" claim. Pointers keep false values in the
// token: LiveKit reads a missing canPublish as true.
type videoGrant struct {
	RoomCreate           bool     `json:"roomCreate,omitempty"`
	RoomList             bool     `json:"roomList,omitempty"`
	RoomAdmin            bool     `json:"roomAdmin,omitempty"`
	RoomJoin             bool     `json:"roomJoin,omitempty"`
	Room                 string   `json:"room,omitempty"`
	CanPublish           *bool    `json:"canPublish,omitempty"`
	CanSubscribe         *bool    `json:"canSubscribe,omitempty"`
	CanPublishData       *bool    `json:"canPublishData,omitempty"`
	CanPublishSources    []string `json:"canPublishSources,omitempty"`
	CanUpdateOwnMetadata *bool    `json:"canUpdateOwnMetadata,omitempty"`
}

type tokenClaims struct {
	Issuer    string     `json:"iss"`
	Subject   string     `json:"sub,omitempty"`
	NotBefore int64      `json:"nbf"`
	Expires   int64      `json:"exp"`
	ID        string     `json:"jti,omitempty"`
	Name      string     `json:"name,omitempty"`
	Video     videoGrant `json:"video"`
}

func (l *liveKit) sign(c tokenClaims) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	unsigned := header + "." + enc.EncodeToString(body)
	mac := hmac.New(sha256.New, l.secret)
	mac.Write([]byte(unsigned))
	return unsigned + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

func ptr[T any](v T) *T { return &v }

// joinToken lets one person into a session's room until the session
// expires. They can watch everything and publish only a screen share and its
// audio: no camera, no microphone, no data messages.
func (l *liveKit) joinToken(s Session, identity, name string, now time.Time) (string, error) {
	return l.sign(tokenClaims{
		Issuer:    l.key,
		Subject:   identity,
		NotBefore: now.Add(-10 * time.Second).Unix(),
		Expires:   s.ExpiresAt.Unix(),
		ID:        identity,
		Name:      name,
		Video: videoGrant{
			RoomJoin:             true,
			Room:                 s.RoomName(),
			CanPublish:           ptr(true),
			CanSubscribe:         ptr(true),
			CanPublishData:       ptr(false),
			CanPublishSources:    []string{"screen_share", "screen_share_audio"},
			CanUpdateOwnMetadata: ptr(false),
		},
	})
}

// twirpError is LiveKit's API error body.
type twirpError struct {
	Status int
	Code   string `json:"code"`
	Msg    string `json:"msg"`
}

func (e *twirpError) Error() string {
	return fmt.Sprintf("livekit: HTTP %d %s: %s", e.Status, e.Code, e.Msg)
}

func isNotFound(err error) bool {
	var te *twirpError
	return errors.As(err, &te) && (te.Code == "not_found" || te.Status == http.StatusNotFound)
}

// call makes a RoomService request with a one-minute admin token.
func (l *liveKit) call(ctx context.Context, method string, grant videoGrant, req, resp any) error {
	now := time.Now()
	tok, err := l.sign(tokenClaims{
		Issuer: l.key, NotBefore: now.Add(-10 * time.Second).Unix(), Expires: now.Add(time.Minute).Unix(), Video: grant,
	})
	if err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, l.base+"/twirp/livekit.RoomService/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+tok)
	res, err := l.client.Do(hr)
	if err != nil {
		return fmt.Errorf("livekit %s: %w", method, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4*mib))
	if err != nil {
		return fmt.Errorf("livekit %s: %w", method, err)
	}
	if res.StatusCode != http.StatusOK {
		te := &twirpError{Status: res.StatusCode}
		_ = json.Unmarshal(b, te)
		return te
	}
	if resp == nil {
		return nil
	}
	if err := json.Unmarshal(b, resp); err != nil {
		return fmt.Errorf("livekit %s: %w", method, err)
	}
	return nil
}

// Rooms are created by the app before it hands out a token (LiveKit's
// auto_create is off), so a room only exists for a session that's open.
// An empty room is dropped after emptyTimeout; the next join creates it
// again. CreateRoom on an existing room returns it unchanged.
const (
	emptyTimeout     = 10 * time.Minute
	departureTimeout = 30 * time.Second
)

func (l *liveKit) createRoom(ctx context.Context, s Session) error {
	return l.call(ctx, "CreateRoom", videoGrant{RoomCreate: true}, map[string]any{
		"name":              s.RoomName(),
		"empty_timeout":     int(emptyTimeout.Seconds()),
		"departure_timeout": int(departureTimeout.Seconds()),
		"max_participants":  s.MaxParticipants,
	}, nil)
}

// deleteRoom disconnects everyone in the room. A room that's already gone
// counts as deleted.
func (l *liveKit) deleteRoom(ctx context.Context, room string) error {
	err := l.call(ctx, "DeleteRoom", videoGrant{RoomCreate: true}, map[string]string{"room": room}, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// participant is the part of LiveKit's ParticipantInfo the admin page shows.
type participant struct {
	Identity string      `json:"identity"`
	Name     string      `json:"name"`
	Tracks   []trackInfo `json:"tracks"`
}

type trackInfo struct {
	// Source comes as an enum name ("SCREEN_SHARE") or number (3),
	// depending on how the server encodes it.
	Source json.RawMessage `json:"source"`
}

// Sharing reports whether the participant is publishing a screen share.
func (p participant) Sharing() bool {
	for _, t := range p.Tracks {
		switch string(t.Source) {
		case `"SCREEN_SHARE"`, `3`:
			return true
		}
	}
	return false
}

func (l *liveKit) listParticipants(ctx context.Context, room string) ([]participant, error) {
	var resp struct {
		Participants []participant `json:"participants"`
	}
	err := l.call(ctx, "ListParticipants", videoGrant{RoomAdmin: true, Room: room}, map[string]string{"room": room}, &resp)
	if isNotFound(err) {
		return nil, nil // no room yet, or it emptied out
	}
	return resp.Participants, err
}
