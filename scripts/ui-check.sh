#!/bin/sh
# make ui-check: the browser checks of tools/ui-check/check.mjs against a throwaway dev instance
# (docs/UI.md, "Checks"). Like `make dev`: the dev build, loopback, no login, dry run, demo data;
# but its data and library live in a fresh temporary directory, and it listens on UI_CHECK_PORT
# (default 8097), so a running `make dev` is left alone. Not run in CI: the runner has no browser.
set -eu
cd "$(dirname "$0")/.."

if ! command -v node >/dev/null 2>&1; then
	echo "ui-check: Node.js is missing: install Node.js 20 or later." >&2
	exit 2
fi
if [ ! -d tools/ui-check/node_modules/playwright ] || [ ! -d tools/ui-check/node_modules/@axe-core/playwright ]; then
	msg="ui-check: the dependencies are missing: run \`npm ci\` in tools/ui-check (it needs the npm registry)."
	if ! command -v npm >/dev/null 2>&1; then
		echo "$msg (npm is missing)" >&2
		exit 2
	fi
	echo "ui-check: installing the dependencies (npm ci)"
	rc=0
	npm ci --prefix tools/ui-check || rc=$?
	if [ "$rc" -ne 0 ]; then
		echo "$msg (npm ci exited with $rc)" >&2
		exit 2
	fi
fi

port=${UI_CHECK_PORT:-8097}
login_port=$((port + 1))
tmp=$(mktemp -d)
pid=
pid2=
p=
# Stops both instances and deletes their directory, however the script ends.
# Inline, not a function: shellcheck reads a function only the trap calls as unreachable (SC2317).
trap 'for p in $pid $pid2; do kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; done; rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM

go build -tags dev -o "$tmp/mimamori" ./cmd/mimamori
sh scripts/dev-settings.sh "$tmp/mimamori" "$tmp"
MIMAMORI_DEV_DEMO=1 MIMAMORI_DATA_DIR="$tmp/data" MIMAMORI_LISTEN="127.0.0.1:$port" \
	"$tmp/mimamori" serve --config deploy/dev/config.toml >"$tmp/server.log" 2>&1 &
pid=$!

# A second instance with a password set: /login and /login/reset exist only then.
sh scripts/dev-settings.sh "$tmp/mimamori" "$tmp/login"
printf 'ui-check-password\n' | MIMAMORI_DATA_DIR="$tmp/login/data" "$tmp/mimamori" user set-password --password-stdin --config deploy/dev/config.toml >/dev/null
MIMAMORI_DEV_DEMO=1 MIMAMORI_AUTH_MODE=password MIMAMORI_DATA_DIR="$tmp/login/data" MIMAMORI_LISTEN="127.0.0.1:$login_port" \
	"$tmp/mimamori" serve --config deploy/dev/config.toml >"$tmp/login.log" 2>&1 &
pid2=$!

status=0
node tools/ui-check/check.mjs "http://127.0.0.1:$port" "http://127.0.0.1:$login_port" || status=$?
if [ "$status" -eq 2 ]; then
	echo "ui-check: the log of the dev instance:" >&2
	cat "$tmp/server.log" >&2
	echo "ui-check: the log of the login instance:" >&2
	cat "$tmp/login.log" >&2
fi
exit "$status"
