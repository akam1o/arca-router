"""Exercise the standalone snapshot against the real datastore migrations."""

import hashlib
import json
import os
import runpy
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
helper = runpy.run_path(str(ROOT / "scripts/backup-sqlite.py"))
backup = helper["backup"]
verify_snapshot = helper["verify_snapshot"]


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

    def test_restore_offline_no_overwrite(self):
        receipt = self.target.with_suffix(".json")
        expected = backup(self.source, self.target)
        receipt.write_text(json.dumps(expected))
        destination = self.target.with_name("restored.db")
        restore = helper["restore"]
        sidecar = Path(str(destination) + "-wal")
        sidecar.touch()
        with self.assertRaises(FileExistsError):
            restore(self.target, receipt, destination)
        sidecar.unlink()
        self.assertEqual(restore(self.target, receipt, destination), expected)
        self.assertNotEqual(destination.stat().st_ino, self.target.stat().st_ino)
        with self.assertRaises(FileExistsError):
            restore(self.target, receipt, destination)
        self.assertEqual(verify_snapshot(destination, receipt), expected)
        destination.unlink()
        self.target.write_bytes(b"damaged")
        with self.assertRaisesRegex(ValueError, "SHA256"):
            restore(self.target, receipt, destination)
        self.assertFalse(destination.exists())

    def test_verify_offline_copy(self):
        original = backup(self.source, self.target)
        receipt = self.target.with_suffix(".json")
        receipt.write_text(json.dumps(original))
        staged = self.target.with_name("staged.db")
        self.target.rename(staged)
        self.assertEqual(verify_snapshot(staged, receipt), original)
        for suffix in ("-shm", "-wal", "-journal"):
            sidecar = Path(str(staged) + suffix)
            sidecar.touch()
            with self.assertRaises(FileExistsError):
                verify_snapshot(staged, receipt)
            sidecar.unlink()
        staged.chmod(0o644)
        with self.assertRaises(ValueError):
            verify_snapshot(staged, receipt)
        staged.chmod(0o600)
        for change in ({"schema": 1}, {"commit_id": "other"}, {"sha256": "0" * 64}):
            receipt.write_text(json.dumps(original | change))
            with self.assertRaises(ValueError):
                verify_snapshot(staged, receipt)
        receipt.write_text(json.dumps(original))
        staged.write_bytes(staged.read_bytes()[:-1])
        with self.assertRaisesRegex(ValueError, "SHA256"):
            verify_snapshot(staged, receipt)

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
