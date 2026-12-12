// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Rule is a stored filter rule. The store keeps it as data; package rules validates and
// compiles it.
type Rule struct {
	ID       int64
	Name     string
	Enabled  bool
	Priority int    // higher runs (and, for prefer rules, ranks) first
	Action   string // "discard", "select" or "prefer"
	Match    string // "all" or "any"
	// Scope limits the rule to these series IDs; empty means every series.
	Scope      []int64
	Conditions []RuleCondition
}

// RuleCondition is one test of a rule: Field Op Value.
type RuleCondition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

const ruleCols = `id, name, enabled, priority, action, match, scope_series_json, conditions_json`

func encodeRule(rl Rule) (scope, conds string, err error) {
	if rl.Scope == nil {
		rl.Scope = []int64{}
	}
	if rl.Conditions == nil {
		rl.Conditions = []RuleCondition{}
	}
	s, err := json.Marshal(rl.Scope)
	if err != nil {
		return "", "", err
	}
	c, err := json.Marshal(rl.Conditions)
	if err != nil {
		return "", "", err
	}
	return string(s), string(c), nil
}

func scanRule(row interface{ Scan(...any) error }) (Rule, error) {
	var (
		rl           Rule
		scope, conds string
	)
	if err := row.Scan(&rl.ID, &rl.Name, &rl.Enabled, &rl.Priority, &rl.Action, &rl.Match, &scope, &conds); err != nil {
		return Rule{}, err
	}
	if err := json.Unmarshal([]byte(scope), &rl.Scope); err != nil {
		return Rule{}, fmt.Errorf("rule %d scope: %w", rl.ID, err)
	}
	if err := json.Unmarshal([]byte(conds), &rl.Conditions); err != nil {
		return Rule{}, fmt.Errorf("rule %d conditions: %w", rl.ID, err)
	}
	return rl, nil
}

// CreateRule inserts rl (its ID is ignored) and returns the new ID.
func (r *repo) CreateRule(ctx context.Context, rl Rule) (int64, error) {
	scope, conds, err := encodeRule(rl)
	if err != nil {
		return 0, fmt.Errorf("store: create rule: %w", err)
	}
	res, err := r.w.ExecContext(ctx, `INSERT INTO rules
		(name, enabled, priority, action, match, scope_series_json, conditions_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, rl.Name, rl.Enabled, rl.Priority, rl.Action, rl.Match, scope, conds)
	if err != nil {
		return 0, fmt.Errorf("store: create rule %q: %w", rl.Name, err)
	}
	return res.LastInsertId()
}

// UpdateRule overwrites the rule with rl.ID; ErrNotFound if there is none.
func (r *repo) UpdateRule(ctx context.Context, rl Rule) error {
	scope, conds, err := encodeRule(rl)
	if err != nil {
		return fmt.Errorf("store: update rule: %w", err)
	}
	return r.mustAffect(ctx, `UPDATE rules SET name = ?, enabled = ?, priority = ?, action = ?, match = ?,
		scope_series_json = ?, conditions_json = ? WHERE id = ?`,
		rl.Name, rl.Enabled, rl.Priority, rl.Action, rl.Match, scope, conds, rl.ID)
}

// DeleteRule removes a rule; ErrNotFound if there is none.
func (r *repo) DeleteRule(ctx context.Context, id int64) error {
	return r.mustAffect(ctx, `DELETE FROM rules WHERE id = ?`, id)
}

// GetRule returns one rule, or ErrNotFound.
func (r *repo) GetRule(ctx context.Context, id int64) (Rule, error) {
	rl, err := scanRule(r.r.QueryRowContext(ctx, `SELECT `+ruleCols+` FROM rules WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("store: get rule %d: %w", id, err)
	}
	return rl, nil
}

// ListRules returns every rule, enabled or not, by priority (highest first), then ID.
func (r *repo) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+ruleCols+` FROM rules ORDER BY priority DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("store: list rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Rule
	for rows.Next() {
		rl, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list rules: %w", err)
		}
		out = append(out, rl)
	}
	return out, rows.Err()
}
