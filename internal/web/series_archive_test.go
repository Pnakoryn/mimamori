// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The series page and GET /api/series/{id} show where an archived series went, or why it
// was not archived yet.
func TestSeriesArchiveState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.cfg.ArchiveRoot = "/archive"

	if err := e.st.SetSeriesArchiveNote(ctx, 154587, "waiting for 2 torrents"); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/154587?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "Archive: waiting for 2 torrents") {
		t.Errorf("note missing:\n%s", body)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if d.ArchiveNote != "waiting for 2 torrents" || d.ArchivedAt != nil {
		t.Errorf("detail %+v", d)
	}

	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	if err := e.st.SetSeriesArchived(ctx, 130003, "/archive/Bocchi the Rock!", at); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "Archived to") ||
		!strings.Contains(body, "/archive/Bocchi the Rock!") || !strings.Contains(body, "2026-11-21") {
		t.Errorf("archived line missing:\n%s", body)
	}
	d = api.SeriesDetail{}
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.ArchivedAt == nil || !d.ArchivedAt.Equal(at) || d.ArchivePath == nil || *d.ArchivePath != "/archive/Bocchi the Rock!" {
		t.Errorf("detail %+v", d)
	}
}
