// SPDX-License-Identifier: GPL-3.0-or-later

package manual

import (
	"strconv"
	"testing"
	"time"
)

// TestPreviewTakeOnce: a preview is used at most once, even by two grabs at the same
// time; a foreign owner gets nothing; a restored preview can be taken again.
func TestPreviewTakeOnce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var ps Previews
	ps.put(&preview{id: "p1", owner: "token:token:a", createdAt: now, expires: now.Add(previewTTL)}, now)

	if _, ok := ps.take("p1", "token:token:b", now); ok {
		t.Fatal("another token took the preview")
	}
	got := make(chan bool, 2)
	for range 2 {
		go func() { _, ok := ps.take("p1", "token:token:a", now); got <- ok }()
	}
	if a, b := <-got, <-got; a == b {
		t.Fatalf("two concurrent takes: %v and %v, want exactly one", a, b)
	}

	ps.put(&preview{id: "p2", owner: "token:token:a", createdAt: now, expires: now.Add(previewTTL)}, now)
	p, ok := ps.take("p2", "token:token:a", now)
	if !ok {
		t.Fatal("take p2")
	}
	ps.restore(p, now)
	if _, ok := ps.take("p2", "token:token:a", now); !ok {
		t.Error("a restored preview cannot be taken again")
	}
	ps.restore(p, now.Add(previewTTL))
	if _, ok := ps.take("p2", "token:token:a", now.Add(previewTTL)); ok {
		t.Error("an expired preview was restored")
	}
}

func TestMCPActPreviewLimit(t *testing.T) {
	testNow := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	var ps Previews
	for i := range previewsPerUser + 5 {
		ps.put(&preview{id: strconv.Itoa(i), owner: "token:a", createdAt: testNow.Add(time.Duration(i) * time.Second), expires: testNow.Add(previewTTL)}, testNow)
	}
	if _, ok := ps.take("0", "token:a", testNow); ok {
		t.Error("the oldest preview survived the limit")
	}
	if _, ok := ps.take("24", "token:b", testNow); ok {
		t.Error("a preview is visible to another owner")
	}
	if _, ok := ps.take("24", "token:a", testNow.Add(previewTTL)); ok {
		t.Error("an expired preview was returned")
	}
	if _, ok := ps.take("24", "token:a", testNow); !ok {
		t.Error("the newest preview is gone")
	}
}
