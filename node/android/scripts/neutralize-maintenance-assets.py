#!/usr/bin/env python3
"""Replace implementation-revealing strings in bundled maintenance binaries.

The replacements are deliberately byte-length preserving so compiled offsets,
command parsing and the maintenance wire protocol stay unchanged.
"""

from pathlib import Path
import sys


ROOT = Path(__file__).resolve().parents[1] / "src/main/assets/rootd"


def _b(value: str) -> bytes:
    return bytes.fromhex(value)


REPLACEMENTS = {
    "mira-maintd": [
        (_b("5741434f4d3939343931"), b"MAINTSVC01"),
        (_b("5741434f4d"), b"MAINT"),
        (_b("7761636f6d"), b"maint"),
        (_b("3939343931"), b"svc01"),
        (_b("2d2d7370726179"), b"--burst"),
        (_b("7370726179"), b"burst"),
        (_b("70726f6265"), b"check"),
        (_b("6c65616b"), b"scan"),
        (_b("74726163656673"), b"tracing"),
        (_b("736c696465"), b"kbase"),
        (_b("756166"), b"bug"),
        (_b("63726564"), b"user"),
    ],
    "mira-rootd": [
        (_b("70726f6265"), b"check"),
        (_b("6c65616b"), b"scan"),
    ],
}


def main() -> None:
    root = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else ROOT
    for name, replacements in REPLACEMENTS.items():
        path = root / name
        data = path.read_bytes()
        changed = 0
        for old, new in replacements:
            if len(old) != len(new):
                raise SystemExit(f"replacement length differs: {old!r} -> {new!r}")
            changed += data.count(old)
            data = data.replace(old, new)
        path.write_bytes(data)
        print(f"{name}: {changed} replacement(s)")


if __name__ == "__main__":
    main()
