// SPDX-License-Identifier: GPL-3.0-or-later

// Package animelisttest is the contract suite for animelist.Provider, plus Fake, an
// in-memory list for tests of the core. An adapter's test builds its provider against
// recorded fixtures (an httptest server answering like the service, no network) for each
// Scenario and calls Run:
//
//	func TestContract(t *testing.T) {
//		animelisttest.Run(t, animelisttest.Harness{Secrets: []string{"test-token"},
//			New: func(t *testing.T, sc animelisttest.Scenario) animelist.Provider { ... }})
//	}
//
// The suite checks the contract documented on animelist.Provider.
package animelisttest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// Scenario is the state of the fake service a provider is built against.
type Scenario int

// Scenarios.
const (
	// Normal: the credentials are accepted and the list has entries of at least two
	// statuses.
	Normal Scenario = iota
	// Unauthorized: the credentials are rejected.
	Unauthorized
)

// UnknownID is the ID, in the provider's namespace, of an anime the fixtures do not know:
// SaveEntry of it must match provider.ErrNotFound.
const UnknownID = "999999999"

// Harness adapts a list provider to the suite.
type Harness struct {
	New func(t *testing.T, sc Scenario) animelist.Provider
	// Writable allows the suite to call SetProgress, SaveEntry and DeleteEntry (the
	// fixture must keep what it is sent, and know the anime of a deleted entry so it can be
	// added again); leave it false for real accounts.
	Writable bool
	// Secrets are the credential values the provider was built with.
	Secrets []string
	// Log, when set, captured what the adapter logged (pass Log.Logger() as Deps.Log); the
	// suite checks it for the secrets too.
	Log *providertest.Log
}

// Run runs the contract suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	t.Cleanup(func() {
		if h.Log != nil {
			providertest.NoSecretsIn(t, h.Secrets, "the log", h.Log.String())
		}
	})
	ctx := context.Background()
	list := func(t *testing.T, p animelist.Provider, statuses ...animelist.Status) []animelist.Entry {
		t.Helper()
		es, err := p.List(ctx, statuses)
		if err != nil {
			t.Fatalf("List(%v): %v", statuses, err)
		}
		CheckEntries(t, p, es, statuses)
		return es
	}

	t.Run("identity", func(t *testing.T) {
		p := h.New(t, Normal)
		if !provider.ValidName(p.Name()) || !provider.ValidName(string(p.Namespace())) {
			t.Errorf("Name() = %q, Namespace() = %q: not valid names", p.Name(), p.Namespace())
		}
		if _, ok := p.(animelist.ProgressWriter); ok != p.Capabilities().WriteProgress {
			t.Errorf("capability WriteProgress = %v, but ProgressWriter is implemented: %v", p.Capabilities().WriteProgress, ok)
		}
		_, ok := p.(animelist.ListWriter)
		if ok != p.Capabilities().WriteList {
			t.Errorf("capability WriteList = %v, but ListWriter is implemented: %v", p.Capabilities().WriteList, ok)
		}
		if _, pw := p.(animelist.ProgressWriter); ok && !pw {
			t.Error("ListWriter is implemented without ProgressWriter")
		}
		providertest.NoSecrets(t, h.Secrets, "the provider", p)
	})

	t.Run("viewer", func(t *testing.T) {
		a, err := h.New(t, Normal).Viewer(ctx)
		if err != nil {
			t.Fatalf("Viewer: %v", err)
		}
		if a.ID == "" || a.Name == "" {
			t.Errorf("Viewer = %+v, want an ID and a name", a)
		}
		providertest.NoSecrets(t, h.Secrets, "the account", a)
	})

	t.Run("list", func(t *testing.T) {
		p := h.New(t, Normal)
		all := list(t, p)
		if len(all) == 0 {
			t.Fatal("the list fixture has no entries")
		}
		every := list(t, p, animelist.Statuses...)
		if len(every) != len(all) {
			t.Errorf("List() returned %d entries, List(every status) %d", len(all), len(every))
		}
		// One status: exactly the entries of that status.
		want := all[0].Status
		some := list(t, p, want)
		n := 0
		for _, e := range all {
			if e.Status == want {
				n++
			}
		}
		if len(some) != n {
			t.Errorf("List(%s) returned %d entries, the full list has %d of them", want, len(some), n)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		p := h.New(t, Unauthorized)
		_, verr := p.Viewer(ctx)
		_, lerr := p.List(ctx, nil)
		for what, err := range map[string]error{"Viewer": verr, "List": lerr} {
			if !errors.Is(err, provider.ErrUnauthorized) {
				t.Errorf("%s with rejected credentials gave %v, want provider.ErrUnauthorized", what, err)
			}
		}
		providertest.NoSecrets(t, h.Secrets, "the error", verr, lerr)
	})

	t.Run("write progress", func(t *testing.T) {
		p := h.New(t, Normal)
		w, ok := p.(animelist.ProgressWriter)
		switch {
		case !ok:
			t.Skip("no WriteProgress capability")
		case !h.Writable:
			t.Skip("the harness does not allow writes")
		}
		e := list(t, p)[0]
		if err := w.SetProgress(ctx, e.ID, e.Progress+1, animelist.StatusCurrent); err != nil {
			t.Fatalf("SetProgress: %v", err)
		}
		i := slices.IndexFunc(list(t, p), func(x animelist.Entry) bool { return x.ID == e.ID })
		if i < 0 {
			t.Fatalf("entry %s gone after SetProgress", e.ID)
		}
		if got := list(t, p)[i]; got.Progress != e.Progress+1 || got.Status != animelist.StatusCurrent {
			t.Errorf("after SetProgress(%d, CURRENT) the entry has %d, %s", e.Progress+1, got.Progress, got.Status)
		}
	})

	t.Run("write list", func(t *testing.T) {
		p := h.New(t, Normal)
		w, ok := animelist.Writer(p)
		switch {
		case !ok:
			t.Skip("no WriteList capability")
		case !h.Writable:
			t.Skip("the harness does not allow writes")
		}
		find := func(id provider.ExternalID) (animelist.Entry, bool) {
			es := list(t, p)
			i := slices.IndexFunc(es, func(x animelist.Entry) bool { return x.ID == id })
			if i < 0 {
				return animelist.Entry{}, false
			}
			return es[i], true
		}
		save := func(id provider.ExternalID, u animelist.EntryUpdate) animelist.Entry {
			t.Helper()
			e, err := w.SaveEntry(ctx, id, u)
			if err != nil {
				t.Fatalf("SaveEntry(%s, %s): %v", id, u.Status, err)
			}
			CheckEntries(t, p, []animelist.Entry{e}, nil)
			if e.ID != id || e.Status != u.Status || (u.Progress != nil && e.Progress != *u.Progress) {
				t.Errorf("SaveEntry(%s, %s) returned %s, %s, %d", id, u.Status, e.ID, e.Status, e.Progress)
			}
			return e
		}
		id := list(t, p)[0].ID
		before := len(list(t, p))

		for range 2 { // deleting what is not there is no error
			if err := w.DeleteEntry(ctx, id); err != nil {
				t.Fatalf("DeleteEntry(%s): %v", id, err)
			}
			if _, ok := find(id); ok {
				t.Fatalf("entry %s still listed after DeleteEntry", id)
			}
		}
		if e := save(id, animelist.EntryUpdate{Status: animelist.StatusPlanning}); e.Progress != 0 {
			t.Errorf("a new entry has progress %d, want 0", e.Progress)
		}
		three := 3
		for range 2 { // saving twice is idempotent
			save(id, animelist.EntryUpdate{Status: animelist.StatusCurrent, Progress: &three})
			e, ok := find(id)
			if !ok || e.Status != animelist.StatusCurrent || e.Progress != 3 {
				t.Fatalf("after SaveEntry(CURRENT, 3) List has %+v (listed: %v)", e, ok)
			}
			if n := len(list(t, p)); n != before {
				t.Errorf("the list has %d entries, before the writes %d", n, before)
			}
		}
		// No progress keeps it.
		if e := save(id, animelist.EntryUpdate{Status: animelist.StatusPaused}); e.Progress != 3 {
			t.Errorf("SaveEntry without a progress changed it to %d, want 3", e.Progress)
		}
	})

	t.Run("write list errors", func(t *testing.T) {
		p := h.New(t, Normal)
		w, ok := animelist.Writer(p)
		if !ok {
			t.Skip("no WriteList capability")
		}
		other := provider.NSAniList
		if p.Namespace() == other {
			other = provider.NSMAL
		}
		u := animelist.EntryUpdate{Status: animelist.StatusPlanning}
		_, unknown := w.SaveEntry(ctx, provider.ExternalID{Namespace: p.Namespace(), ID: UnknownID}, u)
		foreign := provider.ExternalID{Namespace: other, ID: "1"}
		_, serr := w.SaveEntry(ctx, foreign, u)
		derr := w.DeleteEntry(ctx, foreign)
		for what, err := range map[string]error{"SaveEntry of an unknown anime": unknown,
			"SaveEntry of another namespace": serr, "DeleteEntry of another namespace": derr} {
			if !errors.Is(err, provider.ErrNotFound) {
				t.Errorf("%s gave %v, want provider.ErrNotFound", what, err)
			}
		}

		p = h.New(t, Unauthorized)
		w, _ = animelist.Writer(p)
		id := provider.ExternalID{Namespace: p.Namespace(), ID: "1"}
		_, serr = w.SaveEntry(ctx, id, u)
		derr = w.DeleteEntry(ctx, id)
		for what, err := range map[string]error{"SaveEntry": serr, "DeleteEntry": derr} {
			if !errors.Is(err, provider.ErrUnauthorized) {
				t.Errorf("%s with rejected credentials gave %v, want provider.ErrUnauthorized", what, err)
			}
		}
		providertest.NoSecrets(t, h.Secrets, "the error", serr, derr)
	})

	t.Run("cancelled", func(t *testing.T) {
		p := h.New(t, Normal)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := p.List(cctx, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled context gave %v, want an error wrapping context.Canceled", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		p := h.New(t, Normal)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = p.List(ctx, nil)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent listings: %v", err)
		}
	})
}

// CheckEntries checks the entries List returned for statuses (all when empty).
func CheckEntries(t *testing.T, p animelist.Provider, es []animelist.Entry, statuses []animelist.Status) {
	t.Helper()
	seen := map[provider.ExternalID]bool{}
	for _, e := range es {
		switch {
		case e.ID.Namespace != p.Namespace() || e.ID.ID == "":
			t.Errorf("entry %s is not of the provider's namespace %q", e.ID, p.Namespace())
		case seen[e.ID]:
			t.Errorf("entry %s listed twice", e.ID)
		case !slices.Contains(animelist.Statuses, e.Status):
			t.Errorf("entry %s has unknown status %q", e.ID, e.Status)
		case len(statuses) > 0 && !slices.Contains(statuses, e.Status):
			t.Errorf("entry %s has status %s, not one of %v", e.ID, e.Status, statuses)
		case e.Progress < 0:
			t.Errorf("entry %s has progress %d", e.ID, e.Progress)
		}
		seen[e.ID] = true
		if err := e.IDs.Check(); err != nil {
			t.Errorf("entry %s: %v", e.ID, err)
		}
		if id, ok := e.IDs.Get(e.ID.Namespace); !ok || id != e.ID.ID {
			t.Errorf("entry %s: IDs %v do not contain its ID", e.ID, e.IDs)
		}
		checkMedia(t, p, e)
	}
}

func checkMedia(t *testing.T, p animelist.Provider, e animelist.Entry) {
	t.Helper()
	switch {
	case !p.Capabilities().Media:
		if e.Media != nil {
			t.Errorf("entry %s has media without the Media capability", e.ID)
		}
	case e.Media == nil:
		t.Errorf("entry %s has no media", e.ID)
	case e.Media.ID != e.ID:
		t.Errorf("entry %s carries the media of %s", e.ID, e.Media.ID)
	default:
		if err := e.Media.Check(); err != nil {
			t.Errorf("entry %s: %v", e.ID, err)
		}
	}
}
