"""Check CPU accounting and reject incomplete or inconsistent observations."""

import runpy
import unittest
from pathlib import Path

summarize = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/monitoring-lab.py"))["summarize"]


def row(at, ticks, rss=100):
    return {"at": at, "processes": {"routerd": {"ticks": ticks, "rss_kib": rss}}}


class MonitoringLab(unittest.TestCase):
    def test_one_cpu_percent_and_median_rss(self):
        values = summarize([row(0, 100), row(1, 101, 110), row(2.5, 105, 500)], 100)
        self.assertEqual(values["routerd"], {"cpu_pct": 2, "median_rss_kib": 110})

    def test_invalid_samples(self):
        for bad in (row(0, 5), row(4, 5), row(1, 4), row(1, 6, 0)):
            with self.assertRaises(ValueError):
                summarize([row(0, 5), bad], 100)
        with self.assertRaises(ValueError):
            summarize([row(0, 5)], 100)
