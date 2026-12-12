// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

func seasonProvider(t *testing.T, next func(page int) bool, vars *[]map[string]any) metadata.SeasonLister {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		*vars = append(*vars, req.Variables)
		mu.Unlock()
		page := int(req.Variables["page"].(float64))
		_, _ = fmt.Fprintf(w, `{"data":{"Page":{"pageInfo":{"hasNextPage":%v},"media":[
 {"id":%d,"title":{"romaji":"Show %d"},"format":"TV","status":"RELEASING","startDate":{"year":2027,"month":1,"day":8},"relations":{"edges":[]}},
 {"id":%d,"title":{"romaji":"Part %d"},"format":"TV","status":"RELEASING","startDate":{"year":2027,"month":1},"relations":{"edges":[]}},
 {"id":0,"title":{"romaji":"Broken"},"format":"TV"}]}}}`, next(page), page*10, page, page*10+1, page)
	}))
	t.Cleanup(srv.Close)
	p, err := MetadataAdapter(WithSleep(noSleep)).New(
		provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type, Settings: map[string]any{"url": srv.URL}}, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	l, ok := p.(metadata.SeasonLister)
	if !ok {
		t.Fatal("not a metadata.SeasonLister")
	}
	return l
}

func TestSeasonReadsTwoPages(t *testing.T) {
	var vars []map[string]any
	l := seasonProvider(t, func(int) bool { return true }, &vars)
	es, err := l.Season(context.Background(), "WINTER", 2027)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 2 || len(es) != 4 {
		t.Fatalf("%d requests, %d entries; want 2 and 4", len(vars), len(es))
	}
	if vars[0]["season"] != "WINTER" || vars[0]["year"] != float64(2027) {
		t.Errorf("variables = %v", vars[0])
	}
	if want := time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC); !es[0].Start.Equal(want) {
		t.Errorf("start = %v, want %v", es[0].Start, want)
	}
	if !es[1].Start.IsZero() {
		t.Errorf("incomplete date gave start %v", es[1].Start)
	}
}

func TestSeasonStopsWithoutNextPage(t *testing.T) {
	var vars []map[string]any
	l := seasonProvider(t, func(int) bool { return false }, &vars)
	if _, err := l.Season(context.Background(), "FALL", 2026); err != nil || len(vars) != 1 {
		t.Fatalf("err %v, %d requests; want 1", err, len(vars))
	}
}

func TestSeasonUnknownNameMakesNoRequest(t *testing.T) {
	var vars []map[string]any
	l := seasonProvider(t, func(int) bool { return true }, &vars)
	if _, err := l.Season(context.Background(), "AUTUMN", 2026); err == nil || len(vars) != 0 {
		t.Fatalf("err %v, %d requests; want an error and 0", err, len(vars))
	}
}
