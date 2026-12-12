// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPageVerdict(t *testing.T) {
	for _, tc := range []struct {
		name      string
		med, base int64
		hasBase   bool
		want      Status
	}{
		{"2.5x and 400 ms", 400, 160, true, Fail},
		{"1.7x and 400 ms", 400, 235, true, Warn},
		{"4x but 200 ms", 200, 50, true, Pass},
		{"1.2x", 400, 333, true, Pass},
		{"no baseline 1200 ms", 1200, 0, false, Fail},
		{"no baseline 800 ms", 800, 0, false, Pass},
	} {
		if got, _ := pageVerdict(tc.med, tc.base, tc.hasBase); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

type pageServer struct {
	mu      sync.Mutex
	methods []string
	slow    map[string]time.Duration
}

func (p *pageServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.methods = append(p.methods, r.Method)
	d := p.slow[r.URL.Path]
	p.mu.Unlock()
	time.Sleep(d)
	_, _ = w.Write([]byte("<html></html>"))
}

func pageBaseline() *Baseline {
	b := &Baseline{Format: baselineFormat, Pages: map[string]int64{}}
	for _, k := range []string{"/", "/series", seriesPageKey, "/plan", "/calendar", "/approvals", "/settings"} {
		b.Pages[k] = 50
	}
	return b
}

func TestCheckPages(t *testing.T) {
	ps := &pageServer{slow: map[string]time.Duration{}}
	srv := httptest.NewServer(ps)
	t.Cleanup(srv.Close)
	a := &api{base: srv.URL, token: "x", http: srv.Client()}
	ctx := context.Background()

	c, med := checkPages(ctx, a, 7, pageBaseline())
	wantStatus(t, c, Pass)
	if len(med) != 7 {
		t.Errorf("medians %v, want 7 keys", med)
	}
	if _, ok := med[seriesPageKey]; !ok {
		t.Errorf("no %s key in %v", seriesPageKey, med)
	}

	ps.slow["/calendar"] = 320 * time.Millisecond
	c, _ = checkPages(ctx, a, 7, pageBaseline())
	wantStatus(t, c, Fail, "/calendar")

	if len(ps.methods) == 0 {
		t.Fatal("no requests")
	}
	for _, m := range ps.methods {
		if m != http.MethodGet {
			t.Errorf("request method %s, want GET", m)
		}
	}
}

func TestCheckPagesNon200(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c, _ := checkPages(context.Background(), &api{base: srv.URL, http: srv.Client()}, 0, nil)
	wantStatus(t, c, Fail, "/plan", "404")
}

func TestBusiestSeries(t *testing.T) {
	d := func(n int) *SeriesDetail {
		sd := &SeriesDetail{}
		for i := 1; i <= n; i++ {
			sd.Grid = append(sd.Grid, Episode{Episode: i, State: "present"})
		}
		return sd
	}
	if got := busiestSeries(nil); got != 0 {
		t.Errorf("none: %d", got)
	}
	if got := busiestSeries(map[int64]*SeriesDetail{1: d(2), 2: d(5), 3: d(5)}); got != 2 {
		t.Errorf("busiest %d, want 2", got)
	}
}

func TestBaselineBuiltWithPages(t *testing.T) {
	st := &state{pages: pageBaseline().Pages}
	b := st.baseline("i", "v", time.Now())
	if len(b.Pages) != 7 || b.Pages[seriesPageKey] == 0 {
		t.Errorf("pages %v", b.Pages)
	}
}

func TestBaselineWithoutPagesLoads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(p, []byte(`{"format":1,"series":[],"present":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBaseline(p)
	if err != nil || b == nil || len(b.Pages) != 0 {
		t.Fatalf("got %v, %v", b, err)
	}
}
