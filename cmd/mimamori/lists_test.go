// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"flag"
	"net/http"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/relations"
)

// The provider set built for a single AniList account (no `[[metadata]]` entry) holds one
// that can search, so "Find shows to follow" and the catalog API work out of the box.
func TestNewListSingleAccountCanSearch(t *testing.T) {
	args, _ := authFixture(t, func(http.ResponseWriter, *http.Request) {})
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	configPath := addConfigFlag(fs)
	if err := fs.Parse(args[1:]); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	vault, err := openVault(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	list, err := newList(cfg, st, vault, nil, relations.NewManager(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, mp := range list.Metadata {
		if _, ok := mp.(metadata.Searcher); ok {
			return
		}
	}
	t.Fatalf("none of the %d metadata providers can search", len(list.Metadata))
}
