// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"crypto/sha1" //nolint:gosec // G505: SHA-1 only fingerprints a file list for notification dedup
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	// TokenExpiryWarning is how long before the AniList token expires the reminders start.
	TokenExpiryWarning = 14 * 24 * time.Hour
	// reminderEvery is how often a lasting condition is announced again.
	attentionRepeat   = 7 * 24 * time.Hour
	tokenExpiryRepeat = 24 * time.Hour
	// libraryProblemRepeat: a missing mount is worth hearing about again after a day.
	libraryProblemRepeat = 24 * time.Hour
	// listedFiles caps the file names in one "unidentified" message.
	listedFiles = 8
	// groupWaitAfter is how late a locked group must be; the notice is sent once per episode.
	groupWaitAfter  = 24 * time.Hour
	groupWaitRepeat = 30 * 24 * time.Hour
)

// notify turns what the run did into notifications. It only queues events; a dry run
// sends only the conditions that need the owner (attention, unidentified files, token).
func (r *runner) notify(ctx context.Context) {
	n := r.o.d.Notify
	if n == nil {
		return
	}
	res := r.res
	for _, s := range res.Stats.Steps {
		var err error
		switch s.Status {
		case StatusOK:
		case StatusDegraded, StatusFailed:
			err = errors.New(s.Error)
		default:
			continue
		}
		n.Problem(ctx, "step."+s.Name, "the "+s.Name+" step", err)
	}
	if rep := res.Dispatch; rep != nil && !r.dry {
		for _, e := range rep.Entries {
			title := e.Pick.SeriesTitle
			switch e.Action {
			case dispatch.ActionAdded:
				n.Emit(ctx, notify.Event{Kind: notify.Added, Title: "Download added: " + title,
					Message: e.Pick.Release.Title})
			case dispatch.ActionFailed:
				n.Emit(ctx, notify.Event{Kind: notify.Failed, Title: "Could not add: " + title,
					Message: fmt.Sprintf("%s\n%v", e.Pick.Release.Title, e.Err)})
			default:
				// Other actions notify nothing.
			}
		}
	}
	if rep := res.Dispatch; rep != nil && r.queue {
		r.notifyApprovals(ctx, rep)
	}
	if rep := res.Track; rep != nil && !r.dry {
		r.notifyDownloads(ctx, notify.Completed, "Download completed", "", rep.Completed)
		r.notifyDownloads(ctx, notify.Stalled, "Download stalled and removed",
			"No progress for too long; another release will be picked.", rep.Stalled)
		r.notifyDownloads(ctx, notify.Failed, "Download failed", "The download client reports an error.", rep.Failed)
	}
	if res.Plan != nil {
		for _, a := range res.Plan.Attention {
			msg := strings.Join(a.Reasons, "\n")
			if msg == "" {
				msg = "Episode files could not be placed; map the folder to this series."
			}
			n.Emit(ctx, notify.Event{Kind: notify.Attention, Title: "Needs attention: " + a.SeriesTitle,
				Message: msg, Key: fmt.Sprint(a.SeriesID), Repeat: attentionRepeat})
		}
		for _, g := range res.Plan.GaveUp {
			n.Emit(ctx, notify.Event{Kind: notify.Attention, Title: "Gave up: " + g.SeriesTitle,
				Message: "No release of episodes " + g.Ranges() + " downloaded after 3 tries. Search for one yourself, or use Download again.",
				Key:     fmt.Sprintf("gaveup:%d:%s", g.SeriesID, g.Ranges()), Repeat: attentionRepeat})
		}
	}
	for _, p := range r.problems {
		n.Emit(ctx, notify.Event{Kind: notify.Attention, Title: "Library problem", Message: p.Message,
			Key: p.Key(), Repeat: libraryProblemRepeat})
	}
	if len(r.unknown) > 0 {
		r.notifyUnidentified(ctx)
	}
	if r.opts.Sync && r.o.d.TokenExpiry != nil {
		r.notifyToken(ctx)
	}
	r.notifyGroupWait(ctx)
}

// notifyGroupWait tells the user about a locked group that is more than groupWaitAfter
// late with the episode that aired last while another group has released it.
func (r *runner) notifyGroupWait(ctx context.Context) {
	n := r.o.d.Notify
	if !n.Enabled(notify.GroupWait) {
		return
	}
	st := r.o.d.Store
	locks, err := st.GroupLocks(ctx)
	if err != nil {
		r.o.d.Log.Warn("notify: cannot read the group locks", "err", err)
		return
	}
	series, err := st.ListSeries(ctx)
	if err != nil {
		r.o.d.Log.Warn("notify: cannot list the series", "err", err)
		return
	}
	isFollowed, err := r.followedFunc(ctx)
	if err != nil {
		r.o.d.Log.Warn("notify: cannot read the gates", "err", err)
		return
	}
	now := r.o.d.Now()
	for _, s := range series {
		l, ok := locks[s.ID]
		if !ok || !isFollowed(s) || l.Origin == store.LockOriginUnlocked || l.Group == "" ||
			s.LastAiredEp == nil || s.LastAiredAt == nil || now.Sub(*s.LastAiredAt) <= groupWaitAfter {
			continue
		}
		ep := *s.LastAiredEp
		groups, err := st.EpisodeGroups(ctx, s.ID, ep)
		if err != nil {
			r.o.d.Log.Warn("notify: cannot read the episode's groups", "err", err)
			continue
		}
		var others []string
		locked := false
		for _, g := range groups {
			switch {
			case strings.EqualFold(g, l.Group):
				locked = true
			case g != "" && !slices.ContainsFunc(others, func(o string) bool { return strings.EqualFold(o, g) }):
				others = append(others, g)
			}
		}
		if locked || len(others) == 0 {
			continue
		}
		slices.Sort(others)
		n.Emit(ctx, notify.Event{Kind: notify.GroupWait,
			Title:   fmt.Sprintf("Waiting for %s: %s ep %d", l.Group, s.Title(), ep),
			Message: "Other groups have it: " + strings.Join(others, ", ") + ". Remove or change the lock on the series page.",
			Key:     fmt.Sprintf("%d:%d", s.ID, ep), Repeat: groupWaitRepeat})
	}
}

// notifyApprovals announces the picks this run put in the approval queue, with buttons to
// approve or reject them when the service has a base_url to sign links for.
func (r *runner) notifyApprovals(ctx context.Context, rep *dispatch.Report) {
	n := r.o.d.Notify
	if !n.Enabled(notify.Approval) {
		return
	}
	var queued []store.Approval
	for _, e := range rep.Entries {
		if e.Action != dispatch.ActionQueued {
			continue
		}
		a, err := r.o.d.Store.GetApproval(ctx, e.ApprovalID)
		if err != nil {
			r.o.d.Log.Warn("notify: cannot read the approval queue", "err", err)
			return
		}
		queued = append(queued, a)
	}
	if len(queued) == 0 {
		return
	}
	titles := map[int64]string{}
	if series, err := r.o.d.Store.ListSeries(ctx); err == nil {
		for _, sr := range series {
			titles[sr.ID] = store.DisplayTitle(sr.ID, sr.TitleRomaji, sr.TitleEnglish, sr.TitleNative)
		}
	}
	var lines []string
	for _, a := range queued[:min(len(queued), listedFiles)] {
		name := titles[a.SeriesID]
		if name == "" {
			name = fmt.Sprintf("series %d", a.SeriesID)
		}
		lines = append(lines, fmt.Sprintf("%s%s: %s", name, episodeText(a), a.Title))
	}
	if len(queued) > len(lines) {
		lines = append(lines, fmt.Sprintf("… and %d more", len(queued)-len(lines)))
	}
	title := "Approval needed: " + queued[0].Title
	if len(queued) > 1 {
		title = fmt.Sprintf("%d downloads wait for your approval", len(queued))
	}
	ev := notify.Event{Kind: notify.Approval, Title: title, Message: strings.Join(lines, "\n")}
	links := &approval.Links{Store: r.o.d.Store, BaseURL: r.cfg.BaseURL, Now: r.o.d.Now}
	if links.Enabled() {
		yes, no, err := links.ForEntries(ctx, queued)
		if err != nil {
			r.o.d.Log.Warn("notify: cannot sign the approval links", "err", err)
		}
		ev.Click = links.QueueURL()
		ev.Actions = []notify.Action{{Label: "Open queue", URL: links.QueueURL()}}
		if yes != "" {
			word := "this"
			if len(queued) > 1 {
				word = "all"
			}
			ev.Actions = []notify.Action{
				{Label: "Approve " + word, URL: yes, Post: true},
				{Label: "Reject " + word, URL: no, Post: true},
				ev.Actions[0],
			}
		}
	}
	n.Emit(ctx, ev)
}

// episodeText names the episodes of a queued pick: " ep 3", " eps 1-12".
func episodeText(a store.Approval) string {
	if len(a.Episodes) == 0 {
		return ""
	}
	lo, hi := slices.Min(a.Episodes), slices.Max(a.Episodes)
	if lo == hi {
		return fmt.Sprintf(" ep %d", lo)
	}
	return fmt.Sprintf(" eps %d-%d", lo, hi)
}

// notifyDownloads announces the downloads with the given info hashes.
func (r *runner) notifyDownloads(ctx context.Context, kind notify.Kind, title, note string, hashes []string) {
	if len(hashes) == 0 || !r.o.d.Notify.Enabled(kind) {
		return
	}
	rows, err := r.o.d.Store.ListDownloads(ctx)
	if err != nil {
		r.o.d.Log.Warn("notify: cannot list downloads", "err", err)
		return
	}
	for _, h := range hashes {
		var row *store.Download
		for i := range rows {
			if strings.EqualFold(rows[i].InfoHash, h) {
				row = &rows[i]
			}
		}
		name := h
		msg := note
		if row != nil {
			if row.SeriesID != nil {
				if s, err := r.o.d.Store.GetSeries(ctx, *row.SeriesID); err == nil {
					name = store.DisplayTitle(s.ID, s.TitleRomaji, s.TitleEnglish, s.TitleNative)
				}
			}
			if row.EpFrom != nil && row.EpTo != nil {
				eps := fmt.Sprintf("Episode %d", *row.EpFrom)
				if *row.EpTo != *row.EpFrom {
					eps = fmt.Sprintf("Episodes %d-%d", *row.EpFrom, *row.EpTo)
				}
				if row.Partial && len(row.Episodes) > 0 { // the range may span episodes it does not bring
					eps = "Episodes " + library.FormatRanges(row.Episodes)
					if len(row.Episodes) == 1 {
						eps = "Episode " + library.FormatRanges(row.Episodes)
					}
				}
				msg = strings.TrimSpace(eps + ". " + note)
			}
		}
		r.o.d.Notify.Emit(ctx, notify.Event{Kind: kind, Title: title + ": " + name, Message: msg})
	}
}

// notifyUnidentified announces the files the scan could not place, once per set of files.
func (r *runner) notifyUnidentified(ctx context.Context) {
	paths := make([]string, len(r.unknown))
	for i, f := range r.unknown {
		paths[i] = f.Path
	}
	slices.Sort(paths)
	sum := sha1.Sum([]byte(strings.Join(paths, "\n"))) //nolint:gosec // G401: dedup key, not a security use
	shown := paths[:min(len(paths), listedFiles)]
	msg := strings.Join(shown, "\n")
	if len(paths) > len(shown) {
		msg += fmt.Sprintf("\n… and %d more", len(paths)-len(shown))
	}
	r.o.d.Notify.Emit(ctx, notify.Event{Kind: notify.Unidentified,
		Title:   fmt.Sprintf("%d unidentified files in the library", len(paths)),
		Message: msg, Key: hex.EncodeToString(sum[:8]), Repeat: attentionRepeat})
}

// notifyToken reminds of an AniList token that expires within TokenExpiryWarning.
func (r *runner) notifyToken(ctx context.Context) {
	exp, ok := r.o.d.TokenExpiry(ctx)
	if !ok {
		return
	}
	left := exp.Sub(r.o.d.Now())
	if left > TokenExpiryWarning {
		return
	}
	const renew = " Connect the account again under Settings, Lists, AniList."
	msg := fmt.Sprintf("The AniList token expires on %s (in %d days).",
		exp.Format("2006-01-02"), max(0, int(left.Hours()/24))) + renew
	if left <= 0 {
		msg = "The AniList token expired on " + exp.Format("2006-01-02") + "." + renew
	}
	ev := notify.Event{Kind: notify.TokenExpiry, Title: "AniList token expires soon",
		Message: msg, Key: "anilist", Repeat: tokenExpiryRepeat}
	if base := strings.TrimRight(r.cfg.BaseURL, "/"); base != "" {
		ev.Click = base + "/settings/lists#c-anilist"
		ev.Actions = []notify.Action{{Label: "Open Lists", URL: ev.Click}}
	}
	r.o.d.Notify.Emit(ctx, ev)
}
