// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
)

// The badge words of a connection card. Colour is never the only signal: the word is.
const (
	connNotSetUp  = "not set up"     // a required setting or credential is missing
	connConfigure = "configured"     // set up, never tested or the last result is unknown
	connWorking   = "working"        // the last test passed
	connFailing   = "failing"        // the last test failed (or the sign-in expired)
	connRestart   = "restart needed" // the built-in client before the restart that starts it
)

// connTest is the last connection test of a credential group: its report (nil when the
// credentials changed since, so the result is unknown) and when it ran.
type connTest struct {
	at  time.Time
	rep *doctor.GroupReport
}

// noteTest records the outcome of a connection test of group; a nil rep forgets the last one
// (the credentials changed, so it says nothing about them any more).
func (s *Server) noteTest(group string, rep *doctor.Report) {
	var g *doctor.GroupReport
	if rep != nil {
		g = &doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results}
	}
	s.testsMu.Lock()
	defer s.testsMu.Unlock()
	if s.tests == nil {
		s.tests = map[string]connTest{}
	}
	s.tests[group] = connTest{at: s.now(), rep: g}
}

// credentialChanged forgets the last test of the group of the credential key: it tested the
// value before.
func (s *Server) credentialChanged(ctx context.Context, key string) {
	if f, ok := s.catalog(ctx).Lookup(key); ok {
		s.noteTest(f.Group, nil)
	}
}

// noteAniList records a check of the AniList token in force (a Viewer call): err is AniList's
// answer, nil when it accepted the token.
func (s *Server) noteAniList(err error) {
	res := doctor.Result{Name: "anilist token", Status: doctor.Pass, Detail: "AniList accepted the token"}
	if err != nil {
		res.Status, res.Detail = doctor.Fail, err.Error()
		res.Hint, res.Link = "AniList refused the token. Connect again in the AniList form.", connLink(secrets.GroupAniList)
	}
	s.noteTest(secrets.GroupAniList, &doctor.Report{Results: []doctor.Result{res}})
}

// lastTest is the last known test result of group, nil when there is none: the newer of the
// card's own last test and the group's checks in the cached doctor report. It never runs a
// test, so a page renders without waiting on the network.
func (s *Server) lastTest(ctx context.Context, group string) *doctor.GroupReport {
	s.testsMu.Lock()
	own, has := s.tests[group]
	s.testsMu.Unlock()
	s.healthMu.Lock()
	h := s.health
	s.healthMu.Unlock()
	if h != nil && h.rep != nil && (!has || h.at.After(own.at)) {
		if rs := s.doctorResultsOf(ctx, group, h.rep.Results); len(rs) > 0 {
			r := &doctor.Report{Results: rs}
			return &doctor.GroupReport{Group: group, Failed: r.Failed(), Results: rs}
		}
	}
	return own.rep
}

// doctorResultsOf picks the checks of a full doctor run that test the connection of group,
// by the names the doctor gives them (internal/doctor/remote.go).
func (s *Server) doctorResultsOf(ctx context.Context, group string, all []doctor.Result) []doctor.Result {
	var match func(name string) bool
	switch group {
	case secrets.GroupQBittorrent:
		match = func(n string) bool { return strings.HasPrefix(n, "qbittorrent ") }
	case secrets.GroupAniList:
		match = func(n string) bool { return n == "anilist token" }
	default:
		inst, ok := s.groupInstance(ctx, group)
		if !ok {
			return nil
		}
		switch inst.Kind {
		case provider.KindClient:
			match = func(n string) bool { return strings.HasPrefix(n, inst.Name+" ") }
		case provider.KindList:
			match = func(n string) bool { return n == "list "+inst.Name }
		case provider.KindMediaServer:
			match = func(n string) bool { return n == "media server "+inst.Name }
		default:
			return nil // the doctor does not test it
		}
	}
	var out []doctor.Result
	for _, r := range all {
		if match(r.Name) {
			out = append(out, r)
		}
	}
	return out
}

// testedState is the badge word of a card that is set up, from its last test.
func testedState(t *doctor.GroupReport) string {
	switch {
	case t == nil:
		return connConfigure
	case t.Failed:
		return connFailing
	case notTested(t.Results):
		return connConfigure
	}
	return connWorking
}

// notTested reports whether no check of the results ran: every one is a skip.
func notTested(rs []doctor.Result) bool {
	for _, r := range rs {
		if r.Status != doctor.Skip {
			return false
		}
	}
	return len(rs) > 0
}

// builtinPending reports whether the built-in client is the configured download client but
// not the one this process runs: it starts with the next restart.
func (s *Server) builtinPending(ctx context.Context) bool {
	if adapters.ConfiguredClient(s.effective(ctx)).Type != embedded.Type {
		return false
	}
	_, running := s.builtinClient()
	return !running
}

// clientName is the configured download client in words ("qBittorrent", "built-in client").
func (s *Server) clientName(ctx context.Context) string {
	return s.reg().ClientName(adapters.ConfiguredClient(s.effective(ctx)))
}

// clientCheck is the configured download client with its state for the warnings of the
// wizard's last step and the auto-mode confirmation.
type clientCheck struct {
	Name, Group string
	// State is the badge word of the client (connNotSetUp ... connRestart).
	State string
	// Problem is the reason of the last failed test, "" when there is none.
	Problem string
}

// Warn says the client is not known to work: it failed its last test, was never tested, or
// is not set up.
func (c clientCheck) Warn() bool {
	return c.State == connFailing || c.State == connConfigure || c.State == connNotSetUp
}

// configuredClient is the download client in force with its last test result.
func (s *Server) configuredClient(ctx context.Context, missing bool) clientCheck {
	inst := adapters.ConfiguredClient(s.effective(ctx))
	c := clientCheck{Name: s.clientName(ctx), Group: s.clientGroup(ctx, inst)}
	t := s.lastTest(ctx, c.Group)
	switch c.State = testedState(t); {
	case missing:
		c.State = connNotSetUp
	case c.State != connFailing && s.builtinPending(ctx):
		c.State = connRestart
	}
	if t != nil && t.Failed {
		v := checksOf(t.Results, "", false)
		if len(v.Fails) > 0 {
			c.Problem = v.Fails[0].Text
		}
	}
	return c
}
