// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("path %q", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MIMAMORI_DATA_DIR", t.TempDir())
	check := func(listen string, want int, args ...string) {
		t.Helper()
		t.Setenv("MIMAMORI_LISTEN", listen)
		var out, errb bytes.Buffer
		if code := run(append([]string{"healthcheck"}, args...), &out, &errb); code != want {
			t.Errorf("healthcheck %v with listen %q: exit %d, want %d: %s", args, listen, code, want, errb.String())
		}
	}
	check(addr, 0)
	check("0.0.0.0:"+port, 0)
	check("[::]:"+port, 0)
	check(":"+port, 0)
	check(addr, 2, "extra")
	status = http.StatusServiceUnavailable
	check(addr, 1)
	srv.Close()
	check(addr, 1) // unreachable
}

func TestLocalURL(t *testing.T) {
	for listen, want := range map[string]string{
		"0.0.0.0:8085":     "http://127.0.0.1:8085",
		"[::]:8085":        "http://127.0.0.1:8085",
		":8085":            "http://127.0.0.1:8085",
		"[::1]:8085":       "http://[::1]:8085",
		"192.168.1.5:8085": "http://192.168.1.5:8085",
	} {
		if got, err := localURL(listen); err != nil || got != want {
			t.Errorf("localURL(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
}
