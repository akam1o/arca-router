"""Churn duration and fixed-count ping duration must stand independently."""

import json
import runpy
import unittest
from pathlib import Path

summarize = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/churn-report.py")
)["summarize"]


def log(ping_time, seconds=60):
    metrics = dict.fromkeys(
        (
            "rss_kib",
            "fds",
            "sockets",
            "goroutines",
            "heap_live_bytes",
            "gc_cycles_total",
        ),
        1,
    )
    summary = {"cycles": 12, "window": 3, "churn_seconds": seconds}
    for name in metrics:
        summary[name] = {
            "peak": 1,
            "second_quarter_median": 1,
            "last_quarter_median": 1,
        }
    for i in range(12):
        yield json.dumps(
            {"cycle": i + 1, "version": i + 2, "elapsed": 5 * i + 0.1, **metrics}
        )
    yield f"3100 packets transmitted, 3100 received, 0% packet loss, {ping_time}"
    yield "rtt min/avg/max/mdev = 1/2/3/0.1 ms"
    yield json.dumps({"resources": summary})
    yield "PASS management and forwarding test"


class ChurnDuration(unittest.TestCase):
    def test_ping_tail_does_not_extend_churn(self):
        result = summarize(log("time 65000ms"), False, min_seconds=60)
        self.assertEqual(result["ping_elapsed_ms"], 65000)
        self.assertEqual(result["seconds"], 60)
        with self.assertRaisesRegex(ValueError, "churn coverage"):
            summarize(log("time 65000ms", 59), False, min_seconds=60)

    def test_count_alone_is_insufficient(self):
        for timing in ("time 59999ms", "", "time 60000s"):
            with (
                self.subTest(timing=timing),
                self.assertRaisesRegex(ValueError, "ping duration"),
            ):
                summarize(log(timing), False, min_seconds=60)
        self.assertIsNone(summarize(log(""), False)["ping_elapsed_ms"])


if __name__ == "__main__":
    unittest.main()
