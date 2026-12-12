// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

const qbitPasswordKey = "qbittorrent.password"

// qbitForm is what the download-client card posts: the entered values, kept on an error.
type qbitForm struct {
	URL, User, Category string
	Rows                []config.PathMapping // the rows as entered, blank ones included
}

// qbitFormFromRequest reads the card's fields. The rows are path_local / path_remote pairs.
func qbitFormFromRequest(r *http.Request) qbitForm {
	f := qbitForm{
		URL:      strings.TrimSpace(r.PostFormValue("qbittorrent_url")),
		User:     strings.TrimSpace(r.PostFormValue("qbittorrent_username")),
		Category: strings.TrimSpace(r.PostFormValue("qbittorrent_category")),
	}
	locals, remotes := r.PostForm["path_local"], r.PostForm["path_remote"]
	for i, l := range locals {
		m := config.PathMapping{Local: strings.TrimSpace(l)}
		if i < len(remotes) {
			m.Remote = strings.TrimSpace(remotes[i])
		}
		f.Rows = append(f.Rows, m)
	}
	return f
}

// mapping returns the filled rows; ok is false when a row has one side empty.
func (f qbitForm) mapping() (rows []config.PathMapping, ok bool) {
	for _, m := range f.Rows {
		switch {
		case m.Local == "" && m.Remote == "":
		case m.Local == "" || m.Remote == "":
			return nil, false
		default:
			rows = append(rows, m)
		}
	}
	return rows, true
}

// formQBitCard is the one Save of the download-client card: it stores the settings and the
// password, then runs the connection test and shows its result on the card. With add_row or
// remove_row it only changes the rows shown.
func (s *Server) formQBitCard(w http.ResponseWriter, r *http.Request) error {
	_ = r.ParseForm()
	f := qbitFormFromRequest(r)
	if r.PostForm.Has("add_row") {
		f.Rows = append(f.Rows, config.PathMapping{})
		return s.renderQBitCard(w, r, &f, nil)
	}
	if v := r.PostFormValue("remove_row"); v != "" {
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(f.Rows) {
			f.Rows = slices.Delete(f.Rows, i, i+1)
		}
		return s.renderQBitCard(w, r, &f, nil)
	}
	msg, errs, err := s.saveQBitCard(r, f)
	if err != nil {
		return err
	}
	if errs != nil {
		return s.renderQBitCard(w, r, &f, errs)
	}
	rep := s.qbitTest(r.Context())
	s.noteTest(secrets.GroupQBittorrent, rep)
	s.noteClientTest(r.Context(), secrets.GroupQBittorrent, rep)
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		// Saved from the wizard: back to its step, which shows this test on the card.
		redirect(w, r, rt, msg, "")
		return nil
	}
	// Back to the card on Download client, which shows this test on it (clientData).
	redirectAt(w, r, connLink(secrets.GroupQBittorrent), msg, "")
	return nil
}

// saveQBitCard validates everything first, then stores the settings and the password. A
// refusal the owner can fix comes back as the card's errors by field name (docs/UI.md,
// Form errors), not as an error.
func (s *Server) saveQBitCard(r *http.Request, f qbitForm) (string, formErrs, error) {
	ctx := r.Context()
	errs := formErrs{}
	if f.URL != "" && config.CheckHTTPURL(f.URL) != nil {
		errs.add("qbittorrent_url", "An address looks like http://host:8080.")
	}
	rows, complete := f.mapping()
	if !complete {
		errs.add("path_map", "Fill in both folders of a row, or remove the row.")
	}
	pw := r.PostFormValue("qbittorrent_password")
	if pw != "" {
		if _, err := s.checkSecret(ctx, qbitPasswordKey, pw); err != nil {
			var he *route.HTTPError
			if !errors.As(err, &he) || he.Status >= 500 {
				return "", nil, err
			}
			msg := strings.TrimPrefix(he.Msg, qbitPasswordKey+": ")
			if he.Status == http.StatusConflict {
				msg = "The password is set by the configuration and cannot be changed here."
			}
			errs.add("qbittorrent_password", msg)
		}
	}
	if len(errs) > 0 {
		return "", errs.finish(), nil
	}
	if rows == nil {
		rows = []config.PathMapping{}
	}
	pm, err := json.Marshal(rows)
	if err != nil {
		return "", nil, err
	}
	cat, _ := json.Marshal(f.Category)
	url, _ := json.Marshal(f.URL)
	user, _ := json.Marshal(f.User)
	vals := map[string]json.RawMessage{
		"qbittorrent.url": url, "qbittorrent.username": user,
		"qbittorrent.category": cat, "qbittorrent.path_map": pm,
	}
	before := s.effective(ctx)
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, vals); err != nil {
		errs.splitErrors(strings.Split(err.Error(), "\n"), map[string]string{"qbittorrent.url": "qbittorrent_url"})
		return "", errs.finish(), nil
	}
	if pw != "" {
		if err := s.setSecret(ctx, qbitPasswordKey, pw); err != nil {
			return "", nil, err
		}
	}
	s.log.Info("connection settings changed", "by", route.Actor(ctx))
	after := s.effective(ctx)
	msg := "Saved."
	for _, k := range []string{"qbittorrent.category", "qbittorrent.path_map"} {
		a, _ := before.SettingJSON(k)
		b, _ := after.SettingJSON(k)
		if string(a) != string(b) && config.SettingNeedsRestart(k) {
			msg = "Saved. The category and the folder mapping apply after a restart."
			break
		}
	}
	return msg, nil, nil
}

// renderQBitCard renders the Download client page with the entered values on the card.
// Posted from the setup wizard (return), the answer is its step 3 with the card. A saved
// card redirects instead (formQBitCard).
func (s *Server) renderQBitCard(w http.ResponseWriter, r *http.Request, f *qbitForm, errs formErrs) error {
	fill := func(cards []connCard) {
		for i := range cards {
			c := &cards[i]
			if c.Form != "qbit" {
				continue
			}
			c.Conn.QBitURL, c.Conn.QBitUsername, c.Category = f.URL, f.User, f.Category
			c.MapRows = f.Rows
			c.Errs = errs
		}
	}
	if wizardReturn.MatchString(r.PostFormValue("return")) {
		r.Form.Set("client", qbittorrent.Type) // the card is qBittorrent's: keep it chosen
		d, err := s.setupPageData(r, 3, nil)
		if err != nil {
			return err
		}
		fill(d.Cards)
		s.showSetup(w, r, http.StatusOK, d)
		return nil
	}
	d, err := s.clientData(r, nil)
	if err != nil {
		return err
	}
	for i := range d.Sections {
		fill(d.Sections[i].Cards)
	}
	s.renderClient(w, r, d)
	return nil
}
