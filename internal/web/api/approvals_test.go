// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestReplacedSkipsLaterAndOwnDownloads(t *testing.T) {
	var id int64 = 7
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	dead := func(hash string, added time.Time) store.Download {
		return store.Download{ID: int64(len(hash)), InfoHash: hash, SeriesID: &id, State: store.DownloadRemoved, AddedAt: added}
	}
	a := store.Approval{SeriesID: id, InfoHash: "own", CreatedAt: at}
	dls := []store.Download{dead("old", at.Add(-time.Hour)), dead("own", at.Add(-time.Minute)), dead("later", at.Add(time.Hour))}
	got := replaced(a, dls, nil)
	if len(got) != 1 || got[0].InfoHash != "old" {
		t.Errorf("replaced = %+v, want only the older, other download", got)
	}
}
