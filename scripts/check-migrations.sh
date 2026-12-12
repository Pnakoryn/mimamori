#!/bin/sh
# Fails when a migration that exists on origin/main (or main) is modified, renamed or deleted.
set -eu
dir=internal/store/migrations
base=origin/main
git rev-parse --verify -q "$base" >/dev/null || base=main
git rev-parse --verify -q "$base" >/dev/null || { echo "check-migrations: no origin/main or main to compare with" >&2; exit 1; }
mb=$(git merge-base "$base" HEAD)
# Compare the working tree (tracked files) against the merge base.
bad=$(git diff --name-status "$mb" -- "$dir" | grep -v '^A' || true)
if [ -n "$bad" ]; then
	echo "check-migrations: existing migrations must not be modified or deleted:" >&2
	echo "$bad" >&2
	exit 1
fi
