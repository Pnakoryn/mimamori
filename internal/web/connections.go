// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Settings > Connections (docs/adr/0004-ui-tiers.md §4): one card per configured integration
// (list, download client, source, media server, notifications), built from the configured
// adapter instances and their declarations (provider.Descriptor), so a new adapter gets its
// card, its write-only credential fields, its test button and its OAuth connect without page
// code. Their plain settings are the generic form built from the adapter's declared fields
// (integration_form.go); the types in handMade (qBittorrent, the built-in client, AniList's
// own card, Jellyfin, the sources) keep a form of their own. The "Add" menu holds the generic
// form of each type that can be added.

// connectionsPath is the prefix of the card forms (POST); GET answers with a redirect to Overview.
const connectionsPath = "/settings/connections"

// moreIntegrationsTitle heads the collapsed section of the frozen integrations
// (docs/adr/0006-simple-to-run.md §6).
const moreIntegrationsTitle = "More integrations (not actively developed)"

// connAnchor is the id of a card (and the anchor the forms come back to).
func connAnchor(group string) string {
	return "c-" + strings.NewReplacer(".", "-", "_", "-").Replace(group)
}

// connLink is the card of the credential group on the Settings page of its kind.
func connLink(group string) string {
	return cardPage(group, groupKind(group)) + "#" + connAnchor(group)
}

// cardPage is the Settings page that shows the card of the group: Notifications for the
// notification channels, else the page of its kind (kindPage).
func cardPage(group string, kind provider.Kind) string {
	if group == secrets.GroupNotify {
		return notificationsPath
	}
	return kindPage(kind)
}

// groupKind is the kind of the instance a credential group belongs to: the built-in groups
// by name, the declared ones (`sources.prowlarr`) by their config section; "" for none (notify).
func groupKind(group string) provider.Kind {
	switch group {
	case secrets.GroupAniList:
		return provider.KindList
	case secrets.GroupQBittorrent:
		return provider.KindClient
	}
	for _, k := range kindTitles {
		if strings.HasPrefix(group, provider.ConfigSection(k.kind)+".") {
			return k.kind
		}
	}
	return ""
}

// kindPage is the Settings page that shows the cards of the kind; Overview for any other.
func kindPage(kind provider.Kind) string {
	for _, k := range kindTitles {
		if k.kind == kind {
			return k.page
		}
	}
	return overviewPath
}

// wizardReturn matches the setup wizard steps that embed cards: their forms come back there.
var wizardReturn = regexp.MustCompile(`^/setup\?step=[1-6]$`)

// cardLink is the card of the credential key.
func (s *Server) cardLink(ctx context.Context, key string) string {
	if f, ok := s.catalog(ctx).Lookup(key); ok {
		return connLink(f.Group)
	}
	return overviewPath
}

// cardTarget is where a card's form comes back to: the wizard step it was posted from, else
// the card.
func (s *Server) cardTarget(r *http.Request, key string) string {
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		return rt
	}
	return s.cardLink(r.Context(), key)
}

// connCard is one integration.
type connCard struct {
	ID, Group, Title string
	Kind             provider.Kind
	// Instance is the name of the provider instance the card is for.
	Instance string
	// KindLabel is the card's kind in words ("Anime list", "Download client").
	KindLabel string
	// Detail is the address or account the card points at, when it has one.
	Detail string
	// Tone (ok, bad) and Status are the badge.
	Tone, Status string
	Missing      []string
	Rows         []credentialRow
	// Form is "qbit" or "anilist" for the plain settings of those two; Conn are their values.
	Form    string
	Conn    api.Connection
	AniList *aniListCard
	PathMap []config.PathMapping
	// The download-client card's form: Category and the mapping rows to edit (a blank one last).
	Category string
	Jelly    *jellyfinView // the Jellyfin card's form
	Builtin  *builtinView  // the built-in client card's form
	// Generic is the card's generic form (integration_form.go), RemoveText the sentence of its
	// Remove (empty: no Remove), Restart its "Restart now" while the kind's setting waits for a
	// restart.
	Generic    *integrationForm
	RemoveText string
	Restart    *restartNotice
	MapRows    []config.PathMapping
	// Errs are the errors of a refused save of the card's form (qBittorrent, AniList) by
	// field name; "" is what belongs to no field.
	Errs      formErrs
	CanTest   bool
	TestLabel string
	Test      *doctor.GroupReport
	Note      string
	// Notify are the events of the notifications card (nil on the other cards).
	Notify  []notifyEvent
	NoStore bool
	CSRF    string
	Return  string // the wizard step that embeds the card, else empty
	// Save is the action of the card's one form in the wizard (setupCard), Fields the
	// credentials it takes (the plain ones and pasted tokens). Empty outside the wizard and
	// for the cards with a form of their own.
	// On Notifications the notifications card has one such form too (formNotifyEvents), with
	// its events and SaveLabel on its button.
	Save      string
	SaveLabel string
	Fields    []credentialRow
	// Action is where the qBittorrent form posts: Connections, or the wizard step's card
	// route (setupCard), so a refused save stays in the wizard.
	Action string
	// Writable: a list account that can add shows. Targets are all such accounts, Target the
	// follow target, IsTarget whether this card is it. Connected: the card's credentials are
	// in place, so the account is usable (its badge is not a failure).
	Connected          bool
	Writable, IsTarget bool
	Targets            []string
	Target             string
}

// connTestView is what the test result fragment renders.
type connTestView struct {
	ID   string
	Test *doctor.GroupReport
}

type connSection struct {
	// ID is the id of the section's panel on Connections (the target of its chip).
	ID    string
	Title string
	// Collapsed says the section is rendered inside a collapsed <details>: the "More integrations"
	// section of the frozen integrations (docs/adr/0006-simple-to-run.md §6).
	Collapsed bool
	// Add is the "store this section" menu of the section, used by the frozen
	// section; the core Add menu is separate (connectionsData.Add).
	Add   []addGroup
	Cards []connCard
}

// addItem is an adapter that can be added.
type addItem struct {
	Kind              provider.Kind
	Type, Title, Note string
	Creds             []string // labels of the credentials it asks for
	// Form is the generic form that adds it; nil for a type with a form of its own (handMade).
	Form *integrationForm
	// Fields are the settings the form asks for.
	Fields []provider.Field
	// Switch is the "Switch to" form of a client type with a card of its own.
	Switch *clientSwitchForm
}

type addGroup struct {
	Kind  provider.Kind
	Title string
	Items []addItem
}

type connectionsData struct {
	settingsPageData
	Sections []connSection
	Add      []addGroup
	NoStore  bool
	// ClientNow is the download client in force in words (the Download client page).
	ClientNow string
}

// Cards are the cards of the section with the panel id (nil when it has none): the page
// renders its panels in a fixed order, each one even without cards.
func (d connectionsData) Cards(id string) []connCard { return sectionCards(d.Sections, id) }

func sectionCards(secs []connSection, id string) []connCard {
	for _, sec := range secs {
		if sec.ID == id {
			return sec.Cards
		}
	}
	return nil
}

// kindTitles: id is the panel of the kind, title its heading, label the kind on a card, add
// the heading of its entries in the Add menu (not the panel's name), page the Settings page
// that shows the panel (Overview until the kind's own page takes it; Lists, Release
// sources and Library have their own pages).
var kindTitles = []struct {
	kind                             provider.Kind
	id, title, label, addTitle, page string
}{
	{provider.KindList, "lists", "Anime lists", "Anime list", "Lists you can add", listsPath},
	{provider.KindClient, "client", "Download client", "Download client", "Clients you can add", clientPath},
	{provider.KindSource, "sources", sourcesTitle, "Release source", "Sources you can add", sourcesPagePath},
	{provider.KindMediaServer, "media-server", "Media server", "Media server", "Media servers you can add", libraryPath},
}

func (s *Server) connectionCards(r *http.Request, test *doctor.GroupReport, ret string) ([]connSection, error) {
	ctx := r.Context()
	cd, err := s.credentialsData(ctx, nil)
	if err != nil {
		return nil, err
	}
	groups := map[string]credentialGroup{}
	for _, g := range cd.Groups {
		groups[g.Key] = g
	}
	eff := s.effective(ctx)
	csrf := ""
	if p := route.PrincipalOf(r); p != nil {
		csrf = p.CSRF
	}
	cat := s.catalog(ctx)
	insts := s.instances(ctx)
	sv := s.serverState(eff)
	byKind := map[provider.Kind][]connCard{}
	var frozen []connCard
	for _, inst := range insts {
		desc, ok := s.reg().Describe(inst)
		if !ok || inst.Kind == provider.KindMetadata {
			continue
		}
		group := provider.ConfigSection(inst.Kind) + "." + inst.Name
		for _, c := range desc.Credentials {
			if f, ok := cat.Lookup(provider.SecretName(inst, c.Key)); ok {
				group = f.Group
				break
			}
		}
		c := connCard{ID: connAnchor(group), Group: group, Title: desc.DisplayName, Kind: inst.Kind, Instance: inst.Name, NoStore: cd.NoStore,
			CSRF: csrf, Return: ret}
		if inst.Name != inst.Type {
			c.Title = inst.Name + " (" + desc.DisplayName + ")"
		}
		for _, k := range kindTitles {
			if k.kind == inst.Kind {
				c.KindLabel = k.label
			}
		}
		cg := groups[group]
		c.Rows = cg.Rows
		if cg.CanTest {
			c.CanTest, c.TestLabel = true, cg.TestLabel
		} else if s.reg().Checkable(inst, s.deps(ctx)) {
			c.CanTest, c.TestLabel = true, "Test the connection"
		}
		if c.TestLabel == "" {
			c.TestLabel = "Test the connection"
		}
		s.cardState(ctx, &c)
		if inst.Kind == provider.KindClient && inst.Type == embedded.Type && c.Status != connFailing && s.builtinPending(ctx) {
			c.Status = connRestart
			c.Tone = stateTone(c.Status)
		}
		switch {
		case group == secrets.GroupQBittorrent:
			c.Form, c.Conn = "qbit", cd.Connection
			c.Action = "/settings/connections/qbittorrent"
			if n, ok := strings.CutPrefix(ret, "/setup?step="); ok {
				c.Action = "/setup/" + n + "/card"
			}
			c.Detail = eff.QBittorrent.URL
			c.Title = "qBittorrent"
			if c.Detail == "" {
				c.Missing = append([]string{"the address of the web interface"}, c.Missing...)
				c.Status = connNotSetUp
				c.Tone = stateTone(c.Status)
			}
			c.Category = eff.QBittorrent.Category
			// The password is the form's field; a second row would be a second place to set it.
			// A password the configuration sets keeps its row: it says where it comes from and
			// that it cannot be replaced here.
			c.Rows = slices.DeleteFunc(slices.Clone(c.Rows), func(r credentialRow) bool {
				return r.Key == "qbittorrent.password" && !r.ReadOnly
			})
			c.MapRows = append(slices.Clone(adapters.ClientPathMap(eff)), config.PathMapping{})
		case group == secrets.GroupAniList:
			c.Form, c.Conn = "anilist", cd.Connection
			a, err := s.aniListCard(ctx)
			if err != nil {
				return nil, err
			}
			c.AniList = a
			s.aniListState(ctx, &c)
		case inst.Kind == provider.KindSource:
			// Its settings are the forms of "Release sources" below the cards.
			if u, _ := inst.Settings["url"].(string); u != "" {
				c.Detail = u
			}
		case inst.Kind == provider.KindMediaServer && inst.Type == jellyfinType:
			// Its settings are the Jellyfin form of its entry (libraryData).
			c.Detail, _ = inst.Settings["url"].(string)
		case inst.Kind == provider.KindClient && inst.Type == embedded.Type:
			c.Builtin = s.builtinViewFor(eff, csrf)
		default:
			if u, _ := inst.Settings["url"].(string); u != "" {
				c.Detail = u
			}
			switch {
			case handMadeInstance(inst):
				// A hand-made instance whose own form is not on this card.
				c.Note = "Its settings (address, options) have no form here; the credentials are here."
			case ret == "":
				// The generic form (integration_form.go): Edit, Remove, and Restart now while
				// the kind's setting waits for a restart.
				c.Generic = s.editForm(ctx, desc, inst, group, csrf)
				if inst.Kind != provider.KindClient {
					c.RemoveText = "Removes " + c.Title + " and its stored credentials; " + removeConsequence(inst.Kind) + " after a restart."
				}
				if inst.Kind == provider.KindList {
					target, err := listsync.FollowTarget(ctx, s.o.Store)
					if err != nil {
						return nil, err
					}
					if target == inst.Name {
						c.RemoveText += " It is the follow target: follow_series then has no target until another account is chosen."
					}
				}
				if sv.CanRestart && slices.Contains(sv.Pending, provider.ConfigSection(inst.Kind)) {
					c.Restart = &restartNotice{CanRestart: true, NewListen: sv.NewListen, CSRF: csrf,
						Embedded: s.o.Config.Client["type"] == embedded.Type}
				}
			}
		}
		if inst.Kind == provider.KindList && s.o.Syncer != nil {
			for _, l := range s.o.Syncer.Writable() {
				c.Targets = append(c.Targets, l.Provider.Name())
			}
			c.Writable = slices.Contains(c.Targets, inst.Name)
			if c.Target, err = listsync.FollowTarget(ctx, s.o.Store); err != nil {
				return nil, err
			}
			c.IsTarget = c.Target == inst.Name
			// The card's badge was derived above: set up and not failing means connected.
			c.Connected = c.Status == connWorking || c.Status == connConfigure
		}
		if inst.Kind == provider.KindClient {
			c.PathMap = adapters.ClientPathMap(eff)
		}
		if n, ok := strings.CutPrefix(ret, "/setup?step="); ok && c.Form == "" && !cd.NoStore {
			c.Fields = typedFields(c.Rows)
			if len(c.Fields) > 0 {
				c.Save = "/setup/" + n + "/card"
			}
		}
		if test != nil && test.Group == group {
			c.Test = test
		}
		if desc.Frozen {
			frozen = append(frozen, c)
		} else {
			byKind[inst.Kind] = append(byKind[inst.Kind], c)
		}
	}
	var out []connSection
	for _, k := range kindTitles {
		if cards := byKind[k.kind]; len(cards) > 0 {
			out = append(out, connSection{ID: k.id, Title: k.title, Cards: cards})
		}
	}
	// The frozen integrations (docs/adr/0006-simple-to-run.md §6) are kept and compiled in but
	// not actively developed: their configured instances keep working, shown in a collapsed
	// section of their own, and the ones not configured yet are listed there as add entries.
	out = append(out, connSection{ID: "more-integrations", Title: moreIntegrationsTitle, Collapsed: true, Cards: frozen,
		Add: s.frozenAddMenu(ctx)})
	if g, ok := groups[secrets.GroupNotify]; ok {
		c := connCard{ID: connAnchor(g.Key), Group: g.Key, Title: g.Title, KindLabel: "Notifications", Rows: g.Rows, NoStore: cd.NoStore,
			CSRF: csrf, Return: ret, CanTest: true, TestLabel: g.TestLabel,
			Notify: notifyEventsFrom(s.effective(ctx))}
		s.cardState(ctx, &c)
		if ret == "" {
			// One form for the card: its credentials and its events, one Save (formNotifyEvents).
			c.Save, c.SaveLabel = connectionsPath+"/notify-events", "Save notification settings"
			if !cd.NoStore {
				c.Fields = typedFields(c.Rows)
			}
		}
		if test != nil && test.Group == g.Key {
			c.Test = test
		}
		out = append(out, connSection{ID: "notifications", Title: "Notifications", Cards: []connCard{c}})
	}
	return out, nil
}

// typedFields are the rows a card's one form takes: the plain credentials and pasted tokens
// this service may store.
func typedFields(rows []credentialRow) []credentialRow {
	var out []credentialRow
	for _, row := range rows {
		if !row.ReadOnly && (row.OAuth == nil || row.OAuth.Pin) {
			out = append(out, row)
		}
	}
	return out
}

// storeCardFields stores the credentials typed into a card's one form (the wizard's
// setupCard, the notifications form on Connections): every typed value is checked before any
// is stored, so a bad one stores nothing. Fields left empty keep their value.
func (s *Server) storeCardFields(r *http.Request, card *connCard) error {
	ctx := r.Context()
	typed := map[string]string{}
	for _, row := range card.Fields {
		v := r.PostFormValue(row.Key)
		if strings.TrimSpace(v) == "" {
			continue
		}
		if row.OAuth == nil {
			if _, err := s.checkSecret(ctx, row.Key, v); err != nil {
				return err
			}
		}
		typed[row.Key] = v
	}
	for _, row := range card.Fields {
		v, ok := typed[row.Key]
		if !ok {
			continue
		}
		var err error
		if row.OAuth != nil {
			err = s.pasteToken(ctx, row.Key, "pin", v)
		} else {
			err = s.setSecret(ctx, row.Key, v)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cardState derives the badge (conn_state.go): a required credential missing is "not set
// up", an expired OAuth token "failing", else the last test of the card's group says it.
func (s *Server) cardState(ctx context.Context, c *connCard) {
	expired := false
	for _, row := range c.Rows {
		if row.Required && !row.Set {
			c.Missing = append(c.Missing, row.Label)
		}
		if row.OAuth != nil && row.OAuth.Expired {
			expired = true
		}
	}
	switch {
	case len(c.Missing) > 0:
		c.Status = connNotSetUp
	case expired:
		c.Status = connFailing
	default:
		c.Status = testedState(s.lastTest(ctx, c.Group))
	}
	c.Tone = stateTone(c.Status)
}

// aniListState puts the state of the token on the badge: AniList is the one list whose
// token is not one of the generic OAuth rows.
func (s *Server) aniListState(ctx context.Context, c *connCard) {
	a := c.AniList
	c.Missing = nil
	switch {
	case a.Source == "":
		c.Status = connNotSetUp
	case a.Expired:
		c.Status = connFailing
	default:
		c.Status = testedState(s.lastTest(ctx, c.Group))
		if a.User != "" {
			c.Detail = a.User
		}
	}
	c.Tone = stateTone(c.Status)
}

// addGroups lists the adapters that can be added, by kind, either the core ones (wantFrozen
// false) or the frozen ones (true). An item is the generic form of its type (integration_form.go),
// or, for a type with a form of its own (handMade), its name and the credentials it asks for.
func (s *Server) addGroups(ctx context.Context, wantFrozen bool) []addGroup {
	insts := s.instances(ctx)
	active := adapters.ConfiguredClient(s.effective(ctx)).Type
	csrf := csrfOf(route.PrincipalFrom(ctx))
	var out []addGroup
	for _, k := range kindTitles {
		g := addGroup{Kind: k.kind, Title: k.addTitle}
		for _, d := range s.reg().Descriptors() {
			if d.Kind != k.kind {
				continue
			}
			if d.Frozen != wantFrozen {
				continue
			}
			n := 0
			for _, inst := range insts {
				if inst.Kind == d.Kind && inst.Type == d.Type {
					n++
				}
			}
			it := addItem{Kind: d.Kind, Type: d.Type, Title: d.DisplayName, Fields: d.Fields}
			for _, c := range d.Credentials {
				it.Creds = append(it.Creds, c.Label)
			}
			switch {
			case d.Kind == provider.KindClient && d.Type == active:
				continue
			case d.Kind == provider.KindClient && d.Type == qbittorrent.Type:
				it.Note = "The default client."
			case d.Kind == provider.KindClient:
				it.Note = "Replaces the current download client."
			case d.Singleton && n > 0:
				continue
			case d.Kind == provider.KindSource && d.Type == animetosho.Type:
				// One instance, switched on in its own form.
			case n > 0:
				it.Title += " (another)"
				if d.Kind == provider.KindList {
					it.Title = d.DisplayName + " (another account)"
				}
			}
			switch {
			case !handMadeType(d.Kind, d.Type):
				it.Form = s.addForm(ctx, d, csrf)
			case d.Kind == provider.KindClient:
				it.Switch = s.switchForm(ctx, d.Type, csrf)
			}
			g.Items = append(g.Items, it)
		}
		if len(g.Items) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// addMenu is the core Add menu: the frozen integrations are listed in their own section.
func (s *Server) addMenu(ctx context.Context) []addGroup {
	return s.addGroups(ctx, false)
}

// frozenAddMenu is the add menu of the frozen integrations, shown in the "More integrations"
// section (docs/adr/0006-simple-to-run.md §6).
func (s *Server) frozenAddMenu(ctx context.Context) []addGroup {
	return s.addGroups(ctx, true)
}

// connectionParts are the cards (connectionCards) and the Add menu that Overview, Lists and
// Release sources share: page keeps the cards (cardPage) and add entries (the frozen ones
// included) of the kinds that page shows (kindPage). A section left without cards is dropped,
// except the collapsed one.
func (s *Server) connectionParts(r *http.Request, test *doctor.GroupReport, page string) ([]connSection, []addGroup, error) {
	secs, err := s.connectionCards(r, test, "")
	if err != nil {
		return nil, nil, err
	}
	other := func(k provider.Kind) bool { return kindPage(k) != page }
	var out []connSection
	for _, sec := range secs {
		sec.Cards = slices.DeleteFunc(sec.Cards, func(c connCard) bool { return cardPage(c.Group, c.Kind) != page })
		sec.Add = slices.DeleteFunc(sec.Add, func(g addGroup) bool { return other(g.Kind) })
		if len(sec.Cards) > 0 || sec.Collapsed {
			out = append(out, sec)
		}
	}
	add := slices.DeleteFunc(s.addMenu(r.Context()), func(g addGroup) bool { return other(g.Kind) })
	for i := range add {
		add[i].Items = slices.DeleteFunc(add[i].Items, handMadeSource)
	}
	add = slices.DeleteFunc(add, func(g addGroup) bool { return len(g.Items) == 0 })
	return out, add, nil
}

// handMadeSource reports whether the add entry is a source type added on its own panel of
// Release sources (sources_card.go, handMade) rather than through the generic form.
func handMadeSource(it addItem) bool {
	return it.Kind == provider.KindSource && handMadeType(it.Kind, it.Type)
}

// cardsData is what Download client and Notifications show: the cards by section and the
// Add menu of the kinds on page (connectionParts).
func (s *Server) cardsData(r *http.Request, test *doctor.GroupReport, page string) (connectionsData, error) {
	st, err := s.settingsData(r)
	if err != nil {
		return connectionsData{}, err
	}
	secs, add, err := s.connectionParts(r, test, page)
	if err != nil {
		return connectionsData{}, err
	}
	return connectionsData{settingsPageData: st, Sections: secs, Add: add, NoStore: s.o.Secrets == nil}, nil
}

// clientData is the Download client page. Come back from a save (at names a card), the card
// shows the test that save ran.
func (s *Server) clientData(r *http.Request, test *doctor.GroupReport) (connectionsData, error) {
	d, err := s.cardsData(r, test, clientPath)
	if err != nil {
		return connectionsData{}, err
	}
	d.ClientNow = s.clientTitle(adapters.ConfiguredClient(s.effective(r.Context())).Type)
	if at := r.URL.Query().Get("at"); at != "" {
		for i := range d.Sections {
			for j := range d.Sections[i].Cards {
				if c := &d.Sections[i].Cards[j]; c.ID == at && c.Test == nil {
					c.Test = s.lastTest(r.Context(), c.Group)
				}
			}
		}
	}
	return d, nil
}

func (s *Server) renderClient(w http.ResponseWriter, r *http.Request, d connectionsData) {
	s.render(w, r, http.StatusOK, "client", "Download client", "client", d)
}

func (s *Server) clientPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.clientData(r, nil)
	if err != nil {
		return err
	}
	s.renderClient(w, r, d)
	return nil
}

// renderNotifications shows the Notifications page: the notification card, with test
// under it when the card's test ran without htmx.
func (s *Server) renderNotifications(w http.ResponseWriter, r *http.Request, test *doctor.GroupReport) error {
	d, err := s.cardsData(r, test, notificationsPath)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "notifications", "Notifications", "notifications", d)
	return nil
}

func (s *Server) notificationsPage(w http.ResponseWriter, r *http.Request) error {
	return s.renderNotifications(w, r, nil)
}

// overviewRow is one service on Overview: its card, and the page that shows the card.
type overviewRow struct {
	connCard
	// Link is the card on its page, PageTitle that page's name.
	Link, PageTitle string
}

type overviewData struct {
	settingsPageData
	Rows    []overviewRow
	NoStore bool
}

// overviewDataFor is Overview: one row per configured service, every card of every page
// (connectionCards) with the badge of its last test, the notifications card once a channel is
// set; test is the result of a test run without htmx, shown in its row.
func (s *Server) overviewDataFor(r *http.Request, test *doctor.GroupReport) (overviewData, error) {
	st, err := s.settingsData(r)
	if err != nil {
		return overviewData{}, err
	}
	secs, err := s.connectionCards(r, test, "")
	if err != nil {
		return overviewData{}, err
	}
	d := overviewData{settingsPageData: st, NoStore: s.o.Secrets == nil}
	for _, sec := range secs {
		for _, c := range sec.Cards {
			// The notifications card is always there; it is a service once a channel is set.
			if c.Group == secrets.GroupNotify && !slices.ContainsFunc(c.Rows, func(r credentialRow) bool { return r.Set }) {
				continue
			}
			page := cardPage(c.Group, c.Kind)
			d.Rows = append(d.Rows, overviewRow{connCard: c, Link: page + "#" + c.ID, PageTitle: settingsTabTitle(page)})
		}
	}
	return d, nil
}

func (s *Server) renderOverview(w http.ResponseWriter, r *http.Request, test *doctor.GroupReport) error {
	d, err := s.overviewDataFor(r, test)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "connections", "Overview", "settings", d)
	return nil
}

func (s *Server) connectionsPage(w http.ResponseWriter, r *http.Request) error {
	return s.renderOverview(w, r, nil)
}

// formConnectionTest runs the test of a card. With htmx the answer is the result block of
// the card; without it the page, with the result under the card.
func (s *Server) formConnectionTest(w http.ResponseWriter, r *http.Request) error {
	group := r.PathValue("group")
	rep, err := s.testCredentials(r.Context(), group)
	if err != nil {
		return err
	}
	tb := &doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results}
	if r.Header.Get("HX-Request") != "" {
		s.renderBlock(w, r, http.StatusOK, "connections", "conntest_fragment", "Connections", "settings",
			connTestView{ID: connAnchor(group), Test: tb})
		return nil
	}
	if group == secrets.GroupNotify {
		return s.renderNotifications(w, r, tb)
	}
	return s.renderKindPage(w, r, groupKind(group), tb)
}

// notifyEvent is one notify.on_* setting: the events a notification is sent for.
type notifyEvent struct {
	Key, Label string
	On         bool
}

func notifyEventsFrom(c *config.Config) []notifyEvent {
	n := c.Notify
	return []notifyEvent{
		{"on_added", "A release was added to the client", n.OnAdded},
		{"on_completed", "A download completed", n.OnCompleted},
		{"on_stalled", "A download stalled", n.OnStalled},
		{"on_failed", "A download failed", n.OnFailed},
		{"on_attention", "Something needs attention", n.OnAttention},
		{"on_group_wait", "A locked group is late with an episode others have", n.OnGroupWait},
		{"on_problem", "Something stopped working, or works again", n.OnProblem},
		{"on_unidentified", "A release could not be identified", n.OnUnidentified},
		{"on_token_expiry", "A sign-in is about to expire", n.OnTokenExpiry},
		{"on_approval", "A pick waits for approval", n.OnApproval},
		{"on_disk_space", "Free disk space ran low or recovered", n.OnDiskSpace},
	}
}

// formNotifyEvents saves the events of the notifications card (one Save). The channels'
// addresses and tokens are secrets and have their own rows on the card.
func (s *Server) formNotifyEvents(w http.ResponseWriter, r *http.Request) error {
	// The credentials of the form first, with the wizard's one Save (storeCardFields): a bad
	// value stores nothing, the events included.
	secs, err := s.connectionCards(r, nil, "")
	if err != nil {
		return err
	}
	for _, sec := range secs {
		for i, c := range sec.Cards {
			if c.Group == secrets.GroupNotify {
				if err := s.storeCardFields(r, &sec.Cards[i]); err != nil {
					return formErr(w, r, connLink(secrets.GroupNotify), err)
				}
			}
		}
	}
	vals := map[string]string{}
	for _, e := range notifyEventsFrom(s.o.Config) {
		vals["notify."+e.Key] = boolText(r.PostFormValue(e.Key) != "")
	}
	if _, err := settings.SetMany(r.Context(), s.o.Store, s.o.Config, vals); err != nil {
		redirectAt(w, r, connLink(secrets.GroupNotify), "", "Not saved: "+strings.ReplaceAll(err.Error(), "\n", "; "))
		return nil
	}
	redirectAt(w, r, connLink(secrets.GroupNotify), "Notification settings saved.", "")
	return nil
}
