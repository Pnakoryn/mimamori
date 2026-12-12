// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// openVault opens the secret store of the database, creating data_dir/secret.key on first
// use.
func openVault(cfg *config.Config, st *store.Store) (*secrets.Vault, error) {
	return secrets.Open(st, cfg.DataDir)
}
