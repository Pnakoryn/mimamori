// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
)

const (
	// lowRateLimit is the remaining-requests count under which AniList is flagged.
	lowRateLimit = 10
	// maxFolderProbes caps how many earlier download folders are stat'ed.
	maxFolderProbes = 20
)

func (r *runner) checkAniList(ctx context.Context) {
	// The token of the web UI was laid over the configuration by checkSecrets.
	insts := adapters.DefaultLists(r.cfg)
	if r.o.AniListURL != "" {
		insts[0].Settings["url"] = r.o.AniListURL
	}
	cl, err := adapters.Builtin().Lists.Build(insts[0], provider.Deps{HTTP: r.httpClient(),
		Secrets: func(_ context.Context, name string) (string, error) {
			v, _ := r.cfg.SecretValue(name)
			return v.Reveal(), nil
		}})
	if err != nil {
		r.step(ctx, "anilist token", func(context.Context) Result {
			return paged(fail("The AniList settings are not valid. Correct them under Settings, Lists.", "%v", err), pageAniList, "")
		})
		return
	}
	r.step(ctx, "anilist token", func(ctx context.Context) Result {
		u, err := cl.Viewer(ctx)
		switch {
		case errors.Is(err, provider.ErrUnauthorized):
			return paged(fail("AniList refused the token. Connect again in the AniList form.", "%v; %s", err, r.aniListFlow(ctx)),
				pageAniList, "")
		case err != nil:
			return fail(r.hintFor(err, "AniList", "graphql.anilist.co", "Is this computer online?",
				"Check the connection to graphql.anilist.co."), "%v", err)
		}
		return pass("authenticated as %s (id %s); %s", u.Name, u.ID, r.aniListFlow(ctx))
	})
	r.step(ctx, "anilist rate limit", func(context.Context) Result {
		rem, ok := 0, false
		if rl, has := cl.(interface{ RateLimit() (int, bool) }); has {
			rem, ok = rl.RateLimit()
		}
		switch {
		case !ok:
			return skip("AniList reported no rate-limit information")
		case rem < lowRateLimit:
			return warn("wait a minute before syncing again; avoid other tools hitting AniList from this IP", "only %d requests left in the current window", rem)
		}
		return pass("%d requests left in the current window", rem)
	})
}

// checkLists tests the `[[lists]]` instances (Kitsu, MyAnimeList, ...) with their connection test: the
// token is accepted. Their credentials come from the configuration or the secret store.
func (r *runner) checkLists(ctx context.Context) {
	reg := adapters.Builtin()
	insts, err := adapters.ConfiguredLists(r.cfg, reg.Lists)
	if err != nil {
		r.step(ctx, "lists", func(context.Context) Result {
			return paged(fail("The list settings are not valid. Correct them under Settings, Lists.", "%v", err), pageLists, "")
		})
		return
	}
	deps := provider.Deps{HTTP: r.httpClient(),
		Secrets: func(ctx context.Context, name string) (string, error) {
			return secrets.Value(ctx, r.vault, r.cfg, name)
		}}
	for _, inst := range insts {
		r.step(ctx, "list "+inst.Name, func(ctx context.Context) Result {
			p, err := reg.Lists.Build(inst, deps)
			if err != nil {
				return paged(fail("The settings of "+inst.Name+" are not valid. Correct them under Settings, Lists.", "%v", err),
					pageLists+"#"+listAnchor(inst.Name), "")
			}
			if c, ok := p.(provider.Checker); ok {
				err = c.Check(ctx)
			} else {
				_, err = p.Viewer(ctx)
			}
			switch {
			case errors.Is(err, provider.ErrUnauthorized):
				return fail(inst.Name+" refused the sign-in. Connect the account again in the "+inst.Name+" form.", "%v", err)
			case err != nil:
				return fail(r.hintFor(err, inst.Name, addrOf(inst), "Is this computer online?",
					"Check the connection to the service."), "%v", err)
			}
			return pass("signed in")
		})
	}
}

// checkMediaServers tests the `[[media_servers]]` instances with their connection test: the
// server answers and accepts the API key.
func (r *runner) checkMediaServers(ctx context.Context) {
	reg := adapters.Builtin()
	insts, err := adapters.ConfiguredMediaServers(r.cfg, reg.MediaServers)
	if err != nil {
		r.step(ctx, "media servers", func(context.Context) Result {
			return paged(fail("The media server settings are not valid. Correct them under Settings, Library.", "%v", err), pageMediaServer, "")
		})
		return
	}
	deps := provider.Deps{HTTP: r.httpClient(),
		Secrets: func(ctx context.Context, name string) (string, error) {
			return secrets.Value(ctx, r.vault, r.cfg, name)
		}}
	for _, inst := range insts {
		r.step(ctx, "media server "+inst.Name, func(ctx context.Context) Result {
			s, err := reg.MediaServers.Build(inst, deps)
			if err != nil {
				return paged(fail("The settings of "+inst.Name+" are not valid. Correct them under Settings, Library.", "%v", err), pageMediaServer, "")
			}
			c, ok := s.(provider.Checker)
			if !ok {
				return skip("the adapter has no connection test")
			}
			switch err := c.Check(ctx); {
			case errors.Is(err, provider.ErrUnauthorized):
				return fail(inst.Name+" refused the API key. Enter it again in the "+inst.Name+" form.", "%v", err)
			case err != nil:
				return fail(r.hintFor(err, inst.Name, addrOf(inst), "Is the media server running?",
					"Check the address of the media server."), "%v", err)
			}
			if pr, ok := s.(mediaserver.PlayedReader); ok { // the progress sync's user
				switch played, err := pr.Played(ctx); {
				case errors.Is(err, mediaserver.ErrNoUser):
				case err != nil:
					return warn("check the user of the media server; the progress sync skips until it can read it",
						"user %v: %v", inst.Settings["user"], err)
				default:
					return pass("connected; user %v has %d played items", inst.Settings["user"], len(played))
				}
			}
			return pass("connected")
		})
	}
}

// aniListFlow names the connect flow chosen on the AniList page, for the token check.
func (r *runner) aniListFlow(ctx context.Context) string {
	f, err := anilist.LoadFlow(ctx, r.st)
	if err != nil || f == "" {
		return anilist.FlowName("")
	}
	if f == anilist.FlowCallback {
		if r.cfg.BaseURL == "" {
			return anilist.FlowName(f) + ", but base_url is not set"
		}
		return anilist.FlowName(f) + ", redirect URL " + strings.TrimRight(r.cfg.BaseURL, "/") + anilist.CallbackPath
	}
	return anilist.FlowName(f) + ", redirect URL " + anilist.PinRedirect
}

func (r *runner) checkNyaa(ctx context.Context) {
	r.step(ctx, "nyaa", func(ctx context.Context) Result {
		c, err := nyaa.New(nyaa.Options{
			BaseURL: r.cfg.Nyaa.BaseURL, MinInterval: r.cfg.Nyaa.MinInterval.Std(),
			CacheTTL: -1, MaxRetries: -1, HTTP: r.httpClient(),
		})
		if err != nil {
			return paged(fail("The nyaa address is not valid. Correct Address under Settings, Release sources.", "%v", err), pageNyaa, "")
		}
		rels, err := c.Search(ctx, source.Query{Category: r.cfg.Planner.Category, Filter: r.cfg.Nyaa.Filter})
		var se *source.StatusError
		switch {
		case errors.Is(err, source.ErrBlocked):
			return paged(fail("nyaa.si shows this computer a DDoS protection page. Try again later; if it keeps happening, raise Pause between requests or set Address to a mirror under Settings, Release sources.", "blocked by a protection page"),
				pageNyaa, "")
		case errors.As(err, &se):
			return fail("nyaa.si answered with an error. It may be down; try again later.", "%v", err)
		case err != nil:
			return fail(r.hintFor(err, "nyaa.si", r.cfg.Nyaa.BaseURL, "Is this computer online?",
				"Check the connection to "+r.cfg.Nyaa.BaseURL+"."), "%v", err)
		case len(rels) == 0:
			return paged(warn("nyaa.si answered but listed no releases. Check Category and Filter under Settings, Release sources.", "reachable but the feed is empty"),
				pageNyaa, "")
		}
		return pass("%s reachable, feed returned %d releases", r.cfg.Nyaa.BaseURL, len(rels))
	})
}

// checkClient tests a download client configured by a `[client]` table with its connection
// test, and its path mapping against the library.
func (r *runner) checkClient(ctx context.Context, inst provider.Instance) {
	reg := adapters.Builtin()
	deps := provider.Deps{HTTP: r.httpClient(), DataDir: r.cfg.DataDir,
		Secrets: func(ctx context.Context, name string) (string, error) {
			return secrets.Value(ctx, r.vault, r.cfg, name)
		}}
	if reg.Clients.Validate([]provider.Instance{inst}) == nil {
		if built, err := reg.Clients.Build(inst, deps); err == nil {
			if pr, ok := built.(client.Prober); ok {
				r.checkProbes(ctx, inst, pr)
				return
			}
		}
	}
	name := inst.Name + " login"
	login := r.step(ctx, name, func(ctx context.Context) Result {
		if err := reg.Clients.Validate([]provider.Instance{inst}); err != nil {
			return paged(fail("The settings of "+inst.Name+" are not valid. Correct them under Settings, Download client.", "%v", err), pageClient, "")
		}
		built, err := reg.Clients.Build(inst, deps)
		if err != nil {
			return paged(fail("The settings of "+inst.Name+" are not valid. Correct them under Settings, Download client.", "%v", err), pageClient, "")
		}
		ck, ok := built.(provider.Checker)
		if !ok {
			return skip("the adapter has no connection test")
		}
		switch err := ck.Check(ctx); {
		case errors.Is(err, provider.ErrUnauthorized):
			return fail(inst.Name+" refused the user name or password.", "%v", err)
		case err != nil:
			return fail(r.hintFor(err, inst.Name, addrOf(inst), "Is "+inst.Name+" running, and is its remote interface on?",
				"Check the address of "+inst.Name+", and that its remote interface is on."), "%v", err)
		}
		return pass("connected to %s", built)
	})
	if login.Status == Fail {
		r.step(ctx, "path mapping", func(context.Context) Result { return skip("not connected") })
		return
	}
	r.step(ctx, "path mapping", func(context.Context) Result {
		maps := adapters.ClientPathMap(r.cfg)
		pm := client.NewPathMap(maps)
		root := filepath.Clean(r.cfg.LibraryRoot)
		for _, m := range maps {
			if st, err := os.Stat(m.Local); err != nil || !st.IsDir() {
				return fail(fmt.Sprintf("The folder %s of the folder mapping does not exist on this computer.", m.Local),
					"path_map local %q (remote %q) is not an existing directory", m.Local, m.Remote)
			}
		}
		switch {
		case len(maps) == 0:
			return pass("no path_map, paths go to %s unchanged (fine when it runs on the same filesystem view)", inst.Name)
		case !pm.Maps(root):
			return fail(fmt.Sprintf("The folder mapping does not cover the library %s. Add a row for a folder that contains it, with the path where %s sees that folder.", root, inst.Name),
				"library_root %s is not covered by any path_map entry", root)
		}
		return pass("library_root %s is %s for %s", root, pm.ToRemote(root), inst.Name)
	})
}

// checkProbes shows the self-test of a client that runs in this process (the built-in
// client) as steps: it has no login, and it sees the same paths, so no path mapping either.
func (r *runner) checkProbes(ctx context.Context, inst provider.Instance, pr client.Prober) {
	ctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
	probes := pr.Probes(ctx)
	cancel()
	for _, p := range probes {
		res := Result{Status: Pass, Detail: p.Detail, Hint: p.Hint}
		switch p.Status {
		case client.ProbeWarn:
			res.Status = Warn
		case client.ProbeFail:
			res.Status = Fail
		default:
			// A passing probe passes.
		}
		r.step(ctx, inst.Name+" "+p.Name, func(context.Context) Result { return res })
	}
}

func (r *runner) checkQBittorrent(ctx context.Context) {
	if inst, ok, err := adapters.ParseClient(r.cfg); ok {
		if err != nil {
			r.step(ctx, "client", func(context.Context) Result {
				return paged(fail("The download client settings are not valid. Correct them under Settings, Download client.", "%v", err), pageClient, "")
			})
			return
		}
		r.checkClient(ctx, inst)
		return
	}
	q := r.cfg.QBittorrent
	qb, err := qbittorrent.New(q, r.httpClient())
	if err != nil {
		hint := "Correct the address of the web interface in the qBittorrent form."
		if errors.Is(err, qbittorrent.ErrNotConfigured) {
			hint = "Enter the address of the web interface, the user name and the password in the qBittorrent form."
		}
		r.step(ctx, "qbittorrent login", func(context.Context) Result { return fail(hint, "%v", err) })
		return
	}
	login := r.step(ctx, "qbittorrent login", func(ctx context.Context) Result {
		api, err := qb.Version(ctx)
		if err != nil {
			hint := r.qbitHint(err, q.URL)
			if errors.Is(err, qbittorrent.ErrLogin) {
				hint = "qBittorrent refused the user name or password."
			}
			return fail(hint, "%v", err)
		}
		app, err := qb.AppVersion(ctx)
		if err != nil {
			return fail(r.qbitHint(err, q.URL), "%v", err)
		}
		return pass("logged in to %s as %s: qBittorrent %s, WebUI API %s", q.URL, q.Username, app, api)
	})
	if login.Status != Pass {
		r.step(ctx, "qbittorrent category", func(context.Context) Result { return skip("not logged in") })
		r.step(ctx, "path mapping", func(context.Context) Result { return skip("not logged in") })
		return
	}
	r.step(ctx, "qbittorrent category", func(ctx context.Context) Result {
		if q.Category == "" {
			return pass("no category configured")
		}
		_, exists, err := qb.CategorySavePath(ctx, q.Category)
		switch {
		case err != nil:
			return fail(r.qbitHint(err, q.URL), "%v", err)
		case !exists:
			return pass("category %q does not exist yet; it is created on the first download", q.Category)
		}
		return pass("category %q exists", q.Category)
	})
	r.step(ctx, "path mapping", func(ctx context.Context) Result { return r.pathMapping(ctx, qb) })
}

// qbitHint is the hint for a failed request to qBittorrent's web interface at url.
func (r *runner) qbitHint(err error, url string) string {
	return r.hintFor(err, "qBittorrent", url, "Is qBittorrent running, and is its web interface on?",
		"Check the address of the web interface in the qBittorrent form, and that the web interface is on in qBittorrent.")
}

const pathMapHint = "In the folder mapping of the qBittorrent form, each \"For the client\" path must be the same folder as its \"Here\" folder, as qBittorrent sees it. Check the bind mount into the LXC, and the drive letter or UNC path of a Windows qBittorrent."

// pathMapping verifies, without adding anything to qBittorrent, that the paths it
// reports translate to folders that exist for us. It checks the configured mappings
// locally, the save paths qBittorrent advertises and the save paths of torrents we
// added earlier.
func (r *runner) pathMapping(ctx context.Context, qb *qbittorrent.Client) Result {
	q := r.cfg.QBittorrent
	pm := client.NewPathMap(q.PathMap)
	root := filepath.Clean(r.cfg.LibraryRoot)

	for _, m := range q.PathMap {
		if st, err := os.Stat(m.Local); err != nil || !st.IsDir() {
			return fail(fmt.Sprintf("The \"Here\" folder %s in the folder mapping of the qBittorrent form does not exist on this computer.", m.Local),
				"path_map local %q (remote %q) is not an existing directory", m.Local, m.Remote)
		}
	}
	var notes []string
	switch {
	case len(q.PathMap) == 0:
		notes = append(notes, "no path_map, paths go to qBittorrent unchanged (fine when it runs on the same filesystem view)")
	case !pm.Maps(root):
		return fail(fmt.Sprintf("The folder mapping of the qBittorrent form does not cover the library %s. Add a row whose \"Here\" folder contains it, and as \"For the client\" the path where qBittorrent sees that folder.", root),
			"library_root %s is not covered by any path_map entry, so qBittorrent would be given the same path", root)
	default:
		notes = append(notes, fmt.Sprintf("library_root %s is %s for qBittorrent", root, pm.ToRemote(root)))
	}

	var problems []string
	probe := func(what, remote string) {
		if remote == "" {
			return
		}
		local := pm.ToLocal(remote)
		if !within(local, root) {
			notes = append(notes, fmt.Sprintf("%s %s is outside the library (fine, downloads pass explicit paths)", what, remote))
			return
		}
		if st, err := os.Stat(local); err != nil || !st.IsDir() {
			problems = append(problems, fmt.Sprintf("%s %s maps to %s, which does not exist here", what, remote, local))
			return
		}
		notes = append(notes, fmt.Sprintf("%s %s maps to %s", what, remote, local))
	}
	def, err := qb.DefaultSavePath(ctx)
	if err != nil {
		return fail("check the qBittorrent WebUI", "%v", err)
	}
	probe("default save path", def)
	// A Windows qBittorrent reports drive or UNC paths; a mapping whose remote side is in
	// the other style would hand it paths it cannot use (and the reverse).
	var mismatch []string
	if def != "" {
		for _, m := range q.PathMap {
			if windowsStyle(def) != windowsStyle(m.Remote) {
				mismatch = append(mismatch, fmt.Sprintf("qBittorrent's default save path %s is %s-style but path_map remote %s is %s-style",
					def, styleName(def), m.Remote, styleName(m.Remote)))
			}
		}
	}
	if q.Category != "" {
		sp, exists, err := qb.CategorySavePath(ctx, q.Category)
		if err != nil {
			return fail(r.qbitHint(err, q.URL), "%v", err)
		}
		if exists {
			probe("category save path", sp)
		}
	}
	// Folders of torrents we added earlier are the strongest evidence.
	ts, err := qb.List(ctx, client.Tag)
	if err != nil {
		return fail("check the qBittorrent WebUI", "%v", err)
	}
	seen := map[string]bool{}
	var dirs []string
	for _, t := range ts {
		if t.SavePath != "" && !seen[t.SavePath] {
			seen[t.SavePath] = true
			dirs = append(dirs, t.SavePath)
		}
	}
	sort.Strings(dirs)
	if len(dirs) > maxFolderProbes {
		dirs = dirs[:maxFolderProbes]
	}
	for _, d := range dirs {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			problems = append(problems, fmt.Sprintf("folder %s of an earlier download does not exist here", d))
		}
	}
	if len(dirs) > 0 {
		notes = append(notes, fmt.Sprintf("%d folders of earlier downloads exist", len(dirs)))
	}
	if len(problems) > 0 {
		return fail(pathMapHint, "%s", strings.Join(problems, "; "))
	}
	if len(mismatch) > 0 {
		return warn("The \"For the client\" paths in the folder mapping of the qBittorrent form are in another style than qBittorrent's own save path. If qBittorrent runs on Windows, enter its drive or UNC path there, such as Z:\\Anime.",
			"%s", strings.Join(append(mismatch, notes...), "; "))
	}
	return pass("%s", strings.Join(notes, "; "))
}

// windowsStyle reports whether a path reported by or sent to the download client uses
// Windows syntax: a drive letter or backslashes (which also covers UNC paths).
func windowsStyle(p string) bool {
	return strings.Contains(p, `\`) || (len(p) >= 2 && p[1] == ':' &&
		(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z'))
}

func styleName(p string) string {
	if windowsStyle(p) {
		return "Windows"
	}
	return "POSIX"
}

// within reports whether p is root or below it.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
