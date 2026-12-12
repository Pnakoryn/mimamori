// SPDX-License-Identifier: GPL-3.0-or-later

package route

import "testing"

func TestPaginate(t *testing.T) {
	all := make([]int, 45)
	p, err := Paginate(all, 0, "")
	if err != nil || len(p.Items) != 20 || p.Total != 45 || p.NextCursor != "20" {
		t.Fatalf("first %+v %v", p, err)
	}
	p, _ = Paginate(all, 100, "40")
	if len(p.Items) != 5 || p.NextCursor != "" {
		t.Errorf("last %+v", p)
	}
	p, _ = Paginate([]int(nil), 5, "")
	if p.Items == nil || p.Total != 0 {
		t.Errorf("empty %+v", p)
	}
}
