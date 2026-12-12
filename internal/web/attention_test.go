// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func TestSeriesAttention(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	// An unmapped folder whose name ties between Frieren and another series, with a file.
	if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Frieren", Method: store.FolderNone,
		Confidence: 0.7, Candidates: []int64{154587, 999}, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Frieren/01.mkv", Version: 1, Status: store.FileUnknown,
		ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	for _, v := range list {
		switch v.ID {
		case 154587:
			if len(v.Attention) != 1 || !strings.Contains(v.Attention[0], `1 unplaced file in "Frieren"`) || v.WantedCount != 0 {
				t.Errorf("frieren: attention %q, %d wanted", v.Attention, v.WantedCount)
			}
		default:
			if v.Attention == nil || len(v.Attention) != 0 || v.WantedCount == 0 {
				t.Errorf("%d: attention %q, %d wanted", v.ID, v.Attention, v.WantedCount)
			}
		}
	}
}
