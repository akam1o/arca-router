"""Build disposable Linux binaries for sqlite-upgrade-lab.py from the repo root."""

import json
import subprocess as sp
import sys
import tempfile
from pathlib import Path


def build(root):
    root.mkdir(mode=0o700)
    source = Path("pkg/datastore/sqlite.go").resolve()
    original = source.read_text()
    stable = "return openSQLite(cfg, sqliteStable)"
    if original.count(stable) != 1:
        raise RuntimeError("review SQLite constructor before building lab")
    with tempfile.TemporaryDirectory() as tmp:
        replacement = Path(tmp, "sqlite.go")
        replacement.write_text(original.replace(stable, """
        if cfg == nil || cfg.SQLitePath != "/run/lab/router.db" {
            return nil, fmt.Errorf("lab-only schema 3 binary")
        }
        return openSQLite(cfg, sqliteReopenV3)"""))
        overlay = Path(tmp, "overlay.json")
        overlay.write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
        sp.run(["go", "build", "-overlay", overlay, "-o", root / "usr/sbin/arca-routerd",
                "./cmd/arca-routerd"], check=True)
    sp.run(["go", "build", "-o", root / "usr/bin/arca", "./cmd/arca"], check=True)
    sp.run(["go", "test", "-c", "-o", root / "offline.test", "./pkg/datastore"], check=True)


if __name__ == "__main__":
    build(Path(sys.argv[1]).resolve())
