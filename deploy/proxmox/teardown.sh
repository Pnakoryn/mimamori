#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Remove what deploy.sh created on the Proxmox host:
#   - the container (CTID, only if its hostname matches CT_HOSTNAME), including its root disk,
#     its database and config;
#   - the managed /etc/fstab entry and the host mount of the SMB share;
#   - the empty mount directory.
# The pre-upgrade backups (/var/lib/mimamori-backups inside the CT) go with it.
# Never touches files on the NAS: the share is unmounted, not cleaned. The SMB credentials file is
# kept unless --remove-creds is given.
#
#   deploy/proxmox/teardown.sh [--env FILE] [--yes] [--remove-creds] [--keep-mount] [--dry-run]
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
env_file=$here/deploy.env
yes=0 remove_creds=0 keep_mount=0 print_only=0
while [ $# -gt 0 ]; do
	case $1 in
	--env) env_file=$2; shift 2 ;;
	--yes) yes=1; shift ;;
	--remove-creds) remove_creds=1; shift ;;
	--keep-mount) keep_mount=1; shift ;;
	--dry-run) print_only=1; shift ;;
	-h | --help) sed -n '3,14p' "$0"; exit 0 ;;
	*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done
[ -f "$env_file" ] || { echo "missing $env_file" >&2; exit 1; }
# shellcheck source=deploy/proxmox/deploy.env.example
. "$env_file"
# Without SMB_SHARE the deploy mounted nothing on the host: there is no mount to remove.
[ -n "${SMB_SHARE-}" ] || keep_mount=1

if [ "$yes" != 1 ] && [ "$print_only" != 1 ]; then
	echo "This destroys CT $CTID ($CT_HOSTNAME) on $PVE_SSH, including its database, config, its pre-upgrade snapshots"
	echo "and the backups kept in it (/var/lib/mimamori-backups): copy them out first if you want them."
	[ "$keep_mount" = 1 ] || echo "It also removes the host mount $HOST_MNT ($SMB_SHARE). Files on the NAS are not touched."
	read -r -p "Type the CT id ($CTID) to confirm: " answer
	[ "$answer" = "$CTID" ] || { echo "aborted"; exit 1; }
fi

script=$(
	for v in CTID CT_HOSTNAME HOST_MNT SMB_CRED; do printf '%s=%q\n' "$v" "${!v-}"; done
	printf 'REMOVE_CREDS=%s\nKEEP_MOUNT=%s\n' "$remove_creds" "$keep_mount"
	cat <<'REMOTE'
set -euo pipefail
step() { printf '\n==> %s\n' "$*"; }
ok() { printf '    ok: %s\n' "$*"; }
FSTAB_TAG="# managed by mimamori deploy (CT $CTID)"

step "Container $CTID"
if pct status "$CTID" >/dev/null 2>&1; then
	name=$(pct config "$CTID" | sed -n 's/^hostname: //p')
	if [ "$name" != "$CT_HOSTNAME" ]; then
		echo "    ERROR: CT $CTID is '$name', not '$CT_HOSTNAME': refusing to destroy it" >&2
		exit 1
	fi
	[ "$(pct status "$CTID" | awk '{print $2}')" = running ] && { pct stop "$CTID"; ok "stopped"; }
	# Bind mounts (mp0 -> the SMB share) are never deleted by pct destroy; only the CT's own volumes are (including the optional download volume mp1: incomplete files).
	pct destroy "$CTID" --purge
	ok "destroyed"
	rm -f "/var/lib/mimamori-deploy/ct-$CTID.last"
else
	ok "not present"
fi

if [ "$KEEP_MOUNT" = 1 ]; then
	ok "keeping host mount $HOST_MNT"
else
	step "Host mount $HOST_MNT"
	if mountpoint -q "$HOST_MNT"; then
		umount "$HOST_MNT"
		ok "unmounted"
	fi
	if grep -qF "$FSTAB_TAG" /etc/fstab; then
		cp /etc/fstab "/etc/fstab.bak.$(date +%Y%m%d%H%M%S)"
		awk -v tag="$FSTAB_TAG" '$0==tag{getline;next}{print}' /etc/fstab >/etc/fstab.new
		mv /etc/fstab.new /etc/fstab
		systemctl daemon-reload
		ok "removed fstab entry (backup kept)"
	fi
	if [ -d "$HOST_MNT" ] && ! mountpoint -q "$HOST_MNT"; then
		rmdir "$HOST_MNT" 2>/dev/null && ok "removed empty $HOST_MNT" || ok "$HOST_MNT not empty, left in place"
	fi
fi

if [ "$REMOVE_CREDS" = 1 ] && [ -f "$SMB_CRED" ]; then
	step "Credentials"
	shred -u "$SMB_CRED" 2>/dev/null || rm -f -- "$SMB_CRED"
	ok "removed $SMB_CRED"
fi
echo
echo "Teardown complete."
REMOTE
)

if [ "$print_only" = 1 ]; then
	printf '%s\n' "$script"
	exit 0
fi
printf '%s\n' "$script" | ssh -o BatchMode=yes "$PVE_SSH" 'bash -s'
