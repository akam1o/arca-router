"""A deadline exactly met passes; rounding must not hide a late packet."""

import gzip
import runpy
import tempfile
import unittest
from pathlib import Path

scripts = Path(__file__).resolve().parents[1] / "scripts"
ha = runpy.run_path(str(scripts / "ha-report.py"))
restart = runpy.run_path(str(scripts / "restart-report.py"))


class RecoveryTargets(unittest.TestCase):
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
