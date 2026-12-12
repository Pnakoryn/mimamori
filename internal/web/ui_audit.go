// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// uiAction is the audit entry of a UI route (ADR 0005 §6): the action name and the form
// fields the log may record. Nil audit records no field, which credential and connection
// forms rely on: only the key (the target) is kept.
type uiAction struct {
	action string
	audit  []string
}

// uiActions is keyed by the route pattern exactly as passed to the UI's h or d. A UI route
// that does what an API route does uses the API route's action name.
var uiActions = map[string]uiAction{
	"POST /login":             {"auth.login", nil},
	"POST /logout":            {"auth.logout", nil},
	"POST /login/reset/code":  {"auth.reset_code", nil},
	"POST /login/reset":       {"auth.password_reset", nil}, // never a form field: code and passwords
	"POST /setup/{step}":      {"setup.save", nil},
	"POST /setup/{step}/card": {"credential.set", nil},

	"POST /series/{id}/monitor":            {"series.patch", []string{"monitored"}},
	"POST /series/{id}/complete":           {"series.complete", []string{"score"}},
	"POST /series/{id}/complete/dismiss":   {"series.complete_dismiss", nil},
	"POST /series/{id}/follow":             {"series.follow", nil},
	"POST /series/{id}/list":               {"series.list_edit", []string{"status", "progress", "score"}},
	"POST /follow":                         {"series.follow", []string{"namespace", "id"}},
	"POST /series/{id}/unfollow":           {"series.unfollow", []string{"how", "confirm"}},
	"POST /series/{id}/ids/detach":         {"external_id.detach", []string{"namespace", "external_id"}},
	"POST /conflicts/{id}/merge":           {"conflict.merge", nil},
	"POST /conflicts/{id}/dismiss":         {"conflict.dismiss", nil},
	"POST /series/{id}/redownload":         {"series.redownload", []string{"episodes", "scope", "reason", "confirm"}},
	"POST /series/{id}/fetch-missing":      {"series.fetch_missing", []string{"confirm"}},
	"POST /series/{id}/ignore":             {"series.ignore", []string{"action", "episodes", "scope", "reason", "confirm", "specials", "replace"}},
	"POST /ignore":                         {"series.ignore_bulk", []string{"action", "scope", "reason", "confirm"}},
	"POST /series/{id}/confirm-removal":    {"series.confirm_removal", nil},
	"POST /series/{id}/group-lock":         {"series.group_lock", []string{"group"}},
	"POST /series/{id}/group-unlock":       {"series.group_unlock", nil},
	"POST /series/{id}/show-mapping":       {"series.show_mapping", []string{"title", "season", "offset"}},
	"POST /series/{id}/show-mapping/reset": {"series.show_mapping", nil},
	"POST /series/{id}/aliases":            {"alias.add", []string{"title"}},
	"POST /series/{id}/aliases/delete":     {"alias.delete", []string{"title"}},
	"POST /series/{id}/search":             {"series.search", []string{"query"}},
	"POST /series/{id}/grab":               {"series.grab", []string{"infohash", "confirm"}},
	"POST /series/{id}/retry":              {"series.retry", nil},
	"POST /series/{id}/search/pin":         {"pin.add", []string{"infohash"}},
	"POST /series/{id}/pins":               {"pin.add", []string{"kind", "key"}},
	"POST /series/{id}/pins/delete":        {"pin.delete", []string{"kind", "key"}},
	"POST /series/{id}/blocked/delete":     {"release.unblock", []string{"infohash"}},
	"POST /series/{id}/blocked/clear":      {"release.unblock_all", nil},
	"POST /series/{id}/folder":             {"series.folder", []string{"action", "folder", "custom"}},
	"POST /series/{id}/fix":                {"series.fix", []string{"problem", "action", "folder", "custom", "title", "series", "key"}},
	"POST /series/{id}/gates":              {"gates.series", nil},
	"POST /series/{id}/scan":               {"library.scan_series", []string{"full"}},
	"POST /folders/map":                    {"series.folder", []string{"series", "folder"}},
	"POST /folders/add-library":            {"folder.add_library", []string{"folder", "anilist_id"}},
	"POST /folders/ignore":                 {"folder.ignore", []string{"folder"}},
	"POST /folders/unignore":               {"folder.unignore", []string{"folder"}},
	"POST /folders/scan":                   {"library.scan", []string{"full"}},
	"POST /folders/files":                  {"file.choice", []string{"action"}},
	"POST /releases/pin":                   {"pin.add", []string{"series", "infohash"}},

	"POST /approvals/approve-all":           {"approval.approve_all", nil},
	"POST /approvals/reject-all":            {"approval.reject_all", []string{"mode"}},
	"POST /approvals/{id}/approve":          {"approval.approve", nil},
	"POST /approvals/{id}/reject":           {"approval.reject", []string{"mode"}},
	"POST " + approval.LinkPath + "{token}": {"approval.decide", nil},

	"POST " + downloadListPath + "/{id}/remove": {"download.remove", nil},

	"POST /plan/preview": {"plan.preview", nil},
	"POST /plan/run":     {"plan.run", []string{"sync"}},

	"POST /settings/import/dismiss": {"settings.import_dismiss", nil},
	"POST /settings/tokens":         {"token.create", []string{"scope"}},
	"POST /settings/tokens/revoke":  {"token.revoke", nil},

	"POST " + connectionsPath + "/test/{group}":  {"credential.test", nil},
	"POST " + connectionsPath + "/notify-events": {"settings.notify_events", nil},
	"POST " + connectionsPath + "/follow-target": {"list.follow_target", []string{"account"}},
	"POST /settings":                  {"settings.save", []string{"anilist_sync", "feed_interval", "backfill", "track"}},
	"POST /settings/reset":            {"settings.reset", nil},
	"POST /settings/upgrades":         {"settings.upgrades", []string{"enabled", "skip_watched", "cutoff_resolution", "cutoff_group_rank"}},
	"POST /settings/organise":         {"settings.organise", []string{"mode", "template", "move_remove_torrent", "layout"}},
	"POST " + libraryPath:             {"settings.library", []string{"folder_template", "min_free_space"}},
	"POST /settings/backup":           {"settings.backup", []string{"enabled", "include_secrets", "interval", "keep", "dir"}},
	"POST /settings/backup/now":       {"backup.create", []string{"include_secrets"}},
	"POST /settings/password":         {"auth.password_change", nil}, // never a password field
	"POST /settings/login":            {"auth.login_on", nil},        // never a password field
	"POST /settings/auth":             {"settings.auth", []string{"session_ttl", "cookie_secure", "login_max_failures", "login_window"}},
	"POST /settings/agent":            {"settings.agent", []string{"mcp"}},
	"POST /settings/downloads":        {"settings.downloads", []string{"preset", "per_day"}},
	"POST /settings/downloads/expire": {"settings.approval_expire", []string{"expire"}},
	"POST /settings/downloads/timing": {"settings.timing", []string{"wanted_grace", "stall_timeout", "expire"}},
	"POST " + listsPath:               {"settings.lists", []string{"statuses", "progress"}},
	"POST " + listsPath + "/sync":     {"list.sync", nil},
	"POST /settings/gates":            {"gates.save", nil},
	"POST /settings/gates/reset":      {"gates.reset", nil},
	"POST /settings/mode":             {"settings.mode", []string{"mode", "confirm"}},

	"POST /settings/credentials/connection":           {"credential.set", nil},
	"POST /settings/connections/qbittorrent":          {"credential.set", nil},
	"POST /settings/connections/jellyfin":             {"settings.jellyfin", []string{"name", "url", "user"}},
	"POST /settings/connections/jellyfin/remove":      {"settings.jellyfin_remove", []string{"name"}},
	"POST " + integrationsPath:                        {"settings.integration_add", []string{"kind", "type", "name"}},
	"POST " + integrationsPath + "/{group}":           {"settings.integration_edit", []string{"group"}},
	"POST " + integrationsPath + "/{group}/remove":    {"settings.integration_remove", []string{"group"}},
	"POST " + clientSwitchPath:                        {"settings.client_switch", []string{"client"}},
	"POST " + builtinPath:                             {"settings.builtin_client", []string{"download_dir", "listen_port", "download_limit", "upload_limit"}},
	"POST " + sourcesPath + "subsplease":              {"settings.sources", []string{"enabled", "position"}},
	"POST " + sourcesPath + "nyaa":                    {"sources.nyaa", []string{"min_interval", "filter", "category"}}, // no base_url: an address may hold a user and password
	"POST " + sourcesPath + "animetosho":              {"settings.sources", []string{"enabled", "min_interval"}},
	"POST " + sourcesPath + "torznab":                 {"settings.sources", []string{"position"}},
	"POST /settings/credentials/{key}":                {"credential.set", nil},
	"POST /settings/credentials/{key}/clear":          {"credential.clear", nil},
	"POST /settings/credentials/{key}/oauth/start":    {"credential.oauth_start", nil},
	"POST /settings/credentials/{key}/oauth/paste":    {"credential.oauth_paste", nil},
	"POST /settings/credentials/{key}/oauth/password": {"credential.oauth_password", nil},
	"POST /settings/credentials/{key}/oauth/refresh":  {"credential.oauth_refresh", nil},
	"POST /settings/base-url":                         {"settings.base_url", []string{"base_url"}},
	"POST /settings/folders":                          {"settings.folders", []string{"library_root", "download_dir", "archive_root"}},
	"POST /settings/anilist":                          {"credential.set", nil},
	"POST /settings/anilist/disconnect":               {"credential.clear", nil},
	"POST /settings/anilist/connect":                  {"credential.oauth_start", nil},
	"POST /settings/quality/preset":                   {"settings.quality_preset", []string{"preset", "confirm"}},
	"POST /settings/quality/language":                 {"settings.quality_language", []string{"language", "sub", "dual", "dub", "hardsub", "cinema", "codecs", "sources", "bit_depths"}},

	"POST /rules":             {"rule.create", []string{"name", "action", "match", "enabled", "scope"}},
	"POST /rules/{id}":        {"rule.update", []string{"name", "action", "match", "enabled", "scope"}},
	"POST /rules/{id}/enable": {"rule.update", []string{"enabled"}},
	"POST /rules/{id}/move":   {"rule.move", []string{"dir"}},
	"POST /rules/{id}/delete": {"rule.delete", nil},
	"POST /groups/add":        {"groups.add", []string{"series", "name"}},
	"POST /groups/remove":     {"groups.remove", []string{"series", "name"}},
	"POST /groups/move":       {"groups.move", []string{"series", "name", "dir"}},
	"POST /groups/order":      {"groups.order", []string{"series"}},
	"POST /groups/clear":      {"groups.clear", []string{"series"}},
}

// serveUI runs a UI handler and, for an unsafe method, records the request in the audit log.
func (s *Server) serveUI(w http.ResponseWriter, r *http.Request, pattern string, fn func(http.ResponseWriter, *http.Request) error) {
	if !unsafeMethod(r.Method) {
		if err := fn(w, r); err != nil {
			s.uiFail(w, r, err)
		}
		return
	}
	body := route.BufferBody(r)
	rec := &route.AuditWriter{ResponseWriter: w, Status: http.StatusOK}
	err := fn(rec, r)
	detail := ""
	if err != nil {
		detail = strings.Join(strings.Fields(err.Error()), " ")
		s.uiFail(rec, r, err)
	}
	result := "ok"
	switch {
	case rec.Status >= 400:
		result = "error"
	case rec.Refused != "":
		result, detail = "refused", rec.Refused
	}
	entry := uiActions[pattern]
	if entry.action == "" {
		entry.action = "ui.request"
	}
	form := map[string]any{}
	if len(body) <= route.MaxBody {
		// withAuth may have parsed the form already (the CSRF field): the body is then gone.
		vals, _ := url.ParseQuery(string(body))
		if len(body) == 0 {
			vals = r.PostForm
		}
		for k, v := range vals {
			if len(v) > 0 {
				form[k] = v[0]
			}
		}
	}
	via, actor, target := "ui", "", auditTarget(r, pattern)
	switch {
	case strings.HasPrefix(r.URL.Path, approval.LinkPath):
		via, actor = "link", "link"
		if a, ids, verr := s.links(r.Context()).Verify(r.Context(), r.PathValue("token")); verr == nil {
			entry.action, target = "approval."+a, approvalTarget(ids)
		} else {
			// an invalid link changes nothing: not worth a row anyone can make
			return
		}
	case pattern == "POST /settings/tokens" || pattern == "POST /settings/tokens/revoke":
		if n, _ := form["name"].(string); n != "" {
			target = "token:" + n
		}
	}
	s.writeAudit(r, via, actor, entry.action, target, audit.Args(entry.audit, form), result, detail)
}

// approvalTarget names the approvals of a link: approval:<id>, ids joined by commas.
func approvalTarget(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return "approval:" + strings.Join(parts, ",")
}

// auditUIDenied records the 403 withAuth answers a token below admin on a page or form.
func (s *Server) auditUIDenied(r *http.Request, p *route.Principal) {
	_, pattern := s.mux.Handler(r)
	action := uiActions[pattern].action
	if action == "" {
		action = "ui.request"
	}
	s.writeAudit(r, "ui", p.User, action, auditTarget(r, pattern), nil, "denied",
		"scope "+string(p.Scope)+", needs admin")
}
