#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Gives every tracked file and directory a modification time derived from its git object
# hash, so identical content always has the same mtime and changed content a different one.
#
# Why: go test reuses a cached result only if the files and directories a test opened have
# the same size and mtime as before. A fresh checkout stamps everything with the current
# time, which would make every test that reads testdata (the recognition corpus, the
# library fixtures, the e2e scenarios) run again on every CI run. With content-derived
# times the cache is reused exactly when the content is unchanged. The times lie between
# 2001 and 2010: far enough in the past for go test's "file too new" rule.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

stamp() { # stamp <object-hash> <path>
	touch -m -h -d "@$((1000000000 + 16#${1:0:7}))" -- "$2"
}

# Files: "<mode> <hash> <stage>\t<path>". Symlinks are stamped themselves (-h).
while IFS= read -r -d '' line; do
	read -r _ hash _ <<<"${line%%$'\t'*}"
	stamp "$hash" "${line#*$'\t'}"
done < <(git ls-files -s -z)

# Directories, after the files (stamping a file does not touch its directory): the tree
# hash covers the names and hashes of everything below.
while IFS= read -r -d '' line; do
	read -r _ _ hash <<<"${line%%$'\t'*}"
	path=${line#*$'\t'}
	[ -d "$path" ] && stamp "$hash" "$path"
done < <(git ls-tree -r -d -z HEAD)
stamp "$(git rev-parse 'HEAD^{tree}')" .
