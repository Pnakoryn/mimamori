// SPDX-License-Identifier: GPL-3.0-or-later

package approval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestLinksSignVerifyAndExpire(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	l := &Links{Store: st, BaseURL: "https://anime.lan/", Now: func() time.Time { return now }}

	tok, err := l.Sign(ctx, LinkApprove, []int64{3, 1, 2}, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if u := l.URL(tok); !strings.HasPrefix(u, "https://anime.lan"+LinkPath) {
		t.Errorf("url %q", u)
	}
	action, ids, err := l.Verify(ctx, tok)
	if err != nil || action != LinkApprove || len(ids) != 3 || ids[0] != 1 {
		t.Fatalf("verify: %q %v %v", action, ids, err)
	}

	// The key is stored, so a second Links verifies the same token (and survives a restart).
	l2 := &Links{Store: st, BaseURL: "https://anime.lan", Now: l.Now}
	if _, _, err := l2.Verify(ctx, tok); err != nil {
		t.Errorf("second instance: %v", err)
	}

	// A forged payload, a forged signature and garbage are refused.
	payload, sig, _ := strings.Cut(tok, ".")
	// Change the first character, which carries six whole bits: changing the last ones (as
	// before) left the signature as it was when it already ended in "AA" or the changed bits
	// were base64 padding, and the test failed about once in a thousand runs.
	forged := "A" + sig[1:]
	if sig[0] == 'A' {
		forged = "B" + sig[1:]
	}
	other, _ := l.Sign(ctx, LinkReject, []int64{1}, now.Add(time.Hour))
	otherPayload, _, _ := strings.Cut(other, ".")
	for name, bad := range map[string]string{
		"swapped payload": otherPayload + "." + sig,
		"no signature":    payload,
		"bad signature":   payload + "." + forged,
		"garbage":         "x.y",
		"empty":           "",
	} {
		if _, _, err := l.Verify(ctx, bad); !errors.Is(err, ErrBadLink) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Expired.
	now = now.Add(2 * time.Hour)
	if _, _, err := l.Verify(ctx, tok); !errors.Is(err, ErrBadLink) {
		t.Errorf("expired link: %v", err)
	}
	// A new key invalidates old links.
	if err := st.SetSettingJSON(ctx, LinkKeySetting, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-2 * time.Hour)
	if _, _, err := l.Verify(ctx, tok); !errors.Is(err, ErrBadLink) {
		t.Errorf("link signed with an old key: %v", err)
	}
	if _, err := l.Sign(ctx, "delete", []int64{1}, now); err == nil {
		t.Error("unknown action signed")
	}
	if _, err := l.Sign(ctx, LinkApprove, nil, now); err == nil {
		t.Error("link without entries signed")
	}
}
