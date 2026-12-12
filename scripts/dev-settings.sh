#!/bin/sh
# Stores the settings of a dev instance (`make dev`, `make ui-check`) in its database, the way
# an operator does, so that deploy/dev/config.toml keeps only bootstrap keys and the instance
# starts without the "stored in the database" warning. A value already stored stays.
# usage: dev-settings.sh BINARY DIR (absolute; DIR gets data/ and library/)
set -eu
bin=$1
dir=$2
mkdir -p "$dir/data" "$dir/library"

set_missing() {
	MIMAMORI_DATA_DIR="$dir/data" "$bin" settings set "$1" "$2" --if-missing --config deploy/dev/config.toml >/dev/null
}
set_missing library_root "$dir/library"
# The download client of the demo data: nothing listens there, and the demo instance asks no one
# (its setup check reports the client as down, so the health line has a failure to show).
set_missing qbittorrent.url http://127.0.0.1:8080
set_missing qbittorrent.username demo
