#!/usr/bin/env python3
"""Summarize one readiness-lab churn log without counting stale Go heap samples."""

import argparse
import json
import re
import statistics
from pathlib import Path


def summarize(lines, partial):
    samples = []
    collections = []
    result = None
    traffic = None
    passed = False
    for line in lines:
        if line.startswith('{"cycle":'):
            row = json.loads(line)
            if row["cycle"] != len(samples) + 1 or result is not None:
                raise ValueError("missing or out-of-order cycle")
            if samples:
                prev = samples[-1]
                if (
                    row["version"] <= prev["version"]
                    or row["elapsed"] <= prev["elapsed"]
                ):
                    raise ValueError("version or elapsed time did not advance")
                if row["gc_cycles_total"] < prev["gc_cycles_total"]:
                    raise ValueError("GC counter reset during churn")
                if row["gc_cycles_total"] > prev["gc_cycles_total"]:
                    collections.append((row["elapsed"], row["heap_live_bytes"]))
            samples.append(row)
            traffic = None
        elif samples and (
            match := re.match(r"(\d+) packets transmitted, (\d+) received,", line)
        ):
            traffic = tuple(map(int, match.groups()))
        elif line.startswith('{"resources":'):
            result = json.loads(line)["resources"]
        elif result and line.startswith("PASS management and forwarding "):
            passed = True

    if not samples:
        raise ValueError("no churn samples")
    if result and result["cycles"] != len(samples):
        raise ValueError("cycle count differs from final report")
    if not passed and not partial:
        raise ValueError("missing final PASS; use --partial for an unfinished run")
    if passed and (not traffic or not traffic[0] or traffic[0] != traffic[1]):
        raise ValueError("missing or lossy churn traffic")
    duration = result["churn_seconds"] if result else samples[-1]["elapsed"]
    if duration < samples[-1]["elapsed"]:
        raise ValueError("duration shorter than last sample")
    quarters = []
    for i in range(4):
        lo, hi = duration * i / 4, duration * (i + 1) / 4
        rows = [row for row in samples if lo < row["elapsed"] <= hi]
        heap = [size for elapsed, size in collections if lo < elapsed <= hi]
        quarter = {
            "samples": len(rows),
            "fresh_heap_samples": len(heap),
            "heap_live_bytes_median": statistics.median(heap) if heap else None,
        }
        for key in ("rss_kib", "fds", "sockets", "goroutines", "sqlite_bytes"):
            if rows and key in rows[0]:
                quarter[key + "_median"] = statistics.median(row[key] for row in rows)
        quarters.append(quarter)
    return {
        "complete": passed,
        "seconds": duration,
        "cycles": len(samples),
        "received": traffic[1] if traffic else None,
        "quarters": quarters,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--partial", action="store_true", help="allow unfinished logs")
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(json.dumps(summarize(stream, args.partial), indent=2))
    except (OSError, ValueError, KeyError) as exc:
        parser.error(str(exc))
