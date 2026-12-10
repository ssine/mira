#!/bin/sh
set -eu
cd "$(dirname "$0")"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
for mode in classify strict; do
  clang -x c -g -O2 -target bpf -I"/usr/include/$(dpkg-architecture -qDEB_HOST_MULTIARCH)" -c "$mode.bpf.c.txt" -o "$stage/$mode.o"
done
CGO_ENABLED=0 go build -o "$stage/probe" .
mkdir "$stage/pins"
if [ "${1:-}" = native ]; then
  [ "$#" = 4 ] || { echo 'native requires paths to Claude, Codex and AGY' >&2; exit 2; }
  for name in claude codex agy; do
    shift
    cp --reflink=auto -- "$1" "$stage/$name"
    chmod 755 "$stage/$name"
  done
  set -- native
fi
sudo -n unshare --net --mount --propagation private sh -eu -c '
 ip link set lo up
 ip addr add 198.51.100.10/32 dev lo
 ip addr add 198.51.100.20/32 dev lo
 mount -t bpf bpf "$1/pins"
 export MIRA_FIXTURE_BPF_FS="$1/pins"
 "$1/probe" "$1/classify.o"
 if [ "$2" = delegated ] || [ "$2" = native ]; then
   export MIRA_FIXTURE_DELEGATED=1 MIRA_FIXTURE_DROP_UID="$3" MIRA_FIXTURE_DROP_GID="$4"
 fi
 if [ "$2" = native ]; then export MIRA_FIXTURE_NATIVE="$1"; fi
 exec "$1/probe" strict "$1/strict.o"
' probe "$stage" "${1:-root}" "$(id -u)" "$(id -g)"
