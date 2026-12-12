// SPDX-License-Identifier: GPL-3.0-or-later

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

type env struct {
	data, cfg, dir string
}

// newEnv creates a data_dir with a database (one setting "k"), a secret.key and a config
// file with an inline secret.
func newEnv(t *testing.T) env {
	t.Helper()
	root := t.TempDir()
	e := env{data: filepath.Join(root, "data"), cfg: filepath.Join(root, "etc", "config.toml"), dir: filepath.Join(root, "backups")}
	storetest.Seed(t, e.data)
	st, err := store.Open(context.Background(), e.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(context.Background(), "k", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Open(st, e.data); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.cfg), 0o750); err != nil {
		t.Fatal(err)
	}
	cfg := "listen = \"127.0.0.1:1\"\n[qbittorrent]\nurl = \"http://qb:8080\"\npassword = \"hunter2\"\npassword_file = \"/x/pw\"\n[notify.ntfy]\nurl = \"https://ntfy.sh/topic\"\n"
	if err := os.WriteFile(e.cfg, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e env) opts(secretsToo bool) Options {
	return Options{DataDir: e.data, ConfigPath: e.cfg, Dir: e.dir, IncludeSecrets: secretsToo, AppVersion: "v1.2.3"}
}

func setting(t *testing.T, dataDir string) string {
	t.Helper()
	st, err := store.Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var v string
	if err := st.GetSettingJSON(t.Context(), "k", &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestBackupUnderConcurrentWrites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st, err := store.Open(ctx, e.data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := st.WithTx(ctx, func(tx *store.Tx) error {
				for j := 0; j < 5; j++ {
					if err := tx.SetSettingJSON(ctx, fmt.Sprintf("w%d", j), i); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Errorf("write: %v", err)
				return
			}
		}
	}()
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 5; i++ {
		res, err := Create(ctx, e.opts(false))
		if err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		schema, problems, err := store.Inspect(ctx, filepath.Join(res.Path, "data", dbName))
		if err != nil || len(problems) > 0 {
			t.Fatalf("snapshot %d: %v %v", i, err, problems)
		}
		latest, _ := store.MaxSchemaVersion()
		if schema != latest || res.Meta.SchemaVersion != latest {
			t.Errorf("schema = %d / %d, want %d", schema, res.Meta.SchemaVersion, latest)
		}
		// each transaction writes w0..w4 together: a consistent snapshot has them equal
		snap := filepath.Join(res.Path, "data")
		s2, err := store.Open(ctx, snap)
		if err != nil {
			t.Fatal(err)
		}
		var first, last int
		_ = s2.GetSettingJSON(ctx, "w0", &first)
		_ = s2.GetSettingJSON(ctx, "w4", &last)
		_ = s2.Close()
		if first != last {
			t.Errorf("torn snapshot: w0=%d w4=%d", first, last)
		}
	}
	close(stop)
	wg.Wait()
}

func TestSecretsExcludedByDefault(t *testing.T) {
	e := newEnv(t)
	res, err := Create(context.Background(), e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(res.Path, "data", secrets.KeyFile)) {
		t.Error("secret.key was copied without --include-secrets")
	}
	cfg, err := os.ReadFile(filepath.Join(res.Path, "etc", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunter2", "password_file", "ntfy.sh/topic"} {
		if strings.Contains(string(cfg), leak) {
			t.Errorf("config copy still has %q:\n%s", leak, cfg)
		}
	}
	if !strings.Contains(string(cfg), "http://qb:8080") {
		t.Errorf("config copy lost qbittorrent.url:\n%s", cfg)
	}
	if res.Meta.IncludesSecrets || len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "cannot be restored") {
		t.Errorf("meta %+v warnings %v", res.Meta, res.Warnings)
	}

	res, err = Create(context.Background(), e.opts(true))
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(filepath.Join(res.Path, "data", secrets.KeyFile)) || !res.Meta.IncludesSecrets {
		t.Errorf("--include-secrets did not copy the key: %+v", res.Meta)
	}
}

func TestRestoreRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	key, _ := os.ReadFile(secrets.KeyPath(e.data))
	secretFile := filepath.Join(filepath.Dir(e.data), "pw")
	if err := os.WriteFile(secretFile, []byte("pw1"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := e.opts(true)
	o.SecretFiles = []string{secretFile}
	res, err := Create(ctx, o)
	if err != nil {
		t.Fatal(err)
	}

	// change everything after the backup
	st, err := store.Open(ctx, e.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(ctx, "k", "v2"); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	_ = os.WriteFile(secrets.KeyPath(e.data), []byte("other key"), 0o600)
	_ = os.WriteFile(secretFile, []byte("changed"), 0o600)
	_ = os.WriteFile(e.cfg, []byte("listen = \"127.0.0.1:1\"\n"), 0o600)

	rr, err := Restore(ctx, RestoreOptions{Backup: res.Path, DataDir: e.data, ConfigPath: e.cfg, WithConfig: true,
		Listen: "127.0.0.1:1", SafetyDir: e.dir, AppVersion: "v1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := setting(t, e.data); got != "v1" {
		t.Errorf("setting = %q, want v1", got)
	}
	if got, _ := os.ReadFile(secrets.KeyPath(e.data)); string(got) != string(key) {
		t.Error("secret.key not restored")
	}
	if got, _ := os.ReadFile(secretFile); string(got) != "pw1" {
		t.Errorf("secret file = %q", got)
	}
	if got, _ := os.ReadFile(e.cfg); !strings.Contains(string(got), "hunter2") {
		t.Errorf("config not restored: %s", got)
	}
	// the state it replaced is kept and is itself a restorable backup
	if rr.Safety == "" {
		t.Fatal("no safety copy")
	}
	m, err := ReadMeta(rr.Safety)
	if err != nil || m.Kind != KindPreRestore {
		t.Fatalf("safety meta %+v %v", m, err)
	}
	if _, err := Restore(ctx, RestoreOptions{Backup: rr.Safety, DataDir: e.data, Listen: "127.0.0.1:1", SafetyDir: e.dir}); err != nil {
		t.Fatal(err)
	}
	if got := setting(t, e.data); got != "v2" {
		t.Errorf("after restoring the safety copy: %q, want v2", got)
	}
}

func TestRestoreRefusals(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := Create(ctx, e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	base := RestoreOptions{Backup: res.Path, DataDir: e.data, Listen: "127.0.0.1:1", SafetyDir: e.dir}

	t.Run("service running", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		defer func() { _ = ln.Close() }()
		o := base
		o.Listen, o.Force = ln.Addr().String(), true // force does not override a live service
		if _, err := Restore(ctx, o); err == nil || !strings.Contains(err.Error(), "answers") {
			t.Errorf("err = %v", err)
		}
		if got := setting(t, e.data); got != "v1" {
			t.Errorf("data changed: %q", got)
		}
	})

	t.Run("leftover wal needs force", func(t *testing.T) {
		wal := store.DBPath(e.data) + "-wal"
		if err := os.WriteFile(wal, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(ctx, base); err == nil || !strings.Contains(err.Error(), "--force") {
			t.Errorf("err = %v", err)
		}
		o := base
		o.Force = true
		// the bogus WAL is not a real one; Force restores over it
		if _, err := Restore(ctx, o); err != nil {
			t.Errorf("forced restore: %v", err)
		}
		if fileExists(wal) {
			t.Error("old wal left behind")
		}
	})

	t.Run("newer schema", func(t *testing.T) {
		newer := t.TempDir()
		copyDir(t, res.Path, newer)
		db := filepath.Join(newer, "data", dbName)
		latest, _ := store.MaxSchemaVersion()
		bumpSchema(t, db, latest+1)
		before := setting(t, e.data)
		if _, err := Restore(ctx, RestoreOptions{Backup: newer, DataDir: e.data, Listen: "127.0.0.1:1", Force: true, SafetyDir: e.dir}); err == nil ||
			!strings.Contains(err.Error(), "newer than this binary") {
			t.Errorf("err = %v", err)
		}
		if setting(t, e.data) != before {
			t.Error("data changed")
		}
	})

	t.Run("not a backup", func(t *testing.T) {
		if _, err := Restore(ctx, RestoreOptions{Backup: t.TempDir(), DataDir: e.data, SafetyDir: e.dir}); err == nil {
			t.Error("restored an empty directory")
		}
	})

	t.Run("damaged database", func(t *testing.T) {
		bad := t.TempDir()
		copyDir(t, res.Path, bad)
		if err := os.WriteFile(filepath.Join(bad, "data", dbName), []byte("this is not sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(ctx, RestoreOptions{Backup: bad, DataDir: e.data, SafetyDir: e.dir}); err == nil {
			t.Error("restored a damaged database")
		}
	})
}

func TestRestoreKeepsKeyWhenBackupHasNone(t *testing.T) {
	e := newEnv(t)
	res, err := Create(context.Background(), e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(secrets.KeyPath(e.data))
	rr, err := Restore(context.Background(), RestoreOptions{Backup: res.Path, DataDir: e.data, SafetyDir: e.dir})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(secrets.KeyPath(e.data)); string(got) != string(key) {
		t.Error("the current key was replaced")
	}
	if len(rr.Warnings) == 0 {
		t.Error("no warning about the missing key")
	}
}

func TestPruneKeepsManualBackups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(kind string) {
		o := e.opts(false)
		o.Kind = kind
		o.Now = func() time.Time { return now }
		if _, err := Create(ctx, o); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	mk(KindManual)
	for i := 0; i < 4; i++ {
		mk(KindScheduled)
	}
	removed, err := Prune(e.dir, 2)
	if err != nil || len(removed) != 2 {
		t.Fatalf("removed %v, %v", removed, err)
	}
	all, _ := List(e.dir)
	var sched, manual int
	for _, b := range all {
		if b.Meta.Kind == KindScheduled {
			sched++
		} else {
			manual++
		}
	}
	if sched != 2 || manual != 1 {
		t.Errorf("scheduled %d manual %d", sched, manual)
	}
	// the survivors are the newest
	if all[len(all)-1].Meta.Created.Before(all[1].Meta.Created) {
		t.Error("order")
	}
}

func TestSchedulerBacksUpAndPrunes(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	rounds := make(chan struct{}, 16)
	s := &Scheduler{Options: e.opts(false), Interval: 10 * time.Millisecond, Keep: 2, Log: discard(),
		afterRound: func() { rounds <- struct{}{} }}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	// Wait for completed rounds rather than a fixed time: a backup can take longer than
	// any short window under -race. Four rounds with Keep 2 means pruning has happened.
	deadline := time.After(time.Minute)
	for i := 0; i < 4; i++ {
		select {
		case <-rounds:
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("only %d scheduler rounds finished within a minute", i)
		}
	}
	cancel()
	<-done
	all, _ := List(e.dir)
	if len(all) != s.Keep {
		t.Errorf("%d backups kept after 4 rounds, want Keep = %d", len(all), s.Keep)
	}
	for _, b := range all {
		if b.Meta.Kind != KindScheduled {
			t.Errorf("kind %q", b.Meta.Kind)
		}
	}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		return copyFile(p, filepath.Join(dst, rel), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bumpSchema(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, 'future', 0)`, version); err != nil {
		t.Fatal(err)
	}
}

// A crashed service leaves committed rows only in the -wal; the pre-restore copy keeps them.
func TestPreRestoreKeepsWALRowsAndSecretFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	secretFile := filepath.Join(filepath.Dir(e.data), "pw")
	if err := os.WriteFile(secretFile, []byte("pw1"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := e.opts(true)
	o.SecretFiles = []string{secretFile}
	res, err := Create(ctx, o) // the backup to restore: setting k = v1, secret file pw1
	if err != nil {
		t.Fatal(err)
	}

	// commit a row that lives only in the WAL: copy the files while the store is still open
	st, err := store.Open(ctx, e.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(ctx, "k", "v-wal"); err != nil {
		t.Fatal(err)
	}
	crashed := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(crashed, 0o700); err != nil {
		t.Fatal(err)
	}
	db := store.DBPath(e.data)
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(db + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.DBPath(crashed)+suffix, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()
	if st, err := os.Stat(store.DBPath(crashed) + "-wal"); err != nil || st.Size() == 0 {
		t.Fatalf("no WAL to test with: %v", err)
	}
	key, _ := os.ReadFile(secrets.KeyPath(e.data))
	if err := os.WriteFile(secrets.KeyPath(crashed), key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("pw-now"), 0o600); err != nil {
		t.Fatal(err)
	}

	rr, err := Restore(ctx, RestoreOptions{Backup: res.Path, DataDir: crashed, Listen: "127.0.0.1:1", Force: true,
		SafetyDir: e.dir, AppVersion: "v1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := setting(t, crashed); got != "v1" {
		t.Fatalf("restored setting = %q", got)
	}
	if fileExists(filepath.Join(rr.Safety, "data", dbName+"-wal")) {
		t.Error("the safety copy holds a -wal")
	}
	m, err := ReadMeta(rr.Safety)
	if err != nil || len(m.SecretFiles) != 1 {
		t.Fatalf("safety meta %+v %v", m, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rr.Safety, "secrets", m.SecretFiles[0].Stored)); string(b) != "pw-now" {
		t.Errorf("safety secret file = %q, want the old content", b)
	}
	if _, err := Restore(ctx, RestoreOptions{Backup: rr.Safety, DataDir: crashed, Listen: "127.0.0.1:1", SafetyDir: e.dir}); err != nil {
		t.Fatal(err)
	}
	if got := setting(t, crashed); got != "v-wal" {
		t.Errorf("after restoring the safety copy: %q, want v-wal", got)
	}
}

// The most common reason to restore: the current database is damaged. The safety copy then
// holds the database files as they are, with secret.key and the replaced secret files.
func TestRestoreOverCorruptDatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	secretFile := filepath.Join(filepath.Dir(e.data), "pw")
	if err := os.WriteFile(secretFile, []byte("pw1"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := e.opts(true)
	o.SecretFiles = []string{secretFile}
	res, err := Create(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(secrets.KeyPath(e.data))
	db := store.DBPath(e.data)
	for path, content := range map[string]string{db: "this is not sqlite", db + "-wal": "wal bytes", db + "-shm": "shm bytes", secretFile: "pw-now"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rr, err := Restore(ctx, RestoreOptions{Backup: res.Path, DataDir: e.data, Listen: "127.0.0.1:1", Force: true,
		SafetyDir: e.dir, AppVersion: "v1.2.3"})
	if err != nil {
		t.Fatalf("restore over a corrupt database: %v", err)
	}
	if got := setting(t, e.data); got != "v1" {
		t.Errorf("restored setting = %q", got)
	}
	if rr.Safety == "" {
		t.Fatal("no safety copy")
	}
	for name, want := range map[string]string{dbName: "this is not sqlite", dbName + "-wal": "wal bytes", dbName + "-shm": "shm bytes", secrets.KeyFile: string(key)} {
		if b, _ := os.ReadFile(filepath.Join(rr.Safety, "data", name)); string(b) != want {
			t.Errorf("safety copy %s = %q, want %q", name, b, want)
		}
	}
	m, err := ReadMeta(rr.Safety)
	if err != nil || m.Kind != KindPreRestore || len(m.SecretFiles) != 1 {
		t.Fatalf("safety meta %+v %v", m, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rr.Safety, "secrets", m.SecretFiles[0].Stored)); string(b) != "pw-now" {
		t.Errorf("safety secret file = %q, want the old content", b)
	}
	if !slices.ContainsFunc(rr.Warnings, func(w string) bool { return strings.Contains(w, "raw copy") }) {
		t.Errorf("no warning about the raw copy: %q", rr.Warnings)
	}
}

// A restored secret file keeps the mode of the file it replaces; a new one is 0600.
func TestRestoreKeepsSecretFileMode(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := filepath.Dir(e.data)
	shared, gone := filepath.Join(dir, "shared"), filepath.Join(dir, "gone")
	for _, p := range []string{shared, gone} {
		if err := os.WriteFile(p, []byte("s"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o := e.opts(true)
	o.SecretFiles = []string{shared, gone}
	res, err := Create(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, RestoreOptions{Backup: res.Path, DataDir: e.data, Listen: "127.0.0.1:1", SafetyDir: e.dir}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]fs.FileMode{shared: 0o640, gone: 0o600} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", p, got, want)
		}
	}
}

// Run as root, a restore leaves the files with the owner of data_dir.
func TestRestoreKeepsOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to give files to another user")
	}
	e := newEnv(t)
	res, err := Create(t.Context(), e.opts(true))
	if err != nil {
		t.Fatal(err)
	}
	const uid = 54321
	for _, p := range []string{e.data, store.DBPath(e.data), secrets.KeyPath(e.data)} {
		if err := os.Chown(p, uid, uid); err != nil {
			t.Skip(err)
		}
	}
	if _, err := Restore(t.Context(), RestoreOptions{Backup: res.Path, DataDir: e.data, Listen: "127.0.0.1:1", SafetyDir: e.dir}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{store.DBPath(e.data), secrets.KeyPath(e.data)} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Sys().(*syscall.Stat_t).Uid; got != uid {
			t.Errorf("%s owned by %d, want %d", p, got, uid)
		}
	}
}

func TestSchedulerOnResult(t *testing.T) {
	e := newEnv(t)
	var got []error
	s := &Scheduler{Options: e.opts(false), Keep: 3, Log: discard(),
		OnResult: func(_ context.Context, err error) { got = append(got, err) }}
	s.Options.Kind = KindScheduled
	bad := *s
	bad.Options.DataDir = filepath.Join(t.TempDir(), "missing")
	bad.once(context.Background(), e.dir)
	s.once(context.Background(), e.dir)
	if len(got) != 2 || got[0] == nil || got[1] != nil {
		t.Errorf("OnResult errors = %v, want [error nil]", got)
	}
}
