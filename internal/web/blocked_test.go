// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func (e *env) blocked(seriesID int64) []api.BlockedView {
	e.t.Helper()
	var v []api.BlockedView
	e.do("GET", "/api/series/"+itoa(seriesID)+"/blocked", nil, 200, &v)
	return v
}

// The reject form of the queue offers both modes, "Block this release and look again" checked.
func TestApprovalQueueRejectFormPreselectsBlock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	e.queue(1)
	body := e.page("GET", "/approvals", nil, 200).Body.String()
	block := regexp.MustCompile(`<input type="radio" name="mode" value="block" checked>\s*<span class="title">Block this release and look again`)
	if len(block.FindAllString(body, -1)) != 2 { // the row and "Reject all"
		t.Errorf("the block mode is not preselected in both reject forms:\n%s", body)
	}
	if !strings.Contains(body, `name="mode" value="skip">`) || strings.Contains(body, `value="skip" checked`) {
		t.Errorf("skip is missing or preselected:\n%s", body)
	}
}

func TestRejectBlocksByDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.approveMode()
	ids := e.queue(4)
	hash := func(i int) string { return strings.Repeat(string(rune('a'+i)), 40) }

	// REST without a body: blocks, the episode stays wanted.
	e.do("POST", "/api/approvals/"+itoa(ids[0])+"/reject", nil, 200, nil)
	if v := e.blocked(130003); len(v) != 1 || v[0].InfoHash != hash(0) || v[0].BlockedBy != "user" || !strings.Contains(v[0].Release, "03") {
		t.Fatalf("blocked = %+v", v)
	}
	recs, _ := ledger.Load(ctx, e.st, 130003)
	if r, ok := recs[130003][3]; ok && r.State == ledger.Skipped {
		t.Errorf("episode 3 was skipped: %+v", r)
	}
	// The form without a mode blocks too; with "skip" it skips and blocks nothing.
	loc := e.post("/approvals/"+itoa(ids[1])+"/reject", url.Values{})
	if !strings.Contains(loc, "Blocked") {
		t.Errorf("form reject: %q", loc)
	}
	e.do("POST", "/api/approvals/"+itoa(ids[2])+"/reject", map[string]string{"mode": "skip"}, 200, nil)
	if v := e.blocked(130003); len(v) != 2 {
		t.Errorf("blocked after skip = %+v", v)
	}
	recs, _ = ledger.Load(ctx, e.st, 130003)
	if r := recs[130003][5]; r.State != ledger.Skipped || r.Reason != approval.RejectReason {
		t.Errorf("episode 5 = %+v", r)
	}
	// A bad mode is a 400 and decides nothing.
	e.errorOf("POST", "/api/approvals/"+itoa(ids[3])+"/reject", map[string]string{"mode": "bogus"}, http.StatusBadRequest)
	e.errorOf("POST", "/api/approvals/"+itoa(ids[3])+"/reject", map[string]string{"nope": "x"}, http.StatusBadRequest)
	e.page("POST", "/approvals/"+itoa(ids[3])+"/reject", url.Values{"mode": {"bogus"}}, 400)
	// Reject all without a body blocks the rest.
	var b api.BatchBody
	e.do("POST", "/api/approvals/reject-all", nil, 200, &b)
	if b.Decided != 1 || len(e.blocked(130003)) != 3 {
		t.Errorf("reject all: %+v, blocked %+v", b, e.blocked(130003))
	}
}

func TestSeriesPageListsBlockedReleases(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	ids := e.queue(2)
	for _, id := range ids {
		e.do("POST", "/api/approvals/"+itoa(id)+"/reject", nil, 200, nil)
	}
	body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	for _, w := range []string{"Blocked releases", "Bocchi the Rock! - 03", "Bocchi the Rock! - 04", "/series/130003/blocked/delete",
		`<details class="danger"><summary>Clear all</summary>`, "Unblock 2 releases"} {
		if !strings.Contains(body, w) {
			t.Errorf("series page lacks %q", w)
		}
	}
	hash := strings.Repeat("a", 40)
	loc := e.post("/series/130003/blocked/delete", url.Values{"infohash": {hash}})
	if strings.Contains(loc, "err=") || len(e.blocked(130003)) != 1 {
		t.Errorf("unblock: %q, blocked %+v", loc, e.blocked(130003))
	}
	if loc := e.post("/series/130003/blocked/delete", url.Values{"infohash": {hash}}); !strings.Contains(loc, "err=") {
		t.Errorf("unblocking twice: %q", loc)
	}
	// The API unblocks one; clear removes the rest.
	e.do("DELETE", "/api/series/130003/blocked/"+strings.Repeat("b", 40), nil, 200, nil)
	e.errorOf("DELETE", "/api/series/130003/blocked/"+strings.Repeat("b", 40), nil, http.StatusNotFound)
	for _, id := range e.queue(2) {
		e.do("POST", "/api/approvals/"+itoa(id)+"/reject", nil, 200, nil)
	}
	loc = e.post("/series/130003/blocked/clear", url.Values{})
	if !strings.Contains(loc, "Unblocked") || len(e.blocked(130003)) != 0 {
		t.Errorf("clear: %q, blocked %+v", loc, e.blocked(130003))
	}
	if body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "No blocked releases.") {
		t.Error("no empty state")
	}
}
