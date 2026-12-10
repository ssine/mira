#!/bin/sh
set -eu
cd "$(dirname "$0")/../../../.."
clang -x c -O2 -g -target bpfel -fdebug-prefix-map="$PWD"=. \
  -I"/usr/include/$(dpkg-architecture -qDEB_HOST_MULTIARCH)" \
  -c node/internal/accountegress/guardbpf/guard.c \
  -o node/internal/accountegress/guardbpf/guard.bpf
