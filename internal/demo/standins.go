// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

package demo

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Offline is the HTTP transport of a demo instance: it refuses every request before a name
// is resolved or a connection opened, so nothing a page or a button starts reaches AniList,
// a source, a download client or an image host.
type Offline struct{}

// RoundTrip refuses the request.
func (Offline) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("demo instance: no request leaves it (%s %s)", r.Method, r.URL.Host)
}

// Client is the download client of a demo instance: it lists the active downloads of the
// catalogue with their progress, and accepts adds and removals without doing anything.
type Client struct{}

// Add accepts the torrent.
func (Client) Add(context.Context, client.AddRequest) error { return nil }

// Remove accepts the removal.
func (Client) Remove(context.Context, string, bool) error { return nil }

// List returns the downloads in flight.
func (Client) List(context.Context, string) ([]client.Torrent, error) {
	var out []client.Torrent
	for _, d := range downloads {
		t := client.Torrent{Hash: hash(d.Series, d.Ep, "download"), Name: showOf(d.Series).release(d.Ep), Progress: float64(d.Pct) / 100}
		switch d.State {
		case store.DownloadDownloading:
			t.State, t.Seeds, t.ETA = client.StateDownloading, 40, time.Duration(100-d.Pct)*20*time.Second
		case store.DownloadQueued:
			t.State = client.StateQueued
		case store.DownloadStalled:
			t.State = client.StateStalled
		default:
			continue // finished and failed downloads are gone from the client
		}
		out = append(out, t)
	}
	return out, nil
}

// Doctor is the setup check of a demo instance: the report of an instance whose download
// client is down, so the health line and the doctor page have a failure to show.
func Doctor(context.Context) *doctor.Report {
	pass := func(name, detail string) doctor.Result {
		return doctor.Result{Name: name, Status: doctor.Pass, Detail: detail}
	}
	return &doctor.Report{Results: []doctor.Result{
		pass("config", "deploy/dev/config.toml"),
		pass("data dir", "writable"),
		pass("database", "schema up to date, integrity ok"),
		pass("library root", "readable and writable"),
		pass("library scan", "205 files, 204 identified"),
		pass("free space", "412 GiB free"),
		pass("anilist token", "signed in as demo, valid for 11 months"),
		pass("nyaa", "the feed answers (75 releases)"),
		{Name: "qbittorrent login", Status: doctor.Fail, Detail: "dial tcp 127.0.0.1:8080: connect: connection refused",
			Hint: "Nothing answers at http://127.0.0.1:8080. Is qBittorrent running, and is its web interface on?"},
		{Name: "qbittorrent category", Status: doctor.Skip, Detail: "not logged in"},
		{Name: "path mapping", Status: doctor.Skip, Detail: "not logged in"},
	}}
}

// coverColours are pairs of the Graphite palette (internal/web/ui/static/app.css): a dark
// ground and the accent drawn on it.
var coverColours = [][2]color.RGBA{
	{{0x23, 0x20, 0x1d, 0xff}, {0xe8, 0x5d, 0x0c, 0xff}}, // graphite-800, orange-600
	{{0x2a, 0x21, 0x47, 0xff}, {0xb7, 0xa3, 0xff, 0xff}}, // violet-900, violet-400
	{{0x14, 0x30, 0x1f, 0xff}, {0x7f, 0xd4, 0x9b, 0xff}}, // green-900, green-400
	{{0x3d, 0x14, 0x20, 0xff}, {0xff, 0x70, 0x88, 0xff}}, // crimson-900, crimson-400
	{{0x33, 0x2c, 0x08, 0xff}, {0xe8, 0xcf, 0x4a, 0xff}}, // yellow-900, yellow-400
	{{0x34, 0x30, 0x2b, 0xff}, {0xd3, 0xcd, 0xc4, 0xff}}, // graphite-700, graphite-200
	{{0x4a, 0x30, 0xb3, 0xff}, {0xff, 0xb0, 0x7a, 0xff}}, // violet-700, orange-300
}

// Cover draws the cover of a series as a PNG: a ground that lightens towards the bottom, a
// disc and diagonal bands, all chosen by the hash of the title. The same title always gives
// the same bytes; nothing is fetched and no artwork is involved.
func Cover(title string) []byte {
	const w, h = 230, 325 // the 46:65 of AniList's covers
	hs := fnv.New64a()
	_, _ = hs.Write([]byte(title))
	seed := hs.Sum64()
	pair := coverColours[seed%uint64(len(coverColours))]
	cx, cy, r := int(seed>>8%w), int(seed>>20%h), 60+int(seed>>32%70)
	period, band := 40+int(seed>>40%50), 6+int(seed>>48%14)
	mix := func(t float64) color.RGBA {
		f := func(a, b uint8) uint8 { return uint8(float64(a) + (float64(b)-float64(a))*t) }
		return color.RGBA{f(pair[0].R, pair[1].R), f(pair[0].G, pair[1].G), f(pair[0].B, pair[1].B), 0xff}
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			t := 0.25 * float64(y) / h
			if dx, dy := x-cx, y-cy; dx*dx+dy*dy < r*r {
				t += 0.55
			}
			if (x+y)%period < band {
				t += 0.2
			}
			img.SetRGBA(x, y, mix(t))
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img) // a bytes.Buffer does not fail
	return buf.Bytes()
}
