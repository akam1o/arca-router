"""Churn duration and fixed-count ping duration must stand independently."""

import gzip
import json
import runpy
import tempfile
import unittest
from pathlib import Path

report = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/churn-report.py")
)
summarize = report["summarize"]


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
    def test_commit_history_distinguishes_rollback_from_duplicate_writes(self):
        args = report["lab_arguments"](
            {
                "arguments": [
                    "--seconds",
                    "60",
                    "--routes",
                    "100",
                    "--route-steps",
                    "2",
                    "--upgrade",
                    "candidate",
                    "--restarts",
                ]
            }
        )
        summary = {"first_churn_version": 10, "last_churn_version": 11}
        versions = [1, 2, 3, 4, 5, 6, 7, 7, 8, 9, 10, 11]
        lines = [
            f"2026/12/14 11:47:15 INFO Configuration committed version={v} author={'system' if v == 1 else 'lab'}"
            for v in versions
        ]
        check = report["verify_commits"]
        self.assertEqual(check(lines, args, summary), len(versions))
        for invalid in (
            lines[:7] + lines[8:],
            lines[:-1],
            lines + lines[-1:],
            lines[:-1] + [lines[-1].replace("lab", "other")],
            lines[:-1] + [lines[-1].replace("version=11", "version=10")],
        ):
            with self.assertRaises(ValueError):
                check(invalid, args, summary)
        with self.assertRaisesRegex(ValueError, "first churn"):
            check(lines, args, summary | {"first_churn_version": 9})

    def test_snapshot_matches_full_log_and_decompressed_scrapes(self):
        check = report["verify_snapshots"]
        with tempfile.TemporaryDirectory() as tmp:
            current = Path(tmp)
            old = current / "old"
            old.mkdir()
            env = json.dumps({"arguments": ["--seconds", "60", "--restarts"]})
            for path in (old, current):
                (path / "environment.json").write_text(env)
            log_path = current / "log"
            log_path.write_text('setup\n{"cycle": 1}\n{"cycle": 2}\n')
            prior = old / "log"
            prior.write_text('setup\n{"cycle": 1}\n')
            # Four setup scrapes, then one per cycle.
            records = b"initial\nrouterd\nfrr\nvpp\nfirst\n"
            (current / "metrics.jsonl.gz").write_bytes(
                gzip.compress(records + b"second\n")
            )
            metrics = old / "metrics.jsonl.gz"
            metrics.write_bytes(gzip.compress(records, compresslevel=1))
            snapshots = [(prior, old)]
            self.assertEqual(check(log_path, current, snapshots, 2), [1])
            with self.assertRaisesRegex(ValueError, "increasing"):
                check(log_path, current, snapshots * 2, 2)
            for bad in (
                records[:-6],
                records + b"second\n",
                records.replace(b"frr", b"other"),
            ):
                metrics.write_bytes(gzip.compress(bad))
                with self.assertRaisesRegex(ValueError, "scrape"):
                    check(log_path, current, snapshots, 2)
            metrics.write_bytes(gzip.compress(records))
            prior.write_text('setup\n{"cycle": 1}')
            with self.assertRaisesRegex(ValueError, "log prefix"):
                check(log_path, current, snapshots, 2)
            (old / "environment.json").write_text("{}")
            with self.assertRaisesRegex(ValueError, "environment"):
                check(log_path, current, snapshots, 2)

    def test_hourly_windows_are_stable_across_partial_snapshots(self):
        lines = []
        for i, (elapsed, gc, heap) in enumerate(
            [
                (3595, 10, 100),
                (3600, 11, 200),
                (3605, 11, 200),
                (7199, 11, 200),
                (7201, 12, 300),
            ]
        ):
            lines.append(
                json.dumps(
                    {
                        "cycle": i + 1,
                        "version": i + 2,
                        "elapsed": elapsed,
                        "gc_cycles_total": gc,
                        "heap_live_bytes": heap,
                    }
                )
            )
        first = summarize(lines[:4], True)["hourly"]
        self.assertEqual(
            first,
            [
                {
                    "hour": 1,
                    "samples": 2,
                    "fresh_heap_samples": 1,
                    "heap_live_bytes_median": 200,
                }
            ],
        )
        later = summarize(lines, True)["hourly"]
        self.assertEqual(later[:1], first)
        self.assertEqual(len(later), 2)
        self.assertIsNone(later[1]["heap_live_bytes_median"])

    def test_versions_start_after_setup_and_advance_once_per_commit(self):
        lines = list(log("time 65000ms"))
        for i in range(12):
            lines[i] = json.dumps(json.loads(lines[i]) | {"version": 42 + i})
        result = summarize(lines, False)
        self.assertEqual(result["first_churn_version"], 42)
        self.assertEqual(result["last_churn_version"], 53)
        for value in (40, 42, 44, 43.0, True):
            lines[1] = json.dumps(json.loads(lines[1]) | {"version": value})
            with (
                self.subTest(value=value),
                self.assertRaisesRegex(ValueError, "version at cycle 2"),
            ):
                summarize(lines, False)

    def test_daemon_clock_is_relative_to_churn_not_setup(self):
        samples = [{"cycle": i + 1, "elapsed": i * 5 + 0.1} for i in range(3)]
        check = report["clock_summary"]
        self.assertIsNone(check(samples, []))
        self.assertIsNone(check(samples, [None, None, None]))
        with self.assertRaisesRegex(ValueError, "missing daemon uptime at cycle 2"):
            check(samples, [30, None, 40])
        self.assertEqual(check(samples, [30, 35.02, 40])["offset_range_ms"], 20)
        for values in (
            [30, 35],
            [30, 35, 1],
            [30, 35, 35],
            [30, 35, 42],
            [30, float("nan"), 40],
        ):
            with self.subTest(values=values), self.assertRaises(ValueError):
                check(samples, values)

    def test_scrape_clock_requires_order_and_checks_intermediate_skew(self):
        rows = [{"cycle": i + 1, "elapsed": i * 5 + 0.1} for i in range(3)]
        check = report["scrape_clock_summary"]
        self.assertEqual(check(rows, [100, 105.01, 110], 90)["offset_range_ms"], 10)
        for stamps in (
            [100, 107, 110],
            [100, 100, 110],
            [100, None, 110],
            [None] * 3,
            [80, 85, 90],
            [100, True, 110],
            [100, float("inf"), 110],
        ):
            with self.subTest(stamps=stamps), self.assertRaises(ValueError):
                check(rows, stamps, 90)
        with self.assertRaisesRegex(ValueError, "requires --evidence-dir"):
            summarize(log("time 65000ms"), False, require_scrape_clock=True)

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
