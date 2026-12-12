// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// The download canary (docs/DESIGN.md §4.2.12) proves that a release would reach the
// download client the way Dispatch hands it over, without downloading anything: the torrent
// is added stopped, with its own tag and category, into a hidden folder of the library, is
// checked in the client's list and is removed with its data before Canary returns.

// CanaryTag is the only tag of a canary torrent, and its category. It is not client.Tag, so
// Track never adopts a canary torrent and Dispatch never sees one.
const CanaryTag = "mimamori-canary"

// CanaryFolder is the folder below library_root (and download_dir) canary torrents are saved
// to. The scanner skips hidden folders, and a torrent saved there can never share a file
// with the library, so removing it with its data cannot touch an episode.
const CanaryFolder = ".mimamori-canary"

// ErrCanaryConflict means the client holds the release already: the canary refuses to add
// it, because removing it afterwards would remove the user's torrent.
var ErrCanaryConflict = errors.New("canary: the download client holds this release already")

// ErrCanaryPicksDisabled means a canary was asked for a real release. Until real releases
// are proven to add stopped on every client version, the canary adds only the
// self-generated test torrent, which has no trackers and no peers: even a client that
// started it could transfer nothing.
var ErrCanaryPicksDisabled = errors.New("canary: only the self-generated test torrent is allowed (real picks are disabled)")

// CanaryTarget is the release a canary adds: the self-generated test torrent (see
// NewTestTorrent), or a pick of a plan when CanaryOptions.AllowPicks is set.
type CanaryTarget struct {
	SeriesID int64
	InfoHash string
	Title    string
	// Link is the .torrent URL; empty adds a magnet link of InfoHash (and Magnet when set).
	Link   string
	Magnet string
	// Source names the release's source, which may resolve Link (source.LinkResolver).
	Source string
	// File is the .torrent file, uploaded instead of a link when set.
	File []byte
	// test is set only by NewTestTorrent, so no other package can pass a release off as the
	// test torrent.
	test bool
}

// CanaryOptions tune the waiting of Canary; zero values pick the defaults.
type CanaryOptions struct {
	// Wait is how long the torrent may take to show up in, and to leave, the client's list
	// (default 30 s each); Poll is the interval between listings (default 500 ms).
	Wait, Poll time.Duration
	// AllowPicks lets a canary add a real pick. Nothing sets it outside tests until real
	// releases are proven to add stopped; without it only the test torrent goes.
	AllowPicks bool
}

// CanaryCheck is one verification of a canary.
type CanaryCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// CanaryTorrent is what the client listed for the canary.
type CanaryTorrent struct {
	Hash       string   `json:"hash"`
	Name       string   `json:"name"`
	SavePath   string   `json:"save_path"`
	Category   string   `json:"category"`
	Tags       []string `json:"tags"`
	Stopped    bool     `json:"stopped"`
	Progress   float64  `json:"progress"`
	Downloaded int64    `json:"downloaded"`
	// ClientState is the client's own name of the state (qBittorrent's "stoppedDL", ...).
	ClientState string `json:"client_state,omitempty"`
}

// CanaryResult is the outcome of Canary. OK is set when every check passed.
type CanaryResult struct {
	Source   string `json:"source"` // "pick" or "test"
	SeriesID int64  `json:"series_id,omitempty"`
	InfoHash string `json:"infohash"`
	Title    string `json:"title"`
	// SeriesFolder is where Dispatch would save the release (local path); SavePath is the
	// canary's folder (local) and RemoteSavePath that folder as the client sees it.
	SeriesFolder   string         `json:"series_folder,omitempty"`
	SavePath       string         `json:"save_path"`
	RemoteSavePath string         `json:"remote_save_path"`
	Listed         *CanaryTorrent `json:"listed,omitempty"`
	// Leftovers are canary torrents of an earlier, interrupted canary that were removed first.
	Leftovers []string      `json:"leftovers_removed"`
	Checks    []CanaryCheck `json:"checks"`
	OK        bool          `json:"ok"`
	Duration  time.Duration `json:"-"`
	Ms        int64         `json:"ms"`
}

func (r *CanaryResult) check(name string, ok bool, format string, args ...any) {
	r.Checks = append(r.Checks, CanaryCheck{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
}

// NewTestTorrent returns the throw-away torrent of a canary: a random 1 KiB payload that
// exists nowhere, without trackers, as a .torrent file (and a magnet link for reports). The
// canary uploads the file, so the client has its metadata at once and the add completes in
// the request. Stopped, the client never contacts anyone for it; started, it would find no
// tracker and no peer.
func NewTestTorrent() (CanaryTarget, error) {
	payload := make([]byte, 1024)
	suffix := make([]byte, 4)
	if _, err := rand.Read(payload); err != nil {
		return CanaryTarget{}, err
	}
	if _, err := rand.Read(suffix); err != nil {
		return CanaryTarget{}, err
	}
	name := CanaryTag + "-" + hex.EncodeToString(suffix) + ".bin"
	piece := sha1.Sum(payload) //nolint:gosec // see import
	// Bencoded info dictionary, keys in sorted order.
	info := fmt.Sprintf("d6:lengthi%de4:name%d:%s12:piece lengthi16384e6:pieces20:%se", len(payload), len(name), name, piece[:])
	sum := sha1.Sum([]byte(info)) //nolint:gosec // see import
	h := hex.EncodeToString(sum[:])
	return CanaryTarget{InfoHash: h, Title: name, Magnet: "magnet:?xt=urn:btih:" + h + "&dn=" + name,
		File: []byte("d4:info" + info + "e"), test: true}, nil
}

// Canary adds target to the client like Dispatch would, but stopped, tagged and categorised
// CanaryTag only, and saved below CanaryFolder; checks that the client lists it there,
// stopped, with nothing downloaded; and removes it with its data. Whatever happens after the
// add, the torrent is removed before Canary returns, and the store is never written: no
// download row, ledger entry or decision. It ignores dry_run and approve mode, which is
// safe only because of all that.
//
// An error means the canary could not run (no client, the client already holds the release,
// the add failed); a failed check is reported in the result.
func (d *Dispatcher) Canary(ctx context.Context, target CanaryTarget, o CanaryOptions) (*CanaryResult, error) {
	mu.Lock()
	defer mu.Unlock()
	if o.Wait <= 0 {
		o.Wait = 30 * time.Second
	}
	if o.Poll <= 0 {
		o.Poll = 500 * time.Millisecond
	}
	start := time.Now()
	hash := strings.ToLower(target.InfoHash)
	res := &CanaryResult{Source: "pick", SeriesID: target.SeriesID, InfoHash: hash, Title: target.Title,
		Leftovers: []string{}, Checks: []CanaryCheck{}}
	if target.test {
		res.Source = "test"
	} else if !o.AllowPicks {
		return nil, ErrCanaryPicksDisabled
	}
	if d.dl == nil {
		return nil, errors.New("canary: no download client configured")
	}
	if len(hash) != 40 || strings.Trim(hash, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("canary: %q is not a hex info hash", target.InfoHash)
	}
	if d.opts.Root == "" {
		return nil, errors.New("canary: library_root is not set")
	}

	all, err := d.dl.List(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("canary: list client: %w", err)
	}
	for _, t := range all {
		if strings.EqualFold(t.Hash, hash) {
			return nil, ErrCanaryConflict
		}
	}
	// Leftovers of an interrupted canary: only torrents that carry nothing but our marks.
	for _, t := range all {
		if isCanary(t) {
			if err := d.dl.Remove(ctx, t.Hash, true); err != nil {
				return nil, fmt.Errorf("canary: remove the leftover %s: %w", t.Hash, err)
			}
			res.Leftovers = append(res.Leftovers, strings.ToLower(t.Hash))
		}
	}

	dir := filepath.Join(d.opts.Root, CanaryFolder)
	if !target.test {
		res.SeriesFolder = d.plannedFolder(ctx, target.SeriesID)
		if res.SeriesFolder == "" {
			return nil, fmt.Errorf("canary: unknown series %d", target.SeriesID)
		}
		rel, err := filepath.Rel(d.opts.Root, res.SeriesFolder)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return nil, fmt.Errorf("canary: series folder %q is not inside library_root", res.SeriesFolder)
		}
		dir = filepath.Join(dir, rel)
	}
	var downloadDir string
	if d.opts.DownloadDir != "" {
		downloadDir = filepath.Join(d.opts.DownloadDir, CanaryFolder)
	}
	at := addTarget{SeriesID: target.SeriesID, Title: target.Title, Link: target.Link, Source: target.Source}
	req := d.addRequest(at, hash, dir, downloadDir)
	if err := resolveLink(ctx, at, &req); err != nil {
		return nil, fmt.Errorf("canary: %w", err)
	}
	if target.Link == "" && target.Magnet != "" {
		req.Magnet = target.Magnet
	}
	if len(target.File) > 0 {
		req.TorrentFile, req.URL, req.Magnet = target.File, "", ""
	}
	req.InfoHash = hash
	req.Category, req.Tags, req.Paused = CanaryTag, []string{CanaryTag}, true
	res.SavePath = req.SavePath
	res.RemoteSavePath = req.SavePath
	if pm, ok := d.dl.(interface{ RemotePath(string) string }); ok {
		res.RemoteSavePath = pm.RemotePath(req.SavePath)
	}

	d.opts.Log.Info("canary: adding stopped", "title", target.Title, "hash", hash, "path", req.SavePath)
	addErr := d.dl.Add(ctx, req)
	if addErr != nil && !errors.Is(addErr, client.ErrNotStopped) {
		// A rejected add may still have left the torrent behind: remove it all the same.
		d.removeCanary(ctx, hash, o, res, req)
		return nil, fmt.Errorf("canary: add to client: %w", addErr)
	}
	defer func() {
		d.removeCanary(ctx, hash, o, res, req)
		res.OK = !slices.ContainsFunc(res.Checks, func(c CanaryCheck) bool { return !c.OK })
		res.Duration = time.Since(start)
		res.Ms = res.Duration.Milliseconds()
	}()
	if addErr != nil {
		// The client could not stop it: that is the canary's finding, and the deferred
		// removal takes it out again.
		res.check("stopped", false, "%v", addErr)
		return res, nil
	}

	t, err := d.waitListed(ctx, hash, o)
	if err != nil || t == nil {
		why := "not listed within " + o.Wait.String()
		if err != nil {
			why = err.Error()
		}
		res.check("listed", false, "the client does not list %s with tag %s: %s", hash, CanaryTag, why)
		return res, nil
	}
	res.Listed = &CanaryTorrent{Hash: strings.ToLower(t.Hash), Name: t.Name, SavePath: t.SavePath, Category: t.Category,
		Tags: t.Tags, Stopped: t.Stopped, Progress: t.Progress, Downloaded: t.Downloaded, ClientState: t.ClientState}
	res.check("listed", true, "listed as %q", t.Name)
	res.check("save path", samePath(t.SavePath, req.SavePath), "client save path %q (as mapped back), expected %q", t.SavePath, req.SavePath)
	res.check("tags", slices.Contains(t.Tags, CanaryTag) && !slices.Contains(t.Tags, client.Tag),
		"tags %v: must carry %s and not %s", t.Tags, CanaryTag, client.Tag)
	res.check("category", t.Category == CanaryTag, "category %q, expected %q", t.Category, CanaryTag)
	res.check("stopped", t.Stopped, "stopped=%v (state %s, client state %s)", t.Stopped, t.State, orNone(t.ClientState))
	res.check("nothing transferred", t.Downloaded == 0 && t.Progress == 0,
		"downloaded %d bytes, progress %.3f", t.Downloaded, t.Progress)
	return res, nil
}

// removeCanary removes the canary torrent with its data, waits until the client no longer
// lists it and removes the canary folders when they are empty. It runs even when ctx ended.
func (d *Dispatcher) removeCanary(ctx context.Context, hash string, o CanaryOptions, res *CanaryResult, req client.AddRequest) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.Wait+10*time.Second)
	defer cancel()
	if err := d.dl.Remove(ctx, hash, true); err != nil {
		res.check("removed", false, "remove %s: %v", hash, err)
		return
	}
	gone := false
	for deadline := time.Now().Add(o.Wait); ; {
		ts, err := d.dl.List(ctx, CanaryTag)
		if err == nil && !slices.ContainsFunc(ts, func(t client.Torrent) bool { return strings.EqualFold(t.Hash, hash) }) {
			gone = true
			break
		}
		if time.Now().After(deadline) || sleepCtx(ctx, o.Poll) != nil {
			break
		}
	}
	res.check("removed", gone, "removed with its data: %v", gone)
	for _, dir := range []string{req.SavePath, req.DownloadDir} {
		if dir == "" {
			continue
		}
		if err := removeEmptyUpTo(dir, filepath.Dir(d.canaryBase(dir))); err != nil {
			res.check("folder", false, "canary folder %s: %v", dir, err)
		}
	}
}

// canaryBase returns the CanaryFolder that dir lies in.
func (d *Dispatcher) canaryBase(dir string) string {
	for p := dir; ; p = filepath.Dir(p) {
		if filepath.Base(p) == CanaryFolder {
			return p
		}
		if filepath.Dir(p) == p {
			return dir
		}
	}
}

// removeEmptyUpTo removes dir and its parents while they are empty, stopping at stop (which
// stays). A folder that does not exist is fine; one that is not empty is an error.
func removeEmptyUpTo(dir, stop string) error {
	for p := dir; p != stop && len(p) > len(stop); p = filepath.Dir(p) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			if entries, rerr := os.ReadDir(p); rerr == nil && len(entries) > 0 {
				return fmt.Errorf("not empty after the removal (%d entries)", len(entries))
			}
			return err
		}
	}
	return nil
}

func (d *Dispatcher) waitListed(ctx context.Context, hash string, o CanaryOptions) (*client.Torrent, error) {
	for deadline := time.Now().Add(o.Wait); ; {
		ts, err := d.dl.List(ctx, CanaryTag)
		if err != nil {
			return nil, err
		}
		for i := range ts {
			if strings.EqualFold(ts[i].Hash, hash) {
				return &ts[i], nil
			}
		}
		if time.Now().After(deadline) {
			return nil, nil
		}
		if err := sleepCtx(ctx, o.Poll); err != nil {
			return nil, err
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// isCanary reports a torrent a canary added: tag and category CanaryTag, no other tag.
func isCanary(t client.Torrent) bool {
	return t.Category == CanaryTag && len(t.Tags) == 1 && t.Tags[0] == CanaryTag
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}

// samePath compares two local paths in either separator style, ignoring case for Windows paths.
func samePath(a, b string) bool {
	norm := func(s string) string {
		win := strings.Contains(s, `\`) || (len(s) > 1 && s[1] == ':')
		s = strings.TrimRight(strings.ReplaceAll(s, `\`, "/"), "/")
		if win {
			s = strings.ToLower(s)
		}
		return s
	}
	return norm(a) == norm(b)
}
