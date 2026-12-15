"""Quorum evidence must demonstrate a rejected commit and a clean rejoin."""

import json
import runpy
import tempfile
import unittest
from pathlib import Path

replay = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/ha_quorum.py")
)["replay"]


class QuorumReplay(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.events = []
        for i, (phase, result, version, revision) in enumerate(
            (
                ("baseline", None, 1, 6),
                ("minority", 2, 2, 10),
                ("no-quorum", 504, 2, 10),
                ("rejoin", None, 2, 10),
                ("restored", 3, 3, 14),
            )
        ):
            healthy = phase != "no-quorum"
            self.events.append(
                {
                    "phase": phase,
                    "start": 101 + i,
                    "end": 101.5 + i,
                    "health": [False, True, True]
                    if phase == "minority"
                    else [healthy] * 3,
                    "result": result,
                    "states": [
                        {
                            "id": node,
                            "role": role,
                            "version": version,
                            "revision": revision,
                            "sync": healthy,
                            "ha": {
                                "converged": healthy,
                                "issues": []
                                if healthy
                                else ["etcd config synchronizer is unhealthy"],
                            },
                        }
                        for node, role in ((2, "master"), (3, "backup"))
                    ],
                }
            )
        for name, addr in (("out", "10.42.2.10"), ("back", "10.42.1.10")):
            lines = [
                f"[{100 + n / 10:.6f}] 64 bytes from {addr}: icmp_seq={n} ttl=63 time=1 ms\n"
                for n in range(1, 61)
            ]
            (self.directory / f"{name}.ping").write_text(
                "".join(lines) + "60 packets transmitted, 60 received, 0% packet loss\n"
            )

    def check(self):
        (self.directory / "quorum.json").write_text(json.dumps(self.events))
        return replay(self.directory)

    def test_no_quorum_cannot_silently_continue_syncing(self):
        self.assertEqual(self.check()["final_revision"], 14)
        self.events[2]["states"][1]["sync"] = True
        with self.assertRaisesRegex(ValueError, "stalled sync"):
            self.check()

    def test_timed_out_commit_cannot_appear_after_rejoin(self):
        for state in self.events[3]["states"]:
            state["revision"] += 1
        with self.assertRaisesRegex(ValueError, "unexpected running revision"):
            self.check()

    def test_reverse_path_loss_fails_independently(self):
        path = self.directory / "back.ping"
        path.write_text(path.read_text().replace("icmp_seq=25 ", "icmp_seq=26 "))
        with self.assertRaisesRegex(ValueError, "missing or reordered"):
            self.check()
