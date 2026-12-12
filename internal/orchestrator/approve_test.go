// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// approveEnv is an env in mode "approve" with a movable clock.
type approveEnv struct {
	*env
	mu  sync.Mutex
	now time.Time
	svc *approval.Service
}

func newApproveEnv(t *testing.T) *approveEnv {
	t.Helper()
	e := newEnv(t, false)
	e.cfg.Mode = config.ModeApprove
	a := &approveEnv{env: e, now: testNow}
	clock := func() time.Time {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.now
	}
	e.orc = New(e.cfg, Deps{Store: e.st, List: e.al, Source: e.src, Client: e.dl, Now: clock})
	a.svc = &approval.Service{Store: e.st, Client: e.dl, Now: clock,
		Config: func(context.Context) *config.Config { return e.cfg }}
	return a
}

func (a *approveEnv) advance(d time.Duration) {
	a.mu.Lock()
	a.now = a.now.Add(d)
	a.mu.Unlock()
}

func (a *approveEnv) pending() []store.Approval {
	a.t.Helper()
	as, err := a.st.ListApprovals(context.Background(), 0, store.ApprovalPending)
	if err != nil {
		a.t.Fatal(err)
	}
	return as
}

// The acceptance criterion: in approve mode no call reaches the download client
// until a pick is approved, whatever runs happen.
func TestApproveModeMakesNoClientCallsUntilApproved(t *testing.T) {
	e := newApproveEnv(t)
	wantedSeen := false
	for _, kind := range []Kind{KindRun, KindFeeds, KindBackfill, KindTrack, KindRun} {
		res := e.run(kind)
		if res.Err != nil || res.DryRun || !res.Queue {
			t.Fatalf("%s: err %v, dry %v, queue %v", kind, res.Err, res.DryRun, res.Queue)
		}
		for _, s := range res.Stats.Steps { // the product's words, not the table's
			if strings.Contains(s.Summary, "per the downloads table") {
				t.Errorf("%s: step %s says %q", kind, s.Name, s.Summary)
			}
			if s.Name == "wanted" {
				wantedSeen = true
				if !strings.Contains(s.Summary, "episodes already downloading not counted; approve mode") {
					t.Errorf("%s: wanted says %q", kind, s.Summary)
				}
			}
		}
	}
	if !wantedSeen {
		t.Error("no run had a wanted step")
	}
	if n := e.dl.calls(); n != 0 {
		t.Fatalf("the client was called %d times (adds %d, lists %d) before anything was approved", n, len(e.dl.adds), e.dl.lists)
	}
	pend := e.pending()
	if len(pend) != 11 {
		t.Fatalf("%d picks queued, want 11", len(pend))
	}
	if ds, _ := e.st.ListDownloads(context.Background()); len(ds) != 0 {
		t.Errorf("downloads recorded before approval: %+v", ds)
	}
	for _, a := range pend {
		if len(a.Reasons) == 0 || len(a.Episodes) == 0 || a.Title == "" || a.InfoHash == "" || a.Link == "" {
			t.Errorf("queued pick lacks its details: %+v", a)
		}
		if got := a.ExpiresAt.Sub(a.CreatedAt); got != 7*24*time.Hour {
			t.Errorf("expires after %s, want 7d", got)
		}
	}

	// A repeated run proposes the same episodes again; they are not queued twice.
	res := e.run(KindRun)
	if res.Stats.Queued != 0 || res.Stats.ApprovalsPending != 11 {
		t.Errorf("second run: queued %d, pending %d", res.Stats.Queued, res.Stats.ApprovalsPending)
	}

	// Approving one hands exactly that release to the client.
	first := pend[0]
	out, err := e.svc.Approve(context.Background(), first.ID, approval.ByUser)
	if err != nil {
		t.Fatal(err)
	}
	if out.Entry.Action != "added" || len(e.dl.adds) != 1 {
		t.Fatalf("action %q, adds %d", out.Entry.Action, len(e.dl.adds))
	}
	ds, _ := e.st.ListDownloads(context.Background())
	if len(ds) != 1 || ds[0].InfoHash != first.InfoHash {
		t.Fatalf("downloads %+v", ds)
	}
	// Approving it again does nothing.
	if _, err := e.svc.Approve(context.Background(), first.ID, approval.ByUser); !errors.Is(err, approval.ErrNotPending) {
		t.Errorf("second approval: %v", err)
	}
	if len(e.dl.adds) != 1 {
		t.Errorf("added twice: %d", len(e.dl.adds))
	}

	// With an approved download in flight the client is used again, and the next run
	// neither adds that release nor queues its episodes a second time.
	res = e.run(KindRun)
	if res.Err != nil || len(e.dl.adds) != 1 || e.dl.lists == 0 {
		t.Errorf("run with a download in flight: err %v, adds %d, lists %d", res.Err, len(e.dl.adds), e.dl.lists)
	}
	if n := len(e.pending()); n != 10 {
		t.Errorf("%d pending, want 10", n)
	}

	b, err := e.svc.ApproveAll(context.Background(), approval.ByUser)
	if err != nil || len(b.Failed) > 0 || len(b.Done) != 10 || len(e.dl.adds) != 11 {
		t.Fatalf("approve all: %+v %v, adds %d", b, err, len(e.dl.adds))
	}
}

func TestRejectedPicksAreSkippedInTheLedger(t *testing.T) {
	e := newApproveEnv(t)
	ctx := context.Background()
	e.run(KindRun)
	pend := e.pending()
	rejected := pend[0]
	if _, err := e.svc.Reject(ctx, rejected.ID, approval.ByUser, approval.RejectSkip); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reject(ctx, rejected.ID, approval.ByUser, approval.RejectSkip); !errors.Is(err, approval.ErrNotPending) {
		t.Errorf("second rejection: %v", err)
	}
	recs, err := ledger.Load(ctx, e.st, rejected.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range rejected.Episodes {
		r := recs[rejected.SeriesID][ep]
		if r.State != ledger.Skipped || r.Actor != "approval" || r.Reason != approval.RejectReason {
			t.Errorf("episode %d: %+v", ep, r)
		}
	}
	// The planner does not propose them again.
	e.run(KindRun)
	for _, a := range e.pending() {
		if a.ID == rejected.ID || (a.SeriesID == rejected.SeriesID && overlapsInts(a.Episodes, rejected.Episodes)) {
			t.Errorf("a rejected episode was queued again: %+v", a)
		}
	}
	if n := e.dl.calls(); n != 0 {
		t.Errorf("client called %d times", n)
	}
}

func overlapsInts(a, b []int) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func TestPendingPicksExpire(t *testing.T) {
	e := newApproveEnv(t)
	ctx := context.Background()
	e.run(KindRun)
	old := e.pending()
	if len(old) != 11 {
		t.Fatalf("%d queued", len(old))
	}
	e.advance(7*24*time.Hour + time.Minute)
	// Overdue picks cannot be approved, even before a run marks them expired.
	if _, err := e.svc.Approve(ctx, old[0].ID, approval.ByUser); !errors.Is(err, approval.ErrNotPending) {
		t.Errorf("approving an expired pick: %v", err)
	}
	res := e.run(KindRun)
	if res.Stats.ApprovalsExpired != 11 || res.Stats.Queued != 11 {
		t.Errorf("expired %d, queued %d, want 11 and 11", res.Stats.ApprovalsExpired, res.Stats.Queued)
	}
	got, _ := e.st.GetApproval(ctx, old[0].ID)
	if got.Status != store.ApprovalExpired {
		t.Errorf("status %q", got.Status)
	}
	if n := e.dl.calls(); n != 0 {
		t.Errorf("client called %d times", n)
	}
}

// failingClient fails every Add.
type failingClient struct{ *fakeClient }

func (failingClient) Add(context.Context, client.AddRequest) error {
	return errors.New("connection refused")
}

func TestApprovalStaysPendingWhenTheClientFails(t *testing.T) {
	e := newApproveEnv(t)
	ctx := context.Background()
	e.run(KindRun)
	svc := *e.svc
	svc.Client = failingClient{e.dl}
	id := e.pending()[0].ID
	if _, err := svc.Approve(ctx, id, approval.ByUser); err == nil {
		t.Fatal("approval succeeded")
	}
	a, _ := e.st.GetApproval(ctx, id)
	if a.Status != store.ApprovalPending || a.Note == "" {
		t.Errorf("after a failed add: %+v", a)
	}
	if ds, _ := e.st.ListDownloads(ctx); len(ds) != 0 {
		t.Errorf("a download was recorded: %+v", ds)
	}
	if _, err := e.svc.Approve(ctx, id, approval.ByUser); err != nil {
		t.Errorf("retry: %v", err)
	}
}

func TestApprovingInDryRunAddsNothing(t *testing.T) {
	e := newApproveEnv(t)
	e.run(KindRun)
	e.cfg.Mode = config.ModeDryRun
	if _, err := e.svc.Approve(context.Background(), e.pending()[0].ID, approval.ByUser); !errors.Is(err, approval.ErrMode) {
		t.Errorf("approve in dry run: %v", err)
	}
	if n := e.dl.calls(); n != 0 {
		t.Errorf("client called %d times", n)
	}
}

// recorder collects the events of a Manager.
type recorder struct {
	mu     sync.Mutex
	events []notify.Event
}

func (r *recorder) Name() string { return "rec" }
func (r *recorder) Notify(_ context.Context, e notify.Event) error {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
	return nil
}

func TestQueuedPicksAreAnnouncedWithSignedLinks(t *testing.T) {
	e := newApproveEnv(t)
	e.cfg.BaseURL = "https://anime.lan"
	rec := &recorder{}
	mgr := notify.NewManager(notify.Options{Enabled: map[notify.Kind]bool{notify.Approval: true}}, rec)
	e.orc = New(e.cfg, Deps{Store: e.st, List: e.al, Source: e.src, Client: e.dl, Notify: mgr,
		Now: func() time.Time { return testNow }})
	e.run(KindRun)
	mgr.Close(5 * time.Second)
	if len(rec.events) != 1 {
		t.Fatalf("%d events", len(rec.events))
	}
	ev := rec.events[0]
	if ev.Kind != notify.Approval || len(ev.Actions) != 3 || ev.Click != "https://anime.lan/approvals" {
		t.Fatalf("event %+v", ev)
	}
	links := &approval.Links{Store: e.st, BaseURL: e.cfg.BaseURL, Now: func() time.Time { return testNow }}
	if !ev.Actions[0].Post || !ev.Actions[1].Post || ev.Actions[2].Post {
		t.Errorf("actions %+v", ev.Actions)
	}
	tok := ev.Actions[0].URL[len("https://anime.lan"+approval.LinkPath):]
	action, ids, err := links.Verify(context.Background(), tok)
	if err != nil || action != approval.LinkApprove || len(ids) != 11 {
		t.Errorf("approve link: %q %v %v", action, ids, err)
	}
}
