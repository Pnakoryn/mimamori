// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// fileStorage keeps a torrent's files under one folder (the AddRequest's SavePath) with plain
// read and write calls (ADR 0003, follow-up 1). The engine's own file storage was not used:
//   - it maps files into memory by default, which counts the downloaded data as the process's
//     memory and raises SIGBUS when a network share goes away, and only an environment
//     variable switches that off;
//   - its part files lose a half-finished download on restart;
//   - with a persistent completion database it fsyncs after every piece.
//
// Files are written under their final names. A file is fsynced once all of its pieces are
// complete, not after each piece: after a crash the adapter verifies every torrent (see
// cleanMarker), so a piece the database claims but the disk lost is found again. Piece
// completion lives in the database shared by all torrents.
//
// A fresh storage belongs to a torrent whose files this client has not created yet: it refuses
// the torrent when one of its files already exists (checkTargets), so that a torrent never
// writes over, and Remove never deletes, a file it does not own.
type fileStorage struct {
	root       string
	completion storage.PieceCompletion
	fresh      bool
	// kept are the files an earlier removal of this info hash left on disk, by path: a
	// fresh storage accepts one of them that is still as it was left.
	kept map[string]store.EmbeddedKeptFile
	// verify: the files may be kept ones, and the completion database still holds what the
	// earlier run claimed: OpenTorrent drops those claims, the engine then hashes every piece.
	verify bool
	// refused is why OpenTorrent failed. The torrent library only logs that error, drops the
	// metadata and asks the peers for it again, so the engine reads it here (see refusal).
	refused atomic.Pointer[error]
}

func newFileStorage(root string, completion storage.PieceCompletion, fresh bool) *fileStorage {
	return &fileStorage{root: root, completion: completion, fresh: fresh}
}

// torrentFile is one file of a torrent: where it lies in the torrent's data and on disk.
type torrentFile struct {
	path           string // "" for a BEP 47 padding file: zeros, never written
	offset, length int64

	mu sync.Mutex
	f  *os.File // opened on first use, read-write
}

type fileTorrent struct {
	info       *metainfo.Info
	hash       metainfo.Hash
	completion storage.PieceCompletion
	files      []*torrentFile

	mu       sync.Mutex
	complete []bool // the pieces known complete, to fsync a file once all of its are
}

// OpenTorrent implements storage.ClientImpl.
func (s *fileStorage) OpenTorrent(_ context.Context, info *metainfo.Info, hash metainfo.Hash) (storage.TorrentImpl, error) {
	files, err := layout(s.root, info)
	if err == nil && s.fresh {
		err = checkTargets(files, s.kept)
	}
	if err != nil {
		s.refused.Store(&err)
		return storage.TorrentImpl{}, err
	}
	t := &fileTorrent{info: info, hash: hash, completion: s.completion, files: files,
		complete: make([]bool, info.NumPieces())}
	if s.verify {
		// Before the engine reads any piece's completion: nothing the earlier run claimed counts,
		// so nothing is complete (or uploaded) until the verification hashed it.
		for i := range info.NumPieces() {
			if err := s.completion.Set(metainfo.PieceKey{InfoHash: hash, Index: i}, generics.Some(false)); err != nil {
				err = fmt.Errorf("drop the earlier piece completion: %w", err)
				s.refused.Store(&err)
				return storage.TorrentImpl{}, err
			}
		}
	}
	return storage.TorrentImpl{Piece: t.piece, Close: t.close}, nil
}

// layout places a torrent's files under root: root/<name> for a single file, root/<name>/<path>
// for the files of a folder. A path with a component that is empty, "." or "..", or holds a
// path separator or NUL is refused, not cleaned: cleaning "a/../b" to "b" would let a torrent
// name a file outside its own folder.
func layout(root string, info *metainfo.Info) ([]*torrentFile, error) {
	name := info.BestName()
	if name == "" {
		return nil, errors.New("the torrent has no name")
	}
	var out []*torrentFile
	for fi := range info.UpvertedFilesIter() {
		tf := &torrentFile{offset: fi.TorrentOffset, length: fi.Length}
		if !strings.Contains(fi.Attr, "p") {
			comps := []string{name}
			if info.IsDir() {
				comps = append(comps, fi.BestPath()...)
			}
			if !safeComponents(comps) {
				return nil, fmt.Errorf("unsafe file path %q in the torrent", strings.Join(comps, "/"))
			}
			tf.path = filepath.Join(append([]string{root}, comps...)...)
		}
		out = append(out, tf)
	}
	return out, nil
}

// safeComponents reports whether every component names one entry inside its parent folder.
func safeComponents(comps []string) bool {
	if len(comps) == 0 {
		return false
	}
	for _, c := range comps {
		if c == "" || c == "." || c == ".." || strings.ContainsAny(c, "/\x00") ||
			strings.ContainsRune(c, filepath.Separator) {
			return false
		}
	}
	return true
}

// checkTargets refuses a torrent one of whose files already exists: it is not this torrent's
// to write over or to delete. Folders may exist (a torrent named "Season 01" lands in the
// series' folder of that name). The exception is a file in kept (the files an earlier removal of
// this info hash left there) that still has the size and modification time it was left with;
// one that changed since, or that something else created at that path, is foreign.
func checkTargets(files []*torrentFile, kept map[string]store.EmbeddedKeptFile) error {
	for _, f := range files {
		if f.path == "" {
			continue
		}
		st, err := os.Lstat(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check %s: %w", f.path, err)
		}
		if k, ok := kept[f.path]; ok && st.Mode().IsRegular() && st.Size() == k.Size && st.ModTime().UnixNano() == k.ModTime {
			continue
		}
		return &client.InTheWayError{Path: f.path}
	}
	return nil
}

// keptFiles are the torrent's files that exist under root, as they are now: what a removal
// without the files records.
func keptFiles(root string, info *metainfo.Info) ([]store.EmbeddedKeptFile, error) {
	files, err := layout(root, info)
	if err != nil {
		return nil, err
	}
	var out []store.EmbeddedKeptFile
	for _, f := range files {
		if f.path == "" {
			continue
		}
		if st, err := os.Lstat(f.path); err == nil && st.Mode().IsRegular() {
			out = append(out, store.EmbeddedKeptFile{Path: f.path, Size: st.Size(), ModTime: st.ModTime().UnixNano()})
		}
	}
	return out, nil
}

// removeFiles deletes the files the torrent lists under root, then the folders that are left
// empty, bottom-up. A file the torrent does not list stays, and so does its folder; root
// itself is never removed.
func removeFiles(root string, info *metainfo.Info) error {
	files, err := layout(root, info)
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		if f.path == "" {
			continue
		}
		st, err := os.Lstat(f.path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		if st.IsDir() { // not a file this torrent wrote
			continue
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	root = filepath.Clean(root)
	for _, f := range files {
		if f.path == "" {
			continue
		}
		// os.Remove deletes a folder only when it is empty; the first one that is not ends
		// the climb (its parents are not empty either).
		for dir := filepath.Dir(f.path); dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)); dir = filepath.Dir(dir) {
			if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
				break
			}
		}
	}
	return errors.Join(errs...)
}

func (t *fileTorrent) piece(p metainfo.Piece) storage.PieceImpl {
	return &filePiece{t: t, index: p.Index(), off: p.Offset(), length: p.Length()}
}

func (t *fileTorrent) close() error {
	var errs []error
	for _, f := range t.files {
		f.mu.Lock()
		if f.f != nil {
			errs = append(errs, f.f.Close())
			f.f = nil
		}
		f.mu.Unlock()
	}
	return errors.Join(errs...)
}

// open returns the file's handle, creating the file (and its folders) when write is set. A
// missing file read is (nil, nil).
func (f *torrentFile) open(write bool) (*os.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f != nil {
		return f.f, nil
	}
	h, err := os.OpenFile(f.path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) && write {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil { //nolint:gosec // G301: download folders are shared with the media server and qBittorrent group (DEPLOY.md, UMask=0002)
			return nil, err
		}
		h, err = os.OpenFile(f.path, os.O_RDWR|os.O_CREATE, 0o644) //nolint:gosec // G302: downloaded media is shared with the media server (DEPLOY.md, UMask=0002)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.f = h
	return h, nil
}

type filePiece struct {
	t           *fileTorrent
	index       int
	off, length int64
}

// span calls fn for each part of the piece's bytes [off, off+n) that falls into a file (or a
// gap between files, with f nil), with the offset within the file and within the piece.
func (p *filePiece) span(off int64, n int, fn func(f *torrentFile, fileOff int64, b0, b1 int) error) error {
	start := p.off + off
	end := start + int64(n)
	pos := start
	for _, f := range p.t.files {
		fEnd := f.offset + f.length
		if fEnd <= pos || f.length == 0 {
			continue
		}
		if f.offset >= end {
			break
		}
		if f.offset > pos { // a gap (v2 alignment): zeros
			if err := fn(nil, 0, int(pos-start), int(f.offset-start)); err != nil {
				return err
			}
			pos = f.offset
		}
		segEnd := min(end, fEnd)
		if err := fn(f, pos-f.offset, int(pos-start), int(segEnd-start)); err != nil {
			return err
		}
		pos = segEnd
		if pos >= end {
			return nil
		}
	}
	if pos < end {
		return fn(nil, 0, int(pos-start), int(end-start))
	}
	return nil
}

// ReadAt implements io.ReaderAt. A file that is missing or too short ends the read with
// io.EOF, which the engine takes as "the piece is not complete".
func (p *filePiece) ReadAt(b []byte, off int64) (int, error) {
	n := 0
	err := p.span(off, len(b), func(f *torrentFile, fileOff int64, b0, b1 int) error {
		if f == nil || f.path == "" {
			clear(b[b0:b1])
			n = b1
			return nil
		}
		h, err := f.open(false)
		if err != nil {
			return err
		}
		if h == nil {
			return io.EOF
		}
		m, err := h.ReadAt(b[b0:b1], fileOff)
		n = b0 + m
		return err
	})
	return n, err
}

// WriteAt implements io.WriterAt.
func (p *filePiece) WriteAt(b []byte, off int64) (int, error) {
	n := 0
	err := p.span(off, len(b), func(f *torrentFile, fileOff int64, b0, b1 int) error {
		if f == nil || f.path == "" {
			n = b1 // padding: nothing to keep
			return nil
		}
		h, err := f.open(true)
		if err != nil {
			return err
		}
		m, err := h.WriteAt(b[b0:b1], fileOff)
		n = b0 + m
		return err
	})
	return n, err
}

func (p *filePiece) key() metainfo.PieceKey {
	return metainfo.PieceKey{InfoHash: p.t.hash, Index: p.index}
}

// MarkComplete implements storage.PieceImpl: it records the piece and fsyncs the files that
// are now complete.
func (p *filePiece) MarkComplete() error {
	if err := p.t.completion.Set(p.key(), generics.Some(true)); err != nil {
		return err
	}
	p.t.mu.Lock()
	if p.index < len(p.t.complete) {
		p.t.complete[p.index] = true
	}
	var done []*torrentFile
	pl := p.t.info.PieceLength
	_ = p.span(0, int(p.length), func(f *torrentFile, _ int64, _, _ int) error {
		if f == nil || f.path == "" || pl == 0 {
			return nil
		}
		first, last := int(f.offset/pl), int((f.offset+f.length-1)/pl)
		for i := first; i <= last && i < len(p.t.complete); i++ {
			if !p.t.complete[i] {
				return nil
			}
		}
		done = append(done, f)
		return nil
	})
	p.t.mu.Unlock()
	var errs []error
	for _, f := range done {
		h, err := f.open(true) // a zero-length file is created here
		if err == nil && h != nil {
			err = h.Sync()
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// MarkNotComplete implements storage.PieceImpl.
func (p *filePiece) MarkNotComplete() error {
	p.t.mu.Lock()
	if p.index < len(p.t.complete) {
		p.t.complete[p.index] = false
	}
	p.t.mu.Unlock()
	return p.t.completion.Set(p.key(), generics.Some(false))
}

// Completion implements storage.PieceImpl: what the database says, unless a file of the piece
// is missing or too short (deleted or moved by hand, or by organise's move mode).
func (p *filePiece) Completion() storage.Completion {
	c, err := p.t.completion.Get(p.key())
	if err != nil {
		return storage.Completion{Err: err}
	}
	if c.Ok && c.Complete {
		_ = p.span(0, int(p.length), func(f *torrentFile, fileOff int64, b0, b1 int) error {
			if f == nil || f.path == "" {
				return nil
			}
			st, err := os.Stat(f.path)
			if err != nil || st.Size() < fileOff+int64(b1-b0) {
				c.Complete = false
				return io.EOF
			}
			return nil
		})
		if !c.Complete {
			_ = p.t.completion.Set(p.key(), generics.Some(false))
		}
	}
	p.t.mu.Lock()
	if c.Ok && p.index < len(p.t.complete) {
		p.t.complete[p.index] = c.Complete
	}
	p.t.mu.Unlock()
	return c
}
