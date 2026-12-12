// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// fakeAccount is a fake list provider with a custom instance name.
type fakeAccount struct {
	*animelisttest.Fake
	name string
}

func (a fakeAccount) Name() string { return a.name }

// followEnv builds a test environment with a Syncer backed by fake list providers.
func followEnv(t *testing.T, accounts ...string) *env {
	t.Helper()
	e := newEnv(t)
	withSyncer(e, accounts...)
	return e
}

// withSyncer gives an env a Syncer backed by fake list providers, one writable per name.
func withSyncer(e *env, accounts ...string) {
	// The store implements the idmap.Cache interface, so the offline mapping uses its
	// embedded snapshot.
	off := idmap.NewOffline(e.st)
	off.URL = ""
	// Build a Syncer with one writable account per name in accounts.
	s := &listsync.Syncer{Mapping: listsync.Mapping{Offline: off}}
	for _, name := range accounts {
		fake := animelisttest.NewFake(animelist.Account{ID: name, Name: name})
		fake.AddMedia(metadatatest.Sample()...)
		acc := fakeAccount{fake, name}
		s.Add(acc, []string{"CURRENT", "PLANNING", "PAUSED", "DROPPED"})
	}
	e.srv.o.Syncer = s
	// Make the instances function return the list instances.
	e.srv.o.Instances = func(context.Context) []provider.Instance {
		out := []provider.Instance{}
		for _, l := range s.Lists {
			out = append(out, provider.Instance{Kind: provider.KindList, Name: l.Provider.Name(), Type: "anilist"})
		}
		return out
	}
}

func TestFollowAPI(t *testing.T) {
	t.Parallel()
	// One writable account: follow succeeds and the series is monitored.
	e := followEnv(t, "anilist")
	var fb api.FollowBody
	e.do("POST", "/api/follow", map[string]any{"anilist_id": 154587}, 200, &fb)
	if fb.Account != "anilist" || !fb.Monitored {
		t.Fatalf("follow %+v", fb)
	}
	// The series is in the catalog.
	sr, err := e.st.GetSeries(context.Background(), fb.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	if sr.TitleRomaji != "Sousou no Frieren" {
		t.Errorf("series %+v", sr)
	}

	// Several writable accounts, no target: 409 naming them.
	e2 := followEnv(t, "alice", "bob")
	_ = e2.errorOf("POST", "/api/follow", map[string]any{"anilist_id": 154587}, 409)

	// Set the target, then follow uses it.
	e2.do("PUT", "/api/lists/follow-target", map[string]string{"account": "bob"}, 200, nil)
	var fb2 api.FollowBody
	e2.do("POST", "/api/follow", map[string]any{"anilist_id": 154587}, 200, &fb2)
	if fb2.Account != "bob" {
		t.Fatalf("target not used: %+v", fb2)
	}

	// No writable account: 400 with a clear message.
	e3 := followEnv(t)
	_ = e3.errorOf("POST", "/api/follow", map[string]any{"anilist_id": 154587}, 400)

	// Unfollow: pause, drop, remove with and without confirm.
	// First follow to put the series on the list.
	var fb3 api.FollowBody
	e.do("POST", "/api/follow", map[string]any{"anilist_id": 182255}, 200, &fb3)
	// Pause (default).
	var ub api.UnfollowBody
	e.do("POST", "/api/series/"+itoa(fb3.SeriesID)+"/unfollow", map[string]string{"how": "pause"}, 200, &ub)
	if ub.Status != animelist.StatusPaused {
		t.Errorf("pause status %+v", ub)
	}
	// Drop.
	e.do("POST", "/api/series/"+itoa(fb3.SeriesID)+"/unfollow", map[string]string{"how": "drop"}, 200, &ub)
	if ub.Status != animelist.StatusDropped {
		t.Errorf("drop status %+v", ub)
	}
	// Remove without confirm: 400.
	_ = e.errorOf("POST", "/api/series/"+itoa(fb3.SeriesID)+"/unfollow", map[string]string{"how": "remove"}, 400)
	// Remove with confirm.
	e.do("POST", "/api/series/"+itoa(fb3.SeriesID)+"/unfollow", map[string]any{"how": "remove", "confirm": true}, 200, &ub)
	if ub.Status != "" || ub.Monitored {
		t.Errorf("remove %+v", ub)
	}
}

func TestListsAPI(t *testing.T) {
	t.Parallel()
	// GET /api/lists shows writable and follow_target.
	e := followEnv(t, "anilist")
	var accounts []api.ListAccount
	e.do("GET", "/api/lists", nil, 200, &accounts)
	if len(accounts) != 1 || accounts[0].Name != "anilist" || !accounts[0].Writable {
		t.Fatalf("lists %+v", accounts)
	}
	// PUT /api/lists/follow-target sets it.
	var resp map[string]string
	e.do("PUT", "/api/lists/follow-target", map[string]string{"account": "anilist"}, 200, &resp)
	if resp["follow_target"] != "anilist" {
		t.Fatalf("target %+v", resp)
	}
	// Clear it.
	e.do("PUT", "/api/lists/follow-target", map[string]string{"account": ""}, 200, &resp)
	if resp["follow_target"] != "" {
		t.Fatalf("cleared %+v", resp)
	}
	// Bad account: 400.
	_ = e.errorOf("PUT", "/api/lists/follow-target", map[string]string{"account": "no.such"}, 400)
}
