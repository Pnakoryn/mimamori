#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Install or upgrade mimamori on Debian 12 / Alpine (run as root, inside the LXC).
# Re-running upgrades the binary in place; an existing config and the data are never overwritten.
#
#   ./install.sh --binary ./mimamori-linux-amd64 --library /mnt/anime
#   ./install.sh --url https://example.org/mimamori-linux-{arch} --sha256 <hex>
#
# See docs/DEPLOY.md.
set -eu

BIN_DST=/usr/local/bin/mimamori
CONF_DIR=/etc/mimamori
DATA_DIR=/var/lib/mimamori
SVC_USER=mimamori
SVC_GROUP=mimamori

binary=""
url=""
sha256=""
library=/mnt/anime
uid=""
gid=""
start=1

usage() {
	cat <<USAGE
Usage: install.sh [--binary PATH | --url URL] [options]

  --binary PATH   install this local binary
  --url URL       download the binary; "{arch}" becomes amd64 or arm64
  --sha256 HEX    expected SHA-256 of the binary (recommended with --url)
  --library DIR   library folder the service may write to (default: $library)
  --uid N         numeric uid for the $SVC_USER user (first install only)
  --gid N         numeric gid for the $SVC_GROUP group (first install only)
  --no-start      install and enable, but do not (re)start the service
  -h, --help      this text

Without --binary/--url the script looks next to itself and in ./dist for
mimamori or mimamori-linux-<arch>.
USAGE
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

need_arg() {
	[ "$1" -ge 2 ] || die "$2 needs a value"
}

while [ $# -gt 0 ]; do
	case $1 in
	--binary) need_arg $# "$1"; binary=$2; shift 2 ;;
	--url) need_arg $# "$1"; url=$2; shift 2 ;;
	--sha256) need_arg $# "$1"; sha256=$2; shift 2 ;;
	--library) need_arg $# "$1"; library=$2; shift 2 ;;
	--uid) need_arg $# "$1"; uid=$2; shift 2 ;;
	--gid) need_arg $# "$1"; gid=$2; shift 2 ;;
	--no-start) start=0; shift ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "unknown option $1" ;;
	esac
done

[ "$(id -u)" -eq 0 ] || die "run as root"
case $library in /*) ;; *) die "--library must be an absolute path" ;; esac
case $library in *[!A-Za-z0-9_./+@:-]*) die "--library contains unsupported characters" ;; esac
[ -z "$binary" ] || [ -z "$url" ] || die "use either --binary or --url"

case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "unsupported architecture $(uname -m) (amd64 and arm64 only)" ;;
esac

if [ -f /etc/alpine-release ]; then
	init=openrc
elif command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
	init=systemd
else
	die "no systemd or OpenRC found"
fi

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

# 1. Dependencies: CA certificates, plus a downloader when --url is used.
if [ "$init" = openrc ]; then
	apk add --no-cache ca-certificates >/dev/null
	if [ -n "$url" ] && ! command -v wget >/dev/null 2>&1; then apk add --no-cache wget >/dev/null; fi
else
	if [ ! -e /etc/ssl/certs/ca-certificates.crt ] ||
		{ [ -n "$url" ] && ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; }; then
		apt-get update -qq
		apt-get install -y -qq curl ca-certificates >/dev/null
	fi
fi

# 2. Get the binary into a temp file next to the destination (same filesystem, atomic mv).
tmp=$(mktemp /usr/local/bin/.mimamori.XXXXXX)
trap 'rm -f "$tmp"' EXIT INT TERM

if [ -n "$url" ]; then
	real_url=$(printf '%s' "$url" | sed "s/{arch}/$arch/g")
	echo "Downloading $real_url"
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$tmp" "$real_url" || die "download failed"
	else
		wget -q -O "$tmp" "$real_url" || die "download failed"
	fi
else
	if [ -z "$binary" ]; then
		for c in "$here/mimamori" "$here/mimamori-linux-$arch" \
			"$here/../mimamori" "$here/../dist/mimamori-linux-$arch" \
			./mimamori "./mimamori-linux-$arch" "./dist/mimamori-linux-$arch"; do
			if [ -f "$c" ]; then
				binary=$c
				break
			fi
		done
		[ -n "$binary" ] || die "no binary found; pass --binary PATH or --url URL"
	fi
	[ -f "$binary" ] || die "$binary: no such file"
	cp -- "$binary" "$tmp"
fi

if [ -n "$sha256" ]; then
	got=$(sha256sum "$tmp" | cut -d' ' -f1)
	[ "$got" = "$sha256" ] || die "checksum mismatch: got $got, want $sha256"
fi
chmod 0755 "$tmp"
new_version=$("$tmp" version) || die "the binary does not run on this machine (wrong architecture?)"

# 3. System user and directories.
if ! getent group "$SVC_GROUP" >/dev/null 2>&1; then
	if [ "$init" = openrc ]; then
		addgroup -S ${gid:+-g "$gid"} "$SVC_GROUP"
	else
		groupadd --system ${gid:+--gid "$gid"} "$SVC_GROUP"
	fi
fi
if ! getent passwd "$SVC_USER" >/dev/null 2>&1; then
	if [ "$init" = openrc ]; then
		adduser -S -D -H -h "$DATA_DIR" -s /sbin/nologin -G "$SVC_GROUP" ${uid:+-u "$uid"} "$SVC_USER"
	else
		useradd --system --no-create-home --home-dir "$DATA_DIR" --shell /usr/sbin/nologin \
			--gid "$SVC_GROUP" ${uid:+--uid "$uid"} "$SVC_USER"
	fi
fi

install -d -m 0750 -o root -g "$SVC_GROUP" "$CONF_DIR"
install -d -m 0750 -o "$SVC_USER" -g "$SVC_GROUP" "$DATA_DIR"

# 4. Minimal config file (ADR 0006): only data_dir, so the CLI run as the service user
# (`su ... -c 'mimamori user set-password'`) opens the same database as the service;
# the unit's MIMAMORI_DATA_DIR does not reach a su shell. Everything else is a default or lives in
# the web UI. An existing config.toml is left alone (imported once on the next start).
if [ -e "$CONF_DIR/config.toml" ]; then
	echo "Keeping existing $CONF_DIR/config.toml (imported once on the next start)"
else
	printf '# written by install.sh: the data folder of the system install; the rest is in the web UI\ndata_dir = "%s"\n' "$DATA_DIR" \
		>"$CONF_DIR/config.toml"
	chown "root:$SVC_GROUP" "$CONF_DIR/config.toml"
	chmod 0640 "$CONF_DIR/config.toml"
fi

# 5. Binary: replaced atomically (rename); the running process keeps the old inode until restart.
upgrade=0
old_version=""
if [ -e "$BIN_DST" ]; then
	upgrade=1
	old_version=$("$BIN_DST" version 2>/dev/null || echo unknown)
fi
mv -f "$tmp" "$BIN_DST"
trap - EXIT INT TERM

# 6. Service definition.
if [ "$init" = systemd ]; then
	[ -f "$here/mimamori.service" ] || die "mimamori.service not found next to install.sh"
	install -m 0644 "$here/mimamori.service" /etc/systemd/system/mimamori.service
	if [ "$library" != /mnt/anime ]; then
		install -d -m 0755 /etc/systemd/system/mimamori.service.d
		printf '[Service]\nReadWritePaths=%s\n' "$library" \
			>/etc/systemd/system/mimamori.service.d/library.conf
	else
		rm -f /etc/systemd/system/mimamori.service.d/library.conf
	fi
	systemctl daemon-reload
	systemctl enable mimamori.service >/dev/null 2>&1
	if [ "$start" -eq 1 ]; then
		systemctl restart mimamori.service
	fi
else
	[ -f "$here/mimamori.openrc" ] || die "mimamori.openrc not found next to install.sh"
	install -m 0755 "$here/mimamori.openrc" /etc/init.d/mimamori
	rc-update add mimamori default >/dev/null 2>&1 || true
	if [ "$start" -eq 1 ]; then
		rc-service mimamori restart
	fi
fi

if [ "$upgrade" -eq 1 ]; then
	echo "Upgraded: $old_version -> $new_version"
else
	echo "Installed: $new_version"
fi
if [ ! -d "$library" ]; then
	echo "Note: $library does not exist yet; create or mount it before pointing the library at it."
fi
echo "Next:    open http://<host>:8085 and finish the setup there (library folder, qBittorrent, AniList)."
if [ "$init" = systemd ]; then
	echo "Status:  systemctl status mimamori    Logs: journalctl -u mimamori -f"
else
	echo "Status:  rc-service mimamori status   Logs: tail -f /var/log/mimamori.log"
fi
