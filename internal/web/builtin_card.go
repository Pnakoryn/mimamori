// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// builtinPath is where the built-in client's card form posts.
const builtinPath = connectionsPath + "/builtin"

// builtinView is the form on the built-in client's card: the download folder (the
// download_dir setting) and the keys listen_port, download_limit, upload_limit and proxy of
// the client setting, the same places `settings set` writes. The values are as stored, or as
// typed after a refused save.
type builtinView struct {
	Folder, Port, Down, Up, Proxy string
	Errs                          formErrs
	Msg                           string
	CSRF                          string
	// Restart is the "Restart now" of the card while the client setting waits for a restart
	// (nil otherwise).
	Restart *restartNotice
}

// builtinViewFor is the card's form with the values in force.
func (s *Server) builtinViewFor(eff *config.Config, csrf string) *builtinView {
	str := func(k string) string {
		switch v := eff.Client[k].(type) {
		case nil:
			return ""
		case float64: // a number from JSON
			return strconv.FormatFloat(v, 'f', -1, 64)
		default:
			return fmt.Sprint(v)
		}
	}
	v := &builtinView{Folder: eff.DownloadDir, Port: str("listen_port"), Down: str("download_limit"),
		Up: str("upload_limit"), Proxy: str("proxy"), CSRF: csrf}
	if sv := s.serverState(eff); slices.Contains(sv.Pending, "client") {
		v.Restart = &restartNotice{CanRestart: sv.CanRestart, NewListen: sv.NewListen, CSRF: csrf,
			Embedded: s.o.Config.Client["type"] == embedded.Type}
	}
	return v
}

// validate checks the typed values and returns the client table to store (the stored one with
// the form's keys replaced; an empty field removes its key) and the errors by field.
func (v *builtinView) validate(cur map[string]any) (map[string]any, formErrs) {
	errs := formErrs{}
	tbl := maps.Clone(cur)
	if tbl == nil {
		tbl = map[string]any{}
	}
	tbl["type"] = embedded.Type
	set := func(k string, val any) {
		if val == nil {
			delete(tbl, k)
		} else {
			tbl[k] = val
		}
	}
	if v.Folder != "" {
		if !filepath.IsAbs(v.Folder) {
			errs.add("download_dir", "Enter an absolute path, such as /srv/downloads.")
		} else if err := setup.CheckFolder(v.Folder); err != nil {
			errs.add("download_dir", err.Error()+".")
		}
	}
	switch p, err := strconv.Atoi(v.Port); {
	case v.Port == "":
		set("listen_port", nil)
	case err != nil || p < 1 || p > 65535:
		errs.add("listen_port", "A port is a number from 1 to 65535.")
	default:
		set("listen_port", p)
	}
	for _, f := range []struct {
		key string
		val string
	}{{"download_limit", v.Down}, {"upload_limit", v.Up}} {
		var b config.ByteSize
		switch {
		case f.val == "":
			set(f.key, nil)
		case strings.HasPrefix(f.val, "-"):
			errs.add(f.key, "A limit is 0 (no limit) or more.")
		case b.UnmarshalText([]byte(f.val)) != nil:
			errs.add(f.key, "A speed per second looks like 5MiB or 500KB; 0 is no limit.")
		default:
			set(f.key, f.val)
		}
	}
	if v.Proxy == "" {
		set("proxy", nil)
	} else if _, err := embedded.ParseProxy(v.Proxy); err != nil {
		errs.add("proxy", strings.TrimPrefix(err.Error(), "proxy: ")+".")
	} else {
		set("proxy", v.Proxy)
	}
	return tbl, errs.finish()
}

// formBuiltinCard is the Save of the built-in client's card: it checks every field, then
// stores the folder and the client setting in one write, or nothing.
func (s *Server) formBuiltinCard(w http.ResponseWriter, r *http.Request) error {
	_ = r.ParseForm()
	ctx := r.Context()
	eff := s.effective(ctx)
	if eff.Client["type"] != embedded.Type {
		return conflict("the built-in client is not the download client; choose it in the setup wizard first")
	}
	v := &builtinView{
		Folder: strings.TrimSpace(r.PostFormValue("download_dir")),
		Port:   strings.TrimSpace(r.PostFormValue("listen_port")),
		Down:   strings.TrimSpace(r.PostFormValue("download_limit")),
		Up:     strings.TrimSpace(r.PostFormValue("upload_limit")),
		Proxy:  strings.TrimSpace(r.PostFormValue("proxy")),
	}
	tbl, errs := v.validate(eff.Client)
	if errs == nil {
		raw, err := json.Marshal(tbl)
		if err != nil {
			return err
		}
		dir, _ := json.Marshal(v.Folder)
		before, _ := eff.SettingJSON("client")
		if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{"client": raw, "download_dir": dir}); err != nil {
			errs = formErrs{}
			errs.splitErrors(strings.Split(err.Error(), "\n"), map[string]string{"download_dir": "download_dir"})
			errs = errs.finish()
		} else {
			s.log.Info("built-in client settings changed", "by", route.Actor(ctx))
			msg := "Saved."
			if after, _ := s.effective(ctx).SettingJSON("client"); string(after) != string(before) {
				msg = "Saved. The port, the speed limits and the proxy apply after a restart."
			}
			redirectAt(w, r, connLink(s.clientGroup(ctx, adapters.ConfiguredClient(eff))), msg, "")
			return nil
		}
	}
	d, err := s.clientData(r, nil)
	if err != nil {
		return err
	}
	for i := range d.Sections {
		for j := range d.Sections[i].Cards {
			if c := &d.Sections[i].Cards[j]; c.Builtin != nil {
				c.Builtin.Folder, c.Builtin.Port, c.Builtin.Down, c.Builtin.Up, c.Builtin.Proxy = v.Folder, v.Port, v.Down, v.Up, v.Proxy
				c.Builtin.Errs = errs
			}
		}
	}
	s.renderClient(w, r, d)
	return nil
}
