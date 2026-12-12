// SPDX-License-Identifier: GPL-3.0-or-later

package config

import "testing"

func TestByteSizeParsesBinaryUnits(t *testing.T) {
	for in, want := range map[string]ByteSize{
		"20GiB": 20 << 30, "20GB": 20 << 30, "20 G": 20 << 30, "500MiB": 500 << 20,
		"1.5K": 1536, "1024": 1024, "2tib": 2 << 40,
	} {
		var b ByteSize
		if err := b.UnmarshalText([]byte(in)); err != nil || b != want {
			t.Errorf("%q = %d, %v; want %d", in, b, err, want)
		}
	}
	var b ByteSize
	if err := b.UnmarshalText([]byte("20 parsecs")); err == nil {
		t.Error("accepted an invalid size")
	}
}
