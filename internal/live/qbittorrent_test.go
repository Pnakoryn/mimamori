// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
)

// testTorrent is a throw-away torrent: a random 1 KiB payload that exists only here. It has
// no tracker and no peer anywhere, and is added stopped, so qBittorrent never contacts
// anyone for it and nothing can transfer.
type testTorrent struct {
	Name   string
	Hash   string // lower-case hex info hash
	Magnet string
	File   []byte // the .torrent file
}

func newTestTorrent(t *testing.T) testTorrent {
	t.Helper()
	payload := make([]byte, 1024)
	suffix := make([]byte, 4)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := "mimamori-e2e-" + hex.EncodeToString(suffix) + ".bin"
	piece := sha1.Sum(payload) //nolint:gosec // see import
	// Bencoded info dictionary, keys in sorted order.
	info := fmt.Sprintf("d6:lengthi%de4:name%d:%s12:piece lengthi16384e6:pieces20:%se", len(payload), len(name), name, piece[:])
	sum := sha1.Sum([]byte(info)) //nolint:gosec // see import
	h := hex.EncodeToString(sum[:])
	return testTorrent{Name: name, Hash: h, Magnet: "magnet:?xt=urn:btih:" + h + "&dn=" + name,
		File: []byte("d4:info" + info + "e")}
}

// TestQBittorrent logs in, then adds self-generated test torrents stopped and
// removes them with their data:
//
//   - "raw": an upload with only the add fields (paused, stopped), no explicit stop. It
//     records what this qBittorrent reports for such an add and fails only if anything
//     transferred; whether the flag holds is logged, since the client does not rely on it.
//   - "file" and "magnet": client.Add with Paused, the way the canary adds. It must return
//     once qBittorrent lists the torrent stopped, and the torrent must stay stopped with
//     nothing downloaded.
func TestQBittorrent(t *testing.T) {
	e := loadEnv(t)
	if e.QBitURL == "" || e.QBitUser == "" || e.QBitPassword == "" {
		t.Skip("E2E_QBIT_URL, E2E_QBIT_USER and E2E_QBIT_PASSWORD (or *_FILE) not all set")
	}
	cfg := config.QBittorrent{
		URL: e.QBitURL, Username: e.QBitUser, Password: config.Secret(e.QBitPassword),
		Category: Category,
	}
	var localDir string // our test folder as mimamori sees it
	if e.QBitPathMap != "" {
		if err := cfg.PathMap.SetEnv(e.QBitPathMap); err != nil || len(cfg.PathMap) == 0 {
			fatalf(t, e, "E2E_QBIT_PATH_MAP: %v", err)
		}
		local := cfg.PathMap[0].Local
		if strings.Contains(local, `\`) {
			localDir = strings.TrimRight(local, `\`) + `\` + Folder
		} else {
			localDir = strings.TrimRight(local, "/") + "/" + Folder
		}
	}
	qb, err := qbittorrent.New(cfg, nil)
	if err != nil {
		fatalf(t, e, "%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	api, err := qb.Version(ctx)
	if err != nil {
		fatalf(t, e, "login/WebUI API version: %v", err)
	}
	app, err := qb.AppVersion(ctx)
	if err != nil {
		fatalf(t, e, "app version: %v", err)
	}
	logf(t, e, "logged in to %s as %s: qBittorrent %s, WebUI API %s", e.QBitURL, e.QBitUser, app, api)

	wantLocal := localDir
	if wantLocal == "" {
		wantLocal = e.QBitSavePath // no path map: passed through unchanged
	}
	if wantLocal == "" {
		t.Skip("no E2E_QBIT_PATH_MAP or E2E_QBIT_SAVE_PATH: no safe save path for the test torrent")
	}

	// Cleanup always runs. It only ever removes torrents that carry our tag AND are named
	// like ours, and it fails the run if anything is left.
	removeOurs := func(ctx context.Context) {
		ts, err := qb.List(ctx, Tag)
		if err != nil {
			errorf(t, e, "cleanup: listing: %v", err)
			return
		}
		for _, x := range ts {
			if !strings.HasPrefix(x.Name, "mimamori-e2e-") {
				errorf(t, e, "cleanup: torrent %q carries tag %s but is not ours; left alone", x.Name, Tag)
				continue
			}
			if err := qb.Remove(ctx, x.Hash, true); err != nil {
				errorf(t, e, "cleanup: removing %s: %v", x.Hash, err)
			}
		}
	}
	t.Cleanup(func() {
		cctx, ccancel := cleanupCtx()
		defer ccancel()
		removeOurs(cctx)
		// Removal is asynchronous in qBittorrent; give it a moment before judging.
		deadline := time.Now().Add(10 * time.Second)
		for {
			ts, err := qb.List(cctx, Tag)
			if err != nil {
				errorf(t, e, "cleanup: verifying: %v", err)
				return
			}
			if len(ts) == 0 {
				return
			}
			if time.Now().After(deadline) {
				errorf(t, e, "LEFTOVER: %d torrent(s) with tag %s remain in qBittorrent", len(ts), Tag)
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	})
	removeOurs(ctx) // leftovers of an earlier crashed run

	// watch lists hash for d and returns the states seen in order (repeats folded), failing
	// the test when anything was downloaded.
	watch := func(t *testing.T, hash string, d time.Duration) (states []string, last *client.Torrent) {
		for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			ts, err := qb.List(ctx, Tag)
			if err != nil {
				fatalf(t, e, "list: %v", err)
			}
			for i := range ts {
				if ts[i].Hash != hash {
					continue
				}
				last = &ts[i]
				if n := len(states); n == 0 || states[n-1] != ts[i].ClientState {
					states = append(states, ts[i].ClientState)
				}
				if ts[i].Downloaded != 0 || ts[i].Progress != 0 {
					fatalf(t, e, "test torrent %s transferred: %d bytes, progress %v (state %s)",
						hash[:8], ts[i].Downloaded, ts[i].Progress, ts[i].ClientState)
				}
			}
		}
		return states, last
	}
	remove := func(t *testing.T, hash string) {
		if err := qb.Remove(ctx, hash, true); err != nil {
			fatalf(t, e, "remove test torrent: %v", err)
		}
	}

	t.Run("raw", func(t *testing.T) {
		tt := newTestTorrent(t)
		defer remove(t, tt.Hash)
		if err := rawStoppedAdd(ctx, e, tt, qb.RemotePath(wantLocal)); err != nil {
			fatalf(t, e, "raw add: %v", err)
		}
		states, last := watch(t, tt.Hash, 3*time.Second)
		if last == nil {
			fatalf(t, e, "raw add: test torrent %s never showed up in the list", tt.Hash[:8])
		}
		verdict := "the add flag holds"
		if !last.Stopped {
			verdict = "the add flag does NOT hold: the client's explicit stop is needed"
		}
		logf(t, e, "raw stopped add on qBittorrent %s (API %s): states %s; %s",
			app, api, strings.Join(states, " -> "), verdict)
	})

	for _, kind := range []string{"file", "magnet"} {
		t.Run(kind, func(t *testing.T) {
			tt := newTestTorrent(t)
			req := client.AddRequest{InfoHash: tt.Hash, SavePath: wantLocal, Category: Category, Tags: []string{Tag}, Paused: true}
			if kind == "file" {
				req.TorrentFile = tt.File
			} else {
				req.Magnet = tt.Magnet
			}
			start := time.Now()
			err := qb.Add(ctx, req)
			defer remove(t, tt.Hash)
			if err != nil {
				fatalf(t, e, "stopped add (%s): %v", kind, err)
			}
			took := time.Since(start)
			if sp, exists, err := qb.CategorySavePath(ctx, Category); err != nil || !exists {
				fatalf(t, e, "category %q missing after add (exists=%v, save path %q): %v", Category, exists, sp, err)
			}
			states, last := watch(t, tt.Hash, 3*time.Second)
			if last == nil {
				fatalf(t, e, "test torrent %s not listed after a successful stopped add", tt.Hash[:8])
			}
			for _, s := range states {
				if s != "stoppedDL" && s != "pausedDL" {
					errorf(t, e, "test torrent %s was %s after the stopped add returned (states %v)", tt.Hash[:8], s, states)
				}
			}
			if !samePath(last.SavePath, wantLocal) {
				fatalf(t, e, "save path %q does not map back to %q: check E2E_QBIT_PATH_MAP", last.SavePath, wantLocal)
			}
			logf(t, e, "stopped add (%s) of %s verified in %s at %s; states afterwards %s",
				kind, tt.Hash[:8], took.Round(time.Millisecond), last.SavePath, strings.Join(states, " -> "))
		})
	}
}

// rawStoppedAdd uploads tt with the add fields paused and stopped only, in a session of its
// own, so that the live suite records how this qBittorrent treats them without the client's
// explicit stop.
func rawStoppedAdd(ctx context.Context, e Env, tt testTorrent, savePath string) error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	hc := &http.Client{Timeout: 30 * time.Second, Jar: jar}
	base := strings.TrimRight(e.QBitURL, "/")
	post := func(path, contentType string, body []byte) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Referer", base)
		resp, err := hc.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		// qBittorrent 5.2+ answers 204 (no body) where older versions said 200 "Ok.", and 401
		// to bad credentials; any 2xx is success, as in the client.
		if resp.StatusCode == http.StatusUnauthorized {
			return "", fmt.Errorf("%s: HTTP 401 (wrong username or password?)", path)
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return "", fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
		}
		return strings.TrimSpace(string(b)), nil
	}
	login := url.Values{"username": {e.QBitUser}, "password": {e.QBitPassword}}
	out, err := post("/api/v2/auth/login", "application/x-www-form-urlencoded", []byte(login.Encode()))
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if strings.HasPrefix(out, "Fails") {
		return fmt.Errorf("login answered %q", out)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="torrents"; filename="`+tt.Hash+`.torrent"`)
	h.Set("Content-Type", "application/x-bittorrent")
	part, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err := part.Write(tt.File); err != nil {
		return err
	}
	for k, v := range map[string]string{"savepath": savePath, "category": Category, "tags": Tag, "paused": "true", "stopped": "true"} {
		_ = mw.WriteField(k, v)
	}
	if err := mw.Close(); err != nil {
		return err
	}
	out, err = post("/api/v2/torrents/add", mw.FormDataContentType(), buf.Bytes())
	if err != nil {
		return err
	}
	// 4.x says "Ok." and 5.x may answer with JSON; only "Fails." is a refusal (as in Client.Add).
	if strings.HasPrefix(out, "Fails") {
		return fmt.Errorf("add answered %q", out)
	}
	return nil
}

// samePath compares two paths in either separator style, ignoring case for Windows paths.
func samePath(a, b string) bool {
	norm := func(s string) string {
		win := strings.Contains(s, `\`)
		s = strings.TrimRight(filepath.ToSlash(strings.ReplaceAll(s, `\`, "/")), "/")
		if win {
			s = strings.ToLower(s)
		}
		return s
	}
	return norm(a) == norm(b)
}
