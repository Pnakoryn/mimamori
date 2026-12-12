// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// seriesRefs are the columns that hold a series ID, by table: what MergeSeries rewrites.
// TestMergeCoversEverySeriesColumn fails when a migration adds one that is not listed.
var seriesRefs = map[string][]string{
	"series_titles":          {"series_id"},
	"series_relations":       {"series_id"},
	"series_queries":         {"series_id"},
	"series_gates":           {"series_id"},
	"search_state":           {"series_id"},
	"episode_state":          {"series_id"},
	"episode_history":        {"series_id"},
	"file_overrides":         {"series_id"},
	"local_files":            {"series_id", "folder_series_id", "suggestion"},
	"library_folders":        {"series_id", "suggestion", "candidates"},
	"releases":               {"series_id"},
	"decisions":              {"series_id"},
	"downloads":              {"series_id"},
	"pins":                   {"series_id"},
	"ignore_patterns":        {"series_id"},
	"group_priority":         {"scope_series_id"},
	"approvals":              {"series_id"},
	"external_ids":           {"series_id"},
	"external_id_rejections": {"series_id"},
	"id_conflicts":           {"series_id", "other_series_id"},
	"rules":                  {"scope_series_json"},
	"episode_keep":           {"series_id"},
	"upgrades":               {"series_id"},
	"series_list_entries":    {"series_id"},
	"series_group_lock":      {"series_id"},
	"watch_prompt_dismissed": {"series_id"},
	"blocked_releases":       {"series_id"},
	"episode_replacements":   {"series_id"},
}

// MergeSeries makes series from part of series into and deletes from: the user decided
// they are one show (an ID conflict). Everything that refers to from moves to into, so
// nothing is lost: files, downloads, releases, the ledger and its history, approvals, pins,
// aliases, search queries, ignore patterns, rule scopes, group priorities, gate and media
// overrides, external IDs. Where both have a row that can exist only once (an episode's
// ledger state, a gate override, the backfill state), into's wins and from's is dropped;
// the ledger history of both is kept. into keeps its catalog fields; it stays monitored
// when either was, and takes from's library folder when it has none. Conflicts between
// the two are resolved. It stays tracked when either was. Run it inside WithTx.
func (r *repo) MergeSeries(ctx context.Context, into, from int64) error {
	if into == from {
		return fmt.Errorf("store: merge series %d into itself", into)
	}
	a, err := r.GetSeries(ctx, into)
	if err != nil {
		return fmt.Errorf("store: merge into %d: %w", into, err)
	}
	b, err := r.GetSeries(ctx, from)
	if err != nil {
		return fmt.Errorf("store: merge %d: %w", from, err)
	}
	exec := func(q string, args ...any) error {
		if _, err := r.w.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("store: merge %d into %d: %w", from, into, err)
		}
		return nil
	}
	// Rows keyed by the series: move what into does not have, drop the rest.
	for _, t := range []string{"series_titles", "series_relations", "series_queries", "series_gates",
		"search_state", "episode_state", "external_id_rejections", "episode_keep", "series_list_entries",
		"series_group_lock", "watch_prompt_dismissed", "blocked_releases", "episode_replacements"} {
		if err := exec(`UPDATE OR IGNORE `+t+` SET series_id = ? WHERE series_id = ?`, into, from); err != nil {
			return err
		}
		if err := exec(`DELETE FROM `+t+` WHERE series_id = ?`, from); err != nil {
			return err
		}
	}
	if err := exec(`UPDATE OR IGNORE ignore_patterns SET series_id = ? WHERE series_id = ?`, into, from); err != nil {
		return err
	}
	if err := exec(`DELETE FROM ignore_patterns WHERE series_id = ?`, from); err != nil {
		return err
	}
	if err := exec(`UPDATE OR IGNORE group_priority SET scope_series_id = ? WHERE scope_series_id = ?`, into, from); err != nil {
		return err
	}
	if err := exec(`DELETE FROM group_priority WHERE scope_series_id = ?`, from); err != nil {
		return err
	}
	for _, q := range []string{
		`UPDATE episode_history SET series_id = ? WHERE series_id = ?`,
		`UPDATE file_overrides SET series_id = ? WHERE series_id = ?`,
		`UPDATE local_files SET series_id = ? WHERE series_id = ?`,
		`UPDATE local_files SET folder_series_id = ? WHERE folder_series_id = ?`,
		`UPDATE local_files SET suggestion = ? WHERE suggestion = ?`,
		`UPDATE library_folders SET series_id = ? WHERE series_id = ?`,
		`UPDATE library_folders SET suggestion = ? WHERE suggestion = ?`,
		`UPDATE releases SET series_id = ? WHERE series_id = ?`,
		`UPDATE decisions SET series_id = ? WHERE series_id = ?`,
		`UPDATE downloads SET series_id = ? WHERE series_id = ?`,
		`UPDATE pins SET series_id = ? WHERE series_id = ?`,
		`UPDATE approvals SET series_id = ? WHERE series_id = ?`,
		`UPDATE upgrades SET series_id = ? WHERE series_id = ?`,
		`UPDATE external_ids SET series_id = ? WHERE series_id = ?`,
		`UPDATE OR IGNORE id_conflicts SET series_id = ? WHERE series_id = ?`,
		`UPDATE OR IGNORE id_conflicts SET other_series_id = ? WHERE other_series_id = ?`,
	} {
		if err := exec(q, into, from); err != nil {
			return err
		}
	}
	// Conflicts between the two are settled by the merge; copies of conflicts into already
	// has are dropped.
	if err := exec(`DELETE FROM id_conflicts WHERE series_id = ? OR other_series_id = ?`, from, from); err != nil {
		return err
	}
	if err := exec(`UPDATE id_conflicts SET status = 'resolved', resolution = ?, updated_at = strftime('%s', 'now')
		WHERE status = 'open' AND series_id = ? AND other_series_id = ?`,
		fmt.Sprintf("merged series %d into %d", from, into), into, into); err != nil {
		return err
	}
	if err := r.mergeCandidates(ctx, into, from); err != nil {
		return err
	}
	if err := r.mergeRuleScopes(ctx, into, from); err != nil {
		return err
	}
	if err := r.mergeMediaOverrides(ctx, into, from); err != nil {
		return err
	}
	if b.Monitored && !a.Monitored {
		if err := exec(`UPDATE series SET monitored = 1 WHERE id = ?`, into); err != nil {
			return err
		}
	}
	if b.Tracked && !a.Tracked {
		if err := exec(`UPDATE series SET tracked = 1 WHERE id = ?`, into); err != nil {
			return err
		}
	}
	if a.FolderPath == nil && b.FolderPath != nil {
		if err := exec(`UPDATE series SET folder_path = ?, folder_locked = ? WHERE id = ?`, *b.FolderPath, b.FolderLocked, into); err != nil {
			return err
		}
	}
	return exec(`DELETE FROM series WHERE id = ?`, from)
}

// mergeCandidates rewrites the comma-separated candidate lists of library folders.
func (r *repo) mergeCandidates(ctx context.Context, into, from int64) error {
	rows, err := r.w.QueryContext(ctx, `SELECT path, candidates FROM library_folders WHERE candidates <> ''`)
	if err != nil {
		return fmt.Errorf("store: merge candidates: %w", err)
	}
	type fix struct{ path, cands string }
	var fixes []fix
	for rows.Next() {
		var p, c string
		if err := rows.Scan(&p, &c); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: merge candidates: %w", err)
		}
		ids := strings.Split(c, ",")
		changed := false
		var out []string
		for _, id := range ids {
			if id == strconv.FormatInt(from, 10) {
				id, changed = strconv.FormatInt(into, 10), true
			}
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		if changed {
			fixes = append(fixes, fix{p, strings.Join(out, ",")})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := r.w.ExecContext(ctx, `UPDATE library_folders SET candidates = ? WHERE path = ?`, f.cands, f.path); err != nil {
			return fmt.Errorf("store: merge candidates: %w", err)
		}
	}
	return nil
}

// mergeRuleScopes rewrites the series scopes of rules.
func (r *repo) mergeRuleScopes(ctx context.Context, into, from int64) error {
	rows, err := r.w.QueryContext(ctx, `SELECT id, scope_series_json FROM rules`)
	if err != nil {
		return fmt.Errorf("store: merge rule scopes: %w", err)
	}
	type fix struct {
		id    int64
		scope string
	}
	var fixes []fix
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: merge rule scopes: %w", err)
		}
		var scope []int64
		if err := json.Unmarshal([]byte(raw), &scope); err != nil || !slices.Contains(scope, from) {
			continue
		}
		var out []int64
		for _, s := range scope {
			if s == from {
				s = into
			}
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		b, _ := json.Marshal(out)
		fixes = append(fixes, fix{id, string(b)})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := r.w.ExecContext(ctx, `UPDATE rules SET scope_series_json = ? WHERE id = ?`, f.scope, f.id); err != nil {
			return fmt.Errorf("store: merge rule scopes: %w", err)
		}
	}
	return nil
}

// mediaSettingKey is the stored ranking (rules.SettingRanking), whose "media.series" maps
// series IDs to language and format preferences.
const mediaSettingKey = "rules.ranking"

// mergeMediaOverrides moves from's media preferences to into when into has none.
func (r *repo) mergeMediaOverrides(ctx context.Context, into, from int64) error {
	var raw string
	err := r.w.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, mediaSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no stored ranking
	}
	if err != nil {
		return fmt.Errorf("store: merge media overrides: %w", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return fmt.Errorf("store: merge media overrides: %w", err)
	}
	var media map[string]json.RawMessage
	if doc["media"] == nil || string(doc["media"]) == "null" {
		return nil
	}
	if err := json.Unmarshal(doc["media"], &media); err != nil {
		return fmt.Errorf("store: merge media overrides: %w", err)
	}
	var series map[string]json.RawMessage
	if media["series"] == nil || string(media["series"]) == "null" {
		return nil
	}
	if err := json.Unmarshal(media["series"], &series); err != nil {
		return fmt.Errorf("store: merge media overrides: %w", err)
	}
	f, t := strconv.FormatInt(from, 10), strconv.FormatInt(into, 10)
	v, ok := series[f]
	if !ok {
		return nil
	}
	if _, has := series[t]; !has {
		series[t] = v
	}
	delete(series, f)
	if media["series"], err = json.Marshal(series); err != nil {
		return err
	}
	if doc["media"], err = json.Marshal(media); err != nil {
		return err
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if _, err := r.w.ExecContext(ctx, `UPDATE settings SET value_json = ? WHERE key = ?`, string(b), mediaSettingKey); err != nil {
		return fmt.Errorf("store: merge media overrides: %w", err)
	}
	return nil
}
