// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
)

func itoa(n int) string { return strconv.Itoa(n) }

// PathMap translates paths between mimamori's view (local) and the
// download client's view (remote). Either side may use Windows-style paths
// (`D:\Anime`, `\\nas\share`); those match case-insensitively and accept both
// kinds of separator.
type PathMap struct {
	entries []mapping
}

type mapping struct {
	local, remote path
}

// NewPathMap builds a PathMap from the configured mappings.
func NewPathMap(m []config.PathMapping) PathMap {
	p := PathMap{}
	for _, e := range m {
		p.entries = append(p.entries, mapping{local: parsePath(e.Local), remote: parsePath(e.Remote)})
	}
	return p
}

// ToRemote translates a local path for the client. Paths outside every
// mapping are returned unchanged.
func (p PathMap) ToRemote(local string) string {
	best, rest := -1, []string(nil)
	for i, e := range p.entries {
		if r, ok := e.local.rel(parsePath(local)); ok && (best < 0 || len(e.local.parts) > len(p.entries[best].local.parts)) {
			best, rest = i, r
		}
	}
	if best < 0 {
		return local
	}
	return p.entries[best].remote.join(rest)
}

// ToLocal translates a path reported by the client into a local one. Paths
// outside every mapping are returned unchanged.
func (p PathMap) ToLocal(remote string) string {
	best, rest := -1, []string(nil)
	for i, e := range p.entries {
		if r, ok := e.remote.rel(parsePath(remote)); ok && (best < 0 || len(e.remote.parts) > len(p.entries[best].remote.parts)) {
			best, rest = i, r
		}
	}
	if best < 0 {
		return remote
	}
	return p.entries[best].local.join(rest)
}

// path is a path split into a root and components, remembering its style.
type path struct {
	root    string // "" (relative), "/", "C:", "C:/" style prefix, or "//" for UNC
	parts   []string
	windows bool
}

func parsePath(s string) path {
	p := path{}
	p.windows = strings.Contains(s, `\`) || (len(s) >= 2 && s[1] == ':' && isLetter(s[0]))
	if p.windows {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	switch {
	case p.windows && len(s) >= 2 && s[1] == ':':
		p.root = strings.ToUpper(s[:2])
		s = s[2:]
	case p.windows && strings.HasPrefix(s, "//"):
		p.root = "//"
	case strings.HasPrefix(s, "/"):
		p.root = "/"
	}
	for _, c := range strings.Split(s, "/") {
		if c != "" && c != "." {
			p.parts = append(p.parts, c)
		}
	}
	return p
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

// rel returns the components of o below p, if p is an ancestor of (or equal
// to) o on a component boundary.
func (p path) rel(o path) ([]string, bool) {
	if p.root != o.root || len(o.parts) < len(p.parts) {
		return nil, false
	}
	for i, c := range p.parts {
		if c != o.parts[i] && (!p.windows || !strings.EqualFold(c, o.parts[i])) {
			return nil, false
		}
	}
	return o.parts[len(p.parts):], true
}

// join renders p with extra components appended, in p's own style.
func (p path) join(extra []string) string {
	sep := "/"
	if p.windows {
		sep = `\`
	}
	all := append(append([]string(nil), p.parts...), extra...)
	body := strings.Join(all, sep)
	switch p.root {
	case "/":
		return "/" + body
	case "//":
		return `\\` + body
	case "":
		return body
	default: // drive letter
		return p.root + sep + body
	}
}

// Maps reports whether a mapping covers the local path.
func (p PathMap) Maps(local string) bool {
	lp := parsePath(local)
	for _, e := range p.entries {
		if _, ok := e.local.rel(lp); ok {
			return true
		}
	}
	return false
}
