"""Create a standalone, no-overwrite snapshot of a router's SQLite datastore."""

import argparse
import hashlib
import json
import os
import sqlite3
import tempfile
import time
from contextlib import closing
from pathlib import Path


def verify(path):
    # Read only the published bytes, without relying on a WAL or SHM file.
    uri = path.absolute().as_uri() + "?mode=ro&immutable=1"
    with closing(sqlite3.connect(uri, uri=True)) as db:
        if db.execute("PRAGMA integrity_check(1)").fetchone() != ("ok",):
            raise ValueError("SQLite integrity check failed")
        schema = db.execute("SELECT max(version) FROM schema_version").fetchone()[0]
        if schema not in (1, 2):
            raise ValueError("unsupported datastore schema")
        current = db.execute(
            """SELECT r.commit_id, r.config_text = h.config_text
               FROM running_config r LEFT JOIN commit_history h USING (commit_id)
               WHERE r.is_current = 1"""
        ).fetchall()
        if len(current) != 1 or not current[0][0] or not current[0][1]:
            raise ValueError("expected a current configuration matching commit history")
        for table in ("audit_log", "config_locks", "candidate_configs"):
            db.execute(f"SELECT 1 FROM {table} LIMIT 1")
    return {"schema": schema, "commit_id": current[0][0]}


def check_sidecars(path):
    for suffix in ("-wal", "-shm", "-journal"):
        if os.path.lexists(str(path) + suffix):
            raise FileExistsError(f"unexpected SQLite sidecar: {path}{suffix}")


def verify_snapshot(path, manifest):
    """Check a staged, offline copy against the original backup receipt."""
    if path.is_symlink() or not path.is_file() or path.stat().st_mode & 0o077:
        raise ValueError("expected a private regular snapshot file")
    check_sidecars(path)
    expected = json.loads(manifest.read_text(encoding="utf-8"))
    if not isinstance(expected, dict) or set(expected) != {
        "sha256",
        "schema",
        "commit_id",
    }:
        raise ValueError("invalid snapshot manifest")
    with path.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    if digest != expected["sha256"]:
        raise ValueError("snapshot SHA256 mismatch")
    result = verify(path)
    result["sha256"] = digest
    if type(expected["schema"]) is not int or result != expected:
        raise ValueError("snapshot schema or commit ID mismatch")
    return result


def backup(source, destination):
    if not source.is_file():
        raise ValueError("source must be an existing SQLite file")
    if os.path.lexists(destination):
        raise FileExistsError(f"destination exists: {destination}")
    check_sidecars(destination)
    # Keep the temporary database and any sidecars private, on the same
    # filesystem as the destination. Never open the destination for writing.
    with tempfile.TemporaryDirectory(prefix=".arca-db-", dir=destination.parent) as tmp:
        path = Path(tmp) / "snapshot.db"
        path.touch(mode=0o600, exist_ok=False)
        uri = source.absolute().as_uri() + "?mode=ro"
        deadline = time.monotonic() + 60

        def progress(status, _remaining, _total):
            if status != sqlite3.SQLITE_DONE and time.monotonic() > deadline:
                raise TimeoutError("SQLite backup did not finish within 60 seconds")

        with (
            closing(sqlite3.connect(uri, uri=True)) as src,
            closing(sqlite3.connect(path)) as dst,
        ):
            src.backup(dst, pages=256, progress=progress, sleep=0.1)
        result = verify(path)
        with path.open("rb") as stream:
            result["sha256"] = hashlib.file_digest(stream, "sha256").hexdigest()
            os.fsync(stream.fileno())
        check_sidecars(destination)
        os.link(path, destination)
        directory = os.open(destination.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
        return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--verify",
        metavar="MANIFEST",
        type=Path,
        help="check an offline snapshot against saved JSON instead of creating a backup",
    )
    parser.add_argument(
        "source", type=Path, help="live database, or offline snapshot with --verify"
    )
    parser.add_argument("destination", type=Path, nargs="?")
    args = parser.parse_args()
    if bool(args.verify) == bool(args.destination):
        parser.error("specify either a destination or --verify MANIFEST")
    try:
        if args.verify:
            print(json.dumps(verify_snapshot(args.source, args.verify)))
        else:
            print(json.dumps(backup(args.source, args.destination)))
    except (OSError, sqlite3.Error, ValueError) as exc:
        parser.error(str(exc))
