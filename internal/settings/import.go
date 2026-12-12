// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// The one-time import of the settings the configuration file and the environment set into the
// database, where the web UI changes them (docs/adr/0006-simple-to-run.md §4).

// MarkerKey is the settings row that records the import. While it exists nothing is imported.
const MarkerKey = "config.imported"

// Marker records the import.
type Marker struct {
	At time.Time `json:"at"`
	// Source is the config file, "env" when only the environment set settings, "" when
	// nothing did.
	Source string `json:"source,omitempty"`
	// SHA256 is the hash of the config file as it was imported.
	SHA256 string `json:"sha256,omitempty"`
	// Keys are the imported settings (never their values).
	Keys []string `json:"keys"`
	// Dropped are the credentials the configuration set inline in an instance table
	// ("sources[prowlarr].api_key"). Credentials are not read from there and are not stored.
	Dropped []string `json:"dropped,omitempty"`
	// Dismissed hides the dashboard notice about the import.
	Dismissed bool `json:"dismissed,omitempty"`
}

// Imported returns the import marker; ok is false before the import ran.
func Imported(ctx context.Context, st *store.Store) (m Marker, ok bool, err error) {
	err = st.GetSettingJSON(ctx, MarkerKey, &m)
	if errors.Is(err, store.ErrNotFound) {
		return Marker{}, false, nil
	}
	return m, err == nil, err
}

// Dismiss hides the dashboard notice about the import.
func Dismiss(ctx context.Context, st *store.Store) error {
	return st.WithTx(ctx, func(tx *store.Tx) error {
		var m Marker
		if err := tx.GetSettingJSON(ctx, MarkerKey, &m); err != nil {
			return err
		}
		m.Dismissed = true
		return tx.SetSettingJSON(ctx, MarkerKey, m)
	})
}

// Import stores the settings that loaded (the configuration as config.Load read it) sets,
// once per database: the first call writes the marker
// (also when there is nothing to import), later calls return it and import nothing. It runs
// in one transaction; a value that fails validation rolls everything back. The config file
// is never written.
func Import(ctx context.Context, st *store.Store, loaded *config.Config, now time.Time) (m Marker, imported bool, err error) {
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		switch err := tx.GetSettingJSON(ctx, MarkerKey, &m); {
		case err == nil:
			return nil
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		vals, err := importValues(loaded)
		if err != nil {
			return err
		}
		var dropped []string
		for k := range tableKinds {
			raw, ok := vals[k]
			if !ok {
				continue
			}
			clean, removed, err := stripCredentials(k, raw)
			if err != nil {
				return fmt.Errorf("import of the configuration: %w", err)
			}
			vals[k] = clean
			dropped = append(dropped, removed...)
		}
		slices.Sort(dropped)
		stored, err := tx.ListSettings(ctx, config.SettingKeys())
		if err != nil {
			return err
		}
		m = Marker{At: now.UTC(), Source: loaded.SettingsSource(), Keys: []string{}, Dropped: dropped}
		for _, k := range config.SettingKeys() {
			raw, ok := vals[k]
			if !ok {
				continue
			}
			if _, kept := stored[k]; kept {
				continue // a value stored before the import stays
			}
			if err := tx.SetSettingJSON(ctx, k, raw); err != nil {
				return err
			}
			m.Keys = append(m.Keys, k)
		}
		if m.Source != "" && m.Source != "env" {
			if b, err := os.ReadFile(m.Source); err == nil {
				sum := sha256.Sum256(b)
				m.SHA256 = hex.EncodeToString(sum[:])
			}
		}
		if err := tx.SetSettingJSON(ctx, MarkerKey, m); err != nil {
			return err
		}
		imported = true
		return tx.RecordAudit(ctx, store.AuditEntry{At: now, Actor: "system", Action: "config.import",
			Target: "settings", Args: audit.Args([]string{"keys"}, map[string]any{"keys": m.Keys}), Result: "ok"})
	})
	if err != nil {
		return Marker{}, false, err
	}
	return m, imported, nil
}

// importValues returns the stored form of every setting to import, validated together.
func importValues(loaded *config.Config) (map[string]json.RawMessage, error) {
	vals := map[string]json.RawMessage{}
	for _, k := range loaded.ExplicitSettings() {
		raw, err := loaded.SettingJSON(k)
		if err != nil {
			return nil, err
		}
		vals[k] = raw
	}
	check := loaded.Bootstrap()
	for k, raw := range vals {
		if err := check.SetSettingJSON(k, raw); err != nil {
			return nil, fmt.Errorf("import of the configuration: %w", err)
		}
	}
	if p := check.SettingProblems(); len(p) > 0 {
		return nil, fmt.Errorf("import of the configuration: %s", strings.Join(p, "; "))
	}
	return vals, nil
}

// Ignored returns the settings that loaded (config.Load) sets and that are not read from the
// file or the environment, because they are stored in the database.
func Ignored(loaded *config.Config) []string { return loaded.ExplicitSettings() }

// Changed returns the settings that loaded sets to another value than the one in force.
func Changed(loaded, eff *config.Config) []string {
	var out []string
	for _, k := range loaded.ExplicitSettings() {
		a, _ := loaded.SettingJSON(k)
		b, _ := eff.SettingJSON(k)
		if string(a) != string(b) {
			out = append(out, k)
		}
	}
	return out
}

// IgnoredWarning is the warning about the settings the file or the environment still sets
// (ADR 0006 §3.4); "" when there are none.
func IgnoredWarning(loaded, eff *config.Config) string {
	keys := Ignored(loaded)
	if len(keys) == 0 {
		return ""
	}
	src := "the environment"
	if s := loaded.SettingsSource(); s != "env" && s != "" {
		src = s
	}
	msg := fmt.Sprintf("%s sets %s; these are stored in the database and set in Settings; remove them from the file",
		src, strings.Join(keys, ", "))
	if ch := Changed(loaded, eff); len(ch) > 0 {
		msg += fmt.Sprintf(" (ignored: its value of %s differs from the stored one)", strings.Join(ch, ", "))
	}
	return msg
}

// Prepare runs the import on a database just opened and returns the configuration with the
// stored settings in force. It logs what was imported (the keys, never the values); log may
// be nil.
func Prepare(ctx context.Context, st *store.Store, loaded *config.Config, log *slog.Logger, now time.Time) (*config.Config, error) {
	m, imported, err := Import(ctx, st, loaded, now)
	if err != nil {
		return nil, err
	}
	if imported && len(m.Keys) > 0 && log != nil {
		log.Info("imported settings from the configuration; they are now set in Settings", "source", m.Source, "keys", strings.Join(m.Keys, ","))
	}
	if imported && len(m.Dropped) > 0 && log != nil {
		log.Warn("the configuration sets credentials inside instance tables, where they are not read; they are not imported: set them on its Settings page (or MIMAMORI_* env)",
			"credentials", strings.Join(m.Dropped, ","))
	}
	eff, err := Effective(ctx, st, loaded.Bootstrap())
	if err != nil && log != nil {
		log.Warn("ignoring a stored setting", "err", err)
	}
	return eff, nil
}
