// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
)

var infoHashRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

const sourcesSkip = "E2E_SOURCES=1 not set (the source checks hit public sites, so they are opt-in)"

func TestSourceNyaa(t *testing.T) {
	e := loadEnv(t)
	if !e.Sources {
		t.Skip(sourcesSkip)
	}
	c, err := nyaa.New(nyaa.Options{BaseURL: e.NyaaURL, CacheTTL: -1})
	if err != nil {
		fatalf(t, e, "%v", err)
	}
	// The same query the doctor uses: the latest English-translated anime releases.
	checkSource(t, e, c, source.Query{Category: "1_2"})
}

func TestSourceAnimeTosho(t *testing.T) {
	e := loadEnv(t)
	if !e.Sources {
		t.Skip(sourcesSkip)
	}
	c, err := animetosho.New(animetosho.Options{BaseURL: e.AnimeToshoURL, CacheTTL: -1})
	if err != nil {
		fatalf(t, e, "%v", err)
	}
	checkSource(t, e, c, source.Query{Text: "subsplease 1080p"})
}

// checkSource runs one query and checks that the answer parsed into usable releases.
func checkSource(t *testing.T, e Env, s source.Source, q source.Query) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	rels, err := s.Search(ctx, q)
	var se *source.StatusError
	switch {
	case errors.Is(err, animetosho.ErrFeedDisabled):
		// Known and not ours to fix: say so instead of failing every night.
		t.Skipf("AnimeTosho has disabled its feed (403 \"Feed disabled\"); the source is off by default")
	case errors.Is(err, source.ErrBlocked):
		fatalf(t, e, "%s answered with a protection page: %v", s.Name(), err)
	case errors.As(err, &se):
		fatalf(t, e, "%s: HTTP %d (wrong base URL or the site is down?)", s.Name(), se.Code)
	case err != nil:
		fatalf(t, e, "%s: %v", s.Name(), err)
	case len(rels) == 0:
		fatalf(t, e, "%s answered but returned no releases", s.Name())
	}
	for i, r := range rels {
		switch {
		case r.Title == "":
			fatalf(t, e, "release %d has no title: %+v", i, r)
		case !infoHashRE.MatchString(r.InfoHash):
			fatalf(t, e, "release %q has no valid info hash (%q)", r.Title, r.InfoHash)
		case r.Link == "" && r.ViewURL == "":
			fatalf(t, e, "release %q has neither a download link nor a page", r.Title)
		case r.Size <= 0:
			fatalf(t, e, "release %q has no size", r.Title)
		case r.PubDate.IsZero():
			fatalf(t, e, "release %q has no publication date", r.Title)
		}
	}
	logf(t, e, "%s returned %d well-formed releases, newest %q", s.Name(), len(rels), rels[0].Title)
}
