"""Exercise the standalone snapshot against the real datastore migrations."""

import hashlib
import os
import runpy
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
backup = runpy.run_path(str(ROOT / "scripts/backup-sqlite.py"))["backup"]


class SnapshotTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.source = Path(tmp.name) / "source #1.db"
        self.target = self.source.with_name("backup.db")
        self.db = sqlite3.connect(self.source, isolation_level=None)
        self.addCleanup(self.db.close)
        for migration in sorted((ROOT / "pkg/datastore/migrations").glob("*.sql")):
            self.db.executescript(migration.read_text())
        self.db.executescript("""
            PRAGMA journal_mode=WAL;
            PRAGMA wal_autocheckpoint=0;
            BEGIN;
            INSERT INTO running_config(commit_id,config_text,is_current)
            VALUES ('abc','committed',1);
            INSERT INTO commit_history(commit_id,user,config_text)
            VALUES ('abc','admin','committed');
            COMMIT;
        """)

    def test_only_committed_wal_changes_survive_without_sidecars(self):
        self.assertGreater(Path(str(self.source) + "-wal").stat().st_size, 0)
        self.db.execute("BEGIN IMMEDIATE")
        self.db.execute("UPDATE running_config SET config_text='pending'")
        result = backup(self.source, self.target)
        self.assertEqual(result["commit_id"], "abc")
        self.assertEqual(
            result["sha256"], hashlib.sha256(self.target.read_bytes()).hexdigest()
        )
        self.assertEqual(self.target.stat().st_mode & 0o777, 0o600)
        self.assertEqual(list(self.target.parent.glob("backup.db*")), [self.target])
        restored = sqlite3.connect(self.target.as_uri() + "?immutable=1", uri=True)
        self.addCleanup(restored.close)
        self.assertEqual(
            restored.execute("SELECT config_text FROM running_config").fetchall(),
            [("committed",)],
        )

    def test_concurrent_destination_creation(self):
        link = os.link

        def race(source, target):
            target.write_bytes(b"existing")
            link(source, target)

        with patch.object(os, "link", race), self.assertRaises(FileExistsError):
            backup(self.source, self.target)
        self.assertEqual(self.target.read_bytes(), b"existing")
        self.assertFalse(list(self.target.parent.glob(".arca-db-*")))

    def test_invalid_snapshots_not_published(self):
        for change in (
            "DELETE FROM commit_history",
            "UPDATE running_config SET config_text='other'",
            "INSERT INTO schema_version(version) VALUES (99)",
        ):
            with self.subTest(change=change):
                self.db.execute(change)
                with self.assertRaises(ValueError):
                    backup(self.source, self.target)
                self.assertFalse(self.target.exists())
                self.assertFalse(list(self.target.parent.glob(".arca-db-*")))
                self.db.executescript("""
                    INSERT OR IGNORE INTO commit_history(commit_id,user,config_text)
                    VALUES ('abc','admin','committed');
                    UPDATE running_config SET config_text='committed';
                """)

    def test_existing_sidecar_or_dangling_link(self):
        for suffix in ("", "-wal", "-shm", "-journal"):
            entry = Path(str(self.target) + suffix)
            entry.symlink_to("missing")
            with self.assertRaises(FileExistsError):
                backup(self.source, self.target)
            self.assertTrue(entry.is_symlink())
            entry.unlink()


if __name__ == "__main__":
    unittest.main()
