// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// One download client at a time: adding or choosing another client replaces the one in
// force, and that is refused while downloads run in it. The tracker lists only the configured
// client, so a download left in the old one would turn "vanished" and its episodes be wanted
// again. The web paths that change the client type ask clientSwitchRefusal first, to show the
// downloads on their page: the generic form's save (saveIntegration, and so add_connection), the
// switch form (formClientSwitch) and wizard step 3 (setupClient). settings.Store refuses the
// same switch for every other writer (`settings set client`) with a settings.ClientBusyError.

// clientSwitchPath is the "Switch to" form of the client types with a card of their own.
const clientSwitchPath = connectionsPath + "/client"

const clientSwitched = "Saved. The new download client starts after a restart."

// activeDownloads are the downloads still running: queued, downloading or stalled.
func (s *Server) activeDownloads(ctx context.Context) ([]store.Download, error) {
	all, err := s.o.Store.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(d store.Download) bool {
		return d.State != store.DownloadQueued && d.State != store.DownloadDownloading && d.State != store.DownloadStalled
	}), nil
}

// clientBusy refuses a switch of the download client: downloads still run in the current one.
type clientBusy struct {
	// Client is the current client in words.
	Client string
	Rows   []busyDownload
}

// busyDownload is one running download as the refusal lists it.
type busyDownload struct {
	SeriesID    int64 // 0: none
	Series, Eps string
}

func (e *clientBusy) Error() string {
	return settings.BusyMessage(len(e.Rows), e.Client)
}

// clientTitle is the client type in words: "the built-in client", else its adapter's name.
func (s *Server) clientTitle(typ string) string {
	return settings.ClientTitle(s.reg(), typ)
}

// clientSwitchRefusal is the refusal of making typ the download client: nil when typ is the
// type in force (an edit, no switch) or no download runs.
func (s *Server) clientSwitchRefusal(ctx context.Context, typ string) (*clientBusy, error) {
	cur := adapters.ConfiguredClient(s.effective(ctx)).Type
	if typ == cur {
		return nil, nil
	}
	active, err := s.activeDownloads(ctx)
	if err != nil || len(active) == 0 {
		return nil, err
	}
	titles, err := api.SeriesTitles(ctx, s.o.Store)
	if err != nil {
		return nil, err
	}
	busy := &clientBusy{Client: s.clientTitle(cur)}
	for _, d := range active {
		b := busyDownload{Eps: epLabel(d)}
		if d.SeriesID != nil {
			b.SeriesID, b.Series = *d.SeriesID, titles[*d.SeriesID]
		}
		if b.Series == "" {
			b.Series = "a download without a series (" + shortHash(d.InfoHash) + ")"
		}
		busy.Rows = append(busy.Rows, b)
	}
	return busy, nil
}

// shortHash is the start of an info hash, enough to tell downloads apart.
func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

// storeClientType makes typ the download client as wizard step 3 does: `client` is null for
// qBittorrent (its [qbittorrent] section is the client), else the table {"type": typ}.
func (s *Server) storeClientType(ctx context.Context, typ string) error {
	raw := json.RawMessage("null")
	if typ != qbittorrent.Type {
		raw, _ = json.Marshal(map[string]string{"type": typ})
	}
	_, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{"client": raw})
	return err
}

// clientSwitchForm is the "Switch to" form of a client type with a card of its own (the add
// entry of qBittorrent and the built-in client); Errs and Busy hold a refusal.
type clientSwitchForm struct {
	Type, Title, CSRF string
	Errs              formErrs
	Busy              *clientBusy
}

// refusedSwitchKey carries a refused switch in the request's context, so the page built for
// the answer shows it on its form.
type refusedSwitchKey struct{}

// switchForm is the "Switch to" form of typ, or the refused one of the request.
func (s *Server) switchForm(ctx context.Context, typ, csrf string) *clientSwitchForm {
	if f, _ := ctx.Value(refusedSwitchKey{}).(*clientSwitchForm); f != nil && f.Type == typ {
		return f
	}
	return &clientSwitchForm{Type: typ, Title: s.clientTitle(typ), CSRF: csrf}
}

// clientCardID is the id of the card typ has once it is the client in force.
func clientCardID(typ string) string {
	if typ == qbittorrent.Type {
		return connAnchor(qbittorrent.Type)
	}
	return connAnchor(provider.ConfigSection(provider.KindClient) + "." + typ)
}

// formClientSwitch is POST /settings/connections/client: makes another client type with a card
// of its own the download client, refused while downloads run in the current one.
func (s *Server) formClientSwitch(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	ctx := r.Context()
	cur := adapters.ConfiguredClient(s.effective(ctx)).Type
	typ := r.PostFormValue("client")
	if !slices.ContainsFunc(s.clientChoices(cur, ""), func(c clientChoice) bool { return c.Type == typ }) {
		return badRequest("no download client %q to switch to", typ)
	}
	busy, err := s.clientSwitchRefusal(ctx, typ)
	if err != nil {
		return err
	}
	if busy != nil {
		f := &clientSwitchForm{Type: typ, Title: s.clientTitle(typ), CSRF: csrfOf(route.PrincipalOf(r)),
			Errs: formErrs{"": busy.Error()}, Busy: busy}
		d, err := s.clientData(r.WithContext(context.WithValue(ctx, refusedSwitchKey{}, f)), nil)
		if err != nil {
			return err
		}
		s.renderClient(w, r, d)
		return nil
	}
	if typ != cur {
		if err := s.storeClientType(ctx, typ); err != nil {
			return badRequest("%v", err)
		}
		s.log.Info("download client switched", "client", typ, "by", route.Actor(ctx))
	}
	redirectAt(w, r, clientPath+"#"+clientCardID(typ), clientSwitched, "")
	return nil
}
