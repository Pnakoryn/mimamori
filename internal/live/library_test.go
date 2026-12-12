// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// probeFS is the little filesystem surface the library probe needs. Paths are relative to
// the library folder and use forward slashes.
type probeFS interface {
	ReadDir(p string) ([]os.FileInfo, error)
	Stat(p string) (os.FileInfo, error)
	Mkdir(p string, perm os.FileMode) error
	WriteFile(p string, data []byte, perm os.FileMode) error
	ReadFile(p string) ([]byte, error)
	Rename(oldp, newp string) error
	Remove(p string) error
}

// localFS is a probeFS on a directory of the local filesystem.
type localFS struct{ root string }

func (l localFS) abs(p string) string { return path.Join(l.root, p) }

func (l localFS) ReadDir(p string) ([]os.FileInfo, error) {
	ents, err := os.ReadDir(l.abs(p))
	if err != nil {
		return nil, err
	}
	var out []os.FileInfo
	for _, en := range ents {
		if fi, err := en.Info(); err == nil {
			out = append(out, fi)
		}
	}
	return out, nil
}
func (l localFS) Stat(p string) (os.FileInfo, error)     { return os.Stat(l.abs(p)) }
func (l localFS) Mkdir(p string, perm os.FileMode) error { return os.Mkdir(l.abs(p), perm) }
func (l localFS) WriteFile(p string, d []byte, m os.FileMode) error {
	return os.WriteFile(l.abs(p), d, m)
}
func (l localFS) ReadFile(p string) ([]byte, error) { return os.ReadFile(l.abs(p)) }
func (l localFS) Rename(a, b string) error          { return os.Rename(l.abs(a), l.abs(b)) }
func (l localFS) Remove(p string) error             { return os.Remove(l.abs(p)) }

// smbFS is a probeFS on a folder of an SMB share.
type smbFS struct {
	share *smb2.Share
	base  string
}

func (s smbFS) abs(p string) string                     { return path.Join(s.base, p) }
func (s smbFS) ReadDir(p string) ([]os.FileInfo, error) { return s.share.ReadDir(s.abs(p)) }
func (s smbFS) Stat(p string) (os.FileInfo, error)      { return s.share.Stat(s.abs(p)) }
func (s smbFS) Mkdir(p string, perm os.FileMode) error  { return s.share.Mkdir(s.abs(p), perm) }
func (s smbFS) WriteFile(p string, d []byte, m os.FileMode) error {
	return s.share.WriteFile(s.abs(p), d, m)
}
func (s smbFS) ReadFile(p string) ([]byte, error) { return s.share.ReadFile(s.abs(p)) }
func (s smbFS) Rename(a, b string) error          { return s.share.Rename(s.abs(a), s.abs(b)) }
func (s smbFS) Remove(p string) error             { return s.share.Remove(s.abs(p)) }

// openSMB connects to the share. The returned func closes the connection.
func openSMB(ctx context.Context, e Env) (probeFS, func(), error) {
	host, shareName, err := SplitShare(e.SMBShare)
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "445")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, nil, err
	}
	sd := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: e.SMBUser, Password: e.SMBPassword}}
	sess, err := sd.DialContext(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	sh, err := sess.Mount(shareName)
	if err != nil {
		_ = sess.Logoff()
		_ = conn.Close()
		return nil, nil, err
	}
	closeAll := func() { _ = sh.Umount(); _ = sess.Logoff(); _ = conn.Close() }
	return smbFS{share: sh, base: strings.Trim(strings.ReplaceAll(e.SMBLibrary, `\`, "/"), "/")}, closeAll, nil
}

func TestLibrarySMB(t *testing.T) {
	e := loadEnv(t)
	if e.SMBShare == "" || e.SMBUser == "" || e.SMBPassword == "" || e.SMBLibrary == "" {
		t.Skip("E2E_SMB_SHARE, E2E_SMB_USER, E2E_SMB_PASSWORD and E2E_SMB_LIBRARY (or *_FILE) not all set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	fsys, closeFn, err := openSMB(ctx, e)
	if err != nil {
		fatalf(t, e, "connect to %s as %s: %v", e.SMBShare, e.SMBUser, err)
	}
	defer closeFn()
	runLibraryProbe(t, e, fsys, e.SMBShare+"/"+e.SMBLibrary)
}

func TestLibraryLocal(t *testing.T) {
	e := loadEnv(t)
	if e.LibraryRoot == "" {
		t.Skip("E2E_LIBRARY_ROOT not set (use it when running inside the CT instead of SMB)")
	}
	runLibraryProbe(t, e, localFS{root: strings.ReplaceAll(e.LibraryRoot, `\`, "/")}, e.LibraryRoot)
}

// runLibraryProbe lists the library root read-only, then writes, reads back, renames and
// deletes a probe file in <library>/_mimamori-e2e/. Everything it creates is removed again,
// and a leftover fails the run.
func runLibraryProbe(t *testing.T, e Env, fsys probeFS, label string) {
	t.Helper()
	root, err := fsys.ReadDir(".")
	if err != nil {
		fatalf(t, e, "list library root %s: %v", label, err)
	}
	logf(t, e, "library %s lists %d entries", label, len(root))

	created := false
	t.Cleanup(func() {
		ents, err := fsys.ReadDir(Folder)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return
		case err != nil:
			errorf(t, e, "cleanup: listing %s: %v", Folder, err)
			return
		}
		for _, fi := range ents {
			if strings.HasPrefix(fi.Name(), "probe-") {
				if err := fsys.Remove(Folder + "/" + fi.Name()); err != nil {
					errorf(t, e, "cleanup: removing %s: %v", fi.Name(), err)
				}
			}
		}
		if err := fsys.Remove(Folder); err != nil && created {
			errorf(t, e, "cleanup: removing folder %s: %v", Folder, err)
		}
		if _, err := fsys.Stat(Folder); err == nil {
			left, _ := fsys.ReadDir(Folder)
			errorf(t, e, "LEFTOVER: %s still exists in %s (%d entries)", Folder, label, len(left))
		}
	})

	if _, err := fsys.Stat(Folder); errors.Is(err, fs.ErrNotExist) {
		if err := fsys.Mkdir(Folder, 0o755); err != nil {
			fatalf(t, e, "create %s: %v", Folder, err)
		}
		created = true
	}

	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 2048)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	a := Folder + "/probe-" + hex.EncodeToString(id) + ".bin"
	b := Folder + "/probe-" + hex.EncodeToString(id) + ".renamed"

	if err := fsys.WriteFile(a, payload, 0o644); err != nil {
		fatalf(t, e, "write %s: %v", a, err)
	}
	got, err := fsys.ReadFile(a)
	if err != nil || !bytes.Equal(got, payload) {
		fatalf(t, e, "read back %s: err=%v, %d bytes (want %d, identical)", a, err, len(got), len(payload))
	}
	if err := fsys.Rename(a, b); err != nil {
		fatalf(t, e, "rename %s: %v", a, err)
	}
	if _, err := fsys.Stat(a); !errors.Is(err, fs.ErrNotExist) {
		fatalf(t, e, "%s still there after rename (err=%v)", a, err)
	}
	if got, err := fsys.ReadFile(b); err != nil || !bytes.Equal(got, payload) {
		fatalf(t, e, "read renamed %s: err=%v", b, err)
	}
	if err := fsys.Remove(b); err != nil {
		fatalf(t, e, "delete %s: %v", b, err)
	}
	if _, err := fsys.Stat(b); !errors.Is(err, fs.ErrNotExist) {
		fatalf(t, e, "%s still there after delete (err=%v)", b, err)
	}
	logf(t, e, "wrote, read back, renamed and deleted a %d byte probe in %s/", len(payload), Folder)
}
