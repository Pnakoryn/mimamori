// SPDX-License-Identifier: GPL-3.0-or-later
package covers

import "testing"

func TestAllowedURL(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx1-abc.jpg", true},
		{"http://s4.anilist.co/file/x.jpg", false},
		{"https://s4.anilist.co.evil.example/x.jpg", false},
		{"https://evil.example/https://s4.anilist.co/x.jpg", false},
		{"https://user@s4.anilist.co/x.jpg", false},
		{"https://s4.anilist.co:8443/x.jpg", false},
		{"file:///etc/passwd", false},
		{"", false},
		{"https://127.0.0.1/x.jpg", false},
	} {
		if got := allowedURL(tc.url); got != tc.ok {
			t.Errorf("allowedURL(%q) = %v, want %v", tc.url, got, tc.ok)
		}
	}
}

func TestExtFor(t *testing.T) {
	for ct, want := range map[string]string{
		"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif",
		"image/jpeg; charset=binary": "jpg",
		"text/html":                  "", "image/svg+xml": "", "": "",
	} {
		if got := extFor(ct); got != want {
			t.Errorf("extFor(%q) = %q, want %q", ct, got, want)
		}
	}
}
