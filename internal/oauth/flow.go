// SPDX-License-Identifier: GPL-3.0-or-later

package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// FlowTTL is how long a started browser flow waits for its answer.
const FlowTTL = 10 * time.Minute

const maxPending = 32

// Pending is a started authorization-code flow.
type Pending struct {
	// Key names what is being connected (a secret name).
	Key      string
	Verifier string
	Expires  time.Time
}

// Flows remembers started browser flows by their state parameter, in memory: a flow does
// not survive a restart, the user simply starts it again.
type Flows struct {
	Now func() time.Time

	mu      sync.Mutex
	pending map[string]Pending
}

func (f *Flows) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Begin starts a flow for key with the given PKCE verifier ("" for none) and returns its state.
func (f *Flows) Begin(key, verifier string) (string, error) {
	state, err := NewState()
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.pending == nil {
		f.pending = map[string]Pending{}
	}
	for s, p := range f.pending {
		if !now.Before(p.Expires) {
			delete(f.pending, s)
		}
	}
	if len(f.pending) >= maxPending {
		return "", errors.New("too many flows are waiting; try again in a few minutes")
	}
	f.pending[state] = Pending{Key: key, Verifier: verifier, Expires: now.Add(FlowTTL)}
	return state, nil
}

// Take returns and forgets the flow of a state; false when it is unknown or expired.
func (f *Flows) Take(state string) (Pending, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[state]
	delete(f.pending, state)
	if !ok || !f.now().Before(p.Expires) {
		return Pending{}, false
	}
	return p, true
}

// Latest returns the newest waiting flow of key, for the paste flow where the user hands
// over just a code.
func (f *Flows) Latest(key string) (state string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	var newest time.Time
	for s, c := range f.pending {
		if c.Key == key && now.Before(c.Expires) && (!ok || c.Expires.After(newest)) {
			state, newest, ok = s, c.Expires, true
		}
	}
	return state, ok
}

// ParsePaste reads what a user pastes after authorizing in a browser that could not reach
// this service: the redirect URL (or just its query) with code and state, or a bare code.
// state is "" for a bare code.
func ParsePaste(input string) (code, state string, err error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", "", errors.New("nothing was pasted")
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[i+1:]
	}
	if strings.ContainsAny(s, "=&") {
		q, qerr := url.ParseQuery(strings.TrimPrefix(s, "#"))
		if qerr != nil {
			return "", "", errors.New("the pasted address is not valid")
		}
		if q.Get("error") != "" {
			return "", "", fmt.Errorf("the service refused access: %s", q.Get("error"))
		}
		if q.Get("code") == "" {
			return "", "", errors.New("the pasted address has no code")
		}
		return q.Get("code"), q.Get("state"), nil
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return "", "", errors.New("the pasted code must be a single word")
	}
	return s, "", nil
}

// Source hands out a valid access token, refreshing it shortly before it expires and
// persisting the new token set. One refresh runs at a time.
type Source struct {
	// Get returns the stored value (Token.Encode or a bare token); "" when none.
	Get func(ctx context.Context) (string, error)
	// Put stores the refreshed token set.
	Put func(ctx context.Context, value string) error
	// Client builds the OAuth client for a refresh; it is called each time, so a client id or
	// secret changed in the UI applies at once.
	Client func(ctx context.Context) (*Client, error)
	// Skew is how long before expiry a token is refreshed (default one minute).
	Skew time.Duration
	Now  func() time.Time

	mu sync.Mutex
}

// ErrNotConnected means no token is stored.
var ErrNotConnected = errors.New("oauth: not connected; connect the account in Settings, Lists")

// ErrExpired means the token expired and cannot be refreshed.
var ErrExpired = errors.New("oauth: the token expired and cannot be refreshed; connect the account again in Settings, Lists")

// Token returns the access token to use now.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.Get(ctx)
	if err != nil {
		return "", err
	}
	if raw == "" {
		return "", ErrNotConnected
	}
	t, err := Parse(raw)
	if err != nil {
		return "", err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	skew := s.Skew
	if skew == 0 {
		skew = time.Minute
	}
	if !t.Expired(now(), skew) {
		return t.AccessToken, nil
	}
	if t.RefreshToken == "" || s.Client == nil || s.Put == nil {
		if t.Expired(now(), 0) {
			return "", ErrExpired
		}
		return t.AccessToken, nil
	}
	c, err := s.Client(ctx)
	if err != nil {
		return "", err
	}
	nt, err := c.Refresh(ctx, t.RefreshToken)
	if err != nil {
		var oe *Error
		if errors.As(err, &oe) && oe.Rejected() || t.Expired(now(), 0) {
			return "", fmt.Errorf("%w (%w)", ErrExpired, err)
		}
		return t.AccessToken, nil // still valid for now; try again next time
	}
	if err := s.Put(ctx, nt.Encode()); err != nil {
		return "", fmt.Errorf("oauth: store the refreshed token: %w", err)
	}
	return nt.AccessToken, nil
}
