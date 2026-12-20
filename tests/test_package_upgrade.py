"""Replay a complete upgrade transcript, including the rollback database."""

import json
import runpy
import unittest
from pathlib import Path


report = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/package-upgrade-report.py"))["report"]
RETAINED = "PASS SQLite schema 3 retained without rebuild"
MIGRATED = "PASS automatic SQLite upgrade, matching pre-upgrade snapshot and active worker"


def transcript(old="1.6.1", new="1.6.2~dev"):
    def stage(host, version, commit):
        return [
            f"set system host-name {host}", f"arca {version} (commit {commit}, built today)",
            "active", "active", "active", "enabled",
            "/etc/arca-router/hardware.yaml: OK", "/etc/arca-router/arca-router.conf: OK",
            "/etc/vpp/startup.conf: OK", "State consistent", "Pairs 2",
            "3 packets transmitted, 3 received, 0% packet loss, time 400ms",
        ]

    def commit(number, version, host):
        lines = [f"commit complete (id: {number:08d}, version: {version})"]
        if host:
            lines.extend([f"set system host-name {host}", "  rollback archive validation: ok"])
        return lines

    migration = old == "1.5.2"
    digest = "a" * 64
    summary = "1500 packets transmitted, 1500 received, 0% packet loss, time 30000ms"
    return "\n".join([
        f"arca-router_{old}-1.debian12_amd64.deb: OK",
        f"arca-router_{new}-1~debian12_amd64.deb: OK", "backup-sqlite.py: OK",
        *stage("package-lab", old, "aaaaaaa"), *commit(1, 2, "before-upgrade"),
        "configuration backup written to /root/before.conf", "set system host-name before-upgrade",
        json.dumps({"schema": 2 if migration else 3, "commit_id": "00000001-1111-2222-3333-444444444444", "sha256": digest}),
        f"PASS online SQLite snapshot {digest}", *stage("before-upgrade", new, "bbbbbbb"),
        "SQLite schema: 3   Running version: 2",
        "Worker running: true   GC deleted: 0   Vacuum reclaimed: 0 bytes",
        MIGRATED if migration else RETAINED, *commit(2, 3, "after-upgrade"),
        "configuration backup written to /root/after.conf", "set system host-name after-upgrade",
        "configuration restored to candidate from /root/before.conf", "configuration check succeeds",
        *commit(3, 4, None), "configuration backup written to /root/roundtrip.conf",
        "set system host-name before-upgrade", "/root/after.conf: OK",
        "PASS configuration backup round trip and overwrite protection", *commit(4, 5, "before-rollback"),
        f"PASS restored SQLite snapshot {digest}", *stage("before-upgrade", old, "aaaaaaa"),
        *commit(5, 3, "restored"), summary, "max_reply_gap_ms 30.00", summary,
        *(["PASS unsupported layout refused without restart or source modification"] if migration else []),
        "PASS package upgrade and rollback",
    ])


class UpgradeReport(unittest.TestCase):
    def test_recovery_sequence(self):
        evidence = "\n".join([
            "IPv6 output ACL on ge-0/0/1: local ip6-punt order: ok",
            "Route watch 10.42.2.2: ok (zebra=10.42.2.0/24 linux=10.42.2.0/24 vpp=10.42.2.0/24)",
            "Route watch 2001:db8:2::2: ok (zebra=2001:db8:2::/64 linux=2001:db8:2::/64 vpp=2001:db8:2::/64)",
            "PASS packaged route watch IPv4 IPv6 Netlink",
            "VPP restored by daemon restart",
            "PASS VPP replay and forwarding 3.01s",
            "PASS FRR restart and forwarding 2.00s",
            "PASS packaged recovery sequence rollback=60.25s",
        ])
        end = "PASS package upgrade and rollback"
        log = "package-recovery.py: OK\n" + transcript().replace(end, evidence + "\n" + end)
        self.assertEqual(report(log, "debian12", require_recovery=True)["recovery"]["rollback_seconds"], 60.25)
        for bad in (transcript(), log.replace("60.25", "58.99"), log.replace("60.25", "80.00"),
                    log.replace("FRR restart", "VPP replay"), log.replace("package-recovery.py: OK", ""),
                    log.replace("VPP restored by daemon restart", "")):
            with self.assertRaises(ValueError):
                report(bad, "debian12", require_recovery=True)

    def test_schema_paths(self):
        for old, new in (("1.6.0", "1.6.1"), ("1.6.1", "1.6.2~dev")):
            result = report(transcript(old, new), "debian12", require_online=True)
            self.assertEqual(result["sqlite_schema_retained"], 3)
            self.assertNotIn("sqlite_migration", result)
        self.assertEqual(report(transcript("1.5.2"), "debian12")["sqlite_migration"], "2 to 3")

    def test_reject_inconsistent_evidence(self):
        for before, after in (
            ('"schema": 3', '"schema": 2'), ("Running version: 2", "Running version: 1"),
            ("Worker running: true", "Worker running: false"), (RETAINED, ""),
            (RETAINED, MIGRATED), (RETAINED, RETAINED + "\n" + MIGRATED),
            (RETAINED, RETAINED + "\n" + RETAINED), ("PASS restored SQLite snapshot a", "PASS restored SQLite snapshot b"),
        ):
            with self.subTest(before=before, after=after), self.assertRaises(ValueError):
                report(transcript().replace(before, after), "debian12")
        with self.assertRaises(ValueError):
            report(transcript("1.6.1", "1.6.0"), "debian12")
        with self.assertRaises(ValueError):
            report(transcript("1.5.2").replace(MIGRATED, RETAINED), "debian12")


if __name__ == "__main__":
    unittest.main()
