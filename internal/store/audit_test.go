// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestAuditStore(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	base := time.Unix(1_700_000_000, 0).UTC()
	rec := func(at int64, actor, via, action, target, result string) {
		if err := s.RecordAudit(ctx, AuditEntry{
			At:    time.Unix(base.Unix()+at, 0).UTC(),
			Actor: actor, Via: via, Action: action, Target: target,
			Args: json.RawMessage("{}"), Result: result, Detail: "",
		}); err != nil {
			t.Fatal(err)
		}
	}
	rec(0, "token:ci", "api", "grab", "series:1", "ok")
	rec(10, "admin", "ui", "series.patch", "series:2", "ok")
	rec(20, "token:ci", "api", "credential.set", "credential:x", "denied")

	// Newest first.
	all, err := s.ListAudit(ctx, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("all = %d, want 3", len(all))
	}
	if all[0].Action != "credential.set" || all[2].Action != "grab" {
		t.Errorf("order = %s %s %s", all[0].Action, all[1].Action, all[2].Action)
	}

	// Actor filter.
	byActor, err := s.ListAudit(ctx, AuditFilter{Actor: "token:ci"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byActor) != 2 || byActor[0].Action != "credential.set" || byActor[1].Action != "grab" {
		t.Errorf("actor token:ci = %+v", byActor)
	}

	// Via filter.
	byVia, err := s.ListAudit(ctx, AuditFilter{Via: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byVia) != 1 || byVia[0].Action != "series.patch" {
		t.Errorf("via ui = %+v", byVia)
	}

	// Action prefix filter.
	byPrefix, err := s.ListAudit(ctx, AuditFilter{ActionPrefix: "credential."})
	if err != nil {
		t.Fatal(err)
	}
	if len(byPrefix) != 1 || byPrefix[0].Action != "credential.set" {
		t.Errorf("credential.* = %+v", byPrefix)
	}

	// The prefix is literal: no wildcards, case-sensitive.
	for _, p := range []string{"credential*", "credential%", "credential_", "Credential.", "credential.[s]"} {
		got, err := s.ListAudit(ctx, AuditFilter{ActionPrefix: p})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("prefix %q matched %d rows, want 0", p, len(got))
		}
	}

	// Actor prefix filter, literal like the action prefix.
	byActorPrefix, err := s.ListAudit(ctx, AuditFilter{ActorPrefix: "token:"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byActorPrefix) != 2 || byActorPrefix[0].Actor != "token:ci" {
		t.Errorf("actor token:* = %+v", byActorPrefix)
	}
	if got, err := s.ListAudit(ctx, AuditFilter{ActorPrefix: "token%"}); err != nil || len(got) != 0 {
		t.Errorf("actor prefix token%% = %d rows, %v; want 0", len(got), err)
	}

	// Paging: BeforeID gives the entries older than an ID, newest first.
	page2, err := s.ListAudit(ctx, AuditFilter{BeforeID: all[0].ID, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 1 || page2[0].ID != all[1].ID {
		t.Errorf("page after %d = %+v, want %d", all[0].ID, page2, all[1].ID)
	}

	// Since filter.
	bySince, err := s.ListAudit(ctx, AuditFilter{Since: time.Unix(base.Unix()+15, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if len(bySince) != 1 || bySince[0].Action != "credential.set" {
		t.Errorf("since = %+v", bySince)
	}

	// Limit.
	limited, err := s.ListAudit(ctx, AuditFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 2 || limited[0].Action != "credential.set" || limited[1].Action != "series.patch" {
		t.Errorf("limit 2 = %+v", limited)
	}

	// Prune everything recorded before base+15.
	n, err := s.PruneAudit(ctx, time.Unix(base.Unix()+15, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("pruned = %d, want 2", n)
	}
	left, err := s.ListAudit(ctx, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].Action != "credential.set" {
		t.Errorf("after prune = %+v", left)
	}
}
