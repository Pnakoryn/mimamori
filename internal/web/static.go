// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// staticFile is an embedded file of ui/static prepared once at start-up: its bytes, the gzip
// of a text file (nil for images and other compressed formats) and an ETag per encoding.
type staticFile struct {
	body, gz   []byte
	ctype, tag string // tag: the content hash; the ETag is "tag" or "tag-gz"
}

// gzipTypes are the extensions compressed at start-up; everything else is already compressed.
var gzipTypes = []string{".css", ".js", ".svg", ".txt", ".html"}

// minGzip is the size below which a response is sent plain: gzip would not make it smaller.
const minGzip = 512

// loadStatic reads ui/static into memory. A file with a minified copy in ui/min (the stylesheet
// and the scripts) is sent as that copy; TestMinifiedAssetsFresh checks every copy is there
// and current. The minifier itself (package assetmin) stays out of the binary.
func loadStatic() (map[string]*staticFile, error) {
	root, err := fs.Sub(uiFS, "ui/static")
	if err != nil {
		return nil, err
	}
	files := map[string]*staticFile{}
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(uiFS, "ui/min/"+name)
		if errors.Is(err, fs.ErrNotExist) {
			body, err = fs.ReadFile(root, name)
		}
		if err != nil {
			return err
		}
		ext := path.Ext(name)
		sum := sha256.Sum256(body)
		f := &staticFile{body: body, tag: hex.EncodeToString(sum[:8]), ctype: mime.TypeByExtension(ext)}
		if f.ctype == "" {
			f.ctype = http.DetectContentType(body)
		}
		if slices.Contains(gzipTypes, ext) && len(body) >= minGzip {
			if f.gz, err = gzipBytes(body); err != nil {
				return err
			}
		}
		files[name] = f
		return nil
	})
	return files, err
}

// serveStatic answers /static/<name>. A URL with the current asset version (?v=) is cached
// for a year; any other gets an hour and is revalidated with its ETag.
func (s *Server) serveStatic(files map[string]*staticFile) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f := files[strings.TrimPrefix(r.URL.Path, "/static/")]
		if f == nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		if v := r.URL.Query().Get("v"); v != "" && v == s.o.Version && !s.o.Dev {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "public, max-age=3600")
		}
		h.Set("Content-Type", f.ctype)
		body, tag := f.body, f.tag
		if f.gz != nil {
			h.Add("Vary", "Accept-Encoding")
			if acceptsGzip(r) {
				body, tag = f.gz, f.tag+"-gz"
				h.Set("Content-Encoding", "gzip")
			}
		}
		h.Set("ETag", `"`+tag+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	}
}

// acceptsGzip reports whether the request's Accept-Encoding allows gzip (not with q=0).
func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		q, ok := strings.CutPrefix(strings.TrimSpace(params), "q=")
		if !ok {
			return true
		}
		f, err := strconv.ParseFloat(q, 64)
		return err == nil && f > 0
	}
	return false
}

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

func gzipBytes(b []byte) ([]byte, error) {
	var out bytes.Buffer
	zw, _ := gzipPool.Get().(*gzip.Writer)
	defer gzipPool.Put(zw)
	zw.Reset(&out)
	if _, err := zw.Write(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writeHTML writes a rendered page or fragment, gzip-compressed when the request accepts it.
func writeHTML(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Add("Vary", "Accept-Encoding")
	if len(body) >= minGzip && acceptsGzip(r) {
		if gz, err := gzipBytes(body); err == nil {
			body = gz
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
