// SPDX-License-Identifier: GPL-3.0-or-later

// Package offline is the metadata adapter over manami-project's anime-offline-database
// (https://github.com/manami-project/anime-offline-database): titles, synonyms, the episode
// count, the type and the IDs at AniList, MyAnimeList, Kitsu and AniDB of about 40,000
// anime, without a single API request per lookup.
//
// Licence. The database is made available under the Open Database License v1.0 (ODbL) and
// its contents under the Database Contents License v1.0 (DbCL). This adapter downloads the
// file at run time and keeps it unchanged in the data directory (a copy that is neither
// shipped with the binary nor altered), so the attribution is the notice in
// docs/ADAPTERS.md and in the UI's adapter list: "Contains information from
// anime-offline-database by manami-project, made available under the ODbL v1.0". The
// derived cross-reference table embedded for the ID mapping (internal/idmap) carries its
// own notice.
//
// Memory. The file is about 60 MB, far too much to parse into memory on a small container.
// The adapter streams it once to build an index (the IDs of each entry and where its line
// is, a few megabytes) and reads single lines when asked. Only entries with an AniList ID are
// served, because the catalog's series are keyed by it; the others have no use yet.
package offline

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "offline"`). The adapter is a singleton, so the
// instance is named the same.
const Type = "offline"

// Notice is the attribution the ODbL asks for.
const Notice = "Contains information from anime-offline-database by manami-project " +
	"(https://github.com/manami-project/anime-offline-database), made available under the " +
	"Open Database License v1.0 (https://opendatacommons.org/licenses/odbl/1-0/); its contents " +
	"under the Database Contents License v1.0."

const (
	// FileName is the downloaded database inside the instance's folder of the data directory.
	FileName = "anime-offline-database.jsonl"
	// DefaultMaxAge is how old the file may get; upstream releases weekly.
	DefaultMaxAge = 7 * 24 * time.Hour
	// retryAfter spaces download attempts after a failure, so a service down for a day
	// does not make every lookup wait for the network.
	retryAfter = time.Hour
	maxBody    = 256 << 20 // about 62 MB in 2026
	// DefaultMinEntries guards against a truncated or wrong file replacing a good copy.
	DefaultMinEntries = 10000
)

// settings are the keys of an instance.
type settings struct {
	// URL is the JSON Lines release; empty is the latest upstream release.
	URL string `toml:"url"`
	// Path uses a database file that someone else keeps up to date, and never downloads.
	Path string `toml:"path"`
}

// Adapter declares the offline database: no credentials, one instance.
func Adapter() metadata.Adapter {
	return metadata.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindMetadata,
			Type:        Type,
			DisplayName: "Offline anime database (manami-project)",
			APIVersion:  metadata.APIVersion,
			Singleton:   true,
		},
		New: func(inst provider.Instance, d provider.Deps) (metadata.Provider, error) {
			var s settings
			if err := inst.Decode(&s); err != nil {
				return nil, err
			}
			o := Options{Name: inst.Name, URL: s.URL, Path: s.Path, HTTP: d.HTTP, Now: d.Now, Log: d.Log}
			if s.Path == "" && d.DataDir != "" {
				o.Path = filepath.Join(d.DataDir, inst.Name, FileName)
				o.Download = true
			} else if s.Path == "" {
				return nil, fmt.Errorf("%s: no data directory to keep the database in; set path", inst)
			}
			return New(o), nil
		},
	}
}

// Options configure a Provider.
type Options struct {
	Name string // the instance name; Type when empty
	// Path is the database file.
	Path string
	// Download fetches Path from URL when it is missing or older than MaxAge.
	Download bool
	URL      string // default idmap.DefaultOfflineURL
	MaxAge   time.Duration
	HTTP     *http.Client
	Now      func() time.Time
	Log      *slog.Logger
	// MinEntries is the fewest entries a downloaded file must have (DefaultMinEntries).
	MinEntries int
}

// Provider is the metadata.Provider over the database file.
type Provider struct {
	opts Options

	mu          sync.Mutex // guards the fields below; held while the file is refreshed or indexed
	idx         *index
	lastAttempt time.Time
}

var (
	_ metadata.Provider = (*Provider)(nil)
	_ provider.Checker  = (*Provider)(nil)
)

// New returns a Provider. Nothing is read or fetched until the first lookup.
func New(o Options) *Provider {
	if o.Name == "" {
		o.Name = Type
	}
	if o.URL == "" {
		o.URL = idmap.DefaultOfflineURL
	}
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.MinEntries <= 0 {
		o.MinEntries = DefaultMinEntries
	}
	return &Provider{opts: o}
}

// Name is the instance name.
func (p *Provider) Name() string { return p.opts.Name }

// Namespace is anilist: entries are served under their AniList ID.
func (p *Provider) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities say the database has titles with synonyms, episodes and the type, but no airing data and no
// relations; it resolves every namespace its sources give.
func (p *Provider) Capabilities() metadata.Capabilities {
	return metadata.Capabilities{Synonyms: true,
		Namespaces: []provider.Namespace{provider.NSAniList, provider.NSMAL, provider.NSKitsu, provider.NSAniDB}}
}

// Check makes sure there is a readable database (downloading it when needed).
func (p *Provider) Check(ctx context.Context) error {
	_, f, err := p.open(ctx)
	if err == nil {
		_ = f.Close()
	}
	return err
}

// Lookup returns the entries with the given AniList, MyAnimeList, Kitsu or AniDB IDs.
func (p *Provider) Lookup(ctx context.Context, ids []provider.ExternalID) ([]metadata.Media, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	idx, f, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var found []int32
	seen := map[int32]bool{}
	for _, id := range ids {
		if i, ok := idx.find(id); ok && !seen[i] {
			seen[i] = true
			found = append(found, i)
		}
	}
	if len(found) == 0 {
		return nil, nil
	}
	out := make([]metadata.Media, 0, len(found))
	for _, i := range found {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := make([]byte, idx.lens[i])
		if _, err := f.ReadAt(line, idx.offs[i]); err != nil {
			return nil, fmt.Errorf("offline database: %s changed while it was read: %w", p.opts.Path, err)
		}
		m, ok := toMedia(line)
		if !ok {
			continue
		}
		m.IDs = slices.DeleteFunc(m.IDs, func(id provider.ExternalID) bool {
			k, ok := keyOf(id)
			return !ok || idx.ids[k] != i // another entry claims it too
		})
		if err := m.Check(); err != nil {
			continue // an entry that cannot be used is as good as unknown
		}
		out = append(out, m)
	}
	return out, nil
}

// entry is the part of a line of the database the adapter reads.
type entry struct {
	Sources  []string `json:"sources"`
	Title    string   `json:"title"`
	Type     string   `json:"type"`
	Episodes int      `json:"episodes"`
	Status   string   `json:"status"`
	Season   struct {
		Year int `json:"year"`
	} `json:"animeSeason"`
	Synonyms []string `json:"synonyms"`
}

func toMedia(line []byte) (metadata.Media, bool) {
	var e entry
	if err := json.Unmarshal(line, &e); err != nil {
		return metadata.Media{}, false
	}
	ids := idmap.SourceIDs(e.Sources)
	al, ok := ids.Get(provider.NSAniList)
	if !ok {
		return metadata.Media{}, false
	}
	m := metadata.Media{
		ID:       provider.ExternalID{Namespace: provider.NSAniList, ID: al},
		IDs:      ids,
		Episodes: max(e.Episodes, 0),
		Year:     max(e.Season.Year, 0),
	}
	seen := map[string]bool{}
	add := func(text string, kind metadata.TitleKind) {
		text = strings.TrimSpace(text)
		if key := strings.ToLower(text); text != "" && !seen[key] {
			seen[key] = true
			m.Titles = append(m.Titles, metadata.Title{Text: text, Kind: kind})
		}
	}
	add(e.Title, metadata.TitleRomaji)
	for _, s := range e.Synonyms {
		add(s, metadata.TitleSynonym)
	}
	switch e.Type {
	case "TV":
		m.Format = metadata.FormatTV
	case "MOVIE":
		m.Format = metadata.FormatMovie
	case "OVA":
		m.Format = metadata.FormatOVA
	case "ONA":
		m.Format = metadata.FormatONA
	case "SPECIAL":
		m.Format = metadata.FormatSpecial
	}
	switch e.Status {
	case "FINISHED":
		m.Status = metadata.StatusFinished
	case "ONGOING":
		m.Status = metadata.StatusReleasing
	case "UPCOMING":
		m.Status = metadata.StatusNotYetReleased
	}
	return m, true
}

// index says where the entries with an AniList ID are in the file.
type index struct {
	size, mtime int64 // of the file it was built from
	updated     string
	offs        []int64
	lens        []int32
	ids         map[idKey]int32 // -1: claimed by several entries
}

// idKey is an ID of a namespace the database knows, compactly.
type idKey struct {
	ns uint8
	id uint32
}

var namespaces = []provider.Namespace{provider.NSAniList, provider.NSMAL, provider.NSKitsu, provider.NSAniDB}

func keyOf(id provider.ExternalID) (idKey, bool) {
	for i, ns := range namespaces {
		if ns == id.Namespace {
			n, err := strconv.ParseUint(id.ID, 10, 32)
			return idKey{uint8(i), uint32(n)}, err == nil && n > 0
		}
	}
	return idKey{}, false
}

func (x *index) find(id provider.ExternalID) (int32, bool) {
	k, ok := keyOf(id)
	if !ok {
		return 0, false
	}
	i, ok := x.ids[k]
	return i, ok && i >= 0
}

// buildIndex streams the file: a header naming the ODbL, then one anime per line.
func buildIndex(f *os.File, st os.FileInfo) (*index, error) {
	x := &index{size: st.Size(), mtime: st.ModTime().UnixNano(), ids: map[idKey]int32{}}
	r := bufio.NewReaderSize(f, 256<<10)
	var off int64
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		start := off
		off += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if n == 1 {
				var h struct {
					License    *struct{ Name string } `json:"license"`
					LastUpdate string                 `json:"lastUpdate"`
				}
				if err := json.Unmarshal(trimmed, &h); err != nil {
					return nil, fmt.Errorf("line 1: %w", err)
				}
				if h.License == nil || !strings.Contains(h.License.Name, "ODbL") {
					return nil, errors.New("the header does not name the ODbL licence")
				}
				x.updated = h.LastUpdate
			} else {
				var e struct {
					Sources []string `json:"sources"`
				}
				if err := json.Unmarshal(trimmed, &e); err != nil {
					return nil, fmt.Errorf("line %d: %w", n, err)
				}
				ids := idmap.SourceIDs(e.Sources)
				if _, ok := ids.Get(provider.NSAniList); ok && len(line) < 1<<30 {
					i := int32(len(x.offs)) //nolint:gosec // G115: entry count of the offline database stays far below 2^31
					x.offs = append(x.offs, start)
					x.lens = append(x.lens, int32(len(line))) //nolint:gosec // G115: len(line) checked < 1<<30 above
					for _, id := range ids {
						if k, ok := keyOf(id); ok {
							if _, dup := x.ids[k]; dup {
								x.ids[k] = -1
							} else {
								x.ids[k] = i
							}
						}
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if x.updated == "" {
		return nil, errors.New("no header")
	}
	return x, nil
}

// open returns the index and the database file it was built from, refreshing the file when
// it is missing or stale and rebuilding the index when the file changed. The caller closes
// the file; holding it keeps the offsets valid even if a refresh replaces the file.
func (p *Provider) open(ctx context.Context) (*index, *os.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	st, statErr := os.Stat(p.opts.Path)
	if p.opts.Download && p.opts.URL != "" {
		stale := statErr != nil || p.opts.Now().Sub(st.ModTime()) >= p.opts.MaxAge
		if stale && p.opts.Now().Sub(p.lastAttempt) >= retryAfter {
			p.lastAttempt = p.opts.Now()
			if err := p.download(ctx); err != nil {
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				if statErr != nil {
					return nil, nil, err
				}
				p.opts.Log.Warn("offline database: refresh failed, using the copy on disk", "err", err)
			}
		}
	}
	f, err := os.Open(p.opts.Path)
	if err != nil {
		if p.opts.Download && errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("offline database: not downloaded yet: %w", err)
		}
		return nil, nil, fmt.Errorf("offline database: %w", err)
	}
	st, err = f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("offline database: %w", err)
	}
	if x := p.idx; x != nil && x.size == st.Size() && x.mtime == st.ModTime().UnixNano() {
		return x, f, nil
	}
	x, err := buildIndex(f, st)
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("offline database %s: %w", p.opts.Path, err)
	}
	p.idx = x
	return x, f, nil
}

// download fetches the database next to its final place, checks it and moves it in. The
// previous copy stays when anything goes wrong.
func (p *Provider) download(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.opts.URL, nil)
	if err != nil {
		return fmt.Errorf("offline database: %w", err)
	}
	resp, err := p.opts.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("offline database: fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("offline database: fetch: unexpected status %s", resp.Status)
	}
	dir := filepath.Dir(p.opts.Path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("offline database: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "download-*.tmp")
	if err != nil {
		return fmt.Errorf("offline database: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxBody+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("offline database: fetch: %w", err)
	}
	if n > maxBody {
		return errors.New("offline database: the download is larger than expected")
	}
	f, err := os.Open(tmp.Name())
	if err != nil {
		return fmt.Errorf("offline database: %w", err)
	}
	st, err := f.Stat()
	var x *index
	if err == nil {
		x, err = buildIndex(f, st)
	}
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("offline database: downloaded file: %w", err)
	}
	if len(x.offs) < p.opts.MinEntries {
		return fmt.Errorf("offline database: downloaded file has only %d entries", len(x.offs))
	}
	if err := os.Rename(tmp.Name(), p.opts.Path); err != nil {
		return fmt.Errorf("offline database: %w", err)
	}
	return nil
}
