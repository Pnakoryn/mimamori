// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

const savedOK = `{"data":{"SaveMediaListEntry":{"id":7,"status":"PLANNING","progress":0,"media":{"id":1001,"idMal":null,
  "title":{"romaji":"Hoshi no Uta","english":null,"native":null},"synonyms":[],"format":"TV","status":"RELEASING",
  "episodes":null,"seasonYear":2026,"nextAiringEpisode":null,"relations":{"edges":[]}}}}}`

var frieren = provider.ExternalID{Namespace: provider.NSAniList, ID: "1001"}

// AniList's refusals keep their meaning: a rejected token, an unknown anime, a validation
// error with its message.
func TestSaveEntryErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   func(error) bool
	}{
		"invalid token": {http.StatusBadRequest, `{"errors":[{"message":"Invalid token","status":400}],"data":null}`,
			func(err error) bool { return errors.Is(err, provider.ErrUnauthorized) }},
		"not found": {http.StatusNotFound, `{"errors":[{"message":"Not Found.","status":404}],"data":null}`,
			func(err error) bool { return errors.Is(err, provider.ErrNotFound) }},
		"validation": {http.StatusBadRequest, `{"errors":[{"message":"validation","status":400}],"data":null}`,
			func(err error) bool {
				return err != nil && !errors.Is(err, provider.ErrNotFound) && strings.Contains(err.Error(), "validation")
			}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}, "tok")
			_, err := (&listProvider{name: Type, c: c}).SaveEntry(context.Background(), frieren,
				animelist.EntryUpdate{Status: animelist.StatusPlanning})
			if !tc.want(err) {
				t.Fatalf("SaveEntry gave %v", err)
			}
		})
	}
}

// Without a progress the mutation leaves it out, so AniList keeps the entry's; a 429 is
// waited out like any request, since writes share the client's limiter.
func TestSaveEntryRequest(t *testing.T) {
	var vars []map[string]any
	c, sleeps, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&req)
		vars = append(vars, req.Variables)
		if len(vars) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(savedOK))
	}, "tok")
	e, err := (&listProvider{name: Type, c: c}).SaveEntry(context.Background(), frieren,
		animelist.EntryUpdate{Status: animelist.StatusPlanning})
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != frieren || e.Status != animelist.StatusPlanning || e.Media == nil {
		t.Errorf("entry = %+v", e)
	}
	if len(vars) != 2 {
		t.Fatalf("%d requests, want the 429 and its retry", len(vars))
	}
	if _, ok := vars[1]["progress"]; ok || vars[1]["mediaId"] != float64(1001) || vars[1]["status"] != "PLANNING" {
		t.Errorf("variables = %v, want mediaId and status without a progress", vars[1])
	}
	if len(*sleeps) == 0 {
		t.Error("the 429 was not waited out")
	}
}

// An id that is not in canonical decimal form is refused before any request.
func TestSaveEntryNonCanonicalID(t *testing.T) {
	var requests int
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(savedOK))
	}, "tok")
	p := &listProvider{name: Type, c: c}
	for _, id := range []string{"01001", "+1001", " 1001"} {
		_, err := p.SaveEntry(context.Background(), provider.ExternalID{Namespace: provider.NSAniList, ID: id},
			animelist.EntryUpdate{Status: animelist.StatusPlanning})
		if !errors.Is(err, ErrInvalidID) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	if requests != 0 {
		t.Fatalf("%d requests for refused ids", requests)
	}
	if _, err := p.SaveEntry(context.Background(), frieren, animelist.EntryUpdate{Status: animelist.StatusPlanning}); err != nil || requests != 1 {
		t.Fatalf("canonical id: %v, %d requests", err, requests)
	}
}

// A score of 0 is no score: the mutation carries no score variable, so AniList keeps the
// entry's; a positive score is sent.
func TestSaveEntryScore(t *testing.T) {
	var vars []map[string]any
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&req)
		vars = append(vars, req.Variables)
		_, _ = w.Write([]byte(savedOK))
	}, "tok")
	p := &listProvider{name: Type, c: c}
	for _, score := range []float64{0, 7} {
		u := animelist.EntryUpdate{Status: animelist.StatusCompleted, Score: &score}
		if _, err := p.SaveEntry(context.Background(), frieren, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := vars[0]["score"]; ok {
		t.Errorf("score 0 variables = %v, want no score", vars[0])
	}
	if vars[1]["score"] != float64(7) {
		t.Errorf("score 7 variables = %v", vars[1])
	}
}

// Deleting an anime that is not on the list costs the lookup and is no error.
func TestDeleteEntryNotOnList(t *testing.T) {
	var queries []string
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		queries = append(queries, req.Query)
		if strings.Contains(req.Query, "Viewer") {
			_, _ = w.Write([]byte(viewerOK))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"message":"Not Found.","status":404}],"data":{"MediaList":null}}`))
	}, "tok")
	if err := (&listProvider{name: Type, c: c}).DeleteEntry(context.Background(), frieren); err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || strings.Contains(queries[1], "DeleteMediaListEntry") {
		t.Fatalf("queries = %q, want Viewer and MediaList only", queries)
	}
}
