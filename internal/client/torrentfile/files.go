// SPDX-License-Identifier: GPL-3.0-or-later

package torrentfile

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Bounds on the file list of a .torrent file. Its content is untrusted.
const (
	// MaxFiles is the most files a torrent may list.
	MaxFiles = 5000
	// maxElem and maxElems bound one path element and the elements of one path.
	maxElem  = 255
	maxElems = 32
	// maxPathBytes bounds the paths of all files together: a torrent whose name is repeated
	// in front of thousands of files must not multiply into a huge list.
	maxPathBytes = 1 << 20
)

// File is one file of a torrent.
type File struct {
	// Path is relative, "/"-separated; in a multi-file torrent it starts with the torrent's
	// name, the folder the client creates.
	Path string `json:"path"`
	Size int64  `json:"size"`
	// Pad marks a padding file (BEP 47): it only aligns the next file, and clients hide it.
	Pad bool `json:"pad,omitempty"`
}

// Files returns the files of a v1 (or hybrid) .torrent file, single-file or multi-file, in
// the order the torrent lists them, which is how clients number them (padding files
// included). Malformed input, v2-only torrents, more than MaxFiles files and unsafe paths
// (absolute, "..", separators inside a path element) are errors.
func Files(b []byte) ([]File, error) {
	if len(b) == 0 || b[0] != 'd' {
		return nil, errors.New("not a bencoded dictionary")
	}
	if err := CheckDepth(b); err != nil {
		return nil, err
	}
	top, err := dict(b)
	if err != nil {
		return nil, err
	}
	raw, ok := top["info"]
	if !ok {
		return nil, errors.New("no info dictionary")
	}
	info, err := dict(raw)
	if err != nil {
		return nil, fmt.Errorf("info: %w", err)
	}
	if _, ok := info["pieces"]; !ok {
		return nil, errors.New("not a v1 torrent (v2-only is not supported)")
	}
	name, err := element(info["name"])
	if err != nil {
		return nil, fmt.Errorf("name: %w", err)
	}
	length, single := info["length"]
	list, multi := info["files"]
	switch {
	case single == multi:
		return nil, errors.New("want either a length or a file list")
	case single:
		n, err := size(length)
		if err != nil {
			return nil, err
		}
		return []File{{Path: name, Size: n}}, nil
	}
	if len(list) == 0 || list[0] != 'l' {
		return nil, errors.New("the file list is not a list")
	}
	var (
		out          []File
		total, paths int64
	)
	for i := 1; ; {
		if i >= len(list) {
			return nil, errors.New("truncated file list")
		}
		if list[i] == 'e' {
			break
		}
		if len(out) >= MaxFiles {
			return nil, fmt.Errorf("more than %d files", MaxFiles)
		}
		end, err := bencodeEnd(list, i)
		if err != nil {
			return nil, err
		}
		f, err := file(list[i:end], name)
		if err != nil {
			return nil, fmt.Errorf("file %d: %w", len(out)+1, err)
		}
		if f.Size > math.MaxInt64-total {
			return nil, errors.New("file sizes overflow")
		}
		total += f.Size
		if paths += int64(len(f.Path)); paths > maxPathBytes {
			return nil, errors.New("file paths are too long")
		}
		out = append(out, f)
		i = end
	}
	if len(out) == 0 {
		return nil, errors.New("no files")
	}
	return out, nil
}

// file reads one entry of the file list of the torrent called name.
func file(b []byte, name string) (File, error) {
	d, err := dict(b)
	if err != nil {
		return File{}, err
	}
	n, err := size(d["length"])
	if err != nil {
		return File{}, err
	}
	list := d["path"]
	if len(list) == 0 || list[0] != 'l' {
		return File{}, errors.New("no path")
	}
	elems := []string{name}
	for i := 1; i < len(list) && list[i] != 'e'; {
		if len(elems) > maxElems {
			return File{}, errors.New("path is too deep")
		}
		end, err := bencodeEnd(list, i)
		if err != nil {
			return File{}, err
		}
		e, err := element(list[i:end])
		if err != nil {
			return File{}, err
		}
		elems = append(elems, e)
		i = end
	}
	if len(elems) == 1 {
		return File{}, errors.New("empty path")
	}
	attr, _ := str(d["attr"]) // optional
	return File{Path: strings.Join(elems, "/"), Size: n, Pad: strings.Contains(attr, "p") || slices.Contains(elems[1:len(elems)-1], ".pad")}, nil
}

// dict splits the bencoded dictionary b into its values by key, each still encoded. A
// repeated key is an error: readers would disagree about which one counts.
func dict(b []byte) (map[string][]byte, error) {
	if len(b) == 0 || b[0] != 'd' {
		return nil, errors.New("not a dictionary")
	}
	out := map[string][]byte{}
	for i := 1; ; {
		if i >= len(b) {
			return nil, errors.New("truncated dictionary")
		}
		if b[i] == 'e' {
			return out, nil
		}
		keyEnd, err := bencodeEnd(b, i)
		if err != nil {
			return nil, err
		}
		key, err := str(b[i:keyEnd])
		if err != nil {
			return nil, errors.New("malformed dictionary key")
		}
		end, err := bencodeEnd(b, keyEnd)
		if err != nil {
			return nil, err
		}
		if _, dup := out[key]; dup {
			return nil, errors.New("repeated dictionary key")
		}
		out[key] = b[keyEnd:end]
		i = end
	}
}

// str returns the content of the encoded string b, as delimited by bencodeEnd.
func str(b []byte) (string, error) {
	if len(b) == 0 || b[0] < '0' || b[0] > '9' {
		return "", errors.New("not a string")
	}
	_, s, ok := strings.Cut(string(b), ":")
	if !ok {
		return "", errors.New("not a string")
	}
	return s, nil
}

// element is one safe path element.
func element(b []byte) (string, error) {
	s, err := str(b)
	switch {
	case err != nil:
		return "", err
	case s == "" || s == "." || s == "..":
		return "", errors.New("unsafe path element")
	case len(s) > maxElem:
		return "", errors.New("path element is too long")
	case strings.ContainsAny(s, "/\\\x00"):
		return "", errors.New("unsafe path element")
	}
	return s, nil
}

// size reads the encoded non-negative integer b.
func size(b []byte) (int64, error) {
	if len(b) < 3 || b[0] != 'i' || b[len(b)-1] != 'e' {
		return 0, errors.New("no length")
	}
	n, err := strconv.ParseInt(string(b[1:len(b)-1]), 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("bad length")
	}
	return n, nil
}
