// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The act tools of ADR 0005 §8.2. Each calls the function its API route calls, so the
// rails (mode, confirm, self-approval) are the same, writes an audit entry and answers with
// a typed output and a sentence. Previews and approvals are bound to the token's actor.

func boolPtr(b bool) *bool { return &b }

// mcpActor is the actor of the token behind a call ("token:<name>").
func mcpActor(req *mcp.CallToolRequest) string {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		return req.Extra.TokenInfo.UserID
	}
	return ""
}

// mcpErrText turns an error of a tool (or a resource, named by its URI) into the sentence the
// agent reads. Mistakes the agent can correct and states the owner can fix (route.HTTPError:
// validation, "not configured") carry their message; anything else is logged with the tool's
// name and stays hidden. Every tool and resource answers its errors through it.
func (s *server) mcpErrText(tool string, err error) string {
	var he *route.HTTPError
	switch {
	case errors.As(err, &he):
		return he.Msg
	case errors.Is(err, store.ErrNotFound):
		return "not found"
	}
	s.Log.Error("mcp: tool failed", "tool", tool, "err", err)
	return "internal error (see the service log)"
}

// actFn is the body of an act tool: the output, a sentence saying what happened, an error.
type actFn[In, Out any] func(ctx context.Context, actor string, in In) (Out, string, error)

// mcpAct wraps an act tool: it audits the call (via mcp, the allowlisted arguments only) and
// shapes the result. A call without a token actor fails closed: the body does not run, whatever transport or middleware the server is wired with.
func mcpAct[In, Out any](s *server, name string, allow []string, target func(In) string, fn actFn[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		actor := mcpActor(req)
		var args map[string]any
		if b, merr := json.Marshal(in); merr == nil {
			_ = json.Unmarshal(b, &args)
		}
		tgt := ""
		if target != nil {
			tgt = target(in)
		}
		if !strings.HasPrefix(actor, "token:") || actor == "token:" {
			const msg = "no token"
			s.Audit(actor, "tool."+name, tgt, audit.Args(allow, args), "error", msg)
			var zero Out
			return nil, zero, errors.New(msg)
		}
		out, text, err := fn(ctx, actor, in)
		if err != nil {
			msg := s.mcpErrText(name, err)
			s.Audit(actor, "tool."+name, tgt, audit.Args(allow, args), "error", msg)
			var zero Out
			return nil, zero, errors.New(msg)
		}
		s.Audit(actor, "tool."+name, tgt, audit.Args(allow, args), "ok", firstLine(text))
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, out, nil
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func seriesTarget(id int64) string { return fmt.Sprintf("series:%d", id) }

// actTool builds a catalogue entry from a typed handler.
func actTool[In, Out any](name, title, description string, class route.RateClass, ann mcp.ToolAnnotations,
	allow []string, target func(In) string, fn func(s *server) actFn[In, Out]) mcpTool {
	ann.Title = title
	return mcpTool{name: name, description: description, scope: store.ScopeAct, class: class, annotations: &ann,
		register: func(s *server, srv *mcp.Server, t *mcp.Tool) {
			mcp.AddTool(srv, t, mcpAct(s, name, allow, target, fn(s)))
		}}
}

// mcpSeries is how every tool names a series.
type mcpSeries struct {
	SeriesID int64  `json:"series_id"`
	Title    string `json:"title"`
}

func (s *server) seriesRef(ctx context.Context, id int64) mcpSeries {
	ref := mcpSeries{SeriesID: id}
	if sr, err := s.Store.GetSeries(ctx, id); err == nil {
		ref.Title = sr.Title()
	}
	return ref
}

func (s *server) wantedOf(ctx context.Context, id int64) (int, string) {
	if wr, err := s.Wanted(ctx).Series(ctx, id); err == nil {
		return len(wr.Wanted), wr.WantedRanges()
	}
	return 0, ""
}

// --- follow, unfollow, download choice ---

type mcpFollowIn struct {
	AnilistID int64  `json:"anilist_id,omitempty" jsonschema:"the AniList ID of the show, from search_catalog"`
	SeriesID  int64  `json:"series_id,omitempty" jsonschema:"a series in the library, instead of anilist_id"`
	Status    string `json:"status,omitempty" jsonschema:"list status: CURRENT (default) or PLANNING"`
	Download  string `json:"download,omitempty" jsonschema:"what to download for this series: follow (like all series), all_missing, new_only or nothing"`
	Account   string `json:"account,omitempty" jsonschema:"the list account to write to when several can"`
	CheckNow  bool   `json:"check_now,omitempty" jsonschema:"start a check right away"`
}

type mcpFollowOut struct {
	Series      mcpSeries `json:"series"`
	Account     string    `json:"account"`
	ListStatus  string    `json:"list_status"`
	Created     bool      `json:"created"`
	WantedCount int       `json:"wanted_count"`
	Wanted      string    `json:"wanted"`
	NextCheck   string    `json:"next_check,omitempty"`
	Check       string    `json:"check,omitempty"`
}

func (s *server) mcpFollow() actFn[mcpFollowIn, mcpFollowOut] {
	return func(ctx context.Context, _ string, in mcpFollowIn) (mcpFollowOut, string, error) {
		fi := follow.Request{AnilistID: in.AnilistID, Status: in.Status, Account: in.Account, Download: in.Download, CheckNow: in.CheckNow}
		if in.AnilistID == 0 && in.SeriesID != 0 {
			ids, err := s.Store.ExternalIDsOf(ctx, in.SeriesID)
			if err != nil {
				return mcpFollowOut{}, "", err
			}
			for _, e := range ids {
				if e.Namespace == "anilist" {
					fi.ExternalID = provider.ExternalID{Namespace: provider.Namespace(e.Namespace), ID: e.ID}
				}
			}
			if fi.ExternalID.ID == "" {
				return mcpFollowOut{}, "", route.BadRequest("series %d has no AniList ID; follow it with anilist_id from search_catalog", in.SeriesID)
			}
		}
		b, err := s.Backend.Follow(ctx, fi)
		if err != nil {
			return mcpFollowOut{}, "", err
		}
		out := mcpFollowOut{Series: mcpSeries{SeriesID: b.SeriesID, Title: b.SeriesTitle}, Account: b.Account,
			ListStatus: string(b.Status), Created: b.Added, WantedCount: b.WantedCount, Wanted: b.Wanted, Check: b.Check}
		if t, ok := b.Next[orchestrator.KindRun]; ok && !t.IsZero() {
			out.NextCheck = t.Format("2006-01-02T15:04:05Z07:00")
		}
		verb := "Now following"
		if !b.Added {
			verb = "Already following"
		}
		text := fmt.Sprintf("%s “%s” on %s (%s).", verb, b.SeriesTitle, b.Account, b.Status)
		if b.WantedCount > 0 {
			text += fmt.Sprintf(" Episodes %s are wanted; the next check %s.", b.Wanted, s.nextCheckPhrase(ctx))
		} else {
			text += " No episodes are wanted right now."
		}
		if b.Check != "" {
			text += " " + b.Check + "."
		}
		return out, text, nil
	}
}

// nextCheckPhrase says what the next check does in the current mode.
func (s *server) nextCheckPhrase(ctx context.Context) string {
	switch cfg := s.Config(ctx); {
	case cfg.DryRun():
		return "only reports what it would add (dry run)"
	case cfg.EffectiveMode() == "approve":
		return "queues releases for approval"
	}
	return "adds releases to the download client"
}

type mcpCompleteIn struct {
	SeriesID int64   `json:"series_id"`
	Score    float64 `json:"score" jsonschema:"the score in the account's AniList score format; 0 = no score"`
}

type mcpCompleteOut struct {
	Series mcpSeries `json:"series"`
	Score  float64   `json:"score"`
}

func (s *server) mcpComplete() actFn[mcpCompleteIn, mcpCompleteOut] {
	return func(ctx context.Context, actor string, in mcpCompleteIn) (mcpCompleteOut, string, error) {
		if err := s.Backend.CompleteSeries(ctx, in.SeriesID, in.Score, actor); err != nil {
			return mcpCompleteOut{}, "", err
		}
		ref := s.seriesRef(ctx, in.SeriesID)
		text := fmt.Sprintf("Marked “%s” completed on AniList.", ref.Title)
		if in.Score != 0 {
			text = fmt.Sprintf("Marked “%s” completed on AniList with score %v.", ref.Title, in.Score)
		}
		return mcpCompleteOut{Series: ref, Score: in.Score}, text, nil
	}
}

type mcpListEntryIn struct {
	SeriesID int64    `json:"series_id"`
	Status   string   `json:"status" jsonschema:"CURRENT, PLANNING, COMPLETED, DROPPED, PAUSED or REPEATING"`
	Progress *int     `json:"progress,omitempty" jsonschema:"episodes watched; omit to keep it (COMPLETED: the episode count)"`
	Score    *float64 `json:"score,omitempty" jsonschema:"the score in the account's AniList score format; omit or 0 to keep it"`
}

type mcpListEntryOut struct {
	Series   mcpSeries `json:"series"`
	Status   string    `json:"status"`
	Progress int       `json:"progress"`
}

func (s *server) mcpListEntry() actFn[mcpListEntryIn, mcpListEntryOut] {
	return func(ctx context.Context, actor string, in mcpListEntryIn) (mcpListEntryOut, string, error) {
		e := watchdone.Edit{Status: animelist.Status(in.Status), Progress: in.Progress, Score: in.Score}
		if err := s.Backend.EditListEntry(ctx, in.SeriesID, e, actor); err != nil {
			return mcpListEntryOut{}, "", err
		}
		out := mcpListEntryOut{Series: mcpSeries{SeriesID: in.SeriesID}, Status: in.Status}
		if sr, err := s.Store.GetSeries(ctx, in.SeriesID); err == nil {
			out.Series.Title, out.Progress = sr.Title(), sr.Progress
		}
		return out, fmt.Sprintf("Set “%s” to %s, progress %d on AniList.", out.Series.Title, out.Status, out.Progress), nil
	}
}

type mcpUnfollowIn struct {
	SeriesID int64  `json:"series_id"`
	How      string `json:"how,omitempty" jsonschema:"pause (default), drop or remove; remove needs confirm"`
	Account  string `json:"account,omitempty"`
	Confirm  bool   `json:"confirm,omitempty" jsonschema:"required for how=remove"`
}

type mcpUnfollowOut struct {
	Series        mcpSeries `json:"series"`
	Account       string    `json:"account"`
	How           string    `json:"how"`
	StillWantedBy []string  `json:"still_wanted_by"`
	Monitored     bool      `json:"monitored"`
}

func (s *server) mcpUnfollow() actFn[mcpUnfollowIn, mcpUnfollowOut] {
	return func(ctx context.Context, _ string, in mcpUnfollowIn) (mcpUnfollowOut, string, error) {
		b, err := s.Backend.Unfollow(ctx, in.SeriesID, follow.UnfollowRequest{How: in.How, Account: in.Account, Confirm: in.Confirm})
		if err != nil {
			return mcpUnfollowOut{}, "", err
		}
		how := in.How
		if how == "" {
			how = "pause"
		}
		out := mcpUnfollowOut{Series: mcpSeries{SeriesID: b.SeriesID, Title: b.SeriesTitle}, Account: b.Account, How: how,
			StillWantedBy: slices.Clone(b.WantedBy), Monitored: b.Monitored}
		if out.StillWantedBy == nil {
			out.StillWantedBy = []string{}
		}
		text := fmt.Sprintf("Unfollowed “%s” on %s (%s).", b.SeriesTitle, b.Account, how)
		if len(b.WantedBy) > 0 {
			text += " Still on the list of " + strings.Join(b.WantedBy, ", ") + ": still downloaded."
		} else if !b.Monitored {
			text += " It is no longer monitored."
		}
		return out, text, nil
	}
}

type mcpSetDownloadIn struct {
	SeriesID int64  `json:"series_id"`
	Choice   string `json:"choice" jsonschema:"follow (like all series), all_missing, new_only or nothing"`
}

type mcpSetDownloadOut struct {
	Series      mcpSeries `json:"series"`
	Choice      string    `json:"choice"`
	WantedCount int       `json:"wanted_count"`
	Wanted      string    `json:"wanted"`
}

func (s *server) mcpSetDownload() actFn[mcpSetDownloadIn, mcpSetDownloadOut] {
	return func(ctx context.Context, _ string, in mcpSetDownloadIn) (mcpSetDownloadOut, string, error) {
		if _, err := s.Store.GetSeries(ctx, in.SeriesID); err != nil {
			return mcpSetDownloadOut{}, "", err
		}
		if err := s.Backend.SetSeriesChoice(ctx, in.SeriesID, in.Choice); err != nil {
			return mcpSetDownloadOut{}, "", err
		}
		n, ranges := s.wantedOf(ctx, in.SeriesID)
		out := mcpSetDownloadOut{Series: s.seriesRef(ctx, in.SeriesID), Choice: in.Choice, WantedCount: n, Wanted: ranges}
		text := fmt.Sprintf("“%s” now downloads: %s.", out.Series.Title, in.Choice)
		if n > 0 {
			text += fmt.Sprintf(" Wanted episodes: %s.", ranges)
		} else {
			text += " No episodes are wanted right now."
		}
		return out, text, nil
	}
}

// --- releases, plan, grab ---

type mcpSearchIn struct {
	SeriesID int64  `json:"series_id"`
	Query    string `json:"query,omitempty" jsonschema:"an extra search text to try first"`
}

type mcpRelease struct {
	InfoHash   string   `json:"infohash"`
	Title      string   `json:"title"`
	Group      string   `json:"group,omitempty"`
	Resolution int      `json:"resolution,omitempty"`
	Size       int64    `json:"size"`
	Seeders    int      `json:"seeders"`
	Episodes   string   `json:"episodes"`
	Verdict    string   `json:"verdict"`
	Reasons    []string `json:"reasons"`
	Grabbable  bool     `json:"grabbable"`
	Have       string   `json:"have,omitempty"`
}

type mcpSearchOut struct {
	Series   mcpSeries    `json:"series"`
	Total    int          `json:"total"`
	Releases []mcpRelease `json:"releases"`
	Errors   []string     `json:"errors"`
}

const maxSearchRelease = 30

func (s *server) mcpSearch() actFn[mcpSearchIn, mcpSearchOut] {
	return func(ctx context.Context, _ string, in mcpSearchIn) (mcpSearchOut, string, error) {
		res, err := s.Backend.SearchReleases(ctx, in.SeriesID, in.Query)
		if err != nil {
			return mcpSearchOut{}, "", err
		}
		out := mcpSearchOut{Series: mcpSeries{SeriesID: res.SeriesID, Title: res.SeriesTitle}, Total: len(res.Hits),
			Releases: []mcpRelease{}, Errors: res.Errors}
		rank := func(h Hit) int { // accepted ones first
			if h.Verdict == store.VerdictRejected {
				return 1
			}
			return 0
		}
		slices.SortStableFunc(res.Hits, func(a, b Hit) int { return rank(a) - rank(b) })
		for _, h := range res.Hits {
			if len(out.Releases) == maxSearchRelease {
				break
			}
			out.Releases = append(out.Releases, mcpRelease{InfoHash: h.InfoHash, Title: h.Title, Group: h.Group,
				Resolution: h.Resolution, Size: h.Size, Seeders: h.Seeders, Episodes: library.FormatRanges(h.Episodes),
				Verdict: h.Verdict, Reasons: h.Reasons, Grabbable: h.Grabbable, Have: library.FormatRanges(h.Have)})
		}
		text := fmt.Sprintf("Found %d releases for “%s”; showing %d, accepted ones first.", out.Total, out.Series.Title, len(out.Releases))
		if len(out.Errors) > 0 {
			// The sources' own words stay in errors: an indexer writes them.
			text += fmt.Sprintf(" %s; see errors.", plural(len(out.Errors), "source had a problem", "sources had problems"))
		}
		return out, text, nil
	}
}

type mcpPlanIn struct {
	SeriesID int64  `json:"series_id"`
	Episodes []int  `json:"episodes,omitempty" jsonschema:"episode numbers to download; default: what the library lacks"`
	Range    string `json:"range,omitempty" jsonschema:"episodes as a range like 3-5, 8"`
	InfoHash string `json:"infohash,omitempty" jsonschema:"one release from search_releases instead of the planner's picks"`
}

func (s *server) mcpPlan() actFn[mcpPlanIn, manual.PlanBody] {
	return func(ctx context.Context, actor string, in mcpPlanIn) (manual.PlanBody, string, error) {
		b, err := s.Backend.Plan(ctx, "token:"+actor, actor, in.SeriesID,
			PlanInput{Episodes: in.Episodes, Range: in.Range, InfoHash: in.InfoHash})
		if err != nil {
			return manual.PlanBody{}, "", err
		}
		var what string
		switch b.Would {
		case "queue":
			what = "grab would queue them for approval (mode approve)"
		case "add":
			what = "grab would add them to the download client"
		default:
			what = "grab would add nothing (dry run)"
		}
		text := fmt.Sprintf("Preview %s for “%s”: %d release(s), %d MB; %s. Show this to the user and call grab with the preview_id once they agree; it expires %s.",
			b.PreviewID, b.SeriesTitle, len(b.Picks), b.TotalSize>>20, what, b.ExpiresAt.Format("15:04"))
		if b.NeedsConfirm {
			text += " A release covers episodes the user skipped or blocked: grab needs confirm."
		}
		if len(b.Uncovered) > 0 {
			text += fmt.Sprintf(" Episodes %s are not covered.", library.FormatRanges(b.Uncovered))
		}
		return *b, text, nil
	}
}

type mcpGrabIn struct {
	PreviewID string   `json:"preview_id"`
	Confirm   bool     `json:"confirm,omitempty" jsonschema:"set when the preview says needs_confirm and the user agreed"`
	Only      []string `json:"only,omitempty" jsonschema:"grab only these infohashes of the preview"`
}

func (s *server) mcpGrab() actFn[mcpGrabIn, manual.GrabBody] {
	return func(ctx context.Context, actor string, in mcpGrabIn) (manual.GrabBody, string, error) {
		b, err := s.Backend.Grab(ctx, "token:"+actor, actor, GrabInput(in))
		if err != nil {
			return manual.GrabBody{}, "", err
		}
		return *b, grabSummary(b), nil
	}
}

// releaseRef names a release in a tool's text: by its info hash, never by its title, which
// an uploader wrote. The title stays in the structured output.
func releaseRef(infohash string) string { return "release " + infohash }

// grabSummary says in words what a grab did.
func grabSummary(b *manual.GrabBody) string {
	var parts []string
	for _, g := range b.Results {
		rel := releaseRef(g.InfoHash)
		switch {
		case g.Error != "":
			parts = append(parts, rel+": failed, the reason is in results") // a client's error may quote the title
		case g.Action == dispatch.ActionQueued:
			parts = append(parts, fmt.Sprintf("%s (%s) is waiting for approval as #%d", rel, episodesWords(library.FormatRanges(g.Episodes), g.Release), g.ApprovalID))
		case g.Action == dispatch.ActionSkipped && g.ApprovalID != 0:
			parts = append(parts, fmt.Sprintf("%s waits for approval already (#%d)", rel, g.ApprovalID))
		case g.Action == dispatch.ActionWouldAdd:
			parts = append(parts, "dry run: would add "+rel)
		case g.Action == dispatch.ActionSkipped:
			parts = append(parts, rel+" is downloading already")
		default:
			parts = append(parts, fmt.Sprintf("%s %s (%s)", g.Action, rel, episodesWords(library.FormatRanges(g.Episodes), g.Release)))
		}
	}
	if len(parts) == 0 {
		return "Nothing was grabbed."
	}
	return strings.Join(parts, "; ") + "."
}

// episodesWords says which episodes a grab is for ("episodes 4-5"), and what the release
// holds besides when it holds more ("episodes 4-5, the release holds 1-28").
func episodesWords(eps, release string) string {
	s := "episodes " + eps
	if release != "" {
		s += ", the release holds " + release
	}
	return s
}

// --- approvals ---

type mcpDecideIn struct {
	ApprovalID int64 `json:"approval_id,omitempty" jsonschema:"one queue entry: the approval_id of a list_approvals row"`
	All        bool  `json:"all,omitempty" jsonschema:"every pending entry"`
	// Mode is for reject only.
	Mode string `json:"mode,omitempty" jsonschema:"reject only: block (default: block the release and look for another, the episodes stay wanted) or skip (skip the episodes)"`
}

type mcpDecided struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Action string `json:"action"`
}

type mcpFailed struct {
	ID    int64  `json:"id"`
	Error string `json:"error"`
}

type mcpDecideOut struct {
	Decided []mcpDecided `json:"decided"`
	Failed  []mcpFailed  `json:"failed"`
}

func (s *server) mcpDecide(approve bool) actFn[mcpDecideIn, mcpDecideOut] {
	return func(ctx context.Context, actor string, in mcpDecideIn) (mcpDecideOut, string, error) {
		if (in.ApprovalID == 0) == !in.All {
			return mcpDecideOut{}, "", route.BadRequest("give approval_id or all: true, not both")
		}
		if approve && in.Mode != "" {
			return mcpDecideOut{}, "", route.BadRequest("mode is for reject only")
		}
		mode, err := approval.ParseRejectMode(in.Mode)
		if err != nil {
			return mcpDecideOut{}, "", route.BadRequest("%v", err)
		}
		out := mcpDecideOut{Decided: []mcpDecided{}, Failed: []mcpFailed{}}
		verb, tool := "Rejected", "reject"
		if approve {
			verb, tool = "Approved", "approve"
		}
		add := func(o *approval.Outcome) {
			act := "rejected"
			if approve {
				act = string(o.Entry.Action)
			}
			out.Decided = append(out.Decided, mcpDecided{ID: o.Approval.ID, Title: o.Approval.Title, Action: act})
		}
		if in.ApprovalID != 0 {
			o, err := s.Backend.Decide(ctx, in.ApprovalID, approve, actor, mode)
			if err != nil {
				return out, "", err
			}
			add(o)
			// By its ID: the release title is the uploader's, it stays in decided.
			return out, fmt.Sprintf("%s #%d.", verb, o.Approval.ID), nil
		}
		b, err := s.Backend.DecideAll(ctx, approve, actor, mode)
		if err != nil {
			return out, "", err
		}
		for _, o := range b.Done {
			add(o)
		}
		var failed []string
		for _, f := range b.Failed {
			// An internal error may quote the title ("add %q"): it is logged, not passed on.
			msg := s.mcpErrText(tool, f.Err)
			out.Failed = append(out.Failed, mcpFailed{ID: f.ID, Error: msg})
			failed = append(failed, fmt.Sprintf("#%d: %s", f.ID, msg))
		}
		text := fmt.Sprintf("%s %d pick(s).", verb, len(out.Decided))
		if len(out.Failed) > 0 {
			text += fmt.Sprintf(" %d could not be decided: %s.", len(out.Failed), strings.Join(failed, "; "))
		}
		return out, text, nil
	}
}

// --- ignore, fix, run ---

type mcpIgnoreIn struct {
	SeriesID int64  `json:"series_id"`
	Episodes []int  `json:"episodes,omitempty"`
	Range    string `json:"range,omitempty" jsonschema:"episodes as a range like 3-5, 8"`
	How      string `json:"how" jsonschema:"skip (not wanted), block (never download) or redownload (wanted again: a skipped or rejected episode is plain missing again, under the series' download choice; any other is requested whatever the gates say, refused on a series set to Nothing)"`
	Replace  bool   `json:"replace,omitempty" jsonschema:"redownload only: replace episodes that are on disk with another release (the release of the file is blocked; the file is deleted once the new one is downloaded and identified). Without it, redownload refuses episodes on disk"`
}

// ignoreVerbs are the actions of ignore_episode with the verb that reports them.
var ignoreVerbs = map[string]string{"skip": "Skipped", "block": "Blocked", "redownload": "Asked again for"}

type mcpIgnoreOut struct {
	Series   mcpSeries `json:"series"`
	Changed  int       `json:"changed"`
	Episodes string    `json:"episodes"`
	Replaced string    `json:"replaced,omitempty"`
	// Notes say what else the action did, such as a replacement it cancelled.
	Notes []string `json:"notes,omitempty"`
	// Problems are what went wrong cleaning up a cancelled replacement, naming the download.
	Problems []string `json:"problems,omitempty"`
}

func (s *server) mcpIgnore() actFn[mcpIgnoreIn, mcpIgnoreOut] {
	return func(ctx context.Context, actor string, in mcpIgnoreIn) (mcpIgnoreOut, string, error) {
		verb, ok := ignoreVerbs[in.How]
		if !ok {
			return mcpIgnoreOut{}, "", route.BadRequest("how must be skip, block or redownload")
		}
		sel := Selector{Episodes: in.Episodes, Range: in.Range, Reason: "set through MCP by " + actor, Replace: in.Replace}
		eff, err := s.Backend.Ignore(ctx, in.How, in.SeriesID, sel) // all is not offered: no whole-series ignores
		if err != nil {
			return mcpIgnoreOut{}, "", err
		}
		out := mcpIgnoreOut{Series: mcpSeries{SeriesID: eff.SeriesID, Title: eff.Title}, Changed: eff.Count, Episodes: eff.Ranges,
			Replaced: eff.Replaced}
		text := fmt.Sprintf("%s episodes %s of “%s”.", verb, eff.Ranges, eff.Title)
		if eff.Replaced != "" {
			text = fmt.Sprintf("Episodes %s of “%s” will be replaced with another release; the files on disk are deleted once the new ones are there.", eff.Replaced, eff.Title)
			if eff.Ranges != "" {
				text += fmt.Sprintf(" %s episodes %s.", verb, eff.Ranges)
			}
		}
		if len(eff.Notes) > 0 {
			out.Notes = eff.Notes
			text += " " + strings.Join(eff.Notes, " ")
		}
		if len(eff.Problems) > 0 {
			out.Problems = eff.Problems
			text += fmt.Sprintf(" %s; see problems.", plural(len(eff.Problems), "cleanup step failed", "cleanup steps failed"))
		}
		return out, text, nil
	}
}

type mcpFixIn struct {
	SeriesID      int64  `json:"series_id"`
	Problem       string `json:"problem" jsonschema:"folder (files are mapped to another folder), name (releases use another title), unidentified (a release that matched no show belongs to series_id) or release (releases are matched here that belong to another show)"`
	Folder        string `json:"folder,omitempty" jsonschema:"for problem folder: the library-relative folder"`
	Clear         bool   `json:"clear,omitempty" jsonschema:"for problem folder: remove the folder mapping"`
	Title         string `json:"title,omitempty" jsonschema:"for problem name: the title releases use"`
	InfoHash      string `json:"infohash,omitempty" jsonschema:"one release: for problem unidentified it belongs to series_id, for problem release to other_series_id"`
	Prefix        string `json:"prefix,omitempty" jsonschema:"instead of infohash: all releases starting with this name"`
	OtherSeriesID int64  `json:"other_series_id,omitempty" jsonschema:"for problem release: the show they belong to"`
}

type mcpFixOut struct {
	Series mcpSeries `json:"series"`
	Done   bool      `json:"done"`
	Next   string    `json:"next"`
}

func (s *server) mcpFix() actFn[mcpFixIn, mcpFixOut] {
	return func(ctx context.Context, _ string, in mcpFixIn) (mcpFixOut, string, error) {
		if _, err := s.Store.GetSeries(ctx, in.SeriesID); err != nil {
			return mcpFixOut{}, "", err
		}
		fi := Fix{Problem: in.Problem, Folder: in.Folder, Clear: in.Clear, Title: in.Title, Other: in.OtherSeriesID}
		switch {
		case in.InfoHash != "" && in.Prefix != "":
			return mcpFixOut{}, "", route.BadRequest("give infohash or prefix, not both")
		case in.InfoHash != "":
			fi.PinKind, fi.Key = string(store.PinInfoHash), in.InfoHash
		default:
			fi.PinKind, fi.Key = string(store.PinPrefix), in.Prefix
		}
		msg, err := s.Backend.Fix(ctx, in.SeriesID, fi)
		if err != nil {
			return mcpFixOut{}, "", err
		}
		next := "The next library scan or check applies it."
		switch in.Problem {
		case "name", "release":
			next = "Search releases again (search_releases) or wait for the next check."
		case "unidentified":
			// The series' own titles do not find it: that is why it was not identified.
			next = "Search the series with the release's title as query (search_releases), then plan_download with its infohash, or wait until a check sees it again."
		}
		if in.Problem == "folder" && !in.Clear {
			msg = "The folder is locked to this series." // the answer quotes the folder name, which a file's author chose
		}
		return mcpFixOut{Series: s.seriesRef(ctx, in.SeriesID), Done: true, Next: next}, msg + " " + next, nil
	}
}

type mcpAddLibraryIn struct {
	AnilistID int64 `json:"anilist_id" jsonschema:"the AniList ID of the show, from search_catalog"`
}

type mcpAddLibraryOut struct {
	SeriesID int64  `json:"series_id"`
	Added    bool   `json:"added"`
	Title    string `json:"title"`
}

func (s *server) mcpAddLibrary() actFn[mcpAddLibraryIn, mcpAddLibraryOut] {
	return func(ctx context.Context, _ string, in mcpAddLibraryIn) (mcpAddLibraryOut, string, error) {
		if in.AnilistID <= 0 {
			return mcpAddLibraryOut{}, "", route.BadRequest("anilist_id is required")
		}
		a, err := s.Backend.AddLibrary(ctx, in.AnilistID)
		if err != nil {
			return mcpAddLibraryOut{}, "", err
		}
		out := mcpAddLibraryOut{SeriesID: a.SeriesID, Added: a.Added, Title: a.SeriesTitle}
		if !a.Added {
			return out, fmt.Sprintf("%s is already in the catalog; nothing changed.", a.SeriesTitle), nil
		}
		return out, fmt.Sprintf("Added %s as a library-only series.", a.SeriesTitle), nil
	}
}

type mcpRunIn struct {
	DryRun   bool `json:"dry_run,omitempty" jsonschema:"only report what would be added"`
	ScanOnly bool `json:"scan_only,omitempty" jsonschema:"only scan the library: no sync, search or add"`
}

type mcpRunOut struct {
	Accepted bool   `json:"accepted"`
	Kind     string `json:"kind"`
	DryRun   bool   `json:"dry_run"`
}

func (s *server) mcpRun() actFn[mcpRunIn, mcpRunOut] {
	return func(ctx context.Context, _ string, in mcpRunIn) (mcpRunOut, string, error) {
		kind, run := orchestrator.KindRun, s.Backend.RunCheck
		if in.ScanOnly {
			kind, run = orchestrator.KindScan, s.Backend.RunScan
		}
		started, dry, err := run(ctx, in.DryRun)
		if err != nil {
			return mcpRunOut{}, "", err
		}
		out := mcpRunOut{Kind: string(kind)}
		if !started {
			return out, "A check is running; try again when it has finished.", nil
		}
		out.Accepted, out.DryRun = true, dry
		text := "Started a check."
		if in.ScanOnly {
			return out, "Started a library scan.", nil
		}
		if dry {
			text = "Started a check as a dry run: nothing is added."
		}
		return out, text, nil
	}
}

// --- remove_download ---

type mcpRemoveDownloadIn struct {
	DownloadID int64 `json:"download_id" jsonschema:"the id of the download, from list_downloads"`
}

type mcpRemoveDownloadOut struct {
	DownloadID int64  `json:"download_id"`
	SeriesID   *int64 `json:"series_id"`
	State      string `json:"state"`
}

func (s *server) mcpRemoveDownload() actFn[mcpRemoveDownloadIn, mcpRemoveDownloadOut] {
	return func(ctx context.Context, _ string, in mcpRemoveDownloadIn) (mcpRemoveDownloadOut, string, error) {
		sid, err := s.Backend.RemoveDownload(ctx, in.DownloadID)
		if err != nil {
			return mcpRemoveDownloadOut{}, "", err
		}
		out := mcpRemoveDownloadOut{DownloadID: in.DownloadID, SeriesID: sid, State: string(store.DownloadRemoved)}
		return out, fmt.Sprintf("Removed download %d from the download client with its unfinished data; its episodes are wanted again.", in.DownloadID), nil
	}
}

// mcpActTools are the tools of scope act (ADR 0005 §8.2).
var mcpActTools = []mcpTool{
	actTool("follow_series", "Follow a series",
		"Follow a show: put it on the token's list account, add it to the catalog and make it wanted. Optionally choose what to download for it. Use the anilist_id from search_catalog. For a show that is only in the library and should not be downloaded or put on the list, use add_library_series.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		[]string{"anilist_id", "series_id", "status", "download", "account", "check_now"},
		func(in mcpFollowIn) string {
			if in.AnilistID != 0 {
				return fmt.Sprintf("anilist:%d", in.AnilistID)
			}
			return seriesTarget(in.SeriesID)
		}, (*server).mcpFollow),
	actTool("unfollow_series", "Unfollow a series",
		"Pause, drop or remove a series on the list account. Stops downloads only when no other account wants it. remove needs confirm.",
		route.RateUnlimited, mcp.ToolAnnotations{}, []string{"series_id", "how", "account", "confirm"},
		func(in mcpUnfollowIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpUnfollow),
	actTool("complete_series", "Mark a series completed",
		"Mark a series the user has watched to the end COMPLETED on the AniList account, with progress at the episode count, today as the completion date and a score in the account's score format (0 = no score). Only for a finished series whose progress has reached its episode count. Refused in dry run.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
		[]string{"series_id", "score"},
		func(in mcpCompleteIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpComplete),
	actTool("update_list_entry", "Edit a series' list entry",
		"Set the status (CURRENT, PLANNING, COMPLETED, DROPPED, PAUSED, REPEATING), progress and score of a series on the AniList account. Omit progress or score to keep them; score 0 keeps the current score. Never removes an entry: use unfollow_series. Refused in dry run.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
		[]string{"series_id", "status", "progress", "score"},
		func(in mcpListEntryIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpListEntry),
	actTool("set_series_download", "Choose what to download for a series",
		"Set the series' own download choice: follow (like all series), all_missing, new_only or nothing.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), IdempotentHint: true}, []string{"series_id", "choice"},
		func(in mcpSetDownloadIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpSetDownload),
	actTool("search_releases", "Search releases of a series",
		"Search the sources for torrents of a series in the library and judge them like the planner. Shortened to 30, accepted ones first. Then use plan_download.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(true)},
		[]string{"series_id", "query"}, func(in mcpSearchIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpSearch),
	actTool("plan_download", "Preview a download",
		"Step one of a grab: choose the releases for the wanted (or asked-for) episodes and return a preview with an ID. Nothing is added. Show it to the user, then call grab.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
		[]string{"series_id", "episodes", "range", "infohash"}, func(in mcpPlanIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpPlan),
	actTool("grab", "Grab a previewed download",
		"Step two of a grab: carry out a preview from plan_download, once. In mode approve the releases are queued for approval; in dry run nothing is added.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false)}, []string{"preview_id", "confirm", "only"},
		func(in mcpGrabIn) string { return "preview:" + in.PreviewID }, (*server).mcpGrab),
	actTool("approve", "Approve queued picks",
		"Approve one queued pick or all pending ones: the release is added to the download client. A token cannot approve what it queued itself.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false)}, []string{"approval_id", "all"},
		decideTarget, func(s *server) actFn[mcpDecideIn, mcpDecideOut] { return s.mcpDecide(true) }),
	actTool("reject", "Reject queued picks",
		"Reject one queued pick or all pending ones. By default (mode block) the release is blocked for its series and its episodes stay wanted, so the next check proposes another release; mode skip skips the episodes instead. A token cannot reject what it queued itself.",
		route.RateUnlimited, mcp.ToolAnnotations{}, []string{"approval_id", "all", "mode"},
		decideTarget, func(s *server) actFn[mcpDecideIn, mcpDecideOut] { return s.mcpDecide(false) }),
	actTool("ignore_episode", "Skip, block or re-request episodes",
		"Change what happens to named episodes of a series: skip (not wanted), block (never download) or redownload (wanted again). Redownload refuses an episode whose file is on disk unless replace is true: then the release of the file is blocked, another release is downloaded, and the old file is deleted once the new one is identified. Whole-series ignores are not offered.",
		route.RateUnlimited, mcp.ToolAnnotations{}, []string{"series_id", "episodes", "range", "how", "replace"},
		func(in mcpIgnoreIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpIgnore),
	actTool("fix_match", "Fix a wrong match",
		"Fix a series that is matched wrongly: a folder mapping, a title releases use, a release that matched no show, or releases that belong to another show. It never merges series. Use list_unmatched to find folders and files to fix (the next scan, run_now scan_only, applies it) and list_unidentified to find releases.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		[]string{"series_id", "problem", "folder", "clear", "title", "infohash", "prefix", "other_series_id"},
		func(in mcpFixIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpFix),
	actTool("add_library_series", "Add a library-only series",
		"Put a show that is in the library but should not be followed into the catalog: no list entry is written and nothing is downloaded (the series stays unmonitored), so fix_match can map its folder. Use the anilist_id from search_catalog. A show already in the catalog is returned unchanged.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), IdempotentHint: true},
		[]string{"anilist_id"}, func(in mcpAddLibraryIn) string { return fmt.Sprintf("anilist:%d", in.AnilistID) },
		(*server).mcpAddLibrary),
	actTool("set_show_mapping", "Set a series' Jellyfin show mapping",
		"Set by hand which Jellyfin show and season a series belongs to: show_title, season (0 = specials, omit for a movie) and episode_offset (added to each file's episode number). Or reset: true to derive it again. A manual mapping is never overwritten by the automatic one. Check with show_layout; files move only through reorganise.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), IdempotentHint: true},
		[]string{"series_id", "show_title", "season", "episode_offset", "reset"},
		func(in mcpShowMappingIn) string { return seriesTarget(in.SeriesID) }, (*server).mcpSetShowMapping),
	actTool("reorganise", "Move library files into the Jellyfin layout",
		"Two steps like grab. With series_ids: a preview of the moves (and the files skipped, with reasons) and a preview_id, nothing moves. With preview_id: carry out exactly that plan once, after the user agreed. Needs organise.layout = jellyfin. The preview expires after 15 minutes and belongs to the token that made it.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		[]string{"series_ids", "preview_id"},
		func(in mcpReorganiseIn) string {
			if in.PreviewID != "" {
				return "preview:" + in.PreviewID
			}
			return "series:" + joinIDs(in.SeriesIDs)
		}, (*server).mcpReorganise),
	actTool("remove_download", "Remove a download",
		"Remove a download that is queued, downloading, stalled or failed (download_id from list_downloads) from the download client, with the data it downloaded so far, and mark it removed. Its episodes become wanted again, so the next check may pick the same or another release. A completed download is refused, also one the client already reports finished: its files are in the library and are never touched.",
		route.RateUnlimited, mcp.ToolAnnotations{DestructiveHint: boolPtr(true)}, []string{"download_id"},
		func(in mcpRemoveDownloadIn) string { return fmt.Sprintf("download:%d", in.DownloadID) }, (*server).mcpRemoveDownload),
	scanFree(actTool("run_now", "Run a check now",
		"Start a check (library scan, search, queue or add by mode) now. Answers that a check is running if one is. A scan_only run reaches no outside service and is not rate limited.",
		route.RateOutbound, mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
		[]string{"dry_run", "scan_only"}, func(mcpRunIn) string { return "run" }, (*server).mcpRun)),
}

// scanFree makes a run_now call with scan_only true draw from no rate budget: the library
// scan is local. Arguments that do not decode draw from the tool's class (fail closed).
func scanFree(t mcpTool) mcpTool {
	t.free = func(args json.RawMessage) bool {
		var in mcpRunIn
		return json.Unmarshal(args, &in) == nil && in.ScanOnly
	}
	return t
}

func decideTarget(in mcpDecideIn) string {
	if in.All {
		return "approval:all"
	}
	return fmt.Sprintf("approval:%d", in.ApprovalID)
}
