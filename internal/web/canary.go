// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

var errNoClient = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "no download client is configured"}

// postCanary runs the download canary (docs/DESIGN.md §4.2.12): the self-generated test
// torrent (or, once the dispatcher allows picks again, a pick of the latest plan preview)
// goes through the dispatcher stopped and tagged mimamori-canary, is checked in the client
// and removed with its data before the answer. It ignores the mode, which is why it accepts
// nothing else: no other release, no running torrent, nothing that stays. A pick is
// refused with 409 while picks are disabled.
func (s *Server) postCanary(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		InfoHash    string `json:"infohash"`
		TestTorrent bool   `json:"test_torrent"`
	}
	if err := api.Decode(r, &b); err != nil {
		return err
	}
	b.InfoHash = strings.ToLower(strings.TrimSpace(b.InfoHash))
	if (b.InfoHash == "") == !b.TestTorrent {
		return badRequest("give either infohash (a pick of the latest plan preview) or test_torrent: true")
	}
	if s.o.Client == nil {
		return errNoClient
	}
	if !s.canaryMu.TryLock() {
		return conflict("a canary is running")
	}
	defer s.canaryMu.Unlock()
	if s.o.Runner != nil && s.o.Runner.Busy() {
		return conflict("a run is in progress; the canary waits for it to finish")
	}

	var target dispatch.CanaryTarget
	if b.TestTorrent {
		t, err := dispatch.NewTestTorrent()
		if err != nil {
			return err
		}
		target = t
	} else {
		job := s.planStatus()
		if job.State != planDone {
			return conflict("no finished plan preview: start one with POST /api/debug/plan")
		}
		found := false
		for _, p := range job.picks {
			if strings.EqualFold(p.Release.InfoHash, b.InfoHash) {
				target = dispatch.CanaryTarget{SeriesID: p.SeriesID, InfoHash: b.InfoHash, Title: p.Release.Title, Link: p.Release.Link,
					Source: p.Release.Source}
				found = true
				break
			}
		}
		if !found {
			return conflict("%s is not a pick of the latest plan preview", b.InfoHash)
		}
	}

	ctx := r.Context()
	dl := s.o.Client
	if p, ok := dl.(client.Provider); ok {
		c, err := p.Current(ctx)
		if err != nil {
			return &route.HTTPError{Status: http.StatusBadGateway, Msg: "download client: " + err.Error()}
		}
		dl = c
	}
	cfg := s.effective(ctx)
	opts := dispatch.OptionsFrom(cfg)
	opts.Log, opts.Now = s.log, s.now
	res, err := dispatch.New(s.o.Store, dl, nil, opts).Canary(ctx, target, s.o.Canary)
	switch {
	case errors.Is(err, dispatch.ErrCanaryConflict), errors.Is(err, dispatch.ErrCanaryPicksDisabled):
		return conflict("%v", err)
	case err != nil:
		return &route.HTTPError{Status: http.StatusBadGateway, Msg: err.Error()}
	}
	s.log.Info("canary done", "source", res.Source, "hash", res.InfoHash, "ok", res.OK, "took", res.Duration.Round(time.Millisecond))
	route.WriteJSON(w, http.StatusOK, res)
	return nil
}
