// SPDX-License-Identifier: GPL-3.0-or-later

// The UI side of follow and unfollow: buttons on the series page and on catalog
// search results, and the follow target on Connections. Every form calls the same
// follow.Service as the API handlers in follow.go.

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// followView says whether a follow button can be shown, else why not.
type followView struct {
	// Can: a follow resolves to one account (the only writable one, or the follow target).
	Can bool
	// NS is the ID namespace of that account: catalog results follow by their ID in it.
	NS provider.Namespace
	// Account is the name of that account.
	Account string
	// Unfollow: the Syncer exists, so unfollow can write.
	Unfollow bool
	// Reason is the short sentence shown instead of the button.
	Reason string
}

// followState resolves the follow button's state the way Follow does (WriteTarget, which
// asks no list site), so the button shows exactly when a follow would pick an account.
func (s *Server) followState(ctx context.Context) (followView, error) {
	if s.o.Syncer == nil {
		return followView{Reason: "No list account is connected."}, nil
	}
	v := followView{Unfollow: true}
	l, _, err := s.o.Syncer.WriteTarget(ctx, s.o.Store, "")
	switch {
	case err == nil:
		v.Can, v.NS, v.Account = true, l.Provider.Namespace(), l.Provider.Name()
	case errors.Is(err, listsync.ErrNoWritableList):
		v.Reason = "No connected list account can add shows."
	case errors.Is(err, listsync.ErrSeveralAccounts):
		v.Reason = "Several accounts can add shows and none is the follow target."
	case errors.Is(err, listsync.ErrRefused):
		v.Reason = "The follow target can no longer add shows."
	default:
		return v, err
	}
	return v, nil
}

// followForm is a refused follow or unfollow to show again on the page the form was on:
// its status, the sentence, whether the sentence ends in "under" and a link to Connections,
// and the typed namespace and ID of the follow form on the series list.
type followForm struct {
	Status      int
	Msg         string
	Connections bool
	Namespace   string
	ID          string
}

// followFailure words an error of follow.Service for the page: the status (502 when the list
// site failed or timed out, 400 for a bad request, 409 when no account is connected or its
// login expired) and the sentence. ok is false for an error that is the server's own.
func followFailure(err error) (f followForm, ok bool) {
	var he *route.HTTPError
	switch {
	case errors.Is(err, follow.ErrNoLists):
		return followForm{Status: http.StatusConflict, Msg: "No list account is connected. Connect one under", Connections: true}, true
	case errors.Is(err, listsync.ErrNoWritableList):
		return followForm{Status: http.StatusConflict, Msg: "No list connection can add shows. Connect AniList, MyAnimeList or Kitsu under", Connections: true}, true
	case errors.Is(err, provider.ErrUnauthorized):
		return followForm{Status: http.StatusConflict, Msg: "The list site no longer accepts the saved login: it expired or was revoked. Reconnect it under", Connections: true}, true
	case errors.Is(err, provider.ErrNotFound):
		return followForm{Status: http.StatusBadRequest, Msg: "The list site does not know this show."}, true
	case errors.Is(err, listsync.ErrListSite), errors.Is(err, context.DeadlineExceeded):
		return followForm{Status: http.StatusBadGateway, Msg: "The list site did not answer: " + err.Error() + ". Try again in a moment."}, true
	case errors.As(api.RefusalErr(err), &he):
		return followForm{Status: he.Status, Msg: he.Msg}, true
	}
	return followForm{}, false
}

// refusedFollow shows the page the form was on again with the error: the series page when
// the form is one series' (sid != 0), else the series list; any other error passes through.
func (s *Server) refusedFollow(w http.ResponseWriter, r *http.Request, sid int64, f followForm, err error) error {
	ff, ok := followFailure(err)
	if !ok {
		return err
	}
	if back := r.PostFormValue("back"); sid == 0 && localPath(back) {
		msg := ff.Msg
		if ff.Connections {
			msg += " Settings, Lists."
		}
		redirect(w, r, back, "", msg)
		return nil
	}
	ff.Namespace, ff.ID = f.Namespace, f.ID
	if sid != 0 {
		return s.renderSeries(w, r, sid, nil, &seriesRefusal{Follow: &ff})
	}
	return s.renderSeriesList(w, r, nil, &ff)
}

// formFollow is POST /series/{id}/follow and POST /follow (namespace and id, from catalog
// search results): it follows with status PLANNING into the follow target.
func (s *Server) formFollow(w http.ResponseWriter, r *http.Request) error {
	req := follow.Request{Status: string(animelist.StatusPlanning)}
	var form followForm
	if r.PathValue("id") != "" {
		id, err := s.seriesID(r)
		if err != nil {
			return err
		}
		req.SeriesID = id
	} else {
		form.Namespace, form.ID = r.PostFormValue("namespace"), strings.TrimSpace(r.PostFormValue("id"))
		req.ExternalID = provider.ExternalID{Namespace: provider.Namespace(form.Namespace), ID: form.ID}
		if form.Namespace == "" || form.ID == "" {
			return s.refusedFollow(w, r, 0, form, badRequest("choose a show to follow"))
		}
	}
	res, err := s.follows().Follow(r.Context(), req)
	if err != nil {
		return s.refusedFollow(w, r, req.SeriesID, form, err)
	}
	// The season page sends the page to return to; others land on the series.
	if back := r.PostFormValue("back"); r.PathValue("id") == "" && localPath(back) {
		redirect(w, r, back, "Following on "+res.Account+".", "")
		return nil
	}
	redirect(w, r, fmt.Sprintf("/series/%d", res.SeriesID), "Following on "+res.Account+".", "")
	return nil
}

// backWithErr shows a refusal of listsync on the page the form came from; other errors
// are the server's and pass through.
func backWithErr(w http.ResponseWriter, r *http.Request, back string, err error) error {
	var he *route.HTTPError
	if !errors.As(api.RefusalErr(err), &he) {
		return err
	}
	redirect(w, r, back, "", he.Msg)
	return nil
}

// formUnfollow is POST /series/{id}/unfollow: pause, drop or remove; remove needs the
// confirm box.
func (s *Server) formUnfollow(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	how := r.PostFormValue("how")
	if how == "" {
		how = string(listsync.UnfollowPause)
	}
	req := follow.UnfollowRequest{How: how, Account: r.PostFormValue("account"), Confirm: r.PostFormValue("confirm") == "yes"}
	res, err := s.follows().Unfollow(r.Context(), id, req)
	if err != nil {
		return s.refusedFollow(w, r, id, followForm{}, err)
	}
	redirect(w, r, seriesBack(id, "settings", ""), "Unfollowed on "+res.Account+" ("+how+").", "")
	return nil
}

// formFollowTarget is POST /settings/connections/follow-target.
func (s *Server) formFollowTarget(w http.ResponseWriter, r *http.Request) error {
	if s.o.Syncer == nil {
		return api.ErrNoLists
	}
	if err := s.o.Syncer.SetFollowTarget(r.Context(), s.o.Store, strings.TrimSpace(r.PostFormValue("account"))); err != nil {
		return backWithErr(w, r, listsPath, err)
	}
	redirect(w, r, listsPath, "Follow target saved.", "")
	return nil
}

// catalogHit is a catalog search result for a show that is not in the catalog yet. ID is
// its ID in the follow target's namespace, "" when the search result has none.
type catalogHit struct {
	ID    string
	Title string
	Meta  string
}

// catalogHits searches the first metadata provider that can search for q and returns the
// shows not in the catalog, with their IDs in namespace ns (the follow target's). found is
// how many shows the provider returned before the catalog filter.
func (s *Server) catalogHits(ctx context.Context, q string, ns provider.Namespace) (hits []catalogHit, found int, err error) {
	if q == "" {
		return nil, 0, errors.New("give a title to search for")
	}
	var cat metadata.Searcher
	if s.o.Syncer != nil {
		for _, mp := range s.o.Syncer.Metadata {
			if sr, ok := mp.(metadata.Searcher); ok {
				cat = sr
				break
			}
		}
	}
	if cat == nil {
		return nil, 0, errors.New("no metadata provider that can search is configured")
	}
	res, err := cat.Search(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	for _, m := range res {
		_, err := s.o.Store.SeriesOfExternalID(ctx, string(m.ID.Namespace), m.ID.ID)
		if err == nil {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, 0, err
		}
		h := catalogHit{Title: api.MediaTitle(m), Meta: mediaMeta(m)}
		h.ID, _ = m.IDs.Get(ns)
		hits = append(hits, h)
	}
	return hits, len(res), nil
}

func mediaMeta(m metadata.Media) string {
	parts := []string{}
	if m.Format != "" {
		parts = append(parts, string(m.Format))
	}
	if m.Year != 0 {
		parts = append(parts, strconv.Itoa(m.Year))
	}
	return strings.Join(parts, " · ")
}
