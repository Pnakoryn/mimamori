#!/usr/bin/env bash
# Mutation testing for the Go packages a change touches, with go-mutesting
# (pinned in tools/mutation/go.mod; gremlins was tried and cannot drop an `&&` operand,
# so it misses the `need >= 0` guard in store.Scope.Includes).
# Input: CHANGED_FILES, whitespace- or newline-separated repo paths (default: Go files that
# differ from main). Output: one surviving mutant per line,
#   <file>:<line>: <original code> -> <mutated code>
# Always exits 0 (report-only, see `mutation_gate` in .loop/config.json). The whole run is
# capped at MUTATE_TIMEOUT seconds (default 300).
set -u
cd "$(dirname "$0")/.." || exit 0

limit=${MUTATE_TIMEOUT:-300}
deadline=$((SECONDS + limit))

files=${CHANGED_FILES:-}
if [ -z "$files" ]; then
	files=$(git diff --name-only "$(git merge-base HEAD main 2>/dev/null || echo HEAD)" -- '*.go' 2>/dev/null)
fi

# Changed non-test Go files -> their package directories, each once.
pkgs=$(for f in $files; do
	case $f in
	*_test.go | */testdata/* | tools/*) continue ;;
	*.go) [ -f "$f" ] && dirname "$f" ;;
	esac
done | sort -u)

if [ -z "$pkgs" ]; then
	echo "mutate-changed: no changed Go package to mutate" >&2
	exit 0
fi

# go-mutesting prints, per mutant, a unified diff and then PASS (tests caught it) or FAIL
# (tests still passed: the mutant survived). Turn each FAIL into one line.
survivors() {
	awk '
	/^--- Original/ { indiff = 1; first = 0; old = ""; new = ""; next }
	indiff && /^@@/ { split($2, a, ","); ln = -a[1]; n = 0; next }
	indiff && /^\+\+\+/ { next }
	indiff && /^-/ { if (!first) { first = 1; line = ln + n } old = old substr($0, 2); n++; next }
	indiff && /^\+/ { new = new substr($0, 2); next }
	indiff && /^ / { n++; next }
	/^FAIL "/ {
		f = $2; gsub(/"/, "", f)
		sub(/^\/tmp\/go-mutesting-[0-9]*\//, "", f); sub(/\.[0-9]+$/, "", f)
		gsub(/^[ \t]+|[ \t]+$/, "", old); gsub(/^[ \t]+|[ \t]+$/, "", new)
		if (old == "") old = "(removed)"
		if (new == "") new = "(removed)"
		printf "%s:%d: %s -> %s\n", f, line, old, new
		indiff = 0
	}
	/^PASS "/ { indiff = 0 }'
}

# go-mutesting mutates the files in place and runs one mutant at a time (internal/store alone
# takes ~15 min serially), so the files are dealt out to MUTATE_JOBS private copies of the tree
# that run side by side. Each go-mutesting process holds ~1.6G (measured on internal/web), and
# in the agent sandbox (AGENT_SANDBOX=on) the session's tmpfs caches count against the same
# 12G MemoryMax, so 8 jobs there got the run killed (exit 143): it defaults to 3.
if [ "${AGENT_SANDBOX:-}" = on ]; then jobs=${MUTATE_JOBS:-3}; else jobs=${MUTATE_JOBS:-8}; fi
tool="go tool -modfile=tools/mutation/go.mod go-mutesting --exec-timeout 120"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

i=0
for dir in $pkgs; do
	# shellcheck disable=SC2086 # $tool is a command line
	# Changed files first, so a time-limited run reaches them before the rest of the package.
	for f in $( (for c in $files; do echo "$c"; done; $tool --list-files "./$dir" 2>/dev/null) |
		grep "^$dir/[^/]*\.go\$" | grep -v '_test\.go$' | awk '!seen[$0]++'); do
		echo "$f" >>"$work/files.$((i % jobs))"
		i=$((i + 1))
	done
done
if [ "$i" -eq 0 ]; then
	echo "mutate-changed: no mutable files in: $(echo "$pkgs" | tr '\n' ' ')" >&2
	exit 0
fi

for list in "$work"/files.*; do
	n=${list##*.}
	(
		mkdir "$work/tree.$n" && tar --exclude=./.git --exclude=./.beads --exclude=./.dev --exclude=./dist --exclude=./mimamori -cf - . | tar -xf - -C "$work/tree.$n" &&
			cd "$work/tree.$n" || exit 0
		left=$((deadline - SECONDS))
		# shellcheck disable=SC2046,SC2086
		timeout "$left" $tool $(cat "$list") 2>&1 | survivors >"$work/out.$n"
	) &
done
wait
sort -u "$work"/out.* 2>/dev/null
if [ $SECONDS -ge "$deadline" ]; then
	echo "mutate-changed: time limit (${limit}s) reached; results incomplete" >&2
fi
exit 0
