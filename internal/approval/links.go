// SPDX-License-Identifier: GPL-3.0-or-later

package approval

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// LinkPath is the route of the signed links; the token follows it.
const LinkPath = "/approval-link/"

// LinkKeySetting is the settings key of the signing key.
const LinkKeySetting = "approval.link_key"

// maxLinkIDs bounds how many picks one link decides (it has to fit a header of a push).
const maxLinkIDs = 25

// Link actions.
const (
	LinkApprove = "approve"
	LinkReject  = "reject"
)

// ErrBadLink is returned for a token that is malformed, forged or expired.
var ErrBadLink = errors.New("approval: the link is invalid or has expired")

// Links makes and checks the signed links of the notification buttons. A link names an
// action and the queue entries it decides; it is signed with a random key kept in the
// settings and expires with the earliest of those entries. It is one-time in effect: an
// entry is decided once, so a replayed link finds nothing pending and does nothing.
type Links struct {
	Store *store.Store
	// BaseURL is how the browser (or the phone) reaches the service; links need it.
	BaseURL string
	Now     func() time.Time
}

type linkClaims struct {
	Action string  `json:"a"`
	IDs    []int64 `json:"i"`
	Expiry int64   `json:"e"`
}

func (l *Links) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Enabled reports whether links can be made (a base URL is configured).
func (l *Links) Enabled() bool { return l != nil && l.Store != nil && l.BaseURL != "" }

func (l *Links) key(ctx context.Context) ([]byte, error) {
	var hexKey string
	err := l.Store.GetSettingJSON(ctx, LinkKeySetting, &hexKey)
	if err == nil {
		if k, derr := hex.DecodeString(hexKey); derr == nil && len(k) == 32 {
			return k, nil
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := l.Store.SetSettingJSON(ctx, LinkKeySetting, hex.EncodeToString(k)); err != nil {
		return nil, err
	}
	return k, nil
}

// Sign returns the token for action on the given entries (at most 25), valid until expiry.
func (l *Links) Sign(ctx context.Context, action string, ids []int64, expiry time.Time) (string, error) {
	if action != LinkApprove && action != LinkReject {
		return "", fmt.Errorf("approval: unknown link action %q", action)
	}
	if len(ids) == 0 || len(ids) > maxLinkIDs {
		return "", fmt.Errorf("approval: a link decides 1 to %d entries", maxLinkIDs)
	}
	key, err := l.key(ctx)
	if err != nil {
		return "", err
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	body, err := json.Marshal(linkClaims{Action: action, IDs: ids, Expiry: expiry.Unix()})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + sign(key, payload), nil
}

func sign(key []byte, payload string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// Verify checks a token and returns its action and entries.
func (l *Links) Verify(ctx context.Context, token string) (action string, ids []int64, err error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok || payload == "" || sig == "" {
		return "", nil, ErrBadLink
	}
	key, err := l.key(ctx)
	if err != nil {
		return "", nil, err
	}
	if !hmac.Equal([]byte(sig), []byte(sign(key, payload))) {
		return "", nil, ErrBadLink
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", nil, ErrBadLink
	}
	var c linkClaims
	if err := json.Unmarshal(body, &c); err != nil || len(c.IDs) == 0 || len(c.IDs) > maxLinkIDs {
		return "", nil, ErrBadLink
	}
	if (c.Action != LinkApprove && c.Action != LinkReject) || !l.now().Before(time.Unix(c.Expiry, 0)) {
		return "", nil, ErrBadLink
	}
	return c.Action, c.IDs, nil
}

// URL is the address of a token.
func (l *Links) URL(token string) string {
	return strings.TrimRight(l.BaseURL, "/") + LinkPath + token
}

// QueueURL is the address of the approval queue page.
func (l *Links) QueueURL() string { return strings.TrimRight(l.BaseURL, "/") + "/approvals" }

// ForEntries makes the approve and reject links for the given pending entries; they expire
// with the earliest of them. At most 25 entries; more get no links (the queue page does).
func (l *Links) ForEntries(ctx context.Context, as []store.Approval) (approve, reject string, err error) {
	if !l.Enabled() || len(as) == 0 || len(as) > maxLinkIDs {
		return "", "", nil
	}
	ids := make([]int64, len(as))
	exp := as[0].ExpiresAt
	for i, a := range as {
		ids[i] = a.ID
		if a.ExpiresAt.Before(exp) {
			exp = a.ExpiresAt
		}
	}
	at, err := l.Sign(ctx, LinkApprove, ids, exp)
	if err != nil {
		return "", "", err
	}
	rt, err := l.Sign(ctx, LinkReject, ids, exp)
	if err != nil {
		return "", "", err
	}
	return l.URL(at), l.URL(rt), nil
}
