// SPDX-License-Identifier: GPL-3.0-or-later

package kitsu

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

func TestSaveEntryRejectsScore(t *testing.T) {
	s := 8.0
	_, err := (&listProvider{}).SaveEntry(context.Background(), provider.ExternalID{Namespace: provider.NSKitsu, ID: "1"},
		animelist.EntryUpdate{Status: animelist.StatusCompleted, Score: &s})
	if err == nil || !strings.Contains(err.Error(), "score") {
		t.Fatalf("err = %v, want one naming score", err)
	}
}
