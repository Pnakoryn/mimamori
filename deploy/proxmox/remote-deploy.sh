# SPDX-License-Identifier: GPL-3.0-or-later
# Runs on the Proxmox host as root. Variables are prepended by deploy.sh. Do not run directly.
# shellcheck disable=SC2154  # variables are prepended by deploy.sh
set -euo pipefail

step() { printf '\n==> %s\n' "$*"; }
ok() { printf '    ok: %s\n' "$*"; }
die() { printf '    ERROR: %s\n' "$*" >&2; exit 1; }

FSTAB_TAG="# managed by mimamori deploy (CT $CTID)"
HOST_UID=$((100000 + APP_UID))
HOST_GID=$((100000 + APP_GID))
SMB_VERS=${SMB_VERS:-3.0}
HOST_MNT=${HOST_MNT:-/mnt/anime-share}
SMB_SUBDIR=${SMB_SUBDIR:-}
SMB_CRED=${SMB_CRED:-/root/.smb-anime.cred}
LISTEN=${LISTEN:-0.0.0.0:8085}
# The library folder on the host: LIB_HOST_PATH, or the folder of the share mounted below.
LIB_SRC=${LIB_HOST_PATH:-}
if [ -n "${SMB_SHARE:-}" ] && [ -z "$LIB_SRC" ]; then LIB_SRC=$HOST_MNT${SMB_SUBDIR:+/$SMB_SUBDIR}; fi

[ "$(id -u)" = 0 ] || die "must run as root on the Proxmox host"
command -v pct >/dev/null || die "pct not found: is this a Proxmox host?"

BIN=/usr/local/bin/mimamori
CT_BK=/var/lib/mimamori-backups
STATE_DIR=/var/lib/mimamori-deploy
STATE=$STATE_DIR/ct-$CTID.last

checks() {
	step "Checks"
	pct exec "$CTID" -- systemctl is-active --quiet mimamori.service || {
		pct exec "$CTID" -- journalctl -u mimamori -n 30 --no-pager
		echo "    ERROR: service is not running" >&2
		return 1
	}
	ok "service active"
	port=${LISTEN##*:}
	for _ in $(seq 1 15); do
		pct exec "$CTID" -- curl -fsS "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 && break
		sleep 1
	done
	pct exec "$CTID" -- curl -fsS "http://127.0.0.1:$port/healthz" >/dev/null || { echo "    ERROR: /healthz not answering" >&2; return 1; }
	ok "/healthz answers"
	probe="$CT_LIB/.mimamori-write-probe-$$"
	if pct exec "$CTID" -- su -s /bin/sh mimamori -c "touch '$probe' && rm '$probe'"; then
		ok "mimamori can write to $CT_LIB"
	else
		echo "    WARN: mimamori cannot write to $CT_LIB. Check the folder's permissions (for SMB, the share's ACLs)." >&2
	fi
	pct exec "$CTID" -- su -s /bin/sh mimamori -c "$BIN doctor" || echo "    (doctor reported problems: expected until AniList/qBittorrent are configured)"
}

run_checks() { checks || die "checks failed"; }

need_ct() {
	pct status "$CTID" >/dev/null 2>&1 || die "CT $CTID does not exist"
	[ "$(pct status "$CTID" | awk '{print $2}')" = running ] || die "CT $CTID is not running (pct start $CTID)"
}

# The rollback point of the last upgrade is recorded on the host: "snapshot NAME" or "files DIR".
snap_names() { pct listsnapshot "$CTID" 2>/dev/null | awk '{print $2}' | grep '^pre-upgrade-' || true; }

# Put the CT back to the recorded point. A snapshot rolls back the whole CT (rootfs, so binary,
# unit, database); the file fallback restores the application backup, then the previous binary.
rollback_to_point() {
	[ -f "$STATE" ] || die "no rollback point recorded for CT $CTID ($STATE)"
	read -r kind ref <"$STATE"
	case $kind in
	snapshot)
		step "pct rollback $CTID $ref"
		pct shutdown "$CTID" --timeout 60 >/dev/null 2>&1 || pct stop "$CTID" >/dev/null 2>&1 || true
		pct rollback "$CTID" "$ref" || die "pct rollback $ref failed"
		pct start "$CTID"
		for _ in $(seq 1 60); do
			pct exec "$CTID" -- true >/dev/null 2>&1 && break
			sleep 1
		done
		;;
	files)
		step "Restore $ref and the previous binary in CT $CTID"
		pct exec "$CTID" -- systemctl stop mimamori.service
		# The previous binary goes back first: the new one may not run at all (the case this is
		# for), and the backup is in the previous version's format.
		pct exec "$CTID" -- cp -p "$ref/mimamori.bin" "$BIN" || die "putting back the previous binary from $ref failed"
		# --force: the unit is stopped just above, and a service that crashed after the upgrade
		# leaves a write-ahead log, which restore refuses without it.
		pct exec "$CTID" -- su -s /bin/sh mimamori -c "$BIN restore '$ref' --force --config /etc/mimamori/config.toml" || die "restoring $ref failed"
		pct exec "$CTID" -- systemctl start mimamori.service
		;;
	*) die "unknown rollback point '$kind' in $STATE" ;;
	esac
	ok "rolled back to $kind $ref"
}

if [ "$MODE" = list ]; then
	step "Rollback points of CT $CTID"
	pct status "$CTID" >/dev/null 2>&1 || die "CT $CTID does not exist"
	snap_names
	pct exec "$CTID" -- sh -c "ls -1 $CT_BK 2>/dev/null" || true
	[ ! -f "$STATE" ] || echo "last upgrade: $(cat "$STATE")"
	exit 0
fi

if [ "$MODE" = rollback ]; then
	need_ct
	rollback_to_point
	run_checks
	echo
	echo "Rolled back CT $CTID."
	exit 0
fi

# ---------------------------------------------------------------------------
if [ -n "${SMB_SHARE:-}" ]; then
step "SMB credentials ($SMB_CRED)"
[ -f "$SMB_CRED" ] || die "create $SMB_CRED first: lines 'username=...' and 'password=...', then chmod 600"
perm=$(stat -c %a "$SMB_CRED")
[ "$perm" = 600 ] || [ "$perm" = 400 ] || { chmod 600 "$SMB_CRED"; ok "tightened permissions to 600"; }
grep -q '^username=' "$SMB_CRED" || die "$SMB_CRED has no username= line"
ok "present"

step "Host mount $SMB_SHARE -> $HOST_MNT"
command -v mount.cifs >/dev/null || { apt-get install -y -qq cifs-utils >/dev/null; ok "installed cifs-utils"; }
mkdir -p "$HOST_MNT"
opts="credentials=$SMB_CRED,uid=$HOST_UID,gid=$HOST_GID,forceuid,forcegid,file_mode=0664,dir_mode=0775"
opts="$opts,iocharset=utf8,vers=$SMB_VERS,_netdev,nofail,x-systemd.after=network-online.target"
opts="$opts,x-systemd.before=pve-guests.service"
line="$SMB_SHARE $HOST_MNT cifs $opts 0 0"
if grep -qF "$FSTAB_TAG" /etc/fstab; then
	current=$(grep -A1 -F "$FSTAB_TAG" /etc/fstab | tail -n1)
	if [ "$current" != "$line" ]; then
		cp /etc/fstab "/etc/fstab.bak.$(date +%Y%m%d%H%M%S)"
		awk -v tag="$FSTAB_TAG" -v l="$line" '$0==tag{print;getline;print l;next}{print}' /etc/fstab >/etc/fstab.new
		mv /etc/fstab.new /etc/fstab
		ok "updated fstab entry (backup kept)"
		mountpoint -q "$HOST_MNT" && umount "$HOST_MNT"
	else
		ok "fstab entry up to date"
	fi
else
	cp /etc/fstab "/etc/fstab.bak.$(date +%Y%m%d%H%M%S)"
	printf '%s\n%s\n' "$FSTAB_TAG" "$line" >>/etc/fstab
	ok "added fstab entry (backup kept)"
fi
systemctl daemon-reload
mountpoint -q "$HOST_MNT" || mount "$HOST_MNT" || die "mounting $SMB_SHARE failed (check share name and credentials)"
ok "mounted"
fi
[ -n "$LIB_SRC" ] || die "set LIB_HOST_PATH (a host folder) or SMB_SHARE (a share the host mounts) in deploy.env"
[ -d "$LIB_SRC" ] || die "$LIB_SRC does not exist on the host (check LIB_HOST_PATH, or SMB_SUBDIR)"
ok "library folder $LIB_SRC found ($(find "$LIB_SRC" -mindepth 1 -maxdepth 1 | wc -l) entries)"

# ---------------------------------------------------------------------------
step "Container $CTID ($CT_HOSTNAME)"
if pct status "$CTID" >/dev/null 2>&1; then
	name=$(pct config "$CTID" | awk '$1=="hostname:"{print $2}')
	[ "$name" = "$CT_HOSTNAME" ] || die "CT $CTID exists but is '$name', not '$CT_HOSTNAME': refusing to touch it"
	ok "exists"
	want_mp="$LIB_SRC,mp=$CT_LIB,backup=0"
	have_mp=$(pct config "$CTID" | awk '$1=="mp0:"{print $2}')
	if [ "$have_mp" != "$want_mp" ]; then
		pct set "$CTID" --mp0 "$want_mp"
		ok "set mp0 (restart needed)"
		restart=1
	fi
	if [ -n "${DL_DISK_GB:-}" ] && ! pct config "$CTID" | grep -q '^mp1: '; then
		pct set "$CTID" --mp1 "$CT_STORAGE:$DL_DISK_GB,mp=$CT_DL,backup=0"
		ok "added mp1: ${DL_DISK_GB} GB download volume at $CT_DL (restart needed)"
		restart=1
	fi
	have_mem=$(pct config "$CTID" | awk '$1=="memory:"{print $2}')
	[ "$have_mem" = "$CT_MEMORY" ] || { pct set "$CTID" --memory "$CT_MEMORY"; ok "memory -> $CT_MEMORY MB"; }
else
	pvesm list "${CT_TEMPLATE%%:*}" --content vztmpl 2>/dev/null | grep -qF "$CT_TEMPLATE" || {
		pveam update >/dev/null
		pveam download "${CT_TEMPLATE%%:*}" "${CT_TEMPLATE#*vztmpl/}" >/dev/null
		ok "downloaded template"
	}
	net="name=eth0,bridge=$CT_BRIDGE,ip=$CT_IP"
	[ -n "$CT_GW" ] && net="$net,gw=$CT_GW"
	# shellcheck disable=SC2153 # CT_DISK_GB is set by deploy.sh, not a typo of DL_DISK_GB
	pct create "$CTID" "$CT_TEMPLATE" \
		--hostname "$CT_HOSTNAME" --unprivileged 1 --features nesting=1 --ostype debian \
		--cores "$CT_CORES" --memory "$CT_MEMORY" --swap "$CT_SWAP" \
		--rootfs "$CT_STORAGE:$CT_DISK_GB" --net0 "$net" \
		--mp0 "$LIB_SRC,mp=$CT_LIB,backup=0" --onboot 1 \
		${DL_DISK_GB:+--mp1 "$CT_STORAGE:$DL_DISK_GB,mp=$CT_DL,backup=0"} \
		--description "mimamori (deployed by deploy/proxmox/deploy.sh)" >/dev/null
	ok "created"
fi
if [ "$(pct status "$CTID" | awk '{print $2}')" != running ]; then
	pct start "$CTID"
	ok "started"
elif [ "${restart:-0}" = 1 ]; then
	pct reboot "$CTID"
	ok "rebooted to apply mount"
fi

step "Waiting for network in CT $CTID"
for _ in $(seq 1 60); do
	pct exec "$CTID" -- sh -c 'ip -4 route | grep -q "^default"' >/dev/null 2>&1 && break
	sleep 2
done
ip=$(pct exec "$CTID" -- sh -c "ip -4 -o addr show eth0 | awk '{print \$4}' | cut -d/ -f1")
[ -n "$ip" ] || die "no IPv4 address on eth0"
ok "IP $ip"

# ---------------------------------------------------------------------------
step "Base packages"
if ! pct exec "$CTID" -- sh -c 'command -v curl >/dev/null'; then
	pct exec "$CTID" -- sh -c 'export LC_ALL=C; apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates >/dev/null'
	ok "installed curl"
else
	ok "curl present"
fi

step "Install $RELEASE"
arch=$(pct exec "$CTID" -- dpkg --print-architecture)
base=$REPO_URL/releases/download/$RELEASE
# install.sh needs its unit/init files next to it, so fetch the deploy/ files of the same tag.
pct exec "$CTID" -- mkdir -p /root/mimamori-install
for f in install.sh mimamori.service mimamori.openrc; do
	pct exec "$CTID" -- curl -fsSL -o "/root/mimamori-install/$f" "$REPO_URL/raw/refs/tags/$RELEASE/deploy/$f"
done
sum=$(pct exec "$CTID" -- curl -fsSL "$base/SHA256SUMS" | awk -v f="mimamori-linux-$arch" '$2==f{print $1}')
[ -n "$sum" ] || die "no checksum for linux-$arch in $RELEASE"
installed=$(pct exec "$CTID" -- sh -c "$BIN version 2>/dev/null | head -n1" || true)
unit_ok=0
pct exec "$CTID" -- sh -c 'test -f /etc/systemd/system/mimamori.service || test -f /etc/init.d/mimamori' && unit_ok=1
point=
if printf '%s' "$installed" | grep -qF "$RELEASE" && [ "$unit_ok" = 1 ]; then
	ok "already on $RELEASE"
	ok "no rollback point needed"
else
	if [ -z "$installed" ]; then
		ok "first install: no rollback point needed"
	elif printf '%s' "$installed" | grep -qF "$RELEASE"; then
		ok "same version, only the unit is refreshed: no rollback point needed"
	else
		from=$(printf '%s' "$installed" | awk '{print $2}')
		from=$(printf '%s' "$from" | tr -c 'A-Za-z0-9_-' -)
		snap=pre-upgrade-${from:-unknown}
		step "Rollback point before $from -> $RELEASE"
		mkdir -p "$STATE_DIR"
		# A point recorded by an earlier upgrade must never be rolled back to by this one.
		rm -f "$STATE"
		snap_names | grep -qx "$snap" && pct delsnapshot "$CTID" "$snap" >/dev/null
		if pct snapshot "$CTID" "$snap" --description "before the upgrade to $RELEASE" >/dev/null 2>&1; then
			point="snapshot $snap"
			ok "pct snapshot $snap"
			# Keep the newest BACKUP_KEEP pre-upgrade snapshots.
			snap_names | head -n -"$BACKUP_KEEP" | { grep -vx "$snap" || true; } | while read -r old; do pct delsnapshot "$CTID" "$old" >/dev/null && ok "removed old snapshot $old"; done || true
		else
			ok "the storage cannot snapshot this CT (pct snapshot failed): application backup and the previous binary instead"
			dir=$CT_BK/$snap-$(date -u +%Y%m%dT%H%M%SZ)
			# mimamori runs the backup, so it must be able to enter $CT_BK (root-owned): 711 lets it
			# reach its own folder without listing the others.
			pct exec "$CTID" -- sh -c "mkdir -p '$CT_BK' && chmod 711 '$CT_BK' && mkdir -p '$dir' && chown mimamori:mimamori '$dir' && chmod 700 '$dir'"
			pct exec "$CTID" -- su -s /bin/sh mimamori -c "$BIN backup --include-secrets --to '$dir' --config /etc/mimamori/config.toml"
			bdir=$(pct exec "$CTID" -- sh -c "ls -1d '$dir'/*/ | head -n1")
			bdir=${bdir%/}
			[ -n "$bdir" ] || die "mimamori backup left nothing in $dir"
			pct exec "$CTID" -- cp -p "$BIN" "$bdir/mimamori.bin"
			point="files $bdir"
			ok "backup $bdir"
			# Newest first by time (ls -t): the names sort by version string, so v0-10 would come before v0-9.
			pct exec "$CTID" -- sh -c "ls -1dt '$CT_BK'/pre-upgrade-* | tail -n +$((BACKUP_KEEP + 1)) | grep -vxF '$dir' | xargs -r rm -rf" || true
		fi
		echo "$point" >"$STATE"
	fi
	if ! pct exec "$CTID" -- sh /root/mimamori-install/install.sh --url "$base/mimamori-linux-{arch}" --sha256 "$sum" \
		--library "$CT_LIB" --uid "$APP_UID" --gid "$APP_GID"; then
		if [ -n "$point" ]; then
			echo "    ERROR: the install failed; rolling back" >&2
			rollback_to_point
		fi
		die "install of $RELEASE failed"
	fi
	ok "installed ($installed -> $RELEASE)"
fi

if [ -n "${DL_DISK_GB:-}" ]; then
	# On every deploy: a volume added now (also to an existing CT) is owned by root of the CT, and
	# the service user must be able to write to it.
	pct exec "$CTID" -- chown "$APP_UID:$APP_GID" "$CT_DL"
fi

# The config file is never written here: the binary starts on its defaults, and every setting,
# secret included, is in the web UI (Settings) or "mimamori settings set".
if [ -n "${DL_DISK_GB:-}" ]; then
	ok "set the download folder to $CT_DL under Settings if it is not set yet"
fi

if ! checks; then
	if [ -n "$point" ]; then
		echo "    ERROR: the checks failed after the upgrade; rolling back" >&2
		rollback_to_point
		checks || true
		die "upgrade to $RELEASE failed and was rolled back ($point)"
	fi
	die "checks failed"
fi

cat <<DONE

Deployed $RELEASE to CT $CTID at http://$ip:$port  (dry run stays on until you change the mode)
Rollback point: ${point:-none (first install, same version or already current)}${point:+  (roll back: deploy.sh --rollback)}
Next (first install): open http://$ip:$port/setup and enter the setup code, which is in the service's
log and in /var/lib/mimamori/setup-code in the CT. The setup sets the admin password, the client,
AniList and the library folder. Every setting is then changed under Settings, without a restart.
DONE
