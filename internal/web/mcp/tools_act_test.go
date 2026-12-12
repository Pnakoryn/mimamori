// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/manual"
)

// actBackend records the act calls; every other method is unset and panics.
type actBackend struct {
	Backend
	calls []string
	modes []approval.RejectMode
}

func (b *actBackend) Plan(_ context.Context, owner, queueBy string, _ int64, _ PlanInput) (*manual.PlanBody, error) {
	b.calls = append(b.calls, "plan "+owner+" "+queueBy)
	return &manual.PlanBody{}, nil
}

func (b *actBackend) Grab(_ context.Context, owner, queueBy string, _ GrabInput) (*manual.GrabBody, error) {
	b.calls = append(b.calls, "grab "+owner+" "+queueBy)
	return &manual.GrabBody{}, nil
}

func (b *actBackend) Decide(_ context.Context, _ int64, _ bool, actor string, mode approval.RejectMode) (*approval.Outcome, error) {
	b.calls = append(b.calls, "decide "+actor)
	b.modes = append(b.modes, mode)
	return &approval.Outcome{}, nil
}

func (b *actBackend) DecideAll(_ context.Context, _ bool, actor string, mode approval.RejectMode) (*approval.Batch, error) {
	b.calls = append(b.calls, "decide_all "+actor)
	b.modes = append(b.modes, mode)
	return &approval.Batch{}, nil
}

type auditRow struct{ actor, action, result, detail string }

func newActServer(t *testing.T) (*server, *actBackend, *[]auditRow) {
	t.Helper()
	b := &actBackend{}
	var rows []auditRow
	s := &server{Deps: Deps{Log: slog.New(slog.DiscardHandler), Backend: b,
		Audit: func(actor, action, _ string, _ json.RawMessage, result, detail string) {
			rows = append(rows, auditRow{actor, action, result, detail})
		}}}
	return s, b, &rows
}

// A call without a token actor never reaches the tool body: grab would otherwise
// add in mode approve as a person's grab, approve would decide as "".
func TestMCPActRefusesCallWithoutToken(t *testing.T) {
	ctx := context.Background()
	for _, req := range []*mcp.CallToolRequest{
		nil,
		{},
		{Extra: &mcp.RequestExtra{}},
		{Extra: &mcp.RequestExtra{TokenInfo: &auth.TokenInfo{}}},
		{Extra: &mcp.RequestExtra{TokenInfo: &auth.TokenInfo{UserID: "token:"}}},
		{Extra: &mcp.RequestExtra{TokenInfo: &auth.TokenInfo{UserID: "admin"}}},
	} {
		s, b, rows := newActServer(t)
		calls := []func() error{
			func() error {
				_, _, err := mcpAct(s, "grab", nil, nil, s.mcpGrab())(ctx, req, mcpGrabIn{PreviewID: "p1"})
				return err
			},
			func() error {
				_, _, err := mcpAct(s, "plan_download", nil, nil, s.mcpPlan())(ctx, req, mcpPlanIn{SeriesID: 1})
				return err
			},
			func() error {
				_, _, err := mcpAct(s, "approve", nil, decideTarget, s.mcpDecide(true))(ctx, req, mcpDecideIn{ApprovalID: 1})
				return err
			},
			func() error {
				_, _, err := mcpAct(s, "reject", nil, decideTarget, s.mcpDecide(false))(ctx, req, mcpDecideIn{All: true})
				return err
			},
		}
		for i, call := range calls {
			if err := call(); err == nil || err.Error() != "no token" {
				t.Errorf("req %+v, tool %d: err = %v, want no token", req, i, err)
			}
		}
		if len(b.calls) != 0 {
			t.Errorf("req %+v: backend called: %v", req, b.calls)
		}
		if len(*rows) != len(calls) {
			t.Fatalf("req %+v: audit rows = %v", req, *rows)
		}
		for _, r := range *rows {
			if r.result != "error" || r.detail != "no token" {
				t.Errorf("req %+v: audit row %+v, want error no token", req, r)
			}
		}
	}
}

// With a token the body runs as the token's actor.
func TestMCPActRunsWithToken(t *testing.T) {
	s, b, rows := newActServer(t)
	req := &mcp.CallToolRequest{Extra: &mcp.RequestExtra{TokenInfo: &auth.TokenInfo{UserID: "token:bot"}}}
	if _, _, err := mcpAct(s, "grab", nil, nil, s.mcpGrab())(context.Background(), req, mcpGrabIn{PreviewID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if len(b.calls) != 1 || !strings.HasSuffix(b.calls[0], " token:bot") {
		t.Errorf("backend calls = %v, want one grab queued by token:bot", b.calls)
	}
	if len(*rows) != 1 || (*rows)[0].actor != "token:bot" || (*rows)[0].result != "ok" {
		t.Errorf("audit rows = %v", *rows)
	}
}

// A reject without a mode blocks the release; "skip" must be asked for, and approve takes no mode.
func TestMCPRejectModeDefaultsToBlock(t *testing.T) {
	s, b, _ := newActServer(t)
	req := &mcp.CallToolRequest{Extra: &mcp.RequestExtra{TokenInfo: &auth.TokenInfo{UserID: "token:bot"}}}
	ctx := context.Background()
	reject := mcpAct(s, "reject", nil, decideTarget, s.mcpDecide(false))
	for _, in := range []mcpDecideIn{{ApprovalID: 1}, {All: true}, {ApprovalID: 1, Mode: "skip"}} {
		if _, _, err := reject(ctx, req, in); err != nil {
			t.Fatal(err)
		}
	}
	want := []approval.RejectMode{approval.RejectBlock, approval.RejectBlock, approval.RejectSkip}
	if !slices.Equal(b.modes, want) {
		t.Errorf("modes = %v, want %v", b.modes, want)
	}
	if _, _, err := reject(ctx, req, mcpDecideIn{ApprovalID: 1, Mode: "bogus"}); err == nil {
		t.Error("an unknown mode was accepted")
	}
	if _, _, err := mcpAct(s, "approve", nil, decideTarget, s.mcpDecide(true))(ctx, req, mcpDecideIn{ApprovalID: 1, Mode: "skip"}); err == nil {
		t.Error("approve accepted a mode")
	}
}
