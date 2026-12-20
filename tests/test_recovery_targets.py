"""A deadline exactly met passes; rounding must not hide a late packet."""

import gzip
import hashlib
import json
import runpy
import socket
import tempfile
import unittest
from pathlib import Path

scripts = Path(__file__).resolve().parents[1] / "scripts"
ha = runpy.run_path(str(scripts / "ha-report.py"))
restart = runpy.run_path(str(scripts / "restart-report.py"))
upgrade = runpy.run_path(str(scripts / "package-upgrade-report.py"))
load = runpy.run_path(str(scripts / "recovery-load-lab.py"))


class RecoveryTargets(unittest.TestCase):
    def test_restart_relative_package(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            binaries = {}
            for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
                binary = base / relative
                binary.parent.mkdir(parents=True)
                binary.write_bytes(relative.encode())
                binaries["/capture/pkg/" + relative] = {"sha256": hashlib.sha256(binary.read_bytes()).hexdigest()}
            env = base / "environment.json"
            capture = {"arguments": ["pkg", "--restarts"], "binaries": binaries}
            env.write_text(json.dumps(capture))
            restart["check_package"](base, base)
            (base / "usr/bin/arca").write_bytes(b"changed")
            with self.assertRaisesRegex(ValueError, "package mismatch"):
                restart["check_package"](base, base)
            binaries["/other/usr/bin/arca"] = binaries["/capture/pkg/usr/bin/arca"]
            env.write_text(json.dumps(capture))
            with self.assertRaisesRegex(ValueError, "ambiguous"):
                restart["check_package"](base, base)

    def test_vty_requires_listener(self):
        ready = load["lab"]["vty_ready"]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "z.vty"
            self.assertFalse(ready(path))
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as server:
                server.bind(str(path))
                server.listen()
                self.assertTrue(ready(path))
            self.assertTrue(path.exists())
            self.assertFalse(ready(path))

    def test_exit_detection_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp)
            (evidence / "traffic.jsonl").write_text("".join(
                json.dumps({"start": i, "end": i + 1, "sequence": i, "count": 1,
                            "missing": 0, "max_gap_ms": 50})
                + "\n" for i in range(5)))
            log = evidence / "router.log"
            log.write_text("VPP API responsive again plugin=vpp pid=1\n"
                           "VPP configuration restored plugin=vpp old_pid=1 pid=2 vnis=0\n")
            event = {"cycle": 0, "pid": 1, "replacement": 2, "stop": 1, "timeout": 1.05,
                     "responsive": 1.2, "kill": 2, "restored": 2.5}

            def replay():
                (evidence / "events.json").write_text(json.dumps([event]))
                return load["report"](evidence, require_targets=True)

            self.assertNotIn("exit_detection_upper_ms", replay())
            event["exit_detected"] = 2.05
            with self.assertRaisesRegex(ValueError, "missing exit"):
                replay()
            log.write_text("VPP process exit detected plugin=vpp pid=1\n" + log.read_text())
            self.assertAlmostEqual(replay()["exit_detection_upper_ms"][0], 50)
            event["exit_detected"] = 2.100001
            with self.assertRaisesRegex(ValueError, "targets missed"):
                replay()
            event["exit_detected"] = 1.99
            with self.assertRaisesRegex(ValueError, "timeline"):
                replay()

    def test_vrrp_role_metrics(self):
        def sample(role, now, master, backup, tm, tb):
            return {"status": {"role": role}, "unix": now, "metrics": (
                f"arca_router_frr_vrrp_master_transitions_total {master}\n"
                f"arca_router_frr_vrrp_backup_transitions_total {backup}\n"
                f"arca_router_frr_vrrp_last_master_transition_timestamp_seconds {tm}\n"
                f"arca_router_frr_vrrp_last_backup_transition_timestamp_seconds {tb}\n"
            )}
        check = ha["check_role_change"]
        before = sample("backup", 10.8, 0, 0, 0, 0)
        promoted = sample("master", 11, 1, 0, 10, 0)
        self.assertEqual(check(before, promoted, "master"), 10)
        self.assertEqual(check(promoted, sample("backup", 13, 1, 1, 10, 12), "backup"), 12)
        for bad in (
            sample("master", 11, 2, 0, 10, 0),
            sample("master", 11, 1, 1, 10, 10),
            sample("master", 11, 1, 0, 9, 0),
            sample("master", 11, 1, 0, 12, 0),
            {**promoted, "metrics": promoted["metrics"] * 2},
            {**promoted, "metrics": ""},
        ):
            with self.assertRaises(ValueError):
                check(before, bad, "master")

    def test_upgrade_gap_crosses_rollback_boundary(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "upgrade.ping"
            path.write_text("".join(
                f"[{stamp:.6f}] 64 bytes from 10.42.2.2: icmp_seq={seq} ttl=63 time=1 ms\n"
                for seq, stamp in enumerate((1, 1.1, 1.2, 2.3, 2.4), 1)
            ))
            result = {
                "received": 5, "max_reply_gap_ms": 1100,
                "upgrade_trace": {
                    "boundaries": [1.05, 1.15, 1.9, 2.35],
                    "sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
                },
            }
            check = upgrade["replay_upgrade_ping"]
            self.assertEqual(check(result, path), {
                "gap_ending_sequence": 4, "gap_phases": ["upgrade", "rollback"],
            })
            with self.assertRaisesRegex(ValueError, "gap differs"):
                check(result | {"max_reply_gap_ms": 100}, path)
            path.write_text(path.read_text().replace("seq=4", "seq=3"))
            with self.assertRaisesRegex(ValueError, "digest"):
                check(result, path)
            result["upgrade_trace"]["sha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
            with self.assertRaisesRegex(ValueError, "reordered"):
                check(result, path)

    def test_vrrp_deadline(self):
        events = {"failure": 1, "failed_node": 2, "survivor": 3, "rejoin_end": 2.1}
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            for first in ("2.000000", "2.000001"):
                with gzip.open(directory / "udp.csv.gz", "wt") as stream:
                    stream.write(f"monotonic,sequence,node\n0.95,1,2\n{first},22,3\n")
                check = ha["check_packets"]
                self.assertEqual(check(directory, events)["failover_ms"], 1000)
                if first == "2.000000":
                    check(directory, events, require_one_second=True)
                else:
                    with self.assertRaisesRegex(ValueError, "exceeded one second"):
                        check(directory, events, require_one_second=True)

    def test_vpp_deadline(self):
        timing = {"before": 10, "at_ready": 10, "start_ns": 1, "ready_ns": 490000001}
        for gap in (500000, 500001):
            times = [i * 20000 for i in range(10)]
            times += [180000 + gap + i * 20000 for i in range(20)]
            trace = "".join(
                f"[{1 + us // 1000000}.{us % 1000000:06d}] 64 bytes from 10.42.2.2: icmp_seq={i} ttl=63\n"
                for i, us in enumerate(times, 1)
            ) + "30 packets transmitted, 30 received,\n"
            check = restart["restart_summary"]
            self.assertEqual(check("vpp", trace, timing)["max_reply_gap_ms"], 500)
            if gap == 500000:
                check("vpp", trace, timing, require_vpp_500ms=True)
            else:
                with self.assertRaisesRegex(ValueError, "exceeded 500 ms"):
                    check("vpp", trace, timing, require_vpp_500ms=True)

    def test_vrrp_500ms_uses_raw_times(self):
        events = {"failure": 1, "failed_node": 2, "survivor": 3, "rejoin_end": 2}
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            for first in ("1.500000", "1.500001"):
                with gzip.open(directory / "udp.csv.gz", "wt") as stream:
                    stream.write(f"monotonic,sequence,node\n0.95,1,2\n{first},12,3\n")
                if first == "1.500000":
                    ha["check_packets"](directory, events, require_500ms=True)
                else:
                    with self.assertRaisesRegex(ValueError, "exceeded 500 ms"):
                        ha["check_packets"](directory, events, require_500ms=True)
