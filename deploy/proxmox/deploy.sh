#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Deploy (or upgrade) mimamori into an unprivileged Proxmox LXC. The library is a host folder
# (LIB_HOST_PATH) bind-mounted into the CT; optionally the host mounts an SMB share for it (SMB_*).
#
# Runs on your workstation; everything happens on the Proxmox host over SSH.
# Safe to re-run: each step checks the current state first. Re-run with a newer RELEASE to upgrade.
#
#   cp deploy/proxmox/deploy.env.example deploy/proxmox/deploy.env   # adjust
#   deploy/proxmox/deploy.sh [--env FILE] [--dry-run] [--verify]
#   deploy/proxmox/deploy.sh [--env FILE] --list-backups
#   deploy/proxmox/deploy.sh [--env FILE] --rollback [--verify]
#
# An upgrade first takes `pct snapshot CTID pre-upgrade-<version>` and rolls back to it with `pct rollback`
# when the checks after the upgrade fail. When the storage cannot snapshot, it runs `mimamori backup`
# in the CT and keeps the previous binary, and restores both on failure. Same version: no rollback point.
# --rollback does the same by hand. The script installs binary and unit only; it never writes the config.
# --dry-run prints the remote script instead of running it.
# --verify runs `mimamori smoke --quick` (MIMAMORI_BIN, default: from PATH) against SMOKE_URL after
# the deploy (token file: SMOKE_TOKEN_FILE).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
env_file=$here/deploy.env
print_only=0
verify=0
mode=deploy
while [ $# -gt 0 ]; do
	case $1 in
	--env) env_file=$2; shift 2 ;;
	--dry-run) print_only=1; shift ;;
	--verify) verify=1; shift ;;
	--list-backups) mode=list; shift ;;
	--rollback) mode=rollback; shift ;;
	-h | --help) sed -n '3,22p' "$0"; exit 0 ;;
	*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done
[ -f "$env_file" ] || { echo "missing $env_file (copy deploy.env.example)" >&2; exit 1; }
# shellcheck source=deploy/proxmox/deploy.env.example
. "$env_file"

BACKUP_KEEP=${BACKUP_KEEP:-3}
case $BACKUP_KEEP in '' | *[!0-9]* | 0) echo "BACKUP_KEEP must be a number >= 1" >&2; exit 1 ;; esac

if [ "$verify" = 1 ]; then
	[ -n "${SMOKE_URL-}" ] || { echo "--verify needs SMOKE_URL in $env_file" >&2; exit 1; }
	if [ -z "${SMOKE_TOKEN_FILE-}" ] || [ ! -r "$SMOKE_TOKEN_FILE" ]; then
		echo "--verify needs SMOKE_TOKEN_FILE in $env_file, a readable file holding an API token" >&2
		exit 1
	fi
fi

vars="CTID CT_HOSTNAME CT_CORES CT_MEMORY CT_SWAP CT_DISK_GB CT_STORAGE CT_BRIDGE CT_IP CT_GW CT_TEMPLATE
LIB_HOST_PATH SMB_SHARE SMB_SUBDIR SMB_CRED SMB_VERS HOST_MNT CT_LIB APP_UID APP_GID REPO_URL RELEASE LISTEN
DL_DISK_GB CT_DL BACKUP_KEEP"

script=$(
	for v in $vars; do printf '%s=%q\n' "$v" "${!v-}"; done
	printf 'MODE=%s\n' "$mode"
	cat "$here/remote-deploy.sh"
)

if [ "$print_only" = 1 ]; then
	printf '%s\n' "$script"
	exit 0
fi
printf '%s\n' "$script" | ssh -o BatchMode=yes "$PVE_SSH" 'bash -s'

if [ "$verify" = 1 ]; then
	echo "==> smoke --quick of $SMOKE_URL"
	"${MIMAMORI_BIN:-mimamori}" smoke --quick --token-file "$SMOKE_TOKEN_FILE" "$SMOKE_URL"
fi
