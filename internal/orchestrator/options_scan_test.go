// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"reflect"
	"testing"
)

func TestOptionsForScan(t *testing.T) {
	if got, want := OptionsFor(KindScan), (Options{Kind: KindScan, Scan: true}); !reflect.DeepEqual(got, want) {
		t.Fatalf("OptionsFor(KindScan) = %+v, want %+v", got, want)
	}
}
