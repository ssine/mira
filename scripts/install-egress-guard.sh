#!/bin/sh
# Install the optional systemd one-shot preparer for a Linux/WSL Node.
# Arguments are administrator-controlled. No Mira worker runs with root privileges.
set -eu
if [ "$#" -ne 6 ] || [ "$(id -u)" -ne 0 ]; then
  echo 'Usage (root): install-egress-guard.sh IMAGE TRUSTED_SHA256 ACCOUNT_EGRESS_DIR CGROUP_PARENT UID GID' >&2
  exit 2
fi
image=$1
digest=$2
account_dir=$3
cgroup_parent=$4
node_uid=$5
node_gid=$6
case "$account_dir" in /*) ;; *) echo 'absolute account-egress directory required' >&2; exit 2 ;; esac
case "$cgroup_parent" in /sys/fs/cgroup/*) ;; *) echo 'delegated cgroup required' >&2; exit 2 ;; esac
for arg in "$account_dir" "$cgroup_parent"; do
  case "$arg" in *[!A-Za-z0-9_./@:+-]*) echo 'use the native setup command for paths with systemd quoting requirements' >&2; exit 2 ;; esac
done
case "$node_uid" in ''|*[!0-9]*) exit 2 ;; esac
case "$node_gid" in ''|*[!0-9]*) exit 2 ;; esac
case "$digest" in ''|*[!0-9a-f]*) exit 2 ;; esac
[ "${#digest}" = 64 ] || exit 2
key=$(printf '%s' "$account_dir" | sha256sum | cut -c1-20)
unit=mira-egress-"$key"
dest=/usr/local/libexec/mira-egress
install -d -m 0755 "$dest"
stage=$(mktemp "$dest/.image.XXXXXXXX")
trap 'rm -f "$stage"' EXIT HUP INT TERM
install -m 0755 "$image" "$stage"
actual=$(sha256sum "$stage" | cut -d ' ' -f 1)
[ "$actual" = "$digest" ] || { echo 'guard image checksum mismatch' >&2; exit 1; }
mv -f "$stage" "$dest/$unit"
cat > "/etc/systemd/system/$unit.service" <<UNIT
[Unit]
Description=Prepare Mira account network rules
ConditionPathIsDirectory=$cgroup_parent
[Service]
Type=oneshot
ExecStart=$dest/$unit egress-guard-setup --mount-bpffs --watch-requests --account-dir $account_dir --cgroup-parent $cgroup_parent --uid $node_uid --gid $node_gid
UNIT
cat > "/etc/systemd/system/$unit.path" <<UNIT
[Unit]
Description=Watch for Mira account gateway configuration
[Path]
PathChanged=$account_dir/guard-request
[Install]
WantedBy=multi-user.target
UNIT
cat > "/etc/systemd/system/$unit.timer" <<UNIT
[Unit]
Description=Reconcile Mira account rules after boot or service replacement
[Timer]
OnBootSec=20s
OnUnitActiveSec=5min
[Install]
WantedBy=timers.target
UNIT
systemctl daemon-reload
systemctl enable --now "$unit.path" "$unit.timer"
systemctl start "$unit.service"
