// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/library"
)

// inDownloadDir reports whether the client holds a finished torrent in download_dir, which
// is the case only for clients that cannot move the files to the series folder themselves.
func (d *Dispatcher) inDownloadDir(savePath string) bool {
	if d.opts.DownloadDir == "" || savePath == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(d.opts.DownloadDir), filepath.Clean(savePath))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// moveFromDownloadDir copies the finished torrent from download_dir into the series folder
// and returns that folder. Each file is copied under a temporary name, its size verified and
// then renamed into place, so a crash or full disk never leaves a half file under the final
// name, and a file that is already there with the same size is left alone (a retry is safe).
// The source stays so the torrent keeps seeding; remove the torrent with its files in the
// client when it is done seeding.
func (d *Dispatcher) moveFromDownloadDir(ctx context.Context, seriesID int64, t client.Torrent) (string, error) {
	if t.Name == "" {
		return "", errors.New("the client reports no torrent name")
	}
	dir, err := library.EnsureFolder(ctx, d.st, d.opts.Root, d.opts.FolderTemplate, seriesID)
	if err != nil {
		return "", fmt.Errorf("series folder: %w", err)
	}
	src := filepath.Join(t.SavePath, t.Name)
	st, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("download_dir must be visible to mimamori for this client: %w", err)
	}
	dst := filepath.Join(dir, t.Name)
	if !st.IsDir() {
		return dir, copyVerified(ctx, src, dst)
	}
	err = filepath.WalkDir(src, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if de.IsDir() {
			return os.MkdirAll(target, 0o755) //nolint:gosec // G301: library folders are shared with the media server (DEPLOY.md, UMask=0002)
		}
		if !de.Type().IsRegular() {
			return nil
		}
		return copyVerified(ctx, p, target)
	})
	return dir, err
}

// copyVerified copies src to dst atomically and checks the size. An existing dst of the
// same size counts as done; a different one is an error (never overwritten).
func copyVerified(ctx context.Context, src, dst string) (err error) {
	in, err := os.Open(src) //nolint:gosec // G304: source is a finished download inside the configured download_dir
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	si, err := in.Stat()
	if err != nil {
		return err
	}
	if di, derr := os.Lstat(dst); derr == nil {
		if di.Size() == si.Size() {
			return nil
		}
		return fmt.Errorf("%s exists with a different size (%d, expected %d); not overwriting", dst, di.Size(), si.Size())
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // G301: library folders are shared with the media server (DEPLOY.md, UMask=0002)
		return err
	}
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".mimamori.tmp")
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644) //nolint:gosec // G302: library media is shared with the media server (DEPLOY.md, UMask=0002)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(tmp)
		}
	}()
	n, err := io.Copy(out, ctxReader{ctx, in})
	if err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if fi, serr := os.Stat(tmp); serr != nil || n != si.Size() || fi.Size() != si.Size() {
		err = fmt.Errorf("copy %s: size mismatch (source %d bytes, copied %d)", filepath.Base(src), si.Size(), n)
		return err
	}
	_ = os.Chtimes(tmp, si.ModTime(), si.ModTime())
	if err = os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
