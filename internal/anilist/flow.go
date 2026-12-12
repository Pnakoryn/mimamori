// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"errors"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// The two ways to connect, named after what the user registered with the AniList API client.
const (
	// FlowCallback: the redirect URL of the client is this service's callback URL; AniList
	// redirects the browser back here with an authorization code.
	FlowCallback = "callback"
	// FlowPin: the redirect URL of the client is PinRedirect; AniList shows a token to paste.
	FlowPin = "pin"
)

// SettingFlow is the settings key of the flow the user chose on the AniList page.
const SettingFlow = "anilist.flow"

// ValidFlow reports whether f names a flow.
func ValidFlow(f string) bool { return f == FlowCallback || f == FlowPin }

// LoadFlow returns the chosen flow, or "" when none was chosen yet.
func LoadFlow(ctx context.Context, st *store.Store) (string, error) {
	if st == nil {
		return "", nil
	}
	var f string
	if err := st.GetSettingJSON(ctx, SettingFlow, &f); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	if !ValidFlow(f) {
		return "", nil
	}
	return f, nil
}

// SaveFlow remembers the chosen flow.
func SaveFlow(ctx context.Context, st *store.Store, f string) error {
	return st.SetSettingJSON(ctx, SettingFlow, f)
}

// FlowName describes a flow for messages.
func FlowName(f string) string {
	switch f {
	case FlowCallback:
		return "callback flow (AniList redirects back to this service)"
	case FlowPin:
		return "pin flow (AniList shows a token to paste)"
	}
	return "no flow chosen yet"
}
