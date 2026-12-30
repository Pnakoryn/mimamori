// SPDX-License-Identifier: GPL-3.0-or-later

// Package torrentfile holds what download-client adapters and the planner share about
// .torrent files and magnet links: the info hash, the file list, and fetching a file.
package torrentfile

import (
	"context"
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxTorrentFile bounds a .torrent file we fetch to upload it ourselves.
const maxTorrentFile = 10 << 20

// InfoHash returns the lower-case hex v1 info hash of a .torrent file: the SHA-1 of its
// bencoded info dictionary, which is how qBittorrent lists v1 and hybrid torrents.
func InfoHash(file []byte) (string, error) {
	if len(file) == 0 || file[0] != 'd' {
		return "", errors.New("not a bencoded dictionary")
	}
	if err := CheckDepth(file); err != nil {
		return "", err
	}
	for i := 1; i < len(file); {
		if file[i] == 'e' {
			break
		}
		keyEnd, err := bencodeEnd(file, i)
		if err != nil || file[i] < '0' || file[i] > '9' {
			return "", errors.New("malformed dictionary key")
		}
		key := file[i:keyEnd]
		valEnd, err := bencodeEnd(file, keyEnd)
		if err != nil {
			return "", err
		}
		if string(key) == "4:info" {
			if file[keyEnd] != 'd' {
				return "", errors.New("info is not a dictionary")
			}
			sum := sha1.Sum(file[keyEnd:valEnd]) //nolint:gosec // see import
			return hex.EncodeToString(sum[:]), nil
		}
		i = valEnd
	}
	return "", errors.New("no info dictionary")
}

// MaxDepth is the deepest list/dictionary nesting a .torrent file may have. Real files nest
// about four levels; the parsers recurse once per level, and a stack overflow is fatal.
const MaxDepth = 100

// CheckDepth refuses a body nested deeper than MaxDepth. It scans iteratively, so run it
// before any recursive parser sees the body. Malformed bodies pass: the parsers reject them.
func CheckDepth(b []byte) error {
	depth := 0
	for i := 0; i < len(b); {
		switch c := b[i]; {
		case c == 'l' || c == 'd':
			if depth++; depth > MaxDepth {
				return fmt.Errorf("torrent nested deeper than %d levels", MaxDepth)
			}
			i++
		case c == 'e':
			depth--
			i++
		case c == 'i':
			for i < len(b) && b[i] != 'e' {
				i++
			}
			i++
		case c >= '0' && c <= '9':
			n := 0
			for i < len(b) && b[i] >= '0' && b[i] <= '9' {
				if n = n*10 + int(b[i]-'0'); n > len(b) {
					return nil
				}
				i++
			}
			if i >= len(b) || b[i] != ':' {
				return nil
			}
			i += 1 + n
		default:
			return nil
		}
	}
	return nil
}

// bencodeEnd returns the index just after the bencoded value starting at i.
func bencodeEnd(b []byte, i int) (int, error) {
	if i >= len(b) {
		return 0, errors.New("truncated")
	}
	switch c := b[i]; {
	case c == 'i':
		j := i + 1
		for j < len(b) && b[j] != 'e' {
			j++
		}
		if j >= len(b) {
			return 0, errors.New("truncated integer")
		}
		return j + 1, nil
	case c == 'l' || c == 'd':
		j := i + 1
		for j < len(b) && b[j] != 'e' {
			var err error
			if j, err = bencodeEnd(b, j); err != nil {
				return 0, err
			}
		}
		if j >= len(b) {
			return 0, errors.New("truncated list")
		}
		return j + 1, nil
	case c >= '0' && c <= '9':
		n, j := 0, i
		for j < len(b) && b[j] >= '0' && b[j] <= '9' {
			n = n*10 + int(b[j]-'0')
			if n > len(b) {
				return 0, errors.New("string longer than the file")
			}
			j++
		}
		if j >= len(b) || b[j] != ':' || j+1+n > len(b) {
			return 0, errors.New("truncated string")
		}
		return j + 1 + n, nil
	}
	return 0, fmt.Errorf("unexpected byte %q at %d", b[i], i)
}

// MagnetHash returns the lower-case hex v1 info hash of a magnet link (hex or base32 btih).
func MagnetHash(magnet string) (string, error) {
	u, err := url.Parse(magnet)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return "", errors.New("not a magnet link")
	}
	for _, xt := range u.Query()["xt"] {
		v, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:")
		if !ok {
			continue
		}
		switch len(v) {
		case 40:
			if _, err := hex.DecodeString(v); err == nil {
				return v, nil
			}
		case 32:
			if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(v)); err == nil {
				return hex.EncodeToString(b), nil
			}
		}
	}
	return "", errors.New("magnet link has no btih info hash")
}

// StatusError is Fetch's error for an answer other than 200. It does not hold the link,
// which may carry a credential.
type StatusError struct {
	Code int
	// RetryAfter is the answer's Retry-After header, as sent.
	RetryAfter string
}

func (e *StatusError) Error() string { return fmt.Sprintf("fetch .torrent: HTTP %d", e.Code) }

// Fetch downloads the .torrent file at link with a client that carries no cookies of the
// download client (the link is a source's). timeout and transport come from hc, which may be
// nil. A stopped add uploads the file itself instead of letting the client fetch the link
// later in the background, and checks it against the release's hash.
func Fetch(ctx context.Context, hc *http.Client, link string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errors.New("fetch .torrent: invalid link") // not wrapped: it quotes the link
	}
	plain := &http.Client{Timeout: 30 * time.Second}
	if hc != nil {
		plain = &http.Client{Timeout: hc.Timeout, Transport: hc.Transport}
	}
	resp, err := plain.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the link, which may carry a credential
		}
		return nil, fmt.Errorf("fetch .torrent: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{Code: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrentFile+1))
	if err != nil {
		return nil, fmt.Errorf("fetch .torrent: %w", err)
	}
	if len(body) > maxTorrentFile {
		return nil, fmt.Errorf("fetch .torrent: larger than %d bytes", maxTorrentFile)
	}
	return body, nil
}
