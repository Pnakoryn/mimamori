// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import "github.com/Pnakoryn/mimamori/internal/oauth"

// CredentialStatus is a credential's status with, for oauth credentials, the token's.
type CredentialStatus struct {
	Status
	Token *oauth.Info `json:"token,omitempty"`
}
