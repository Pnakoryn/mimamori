// SPDX-License-Identifier: GPL-3.0-or-later

// Package backup writes and restores application-level backups (docs/DEPLOY.md, "Backup and
// restore"): a consistent snapshot of the database taken with VACUUM INTO while the service
// runs, the config file, and optionally the secrets (secret.key and the *_file files).
//
// A backup is a directory ROOT/<app version>-<UTC time>/:
//
//	data/mimamori.db  the snapshot (data/secret.key with secrets)
//	etc/config.toml   the config file (without inline secrets unless included)
//	secrets/N         the *_file secrets (with secrets only)
//	meta.json         app version, schema version, time
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Backup kinds (Meta.Kind).
const (
	KindManual     = "manual"      // mimamori backup
	KindScheduled  = "scheduled"   // serve, [backup]; the only kind retention removes
	KindPreRestore = "pre-restore" // the state a restore replaced
)

const (
	metaFile    = "meta.json"
	dbName      = "mimamori.db"
	configName  = "config.toml"
	stampLayout = "20060102T150405Z"
)

// Meta describes a backup (meta.json).
type Meta struct {
	AppVersion      string       `json:"app_version"`
	SchemaVersion   int          `json:"schema_version"`
	Created         time.Time    `json:"created"`
	Kind            string       `json:"kind"`
	DataDir         string       `json:"data_dir"`
	ConfigFile      string       `json:"config_file,omitempty"` // where the config file was
	IncludesSecrets bool         `json:"includes_secrets"`
	SecretFiles     []SecretFile `json:"secret_files,omitempty"`
}

// SecretFile is a *_file secret kept in a backup: Path is where it was, Stored its name
// below secrets/.
type SecretFile struct {
	Path   string `json:"path"`
	Stored string `json:"stored"`
}

// Options says what Create backs up.
type Options struct {
	DataDir string
	// ConfigPath is the config file to copy; empty or missing means none.
	ConfigPath string
	// SecretFiles are the *_file secrets of the configuration (config.SecretFiles).
	SecretFiles []string
	// Dir is the folder receiving the backup directory.
	Dir            string
	IncludeSecrets bool
	Kind           string
	AppVersion     string
	Now            func() time.Time
}

// Result is a finished backup.
type Result struct {
	Path     string
	Meta     Meta
	Warnings []string // what the backup does not contain
}

// DefaultDir is where backups go when none is configured.
func DefaultDir(dataDir string) string { return filepath.Join(dataDir, "backups") }

// Create writes a backup while the service may be running.
func Create(ctx context.Context, o Options) (*Result, error) {
	return create(ctx, o, func(dest string) error { return store.VacuumInto(ctx, o.DataDir, dest) })
}

func create(ctx context.Context, o Options, snapshot func(dest string) error) (res *Result, err error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Kind == "" {
		o.Kind = KindManual
	}
	if o.Dir == "" {
		o.Dir = DefaultDir(o.DataDir)
	}
	now := o.Now().UTC()
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	name := sanitize(o.AppVersion) + "-" + now.Format(stampLayout)
	if o.Kind == KindPreRestore {
		name = "pre-restore-" + name
	}
	dest, err := mkUnique(o.Dir, name)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dest)
		}
	}()
	dataDest := filepath.Join(dest, "data")
	if err = os.MkdirAll(dataDest, 0o700); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	dbDest := filepath.Join(dataDest, dbName)
	if err = snapshot(dbDest); err != nil {
		return nil, err
	}
	schema, problems, ierr := store.Inspect(ctx, dbDest)
	if o.Kind != KindPreRestore { // the copy of a broken state is still worth keeping
		if ierr != nil {
			return nil, ierr
		}
		if len(problems) > 0 {
			err = fmt.Errorf("backup: the snapshot fails the integrity check: %s", strings.Join(problems, "; "))
			return nil, err
		}
	}

	m := Meta{AppVersion: o.AppVersion, SchemaVersion: schema, Created: now, Kind: o.Kind,
		DataDir: o.DataDir, IncludesSecrets: o.IncludeSecrets}
	res = &Result{Path: dest}

	if o.ConfigPath != "" {
		text, rerr := os.ReadFile(o.ConfigPath)
		switch {
		case errors.Is(rerr, fs.ErrNotExist):
			res.Warnings = append(res.Warnings, "no config file at "+o.ConfigPath+": settings that come from MIMAMORI_* environment variables are not backed up")
		case rerr != nil:
			err = fmt.Errorf("backup: %w", rerr)
			return nil, err
		default:
			out := string(text)
			if !o.IncludeSecrets {
				if out, err = config.StripSecrets(out); err != nil {
					return nil, fmt.Errorf("backup: %w", err)
				}
			}
			if err = writeFile(filepath.Join(dest, "etc", configName), []byte(out)); err != nil {
				return nil, err
			}
			m.ConfigFile = o.ConfigPath
		}
	}
	if o.IncludeSecrets {
		key, rerr := os.ReadFile(secrets.KeyPath(o.DataDir))
		switch {
		case errors.Is(rerr, fs.ErrNotExist):
			res.Warnings = append(res.Warnings, "there is no "+secrets.KeyFile+" yet, so none was backed up")
		case rerr != nil:
			err = fmt.Errorf("backup: %w", rerr)
			return nil, err
		default:
			if err = writeFile(filepath.Join(dataDest, secrets.KeyFile), key); err != nil {
				return nil, err
			}
		}
		for i, p := range o.SecretFiles {
			b, rerr := os.ReadFile(p) //nolint:gosec // G304: secret file paths come from the operator config
			if rerr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("secret file %s was not backed up: %v", p, rerr))
				continue
			}
			stored := strconv.Itoa(i + 1)
			if err = writeFile(filepath.Join(dest, "secrets", stored), b); err != nil {
				return nil, err
			}
			m.SecretFiles = append(m.SecretFiles, SecretFile{Path: p, Stored: stored})
		}
	} else {
		res.Warnings = append(res.Warnings,
			secrets.KeyFile+" and the *_file secrets are not in this backup (it was made without secrets): credentials stored by the web UI "+
				"cannot be restored from it and must be entered again; inline secrets were removed from the config copy")
	}

	b, _ := json.MarshalIndent(m, "", "  ")
	if err = writeFile(filepath.Join(dest, metaFile), append(b, '\n')); err != nil {
		return nil, err
	}
	res.Meta = m
	return res, nil
}

// Entry is a backup found by List.
type Entry struct {
	Name string
	Path string
	Meta Meta
	Size int64 // bytes of the files in the backup directory
}

// List returns the backups in dir, oldest first. Directories without readable metadata are
// skipped.
func List(dir string) ([]Entry, error) {
	des, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	var out []Entry
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		p := filepath.Join(dir, de.Name())
		if m, err := ReadMeta(p); err == nil {
			out = append(out, Entry{Name: de.Name(), Path: p, Meta: m, Size: dirSize(p)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Meta.Created.Before(out[j].Meta.Created) })
	return out, nil
}

// ReadMeta reads meta.json of a backup directory.
func ReadMeta(path string) (Meta, error) {
	var m Meta
	b, err := os.ReadFile(filepath.Join(path, metaFile)) //nolint:gosec // G304: backup directory chosen by the operator
	if err != nil {
		return m, fmt.Errorf("backup: %s is not a backup (no %s)", path, metaFile)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("backup: %s: %w", metaFile, err)
	}
	return m, nil
}

// Prune removes the oldest scheduled backups in dir beyond keep and returns their names.
// Backups of other kinds are never removed.
func Prune(dir string, keep int) ([]string, error) {
	all, err := List(dir)
	if err != nil {
		return nil, err
	}
	var sched []Entry
	for _, e := range all {
		if e.Meta.Kind == KindScheduled {
			sched = append(sched, e)
		}
	}
	var removed []string
	for i := 0; i < len(sched)-keep; i++ {
		if err := os.RemoveAll(sched[i].Path); err != nil {
			return removed, fmt.Errorf("backup: prune: %w", err)
		}
		removed = append(removed, sched[i].Name)
	}
	return removed, nil
}

func sanitize(v string) string {
	if v == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == ' ' {
			return '_'
		}
		return r
	}, v)
}

// mkUnique creates dir/name, or dir/name-N when that exists.
func mkUnique(dir, name string) (string, error) {
	for i := 0; i < 100; i++ {
		p := filepath.Join(dir, name)
		if i > 0 {
			p += "-" + strconv.Itoa(i)
		}
		err := os.Mkdir(p, 0o700)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("backup: %w", err)
		}
	}
	return "", fmt.Errorf("backup: cannot create a directory for %s in %s", name, dir)
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil { //nolint:gosec // G703: path is inside the backup directory chosen by the operator
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src) //nolint:gosec // G304: source paths come from the operator config or backup directory
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode) //nolint:gosec // G304: destination is inside the operator's data or backup directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// dirSize sums the sizes of the regular files below dir; unreadable entries count as 0.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, ierr := d.Info(); ierr == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
