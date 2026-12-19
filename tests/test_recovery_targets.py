"""A deadline exactly met passes; rounding must not hide a late packet."""

import gzip
import hashlib
import runpy
import tempfile
import unittest
from pathlib import Path

scripts = Path(__file__).resolve().parents[1] / "scripts"
ha = runpy.run_path(str(scripts / "ha-report.py"))
restart = runpy.run_path(str(scripts / "restart-report.py"))
upgrade = runpy.run_path(str(scripts / "package-upgrade-report.py"))


class RecoveryTargets(unittest.TestCase):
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
