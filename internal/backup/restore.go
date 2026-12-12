// SPDX-License-Identifier: GPL-3.0-or-later

package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// RestoreOptions says what Restore replaces.
type RestoreOptions struct {
	// Backup is the backup directory.
	Backup  string
	DataDir string
	// ConfigPath is where the config file lives; it is written only with WithConfig.
	ConfigPath string
	WithConfig bool
	// Listen is the configured listen address; a service answering there is running.
	Listen string
	// Force restores over a database with a leftover write-ahead log (a crashed service).
	// It never overrides a reachable service or a newer schema.
	Force bool
	// SafetyDir receives the copy of the current state (default: data_dir/backups).
	SafetyDir  string
	AppVersion string
	Now        func() time.Time
}

// RestoreResult reports a restore.
type RestoreResult struct {
	Meta     Meta
	Safety   string // the copy of the state that was replaced; empty when there was none
	Warnings []string
}

// Restore replaces the database (and secret.key, secret files and, on request, the config
// file) with those of a backup. The service must be stopped.
func Restore(ctx context.Context, o RestoreOptions) (*RestoreResult, error) {
	meta, err := ReadMeta(o.Backup)
	if err != nil {
		return nil, err
	}
	src := filepath.Join(o.Backup, "data", dbName)
	schema, problems, err := store.Inspect(ctx, src)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("restore: the backup database fails the integrity check: %s", strings.Join(problems, "; "))
	}
	maxSchema, err := store.MaxSchemaVersion()
	if err != nil {
		return nil, err
	}
	if schema > maxSchema {
		return nil, fmt.Errorf("restore: the backup has schema v%d, newer than this binary supports (v%d); use a newer mimamori", schema, maxSchema)
	}
	if o.WithConfig {
		if !fileExists(filepath.Join(o.Backup, "etc", configName)) {
			return nil, errors.New("restore: --with-config, but the backup holds no config file")
		}
		if o.ConfigPath == "" {
			return nil, errors.New("restore: --with-config needs a config path (--config)")
		}
	}
	if err := checkStopped(ctx, o.DataDir, o.Listen, o.Force); err != nil {
		return nil, err
	}

	res := &RestoreResult{Meta: meta}
	dbPath := store.DBPath(o.DataDir)
	keyPath := secrets.KeyPath(o.DataDir)
	targets := []string{dbPath, keyPath}
	var replaced []string // the existing secret files the restore overwrites
	for _, sf := range meta.SecretFiles {
		targets = append(targets, sf.Path)
		if fileExists(sf.Path) {
			replaced = append(replaced, sf.Path)
		}
	}
	if o.WithConfig {
		targets = append(targets, o.ConfigPath)
	}
	owners, err := planOwners(o.DataDir, targets)
	if err != nil {
		return nil, err
	}
	if fileExists(dbPath) {
		// A damaged database is the usual reason to restore, and it cannot be snapshotted:
		// keep its files as they are instead. The -wal and -shm are copied before the
		// attempt, because SQLite deletes those of a file it does not recognise.
		snapshot := func(dest string) error {
			sidecars := []string{"-wal", "-shm"}
			for _, suffix := range sidecars {
				if err := copyFile(dbPath+suffix, dest+suffix, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			verr := store.VacuumInto(ctx, o.DataDir, dest)
			if verr == nil {
				for _, suffix := range sidecars { // the snapshot holds their rows
					if err := os.Remove(dest + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return err
					}
				}
				return nil
			}
			if err := copyFile(dbPath, dest, 0o600); err != nil {
				return errors.Join(verr, err)
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"the current database could not be read (%v); the copy of the previous state holds a raw copy of its files, not a restorable snapshot", verr))
			return nil
		}
		safety, err := create(ctx, Options{DataDir: o.DataDir, ConfigPath: o.ConfigPath, SecretFiles: replaced, Dir: o.SafetyDir,
			IncludeSecrets: true, Kind: KindPreRestore, AppVersion: o.AppVersion, Now: o.Now}, snapshot)
		if err != nil {
			return nil, fmt.Errorf("restore: could not keep a copy of the current state, nothing was changed: %w", err)
		}
		res.Safety = safety.Path
	}

	if err := os.MkdirAll(o.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}
	tmp := dbPath + ".restore"
	if err := copyFile(src, tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("restore: %w", err)
	}
	// A leftover WAL belongs to the replaced database and would corrupt the restored one.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(tmp)
			return nil, fmt.Errorf("restore: %w", err)
		}
	}
	if err := owners.apply(tmp, dbPath); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("restore: %w", err)
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("restore: %w", err)
	}

	if key := filepath.Join(o.Backup, "data", secrets.KeyFile); fileExists(key) {
		if err := copyFile(key, keyPath, 0o600); err != nil {
			return res, fmt.Errorf("restore: the database is restored, but %s is not: %w", secrets.KeyFile, err)
		}
		if err := owners.apply(keyPath, keyPath); err != nil {
			return res, fmt.Errorf("restore: the database is restored, but %s: %w", secrets.KeyFile, err)
		}
	} else {
		res.Warnings = append(res.Warnings,
			"the backup holds no "+secrets.KeyFile+"; the current one was kept. Credentials stored by the web UI can only be read if it is the key they were sealed with; otherwise enter them again")
	}
	for _, sf := range meta.SecretFiles {
		if err := copyFile(filepath.Join(o.Backup, "secrets", sf.Stored), sf.Path, 0o600); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("secret file %s was not restored: %v", sf.Path, err))
		} else if err := owners.apply(sf.Path, sf.Path); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("secret file %s: %v", sf.Path, err))
		}
	}
	switch {
	case o.WithConfig:
		if err := copyFile(filepath.Join(o.Backup, "etc", configName), o.ConfigPath, 0o640); err != nil {
			return res, fmt.Errorf("restore: the database is restored, but the config file is not: %w", err)
		}
		if err := owners.apply(o.ConfigPath, o.ConfigPath); err != nil {
			return res, fmt.Errorf("restore: the database is restored, but the config file: %w", err)
		}
		if !meta.IncludesSecrets {
			res.Warnings = append(res.Warnings, "the restored config file has no inline secrets (the backup was made without --include-secrets); add them again")
		}
	case fileExists(filepath.Join(o.Backup, "etc", configName)):
		res.Warnings = append(res.Warnings, "the config file was left as it is; pass --with-config to restore the one from the backup")
	}
	return res, nil
}

// checkStopped refuses when a service uses the database in dataDir.
func checkStopped(ctx context.Context, dataDir, listen string, force bool) error {
	if host, port, err := net.SplitHostPort(listen); err == nil {
		if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
			host = "127.0.0.1"
		}
		d := net.Dialer{Timeout: time.Second}
		if c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port)); err == nil {
			_ = c.Close()
			return fmt.Errorf("restore: something answers on %s; stop the mimamori service first (systemctl stop mimamori)", listen)
		}
	}
	if st, err := os.Stat(store.DBPath(dataDir) + "-wal"); err == nil && st.Size() > 0 && !force {
		return errors.New("restore: the database has a write-ahead log, so the service is running or crashed; stop it, or pass --force if it crashed")
	}
	return nil
}

// ownerSet maps each file a restore writes to the owner it must have: that of the file it
// replaces, or of data_dir when there was none.
type ownerSet map[string]*syscall.Stat_t

// planOwners works out the owners before anything changes. Only root can give a file to
// another user, so any other user whose files would end up with a different owner is
// refused, naming the user to run as.
func planOwners(dataDir string, targets []string) (ownerSet, error) {
	set := ownerSet{}
	var dirOwner *syscall.Stat_t
	if st, err := os.Stat(dataDir); err == nil {
		dirOwner, _ = st.Sys().(*syscall.Stat_t)
	}
	for _, p := range targets {
		owner := dirOwner
		if st, err := os.Stat(p); err == nil {
			owner, _ = st.Sys().(*syscall.Stat_t)
		}
		if owner == nil {
			continue
		}
		if me := os.Geteuid(); me != 0 && int(owner.Uid) != me {
			name := strconv.Itoa(int(owner.Uid))
			if u, err := user.LookupId(name); err == nil {
				name = u.Username
			}
			return nil, fmt.Errorf("restore: %s belongs to %s, so the restored file would not be theirs; nothing was changed. Run the restore as %s (sudo -u %s ...)", p, name, name, name)
		}
		set[p] = owner
	}
	return set, nil
}

// apply gives file the owner planned for target. It does nothing when not run as root
// (planOwners already checked that the owner is the current user).
func (s ownerSet) apply(file, target string) error {
	owner := s[target]
	if owner == nil || os.Geteuid() != 0 {
		return nil
	}
	if err := os.Chown(file, int(owner.Uid), int(owner.Gid)); err != nil {
		return fmt.Errorf("give %s to its owner: %w", target, err)
	}
	return nil
}
