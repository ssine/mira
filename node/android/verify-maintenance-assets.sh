#!/usr/bin/env bash
set -euo pipefail

apk=${1:?usage: verify-maintenance-assets.sh APK}
manifest=$(cd "$(dirname "$0")" && pwd)/src/main/assets/rootd/SHA256SUMS

while read -r expected name; do
  [[ -n $expected && -n $name ]] || continue
  actual=$(unzip -p "$apk" "assets/rootd/$name" | sha256sum | cut -d' ' -f1)
  [[ $actual == "$expected" ]] || {
    echo "packaged maintenance asset mismatch: $name" >&2
    exit 1
  }
done < "$manifest"

python3 - "$apk" <<'PY'
from pathlib import Path
import sys
import zipfile

forbidden = [
    bytes.fromhex(value)
    for value in (
        "7761636f6d", "3939343931", "70726f6265", "6c65616b",
        "7370726179", "756166", "6b61736c72", "736c696465",
        "63726564", "74726163656673",
    )
]
with zipfile.ZipFile(Path(sys.argv[1])) as archive:
    for name in ("mira-maintd", "mira-rootd"):
        data = archive.read(f"assets/rootd/{name}")
        for label in forbidden:
            if label in data:
                raise SystemExit(f"legacy label {label.decode()} remains in {name}")
PY
unzip -Z1 "$apk" | grep -Fxq "assets/rootd/SHA256SUMS"
