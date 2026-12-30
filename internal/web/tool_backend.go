// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/mcp"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The MCP server lives in internal/web/mcp. Its tools reach the views and operations that the
// UI and the API use through mcp.Backend, which toolBackend implements over the Server, with
// the errors mapped as the API maps them.

// mcpHandler returns the handler of /mcp.
func (s *Server) mcpHandler() http.Handler {
	return mcp.Handler(mcp.Deps{
		Version: s.o.Version,
		Enabled: s.o.Config.API.MCP,
		Store:   s.o.Store,
		Log:     s.log,
		Now:     func() time.Time { return s.now() },
		Limiter: &s.limiter,
		Audit: func(actor, action, target string, args json.RawMessage, result, detail string) {
			s.writeAudit(nil, "mcp", actor, action, target, args, result, detail)
		},
		HashToken: HashToken,
		Config:    s.effective,
		Next:      s.o.Next,
		Wanted:    s.calculator,
		Backend:   toolBackend{s},
	})
}

// toolBackend is the mcp.Backend of a Server.
type toolBackend struct{ s *Server }

var _ mcp.Backend = toolBackend{}

// request is a request for the Server methods that take one.
func request(ctx context.Context) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	return r
}

// --- read ---

func (b toolBackend) Setup(ctx context.Context) (setup.Status, error) { return b.s.setupStatus(ctx) }

func (b toolBackend) Running() bool { return b.s.o.Runner != nil && b.s.o.Runner.Busy() }

func (b toolBackend) Doctor(ctx context.Context) *doctor.Report { return b.s.doctorReport(ctx) }

func (b toolBackend) FollowState(ctx context.Context) (bool, string, error) {
	fv, err := b.s.followState(ctx)
	if err != nil || !fv.Can {
		return fv.Can, fv.Reason, err
	}
	// The account resolves, but a follow only writes when its login is in place: an account
	// without a token, or with an expired or failing one, cannot follow.
	secs, err := b.s.connectionCards(request(ctx), nil, "")
	if err != nil {
		return false, "", err
	}
	for _, sec := range secs {
		for _, c := range sec.Cards {
			if c.Kind == provider.KindList && c.Instance == fv.Account && !c.Connected {
				return false, fmt.Sprintf("The list account %s is not connected, or its login expired or fails. Connect it under Settings, Lists.", fv.Account), nil
			}
		}
	}
	return true, "", nil
}

func (b toolBackend) Approvals(ctx context.Context, status string) ([]mcp.Approval, error) {
	statuses, err := api.ParseApprovalStatuses(status)
	if err != nil {
		return nil, err
	}
	views, err := b.s.listedApprovals(request(ctx), statuses...)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.Approval, 0, len(views))
	for _, v := range views {
		out = append(out, mcp.Approval{ID: v.ID, SeriesID: v.SeriesID, SeriesTitle: v.SeriesTitle, Release: v.Release,
			Group: v.Group, Size: v.Size, Episodes: v.Episodes, ReleaseEpisodes: v.ReleaseEpisodes, Reasons: v.Reasons, Status: v.Status,
			CreatedAt: v.CreatedAt, ExpiresAt: v.ExpiresAt})
	}
	return out, nil
}

func (b toolBackend) Attention(ctx context.Context) ([]mcp.Attention, error) {
	var out []mcp.Attention
	all, res, err := b.s.seriesList(ctx)
	if err != nil {
		return nil, err
	}
	if rows := needsAttention(all, res); len(rows) > 0 {
		out = append(out, mcp.Attention{Kind: "series", Count: len(rows),
			Example: api.DisplayTitle(rows[0].Series) + ": " + strings.Join(rows[0].Reasons, "; ")})
	}
	if rows, err := b.s.unmappedFolders(ctx, all); err != nil {
		return nil, err
	} else if len(rows) > 0 {
		out = append(out, mcp.Attention{Kind: "unmapped_folders", Count: len(rows), Example: rows[0].Path})
	}
	if cs, err := b.s.conflictViews(ctx, store.ConflictOpen); err != nil {
		return nil, err
	} else if cs = holdingConflicts(cs); len(cs) > 0 {
		out = append(out, mcp.Attention{Kind: "id_conflicts", Count: len(cs), Example: cs[0].Detail})
	}
	return out, nil
}

func (b toolBackend) SearchCatalog(ctx context.Context, q string) ([]follow.CatalogResult, error) {
	return b.s.restAPI().CatalogSearch(ctx, q)
}

func (b toolBackend) Series(ctx context.Context, id int64) (*mcp.Series, error) {
	d, err := b.s.seriesDetail(request(ctx), id)
	if err != nil {
		return nil, err
	}
	out := &mcp.Series{ID: d.ID, Title: api.DisplayTitle(d.SeriesView), TitleEnglish: d.TitleEnglish, Format: d.Format,
		AiringStatus: d.AiringStatus, Episodes: d.Episodes, NextAiringEp: d.NextAiringEp, NextAiringAt: d.NextAiringAt,
		Monitored: d.Monitored, Download: gates.SeriesChoiceOf(d.GateOverrides), Attention: d.Attention}
	counts := map[string]int{}
	for _, e := range d.Grid {
		out.Grid = append(out.Grid, mcp.Cell{Episode: e.Episode, State: e.State, Why: e.Why, Reason: e.Reason, Gate: e.Gate})
		counts[e.State]++
	}
	for _, h := range d.Held {
		out.Held = append(out.Held, wanted.Held{Gate: string(h.Gate), Reason: h.Reason, Ranges: h.Ranges})
	}
	for _, l := range d.Lists {
		out.Lists = append(out.Lists, mcp.ListEntry{Account: l.Instance, Status: l.Status, Progress: l.Progress})
	}
	if h, ok := d.Cause.Held(); ok {
		out.Held = append(out.Held, h)
	}
	out.Next, out.LockedOut, out.InTheWay = d.Next, d.LockedOut, d.Cause.InTheWay()
	if d.Cause != nil { // the sentence without the locked group's or the file's name, which are in LockedOut and InTheWay
		out.Next = strings.Replace(d.Next, d.Cause.Text, d.Cause.AgentText(), 1)
	}
	out.MoreFrom, out.ExpectedRanges = d.MoreFrom, d.ExpectedRanges
	return out, nil
}

func (b toolBackend) Wanted(ctx context.Context, seriesID int64) ([]wanted.Item, error) {
	return b.s.restAPI().WantedList(ctx, seriesID)
}

func (b toolBackend) SeriesTitles(ctx context.Context) (map[int64]string, error) {
	return api.SeriesTitles(ctx, b.s.o.Store)
}

func (b toolBackend) Progress(ctx context.Context) map[string]int {
	out := map[string]int{}
	for hash, a := range b.s.progressOf(ctx) {
		if a.HasProgress {
			out[hash] = a.Percent
		}
	}
	return out
}

func (b toolBackend) Calendar(ctx context.Context, from, to string) ([]ledger.CalendarItem, error) {
	return b.s.restAPI().CalendarList(ctx, from, to)
}

func (b toolBackend) Explain(ctx context.Context, seriesID int64, episode int, infohash string, limit int, cursor string) (*ledger.Explanation, error) {
	return b.s.restAPI().Explain(ctx, seriesID, episode, infohash, limit, cursor)
}

func (b toolBackend) GlobalGates(ctx context.Context) (gates.Config, error) {
	cfg, _, err := b.s.globalGates(ctx)
	return cfg, err
}

func (b toolBackend) Quality(ctx context.Context) (rules.Ranking, rules.Preset, error) {
	_, rk, cur, err := b.s.qualityState(ctx, b.s.o.Store)
	return rk, cur, err
}

func (b toolBackend) Connections(ctx context.Context) ([]mcp.ConnectionCard, error) {
	secs, err := b.s.connectionCards(request(ctx), nil, "")
	if err != nil {
		return nil, err
	}
	var out []mcp.ConnectionCard
	for _, sec := range secs {
		for _, c := range sec.Cards {
			out = append(out, mcp.ConnectionCard{Group: c.Group, Title: c.Title, Kind: c.Kind, KindLabel: c.KindLabel,
				Status: c.Status, Missing: c.Missing, Writable: c.Writable})
		}
	}
	return out, nil
}

// --- act ---

func (b toolBackend) Follow(ctx context.Context, in follow.Request) (*follow.Followed, error) {
	f, err := b.s.follows().Follow(ctx, in)
	if err != nil {
		return nil, api.FollowErr(err)
	}
	return f, nil
}

func (b toolBackend) Unfollow(ctx context.Context, id int64, in follow.UnfollowRequest) (*follow.Unfollowed, error) {
	u, err := b.s.follows().Unfollow(ctx, id, in)
	if err != nil {
		return nil, api.FollowErr(err)
	}
	return u, nil
}

func (b toolBackend) CompleteSeries(ctx context.Context, id int64, score float64, actor string) error {
	d := watchdone.Deps{Store: b.s.o.Store, Lists: b.s.o.Syncer, DryRun: b.s.dryRun(ctx), Actor: actor, Via: "mcp", Now: b.s.now}
	return api.DomainErr(watchdone.Complete(ctx, d, id, score))
}

func (b toolBackend) EditListEntry(ctx context.Context, id int64, e watchdone.Edit, actor string) error {
	d := watchdone.Deps{Store: b.s.o.Store, Lists: b.s.o.Syncer, DryRun: b.s.dryRun(ctx), Actor: actor, Via: "mcp", Now: b.s.now}
	return api.DomainErr(watchdone.Save(ctx, d, id, e))
}

func (b toolBackend) SetSeriesChoice(ctx context.Context, id int64, choice string) error {
	return b.s.setSeriesChoice(ctx, id, choice)
}

func (b toolBackend) SearchReleases(ctx context.Context, id int64, query string) (*mcp.ReleaseSearch, error) {
	if b.s.o.Manual == nil {
		return nil, api.ErrNoManual
	}
	if _, err := b.s.o.Store.GetSeries(ctx, id); err != nil {
		return nil, err
	}
	res, err := b.s.o.Manual.Search(ctx, id, query)
	if err != nil {
		return nil, api.ManualErr(err)
	}
	body := api.NewSearchBody(res, b.s.effective(ctx).EffectiveMode())
	out := &mcp.ReleaseSearch{SeriesID: res.SeriesID, SeriesTitle: res.SeriesTitle, Errors: body.Errors}
	for _, h := range body.Results {
		out.Hits = append(out.Hits, mcp.Hit{InfoHash: h.InfoHash, Title: h.Title, Group: h.Group, Resolution: h.Resolution,
			Size: h.Size, Seeders: h.Seeders, Episodes: h.Episodes, Verdict: h.Verdict, Reasons: h.Reasons,
			Grabbable: h.Grabbable, Have: h.Have})
	}
	return out, nil
}

func (b toolBackend) Plan(ctx context.Context, owner, queueBy string, id int64, in mcp.PlanInput) (*manual.PlanBody, error) {
	return b.s.planDownload(ctx, owner, queueBy, id, api.PlanInput(in))
}

func (b toolBackend) Grab(ctx context.Context, owner, queueBy string, in mcp.GrabInput) (*manual.GrabBody, error) {
	return b.s.grabPreview(ctx, owner, queueBy, api.GrabInput(in))
}

func (b toolBackend) Decide(ctx context.Context, id int64, approve bool, actor string, mode approval.RejectMode) (*approval.Outcome, error) {
	svc := b.s.approvals()
	if _, err := svc.Expire(ctx); err != nil {
		return nil, err
	}
	o, err := svc.Decide(ctx, id, approve, actor, mode)
	if err != nil {
		return nil, api.ApprovalError(err)
	}
	return o, nil
}

func (b toolBackend) DecideAll(ctx context.Context, approve bool, actor string, mode approval.RejectMode) (*approval.Batch, error) {
	batch, err := b.s.approvals().DecideAll(ctx, approve, actor, mode)
	if err != nil {
		return nil, err
	}
	for i := range batch.Failed {
		batch.Failed[i].Err = api.ApprovalError(batch.Failed[i].Err)
	}
	return batch, nil
}

func (b toolBackend) Ignore(ctx context.Context, how string, id int64, sel mcp.Selector) (mcp.Ignored, error) {
	eff, err := b.s.ignoreOne(ctx, how, id, api.Selector{Episodes: sel.Episodes, Range: sel.Range, Reason: sel.Reason, Replace: sel.Replace})
	if err != nil {
		return mcp.Ignored{}, err
	}
	return mcp.Ignored{SeriesID: eff.SeriesID, Title: eff.Title, Count: eff.Count, Ranges: eff.Ranges,
		Replaced: library.FormatRanges(eff.Replaced), Notes: eff.Notes, Problems: eff.Problems}, nil
}

func (b toolBackend) Fix(ctx context.Context, id int64, in mcp.Fix) (string, error) {
	return b.s.applyFix(ctx, id, fixInput(in))
}

func (b toolBackend) Unmapped(ctx context.Context) ([]mcp.UnmappedFolder, error) {
	all, _, err := b.s.seriesList(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := b.s.unmappedFolders(ctx, all)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.UnmappedFolder, 0, len(rows))
	for _, r := range rows {
		out = append(out, mcp.UnmappedFolder{Path: r.Path, Confidence: r.Confidence, Notes: r.Notes,
			Suggestion: r.Suggestion, Candidates: r.Candidates})
	}
	return out, nil
}

func (b toolBackend) Unidentified(ctx context.Context) ([]mcp.UnidentifiedName, error) {
	return b.s.unidentifiedReleases(ctx)
}

func (b toolBackend) ApplyLayout(ctx context.Context, moves []layout.Move) (int, []layout.Move, error) {
	return layout.Apply(ctx, b.s.o.Store, b.s.o.Client, b.s.effective(ctx).LibraryRoot, moves, b.s.now())
}

func (b toolBackend) AddLibrary(ctx context.Context, anilistID int64) (*follow.AddedLibrary, error) {
	a, err := b.s.follows().AddLibrary(ctx, anilistID)
	if err != nil {
		return nil, api.FollowErr(err)
	}
	return a, nil
}

func (b toolBackend) RemoveDownload(ctx context.Context, id int64) (*int64, error) {
	d, err := b.s.restAPI().RemoveUnfinished(ctx, id)
	return d.SeriesID, err
}

func (b toolBackend) RunScan(ctx context.Context, dryRun bool) (bool, bool, error) {
	return b.startRun(ctx, orchestrator.KindScan, dryRun)
}

func (b toolBackend) RunCheck(ctx context.Context, dryRun bool) (bool, bool, error) {
	return b.startRun(ctx, orchestrator.KindRun, dryRun)
}

func (b toolBackend) startRun(ctx context.Context, kind orchestrator.Kind, dryRun bool) (bool, bool, error) {
	if b.s.o.Runner == nil {
		return false, false, api.ErrNoRunner
	}
	if b.s.o.Runner.Busy() {
		return false, false, nil
	}
	dry, err := b.s.startBackground(ctx, kind, dryRun)
	if err != nil {
		return false, false, err
	}
	return true, dry, nil
}

// --- admin ---

func (b toolBackend) ChangeDownloadPreset(ctx context.Context, preset string, perDay *int) (settings.DownloadPresetResult, error) {
	return b.s.restAPI().ChangeDownloadPreset(ctx, preset, perDay)
}

func (b toolBackend) ApplyQualityPreset(ctx context.Context, p rules.Preset, confirm bool) (bool, error) {
	return b.s.applyQualityPreset(ctx, p, confirm)
}

func (b toolBackend) ApplyLanguage(ctx context.Context, l rules.Language, hardsub rules.Policy) error {
	return b.s.applyLanguage(ctx, l, hardsub)
}

func (b toolBackend) ChangeMode(ctx context.Context, mode string, confirm bool) (settings.ModeResult, error) {
	return b.s.restAPI().ChangeMode(ctx, mode, confirm)
}

func (b toolBackend) CredentialStatuses(ctx context.Context) ([]secrets.CredentialStatus, error) {
	return b.s.statuses(ctx)
}

func (b toolBackend) CredentialStatus(ctx context.Context, key string) (secrets.CredentialStatus, error) {
	return b.s.statusOf(ctx, key)
}

func (b toolBackend) SetSecret(ctx context.Context, key, value string) error {
	return b.s.setSecret(ctx, key, value)
}

func (b toolBackend) ClearSecret(ctx context.Context, key string) error {
	return b.s.clearSecret(ctx, key)
}

func (b toolBackend) TestCredentials(ctx context.Context, group string) (*doctor.Report, error) {
	return b.s.testCredentials(ctx, group)
}

func (b toolBackend) Connection(ctx context.Context) mcp.Connection {
	c := b.s.connection(ctx)
	return mcp.Connection{QBitURL: c.QBitURL, QBitUsername: c.QBitUsername, AniListClientID: c.AniListClientID}
}

func (b toolBackend) SaveConnection(ctx context.Context, url, user, clientID *string) error {
	return b.s.saveConnection(ctx, url, user, clientID)
}

func (b toolBackend) Groups() []mcp.Group {
	out := make([]mcp.Group, 0, len(groupTitles))
	for _, g := range groupTitles {
		out = append(out, mcp.Group{Key: g.key, Title: g.title})
	}
	return out
}

func (b toolBackend) Testable(ctx context.Context, group string) bool {
	inst, ok := b.s.groupInstanceIn(b.s.instances(ctx), group)
	return ok && b.s.reg().Checkable(inst, b.s.deps(ctx))
}

func (b toolBackend) Instances(ctx context.Context) []provider.Instance { return b.s.instances(ctx) }

func (b toolBackend) GroupInstance(ctx context.Context, group string) (provider.Instance, bool) {
	return b.s.groupInstance(ctx, group)
}

// AddMenu is the Add menu of every page, the frozen integrations included.
func (b toolBackend) AddMenu(ctx context.Context) []mcp.AddItem {
	var out []mcp.AddItem
	for _, g := range append(b.s.addGroups(ctx, false), b.s.addGroups(ctx, true)...) {
		for _, it := range g.Items {
			page := kindPage(it.Kind)
			out = append(out, mcp.AddItem{Kind: it.Kind, Type: it.Type, Title: it.Title, Note: it.Note, Form: it.Form != nil,
				Fields: it.Fields, Page: page, PageTitle: settingsTabTitle(page)})
		}
	}
	return out
}

func (b toolBackend) IntegrationFields(inst provider.Instance) ([]provider.Field, bool) {
	d, ok := b.s.reg().Describe(inst)
	return d.Fields, ok && genericKind(inst.Kind) && !handMadeInstance(inst)
}

// SaveIntegration is the generic form's save (saveIntegration) without its test, which
// test_connection runs. An edit keeps the stored value of each field vals leaves out, as the
// form, which sends every field, does. A refused value answers 400 with the errors by field.
func (b toolBackend) SaveIntegration(ctx context.Context, kind provider.Kind, typ, group string, vals map[string][]string) (string, error) {
	in := integrationSave{Kind: kind, Type: typ, Vals: vals}
	if group != "" {
		inst, d, err := b.s.genericInstance(ctx, group)
		if err != nil {
			return "", err
		}
		in.Kind, in.Type, in.Orig = inst.Kind, inst.Type, inst.Name
		in.Vals = maps.Clone(vals)
		for _, f := range b.s.editForm(ctx, d, inst, group, "").Fields {
			if f.Kind != provider.FieldPathMap {
				if _, given := vals[f.Key]; !given {
					in.Vals[f.Key] = []string{f.Value}
				}
				continue
			}
			if _, given := vals[f.Key+"_local"]; given {
				continue
			}
			for _, m := range f.Rows {
				in.Vals[f.Key+"_local"] = append(in.Vals[f.Key+"_local"], m.Local)
				in.Vals[f.Key+"_remote"] = append(in.Vals[f.Key+"_remote"], m.Remote)
			}
		}
	}
	inst, errs, err := b.s.saveIntegration(ctx, in)
	if busy := (*clientBusy)(nil); errors.As(err, &busy) {
		return "", route.Conflict("%s", busy.Error())
	}
	if err != nil {
		return "", err
	}
	if errs != nil {
		var msgs []string
		for _, k := range slices.Sorted(maps.Keys(errs)) {
			if k != "" && k != storedKey {
				msgs = append(msgs, k+": "+errs[k])
			}
		}
		if len(msgs) == 0 {
			msgs = append(msgs, errs[""])
		}
		return "", badRequest("%s", strings.Join(msgs, "; "))
	}
	return provider.ConfigSection(inst.Kind) + "." + inst.Name, nil
}

func (b toolBackend) SetFollowTarget(ctx context.Context, account string) (string, error) {
	if b.s.o.Syncer == nil {
		return "", api.ErrNoLists
	}
	if err := b.s.o.Syncer.SetFollowTarget(ctx, b.s.o.Store, account); err != nil {
		return "", api.RefusalErr(err)
	}
	return listsync.FollowTarget(ctx, b.s.o.Store)
}
