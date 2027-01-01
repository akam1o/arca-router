"""Replay a complete upgrade transcript, including the rollback database."""

import json
import runpy
import unittest
from pathlib import Path
from unittest.mock import patch


report = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/package-upgrade-report.py"))["report"]
recovery = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/package-recovery.py"))
verify_neighbors = recovery["verify_neighbors"]
RETAINED = "PASS SQLite schema 3 retained without rebuild"
MIGRATED = "PASS automatic SQLite upgrade, matching pre-upgrade snapshot and active worker"
CONVERTED = "PASS earlier statements read in the Junos MX hierarchy"
OLD_SNMP = "set system services snmp community package-lab"
NEW_SNMP = "set snmp community package-lab authorization read-only"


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
    converted = old.startswith(("1.6.", "1.7.")) and new.startswith("1.8.")
    digest = "a" * 64
    summary = "1500 packets transmitted, 1500 received, 0% packet loss, time 30000ms"
    return "\n".join([
        f"arca-router_{old}-1.debian12_amd64.deb: OK",
        f"arca-router_{new}-1~debian12_amd64.deb: OK", "backup-sqlite.py: OK",
        *stage("package-lab", old, "aaaaaaa"), *commit(1, 2, "before-upgrade"),
        "configuration backup written to /root/before.conf", "set system host-name before-upgrade",
        *([OLD_SNMP] if converted else []),
        json.dumps({"schema": 2 if migration else 3, "commit_id": "00000001-1111-2222-3333-444444444444", "sha256": digest}),
        f"PASS online SQLite snapshot {digest}", *stage("before-upgrade", new, "bbbbbbb"),
        "SQLite schema: 3   Running version: 2",
        "Worker running: true   GC deleted: 0   Vacuum reclaimed: 0 bytes",
        MIGRATED if migration else RETAINED,
        *(["configuration backup written to /root/upgraded.conf", "set system host-name before-upgrade",
           "set snmp disable", NEW_SNMP, CONVERTED] if converted else []),
        *commit(2, 3, "after-upgrade"),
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
    def test_direct_route_observations(self):
        direct = recovery["direct_routes"]
        answers = {}
        for dst, prefix, family, flag, fib in (
            ("10.42.2.2", "10.42.2.0/24", "ip", "-4", "ip"),
            ("2001:db8:2::2", "2001:db8:2::/64", "ipv6", "-6", "ip6"),
        ):
            answers["vtysh", "-d", "zebra", "-c", f"show {family} route {dst} json"] = json.dumps(
                {prefix: [{"selected": True}]})
            answers["ip", "-j", flag, "route", "get", "fibmatch", dst] = json.dumps([{"dst": prefix}])
            answers["vppctl", "show", fib, "fib", "table", "0"] = f"table 0\n{prefix}\n"
        with patch.dict(direct.__globals__, run=lambda *args: answers[args]), patch("builtins.print"):
            self.assertTrue(direct())
            for command in list(answers):
                missing = {"vtysh": "{}", "ip": "[]", "vppctl": "0.0.0.0/0"}[command[0]]
                with self.subTest(command=command), patch.dict(answers, {command: missing}):
                    self.assertFalse(direct())

    def test_gateway_identity(self):
        hosts = ["aa:bb:11:22:33:44", "cc:dd:55:66:77:88"]
        replies = [
            "10.42.1.1 lladdr 02:fe:11:22:33:44 REACHABLE", "Ethernet address 02:fe:11:22:33:44",
            "10.42.2.1 lladdr 02:fe:55:66:77:88 STALE", "Ethernet address 02:fe:55:66:77:88",
        ]
        for mismatch in (None, 0, 1, 2, 3):
            answers = replies.copy()
            if mismatch is not None:
                answers[mismatch] = answers[mismatch].replace("02:fe", "02:ff")
            with self.subTest(mismatch=mismatch), patch.object(Path, "read_text", side_effect=hosts), \
                    patch.dict(verify_neighbors.__globals__, run=lambda *args: answers.pop(0)), \
                    patch("builtins.print"):
                if mismatch is None:
                    verify_neighbors()
                    self.assertFalse(answers)
                else:
                    with self.assertRaises(RuntimeError):
                        verify_neighbors()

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
        marker = "VPP restored by daemon restart"
        phases = "VPP phases replacement=0.600 config=1.100 routes=1.900 forwarding=3.014"
        timed = log.replace(marker, phases + "\n" + marker)
        result = report(timed, "debian12", require_vpp_phases=True)
        self.assertEqual(result["recovery"]["vpp_elapsed_seconds"],
                         {"replacement": 0.6, "config": 1.1, "routes": 1.9, "forwarding": 3.014})
        independent = "VPP independent direct=1.300 replies=2.000"
        probed = timed.replace(marker, independent + "\n" + marker)
        for direct, replies in (("1.300", "2.000"), ("2.500", "1.500")):
            sample = probed.replace("direct=1.300 replies=2.000", f"direct={direct} replies={replies}")
            times = report(sample, "debian12", require_independent=True)["recovery"]["vpp_elapsed_seconds"]
            self.assertEqual((times["direct"], times["replies"]), (float(direct), float(replies)))
        for bad in (timed, probed.replace("direct=1.300", "direct=1.099"),
                    probed.replace("replies=2.000", "replies=3.015"),
                    probed.replace(independent, independent + "\n" + independent)):
            with self.assertRaises(ValueError):
                report(bad, "debian12", require_independent=True)
        for bad in (log, timed.replace(phases, phases + "\n" + phases),
                    timed.replace("0.600", "0.000"), timed.replace("1.900", "1.099"),
                    timed.replace("3.014", "3.016"), timed.replace("config=", "other=")):
            with self.assertRaises(ValueError):
                report(bad, "debian12", require_vpp_phases=True)
        for bad in (transcript(), log.replace("60.25", "58.99"), log.replace("60.25", "80.00"),
                    log.replace("FRR restart", "VPP replay"), log.replace("package-recovery.py: OK", ""),
                    log.replace("VPP restored by daemon restart", "")):
            with self.assertRaises(ValueError):
                report(bad, "debian12", require_recovery=True)

    def test_schema_paths(self):
        for old, new in (("1.6.0", "1.6.1"), ("1.6.1", "1.6.2~dev"), ("1.6.2", "1.6.3~dev"),
                         ("1.6.3", "1.7.0~dev"), ("1.6.3", "1.7.0"), ("1.6.3", "1.8.0~dev"),
                         ("1.7.0", "1.8.1"), ("1.8.0", "1.8.1"), ("1.8.1", "1.8.2~dev"), ("1.8.2", "1.8.3~dev")):
            result = report(transcript(old, new), "debian12", require_online=True)
            self.assertEqual(result["sqlite_schema_retained"], 3)
            self.assertNotIn("sqlite_migration", result)
            # Only a source older than 1.8 stores the earlier statements.
            self.assertEqual(result.get("statements_converted", False),
                             new.startswith("1.8.") and not old.startswith("1.8."))
        for new in ("1.6.0", "1.7.0~dev", "1.8.1"):
            result = report(transcript("1.5.2", new), "debian12")
            self.assertEqual(result["sqlite_migration"], "2 to 3")
            self.assertNotIn("statements_converted", result)
        for old, new in (("1.6.3", "1.6.3~dev"), ("1.6.3", "1.6.2"), ("1.6.3", "1.9.0"), ("1.7.0", "1.7.0~dev"),
                         ("1.7.0", "1.6.3"), ("1.8.1", "1.8.0"), ("1.8.1", "1.8.1~dev")):
            with self.subTest(old=old, new=new), self.assertRaises(ValueError):
                report(transcript(old, new), "debian12")

    def test_statement_conversion(self):
        log = transcript("1.7.0", "1.8.1")
        self.assertTrue(report(log, "debian12", require_online=True)["statements_converted"])
        for before, after in (
            (CONVERTED, ""), (CONVERTED, CONVERTED + "\n" + CONVERTED), (OLD_SNMP, ""), (NEW_SNMP, ""),
            ("set snmp disable", ""), ("configuration backup written to /root/upgraded.conf", ""),
        ):
            with self.subTest(before=before, after=after), self.assertRaises(ValueError):
                report(log.replace(before, after), "debian12")
        # The check must precede the first commit made by the upgraded daemon.
        round_trip = "PASS configuration backup round trip"
        late = log.replace(CONVERTED + "\n", "").replace(round_trip, CONVERTED + "\n" + round_trip)
        with self.assertRaises(ValueError):
            report(late, "debian12")
        # A source that writes the 1.8 statements has nothing to convert.
        with self.assertRaises(ValueError):
            report(transcript("1.8.0", "1.8.1").replace(RETAINED, RETAINED + "\n" + CONVERTED), "debian12")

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
