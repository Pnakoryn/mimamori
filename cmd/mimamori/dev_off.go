// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !dev

package main

import (
	"context"
	"log/slog"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web"
)

// devBuild is false in every normal build; see dev_on.go.
const devBuild = false

// devDemo does nothing in a normal build: the demo data and its stand-ins (internal/demo)
// are compiled into the dev build only; see dev_on.go.
func devDemo(context.Context, *config.Config, *store.Store, *slog.Logger, *web.Options) (bool, error) {
	return false, nil
}
