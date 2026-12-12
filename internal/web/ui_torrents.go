// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// engineStatus is the built-in client: it runs in this process and can say what each
// torrent is doing.
type engineStatus interface {
	Status() (embedded.Status, bool)
}

// builtinClient returns the built-in client, when it is the download client.
func (s *Server) builtinClient() (engineStatus, bool) {
	es, ok := s.o.Client.(engineStatus)
	return es, ok
}

type torrentsData struct {
	Running bool
	embedded.Status
}

// torrentsPage is GET /torrents: the built-in client's torrents with their transfer state.
// Without the built-in client there is nothing to show (the external clients have their own UI).
func (s *Server) torrentsPage(w http.ResponseWriter, r *http.Request) error {
	es, ok := s.builtinClient()
	if !ok {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "the built-in torrent client is not the download client"}
	}
	st, running := es.Status()
	s.render(w, r, http.StatusOK, "torrents", "Torrents", "transfers", torrentsData{Running: running, Status: st})
	return nil
}
