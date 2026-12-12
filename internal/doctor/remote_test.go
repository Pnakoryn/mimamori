// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The progress sync's Jellyfin user is checked too: a user that does not exist is a
// warning, not a failure, since downloads still work.
func TestMediaServerUser(t *testing.T) {
	jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info":
			_, _ = w.Write([]byte(`{"ServerName":"jf","Version":"10.8.13"}`))
		case "/Users":
			_, _ = w.Write([]byte(`[{"Name":"alice","Id":"u1"}]`))
		case "/Items": // Jellyfin 12: GET /Items?userId= (no /Users/{id}/Items)
			if r.URL.Query().Get("userId") != "u1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"Items":[{"Path":"/a.mkv","UserData":{"Played":true}}],"TotalRecordCount":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(jf.Close)
	t.Setenv("MIMAMORI_MEDIA_SERVERS_HOME_API_KEY", "k")
	f := newFakes(t)
	for _, tc := range []struct {
		user   any
		status Status
		detail string
	}{
		{nil, Pass, "connected"},
		{"alice", Pass, "user alice has 1 played items"},
		{"ghost", Warn, `no user named "ghost"`},
	} {
		cfg := f.config(t)
		inst := map[string]any{"type": "jellyfin", "name": "home", "url": jf.URL}
		if tc.user != nil {
			inst["user"] = tc.user
		}
		cfg.MediaServers = []map[string]any{inst}
		want(t, f.run(cfg), "media server home", tc.status, tc.detail)
	}
}
