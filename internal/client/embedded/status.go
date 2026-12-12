// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// Status is what the web UI shows of a running engine.
type Status struct {
	Mode  string   // direct, proxy or bind
	Addrs []string // where it listens
	// DownRate and UpRate are the totals in bytes per second.
	DownRate, UpRate float64
	Downloading      int
	Seeding          int
	Torrents         []TorrentStatus
}

// TorrentStatus is one torrent of the engine.
type TorrentStatus struct {
	client.Torrent
	Size             int64
	DownRate, UpRate float64
	Peers            int
	Ratio            float64
	Uploaded         int64
}

// Status reports the engine's torrents, newest first.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := Status{Mode: e.net.mode, Addrs: e.Addrs()}
	type row struct {
		ts    TorrentStatus
		added int64
	}
	var rows []row
	for _, en := range e.torrents {
		ts := TorrentStatus{Torrent: en.snapshotLocked(), DownRate: en.downRate, UpRate: en.upRate,
			Peers: en.t.Stats().ActivePeers, Uploaded: en.row.Uploaded}
		if hasInfo(en.t) {
			ts.Size = en.t.Length()
			if ts.Size > 0 {
				ts.Ratio = float64(en.row.Uploaded) / float64(ts.Size)
			}
		}
		st.DownRate += en.downRate
		st.UpRate += en.upRate
		switch {
		case ts.State == client.StateCompleted && !ts.Stopped:
			st.Seeding++
		case ts.State == client.StateDownloading || ts.State == client.StateStalled:
			st.Downloading++
		}
		rows = append(rows, row{ts, en.row.AddedAt.UnixNano()})
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.added != b.added {
			if a.added > b.added {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ts.Hash, b.ts.Hash)
	})
	for _, r := range rows {
		st.Torrents = append(st.Torrents, r.ts)
	}
	return st
}
