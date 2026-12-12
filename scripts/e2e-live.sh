#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Run the live integration suite (internal/live) against the real services and print a
# pass/skip/fail table. Configuration comes from .env.e2e (git-ignored, see .env.e2e.example)
# or from the environment. With no secrets every check skips and the exit code is 0.
# Secrets are never printed; the report fails the run if one shows up in the test output.
#
# Usage: scripts/e2e-live.sh [-e env-file] [-- extra go test args]
set -euo pipefail

cd "$(dirname "$0")/.."

env_file=.env.e2e
while getopts "e:h" opt; do
	case $opt in
	e) env_file=$OPTARG ;;
	h | *)
		sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	esac
done
shift $((OPTIND - 1))
[ "${1:-}" = "--" ] && shift

if [ -f "$env_file" ]; then
	echo "loading $env_file"
	set -a
	# shellcheck disable=SC1090
	. "$env_file"
	set +a
else
	echo "no $env_file, using the environment only"
fi

# pipefail makes a failing `go test` fail the run even though the report prints the table.
go test -tags live -count=1 -json "$@" ./internal/live/ | go run ./internal/live/livereport
