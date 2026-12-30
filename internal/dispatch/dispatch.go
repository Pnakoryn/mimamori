// SPDX-License-Identifier: GPL-3.0-or-later

// Package dispatch carries out a planner.Plan and follows the downloads through to
// completion (docs/DESIGN.md §4.2 steps 7–8, §4.2.4).
//
// Dispatch adds each pick to the download client with the series folder as save path and
// our tags, and records it in the downloads table (which doubles as the archive of info
// hashes). It is idempotent: a hash that already has a row, or that the client already
// holds, is never added again; a torrent the client holds without a row (a crash between
// Add and the database write) is adopted. Track polls the client by tag, rescans a series
// when its download finished, and removes downloads that have made no progress for too long so
// the next planner run picks another release.
//
// With dry_run set nothing touches the client or the file system: Dispatch only stores the
// planner's decisions and reports what it would do, and Track does nothing.
//
// With Queue set (mode "approve") Dispatch does not call the client either: it stores the
// picks in the approval queue, and Approve carries one out once the user has approved it.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/organise"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// DefaultStallTimeout is how long a download may stay without progress.
const DefaultStallTimeout = 6 * time.Hour

// DefaultApprovalExpiry is how long a queued pick waits for a decision.
const DefaultApprovalExpiry = 7 * 24 * time.Hour

// vanishGrace is how long a freshly added torrent may be missing from the client's list
// before it counts as removed by hand.
const vanishGrace = 2 * time.Minute

// Rescanner rescans the library folders of one series (*library.Scanner).
type Rescanner interface {
	ScanSeries(ctx context.Context, seriesID int64, full bool) (*library.Report, error)
}

// Options configure a Dispatcher.
type Options struct {
	// DryRun makes Dispatch report instead of act, and Track a no-op.
	DryRun bool
	// Queue (mode "approve") makes Dispatch queue its picks for approval instead of adding
	// them: it makes no client call at all. Approve adds an approved pick.
	Queue bool
	// ApprovalExpiry is how long a queued pick waits for a decision (zero: DefaultApprovalExpiry).
	ApprovalExpiry time.Duration
	// Root and FolderTemplate locate and name series folders (library_root, folder_template).
	Root           string
	FolderTemplate string
	// Category is set on every torrent we add; empty uses the client's default.
	Category string
	// DownloadDir is the optional local folder for incomplete downloads (download_dir).
	DownloadDir string
	// StallTimeout is how long a download may stay without progress; zero means
	// DefaultStallTimeout.
	StallTimeout time.Duration
	// Space is the free-space guard (min_free_space): while it reports low space, Dispatch and
	// Approve add and queue nothing (nil: no guard).
	Space *diskguard.Guard
	// Organiser names the files of a finished download (nil or mode off: leave them as they
	// are). MoveRemoveTorrent lets mode move remove the torrent from the client first.
	Organiser         *organise.Organiser
	MoveRemoveTorrent bool
	// Layout puts new downloads into the Jellyfin library layout and renames finished files
	// into it (organise.layout = "jellyfin"); it replaces the Organiser for series with a mapping.
	Layout bool
	Log    *slog.Logger
	Now    func() time.Time
}

// OptionsFrom maps the configuration to Options.
func OptionsFrom(c *config.Config) Options {
	o := Options{
		DryRun:         c.DryRun(),
		Queue:          !c.DryRun() && c.EffectiveMode() == config.ModeApprove,
		ApprovalExpiry: c.Approval.Expire.Std(),
		Root:           c.LibraryRoot,
		FolderTemplate: c.FolderTemplate,
		Category:       c.ClientCategory(),
		DownloadDir:    c.DownloadDir,
		StallTimeout:   c.Dispatch.StallTimeout.Std(),
	}
	o.Layout = c.Organise.Layout == config.LayoutJellyfin
	mode, err := organise.ParseMode(c.Organise.Mode)
	tmpl, terr := organise.ParseTemplate(c.Organise.Template)
	if err == nil && terr == nil && mode != organise.Off {
		o.Organiser = organise.New(organise.Options{Mode: mode, Template: tmpl, VideoExtensions: config.VideoExtensions(),
			// A separate download folder is normally another file system: copy rather than fail.
			CopyAcrossDevices: c.DownloadDir != ""})
		o.MoveRemoveTorrent = c.Organise.MoveRemoveTorrent
	}
	return o
}

// mu serialises the state-changing passes of every Dispatcher in the process: the
// web UI's cancel, approve and grab each build their own Dispatcher, and must not interleave
// their store writes with the orchestrator's Track pass on the same download.
var mu sync.Mutex

// Dispatcher hands releases to the download client and tracks them. It is safe for
// concurrent use; calls are serialised across all Dispatchers.
type Dispatcher struct {
	st     *store.Store
	dl     client.DownloadClient
	rescan Rescanner
	opts   Options
}

// New returns a Dispatcher. rescan may be nil (no rescan after a completion).
func New(st *store.Store, dl client.DownloadClient, rescan Rescanner, opts Options) *Dispatcher {
	if opts.StallTimeout <= 0 {
		opts.StallTimeout = DefaultStallTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Dispatcher{st: st, dl: dl, rescan: rescan, opts: opts}
}

// Action is what Dispatch did (or would do) with one pick.
type Action string

// Actions.
const (
	ActionAdded    Action = "added"     // handed to the client
	ActionAdopted  Action = "adopted"   // the client already had it; only recorded
	ActionSkipped  Action = "skipped"   // already tracked
	ActionWouldAdd Action = "would-add" // dry run
	ActionQueued   Action = "queued"    // approve mode: waits in the approval queue
	ActionPaused   Action = "paused"    // free space below min_free_space: nothing added or queued
	ActionFailed   Action = "failed"
)

// Entry is the outcome for one pick.
type Entry struct {
	Pick     planner.Pick
	Action   Action
	SavePath string // local path of the series folder
	Err      error
	// ApprovalID is the queue entry of a queued pick (also of one that was queued before).
	ApprovalID int64
}

// Report is the outcome of Dispatch.
type Report struct {
	DryRun  bool
	Entries []Entry
	// Paused is why nothing was added or queued (free space below min_free_space); empty otherwise.
	Paused string
	// Ledger are the episode transitions the new downloads caused (docs/DESIGN.md §4.2.7).
	Ledger []store.EpisodeTransition
}

// Count returns how many entries have the action.
func (r *Report) Count(a Action) int {
	n := 0
	for _, e := range r.Entries {
		if e.Action == a {
			n++
		}
	}
	return n
}

// Write prints the report, one line per pick.
func (r *Report) Write(w io.Writer) error {
	for _, e := range r.Entries {
		verb := string(e.Action)
		switch e.Action {
		case ActionWouldAdd:
			verb = "would add"
		case ActionQueued:
			verb = "queued for approval"
		case ActionPaused:
			verb = "paused (low disk space)"
		default:
			// The action's own name.
		}
		line := fmt.Sprintf("%s: %s [%s] -> %s", verb, e.Pick.Release.Title, e.Pick.SeriesTitle, e.SavePath)
		if e.Err != nil {
			line += ": " + e.Err.Error()
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// Dispatch carries out the picks of plan. runID is the run the decisions belong to; the
// planner's decisions are stored for it (also in a dry run) unless it is zero. A pick that
// fails is reported in its entry and does not stop the others; an error is returned only
// when the client cannot be listed or the context ends.
func (d *Dispatcher) Dispatch(ctx context.Context, runID int64, plan *planner.Plan) (*Report, error) {
	mu.Lock()
	defer mu.Unlock()
	rep := &Report{DryRun: d.opts.DryRun}
	if runID != 0 {
		err := d.st.WithTx(ctx, func(tx *store.Tx) error { return tx.SaveDecisions(ctx, plan.Decisions(runID)) })
		if err != nil {
			return nil, err
		}
	}
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]store.Download{}
	for _, r := range rows {
		known[strings.ToLower(r.InfoHash)] = r
	}
	// A paused dispatch makes no client call at all, not even the listing.
	if !d.opts.DryRun {
		if st := d.opts.Space.Status(); st.Low {
			rep.Paused = st.Reason()
		}
	}
	var live map[string]client.Torrent
	if !d.opts.DryRun && !d.opts.Queue && rep.Paused == "" && len(plan.Picks) > 0 {
		d.recoverPending(ctx)
		ts, err := d.dl.List(ctx, client.Tag)
		if err != nil {
			return nil, fmt.Errorf("dispatch: list client: %w", err)
		}
		live = indexTorrents(ts)
	}
	added := false
	for _, p := range plan.Picks {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		e := Entry{Pick: p}
		hash := strings.ToLower(p.Release.InfoHash)
		prev, seen := known[hash]
		switch {
		case hash == "":
			e.Action, e.Err = ActionFailed, errors.New("release has no info hash")
		case seen && prev.State != store.DownloadCompleted:
			e.Action = ActionSkipped
		case d.opts.DryRun:
			e.Action = ActionWouldAdd
			e.SavePath = d.plannedFolder(ctx, p.SeriesID)
			d.opts.Log.Info("dry run: would add", "title", p.Release.Title, "series", p.SeriesID, "path", e.SavePath)
		case rep.Paused != "":
			e.Action = ActionPaused
			d.pause(ctx, runID, &e, rep.Paused)
		case d.opts.Queue:
			d.enqueue(ctx, runID, p, "run", &e)
		default:
			// A completed hash is picked again only for episodes the user asked for again.
			var again *store.Download
			if seen {
				again = &prev
			}
			from, to := episodeRange(p)
			d.add(ctx, runID, addTarget{SeriesID: p.SeriesID, Title: p.Release.Title, Link: p.Release.Link,
				Source: p.Release.Source, From: from, To: to, Episodes: p.Episodes, Upgrade: p.Upgrade, Files: p.Files}, hash, live, again, &e)
			if e.Action != ActionFailed {
				known[hash] = store.Download{InfoHash: hash, State: store.DownloadQueued}
				added = true
			}
		}
		rep.Entries = append(rep.Entries, e)
	}
	if added {
		ts, err := ledger.Reconcile(ctx, d.st, d.opts.Now())
		if err != nil {
			return rep, fmt.Errorf("dispatch: episode ledger: %w", err)
		}
		rep.Ledger = ts
	}
	return rep, nil
}

// add adds one pick, or adopts it when the client already holds it. again is the row of a
// completed download of the same release when its episodes were requested again: the
// torrent is removed from the client if it is still there, keeping its files, and added anew.
// Whatever of it is still in the save path (the other episodes of a batch, everything with
// organise off, hardlink or copy) is the client's to verify and reuse: the built-in client
// accepts the same info hash over the files it kept. again may also be the row of a
// failed download the user asked for again (addNow): a torrent the client still holds is then
// adopted and the row follows it, never removed. The one torrent that is removed without a
// completed row is the built-in client's refused entry (client.Torrent.Refused): there is no
// torrent, data or progress behind it, and adding it anew is the retry.
func (d *Dispatcher) add(ctx context.Context, runID int64, p addTarget, hash string, live map[string]client.Torrent,
	again *store.Download, e *Entry) {
	id := p.SeriesID
	row := store.Download{InfoHash: hash, SeriesID: &id, State: store.DownloadQueued, AddedAt: d.opts.Now()}
	row.EpFrom, row.EpTo = p.From, p.To
	if p.From != nil && p.To != nil && len(p.Episodes) > 0 && len(p.Episodes) < *p.To-*p.From+1 {
		row.Episodes = slices.Clone(p.Episodes)
	}

	if t, ok := live[hash]; p.Files != nil && (!ok || again != nil && again.State == store.DownloadCompleted) {
		d.addPartial(ctx, runID, p, row, t, ok, again, e)
		return
	}
	if t, ok := live[hash]; ok && (t.Refused() || again != nil && again.State == store.DownloadCompleted) {
		if err := d.dl.Remove(ctx, t.Hash, false); err != nil {
			d.fail(ctx, runID, e, p, fmt.Errorf("remove the finished torrent before adding it again: %w", err))
			return
		}
		delete(live, hash)
	}
	if t, ok := live[hash]; ok {
		e.Action, e.SavePath = ActionAdopted, t.SavePath
		row.ClientID, row.SavePath, row.State = t.Hash, t.SavePath, stateOf(t.State)
		if again != nil && again.Partial { // the torrent still has that selection
			row.Partial, row.Episodes, row.EpFrom, row.EpTo = true, again.Episodes, again.EpFrom, again.EpTo
		}
		if row.State == store.DownloadCompleted {
			row.State = store.DownloadQueued // Track runs the move, organise and rescan of a finished torrent
		}
		d.opts.Log.Info("adopting torrent already in the client", "hash", hash, "series", id)
	} else {
		dir, err := d.seriesDir(ctx, p.SeriesID)
		if err != nil {
			d.fail(ctx, runID, e, p, fmt.Errorf("series folder: %w", err))
			return
		}
		req := d.addRequest(p, hash, dir, d.opts.DownloadDir)
		if err := resolveLink(ctx, p, &req); err != nil {
			d.fail(ctx, runID, e, p, err)
			return
		}
		req.Category, req.Tags = d.opts.Category, []string{client.Tag, client.SeriesTag(p.SeriesID)}
		if err := d.dl.Add(ctx, req); err != nil {
			d.fail(ctx, runID, e, p, fmt.Errorf("add to client: %w", err))
			return
		}
		e.Action, e.SavePath = ActionAdded, dir
		row.ClientID, row.SavePath = hash, req.SavePath
		d.opts.Log.Info("added", "title", p.Title, "series", id, "path", dir, "again", again != nil)
	}
	if again != nil {
		if err := d.st.RedownloadDownload(ctx, row); err != nil {
			e.Err = fmt.Errorf("record download: %w", err)
		}
		return
	}
	if err := d.st.UpsertDownload(ctx, row); err != nil {
		// The torrent is in the client; the next Dispatch or Track adopts it by its tag.
		e.Err = fmt.Errorf("record download (recovered by tag on the next run): %w", err)
		return
	}
	if p.Upgrade != nil {
		if err := d.recordUpgrade(ctx, p, hash); err != nil {
			// The download stays a plain download: its file lands next to the old one.
			e.Err = fmt.Errorf("record upgrade: %w", err)
		}
	}
}

// lockGroup locks the series when its first download completes (§2.2): to the group most of
// the series' torrents in the client are from (those that did not fail), on a tie to the group
// of the completed torrent t. It does nothing when the series has a lock row already (also an
// 'unlocked' one). No parsed group locks nothing; an error is logged and does not fail Track.
// names are the torrent names of the series in the client.
func (d *Dispatcher) lockGroup(ctx context.Context, seriesID int64, t client.Torrent, names []string) {
	if _, err := d.st.GroupLock(ctx, seriesID); err == nil {
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		d.opts.Log.Warn("lock release group failed", "series", seriesID, "err", err)
		return
	}
	group := strings.TrimSpace(release.Parse(t.Name).Group)
	count := map[string]int{}
	for _, n := range names {
		if g := strings.TrimSpace(release.Parse(n).Group); g != "" {
			count[strings.ToLower(g)]++
		}
	}
	best := count[strings.ToLower(group)]
	for _, n := range names {
		g := strings.TrimSpace(release.Parse(n).Group)
		if c := count[strings.ToLower(g)]; g != "" && c > best {
			group, best = g, c
		}
	}
	if group == "" {
		return
	}
	ok, err := d.st.LockGroupIfUnset(ctx, seriesID, group, store.LockOriginDownload, d.opts.Now())
	switch {
	case err != nil:
		d.opts.Log.Warn("lock release group failed", "series", seriesID, "group", group, "err", err)
	case ok:
		d.opts.Log.Info("series locked to release group", "series", seriesID, "group", group)
	}
}

// addRequest is the client request for a release saved to dir; downloadDir is the folder for
// incomplete downloads (empty: none). Category and tags are left to the caller.
func (d *Dispatcher) addRequest(p addTarget, hash, dir, downloadDir string) client.AddRequest {
	req := client.AddRequest{URL: p.Link, SavePath: dir}
	if downloadDir != "" {
		if ic, ok := d.dl.(client.IncompleteDirClient); ok && ic.SupportsIncompleteDir() {
			req.DownloadDir = downloadDir
		} else {
			// The client cannot move finished files itself: it downloads into the download
			// dir and Track copies them into the series folder (move.go).
			req.SavePath = downloadDir
		}
	}
	if req.URL == "" {
		req.Magnet = "magnet:?xt=urn:btih:" + hash + "&dn=" + url.QueryEscape(p.Title)
	}
	return req
}

// resolveLink lets the release's source turn its stored link into what the client can add.
// Links of sources such as Torznab are stored without their API key, which the source puts
// back here: the client gets the torrent file, or the magnet link the proxy answered with.
func resolveLink(ctx context.Context, p addTarget, req *client.AddRequest) error {
	if p.Link == "" || p.Source == "" {
		return nil
	}
	dl, ok, err := source.ResolveLink(ctx, p.Source, p.Link)
	switch {
	case err != nil:
		return fmt.Errorf("fetch the torrent from %s: %w", p.Source, err)
	case !ok:
		return nil
	case len(dl.Torrent) > 0:
		req.TorrentFile, req.URL, req.Magnet = dl.Torrent, "", ""
	case dl.Magnet != "":
		req.Magnet, req.URL = dl.Magnet, ""
	}
	return nil
}

// pause records a pick that was not added or queued because free space is low. It is not an
// error: the planner proposes the pick again on a later run.
func (d *Dispatcher) pause(ctx context.Context, runID int64, e *Entry, reason string) {
	if runID == 0 {
		return
	}
	sid := e.Pick.SeriesID
	reasons := append(slices.Clone(e.Pick.Reasons), "not dispatched: "+reason)
	if serr := d.st.SaveDecisions(ctx, []store.Decision{{RunID: runID, InfoHash: strings.ToLower(e.Pick.Release.InfoHash),
		SeriesID: &sid, Verdict: store.VerdictSkipped, Reasons: reasons}}); serr != nil {
		d.opts.Log.Warn("could not save the decision", "run", runID, "title", e.Pick.Release.Title, "err", serr)
	}
}

func (d *Dispatcher) fail(ctx context.Context, runID int64, e *Entry, p addTarget, err error) {
	e.Action, e.Err = ActionFailed, err
	d.opts.Log.Warn("dispatch failed", "title", p.Title, "series", p.SeriesID, "err", err)
	if runID == 0 {
		return
	}
	sid := p.SeriesID
	reasons := append(slices.Clone(e.Pick.Reasons), "not dispatched: "+err.Error())
	if serr := d.st.SaveDecisions(ctx, []store.Decision{{RunID: runID, InfoHash: strings.ToLower(e.Pick.Release.InfoHash),
		SeriesID: &sid, Verdict: store.VerdictSkipped, Reasons: reasons}}); serr != nil {
		d.opts.Log.Warn("could not save the decision", "run", runID, "title", e.Pick.Release.Title, "err", serr)
	}
}

// addTarget is what add hands to the client: the pick, or an approved queue entry.
type addTarget struct {
	SeriesID int64
	Title    string
	Link     string
	// Source is the release's source: it may have to resolve the link (source.LinkResolver).
	Source string
	// From and To are the episode range the download records.
	From, To *int
	// Episodes are the episodes the download is for (the pick's or the approval's); the
	// row keeps them when they are fewer than From-To.
	Episodes []int
	// Upgrade is set when the download replaces the file of an episode (§4.2.13).
	Upgrade *store.UpgradeSpec
	// Files is set when only some files of the torrent are downloaded (partial.go).
	Files *store.FileSelection
}

// seriesDir is the folder a new download of the series is saved to, created on demand:
// with the Jellyfin layout on and a mapping, the season folder (the series is locked to
// it); otherwise today's series folder. A series that already has files in another folder
// keeps that folder, so the scanner still finds them.
func (d *Dispatcher) seriesDir(ctx context.Context, seriesID int64) (string, error) {
	if d.opts.Layout {
		rel, ok, err := layout.FolderFor(ctx, d.st, seriesID)
		if err != nil {
			return "", err
		}
		if ok {
			if dir, used, err := d.layoutDir(ctx, seriesID, rel); err != nil || used {
				return dir, err
			}
		}
	}
	return library.EnsureFolder(ctx, d.st, d.opts.Root, d.opts.FolderTemplate, seriesID)
}

// keepsFolder reports whether the series stays in its current folder instead of the layout
// folder rel: it has a folder other than rel with files present in it.
func (d *Dispatcher) keepsFolder(ctx context.Context, s store.Series, rel string) (bool, error) {
	if s.FolderPath == nil || *s.FolderPath == rel {
		return false, nil
	}
	files, err := d.st.ListLocalFilesBySeries(ctx, s.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(files, func(f store.LocalFile) bool { return f.Status == store.FilePresent }), nil
}

func (d *Dispatcher) layoutDir(ctx context.Context, seriesID int64, rel string) (dir string, used bool, err error) {
	s, err := d.st.GetSeries(ctx, seriesID)
	if err != nil {
		return "", false, err
	}
	if keep, err := d.keepsFolder(ctx, s, rel); err != nil || keep {
		return "", false, err
	}
	dir = filepath.Join(filepath.Clean(d.opts.Root), filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o775); err != nil { //nolint:gosec // G301: series folders are group-writable for qBittorrent (DEPLOY.md, UMask=0002)
		return "", false, fmt.Errorf("layout folder: %w", err)
	}
	if s.FolderPath == nil || *s.FolderPath != rel {
		err = d.st.WithTx(ctx, func(tx *store.Tx) error {
			if err := tx.SetSeriesFolder(ctx, seriesID, &rel, true); err != nil {
				return err
			}
			id := seriesID
			return tx.UpsertLibraryFolder(ctx, store.LibraryFolder{
				Path: rel, SeriesID: &id, Confidence: 1, Method: store.FolderCreated, ScannedAt: d.opts.Now(),
			})
		})
		if err != nil {
			return "", false, fmt.Errorf("layout folder: %w", err)
		}
	}
	return dir, true, nil
}

// plannedFolder is where a dry run would put the download; it creates nothing.
func (d *Dispatcher) plannedFolder(ctx context.Context, seriesID int64) string {
	s, err := d.st.GetSeries(ctx, seriesID)
	if err != nil {
		return ""
	}
	if d.opts.Layout {
		if rel, ok, err := layout.FolderFor(ctx, d.st, seriesID); err == nil && ok {
			if keep, err := d.keepsFolder(ctx, s, rel); err == nil && !keep {
				return filepath.Join(d.opts.Root, filepath.FromSlash(rel))
			}
		}
	}
	if s.FolderPath != nil {
		return filepath.Join(d.opts.Root, filepath.FromSlash(*s.FolderPath))
	}
	return filepath.Join(d.opts.Root, library.FolderName(d.opts.FolderTemplate, s))
}

// episodeRange gives the whole-episode range a download holds: the full range of a batch,
// the wanted episodes of a single or of a partial download.
func episodeRange(p planner.Pick) (from, to *int) {
	if p.Files == nil && p.Batch && p.Match.Episodes != nil {
		return rangeOf(*p.Match.Episodes)
	}
	if len(p.Episodes) > 0 {
		lo, hi := slices.Min(p.Episodes), slices.Max(p.Episodes)
		return &lo, &hi
	}
	if p.Match.Episodes != nil {
		return rangeOf(*p.Match.Episodes)
	}
	return nil, nil
}

func rangeOf(e release.Episodes) (from, to *int) {
	lo, hi := int(e.First), int(e.Last)
	return &lo, &hi
}

func indexTorrents(ts []client.Torrent) map[string]client.Torrent {
	m := make(map[string]client.Torrent, len(ts))
	for _, t := range ts {
		m[strings.ToLower(t.Hash)] = t
	}
	return m
}

func stateOf(s client.State) store.DownloadState {
	switch s {
	case client.StateDownloading:
		return store.DownloadDownloading
	case client.StateCompleted:
		return store.DownloadCompleted
	case client.StateStalled:
		return store.DownloadStalled
	case client.StateFailed:
		return store.DownloadFailed
	default:
		// Queued and unknown states: queued below.
	}
	return store.DownloadQueued
}

// seriesFromTags returns the series ID of a torrent's "mimamori-<id>" tag.
func seriesFromTags(tags []string) (int64, bool) {
	for _, t := range tags {
		if rest, ok := strings.CutPrefix(t, client.Tag+"-"); ok {
			if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id > 0 {
				return id, true
			}
		}
	}
	return 0, false
}
