// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// A database a newer binary upgraded is not a permissions problem: the hint names the newer
// binary and the backup.
func TestDatabaseNewerThanBinary(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	if err := openSeeded(t, cfg).Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(cfg.DataDir, "mimamori.db")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `INSERT INTO schema_migrations(version, name, applied_at) VALUES (99999, 'future', 0)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	res := want(t, f.run(cfg), "database", Fail, "newer")
	for _, w := range []string{"newer binary", "backup"} {
		if !strings.Contains(res.Hint, w) {
			t.Errorf("hint %q lacks %q", res.Hint, w)
		}
	}
	if strings.Contains(res.Hint, "permissions") {
		t.Errorf("hint %q blames permissions", res.Hint)
	}
}
