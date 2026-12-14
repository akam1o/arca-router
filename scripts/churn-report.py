#!/usr/bin/env python3
"""Summarize one readiness-lab churn log without counting stale Go heap samples."""

import argparse
import gzip
import hashlib
import itertools
import json
import math
import re
import statistics
from pathlib import Path


def clock_summary(samples, readings, label="daemon uptime"):
    """Compare clock increments, excluding setup and planned restarts."""
    if all(value is None for value in readings):
        return None
    if len(readings) != len(samples):
        raise ValueError(f"missing {label} in some churn scrapes")
    offsets = []
    previous = -1
    for sample, value in zip(samples, readings, strict=True):
        if value is None:
            raise ValueError(f"missing {label} at cycle {sample['cycle']}")
        if (
            type(value) not in (int, float)
            or not math.isfinite(value)
            or value < 0
            or value <= previous
        ):
            raise ValueError(f"invalid or reset {label} at cycle {sample['cycle']}")
        offsets.append(value - sample["elapsed"])
        previous = value
    spread = max(offsets) - min(offsets)
    if spread > 1:
        raise ValueError(f"{label} and churn elapsed time diverge by over 1s")
    return {
        "verified_cycles": len(readings),
        "first_seconds": readings[0],
        "last_seconds": readings[-1],
        "offset_range_ms": round(1000 * spread, 3),
    }


def scrape_clock_summary(samples, timestamps, started):
    if type(started) not in (int, float) or not math.isfinite(started) or started <= 0:
        raise ValueError("invalid lab start timestamp")
    summary = clock_summary(samples, timestamps, "scrape timestamp")
    if not summary or summary["first_seconds"] < started:
        raise ValueError("missing scrape timestamps or first scrape predates lab start")
    return summary


def lab_arguments(env):
    options = argparse.ArgumentParser(add_help=False)
    options.add_argument("--seconds", type=int, required=True)
    options.add_argument("--upgrade")
    options.add_argument("--restarts", action="store_true")
    options.add_argument("--routes", type=int, default=0)
    options.add_argument("--route-steps", type=int, default=1)
    return options.parse_known_args(env["arguments"])[0]


def setup_scrapes(args):
    # One initial check, then one per binary switch and per daemon restart.
    return 1 + (2 if args.upgrade else 0) + (3 if args.restarts else 0)


def verify_commits(lines, args, report):
    """Reconstruct the disposable database history, including planned rollback."""
    expected = [(1, "system")]
    version = 1
    if args.routes:
        if args.route_steps not in (1, 2, 5, 10):
            raise ValueError("invalid route step count")
        for _ in range(2 * args.route_steps):
            version += 1
            expected.append((version, "lab"))
    if args.upgrade:
        # Back up after pre-upgrade, then restore before the "restored" commit.
        expected.extend((version + n, "lab") for n in (1, 2, 2))
        version += 2
    if args.restarts:
        expected.extend([(version + 1, "lab"), (version + 2, "lab")])
        version += 2
    if report["first_churn_version"] != version + 1:
        raise ValueError("first churn version differs from lab setup")
    expected.extend(
        (n, "lab") for n in range(version + 1, report["last_churn_version"] + 1)
    )
    count = 0
    for line in lines:
        if "Configuration committed" not in line:
            continue
        match = re.fullmatch(
            r"\d{4}/\d\d/\d\d \d\d:\d\d:\d\d INFO Configuration committed version=(\d+) author=(\S+)",
            line.rstrip("\r\n"),
        )
        if (
            not match
            or count >= len(expected)
            or (int(match[1]), match[2]) != expected[count]
        ):
            raise ValueError(f"unexpected daemon commit at record {count + 1}")
        count += 1
    if count != len(expected):
        raise ValueError("incomplete daemon commit log")
    return count


def verify_snapshots(log, directory, snapshots, cycles):
    """Compare complete records, not gzip headers or compression boundaries."""
    environment = (directory / "environment.json").read_bytes()
    setup = setup_scrapes(lab_arguments(json.loads(environment)))
    verified = []
    for earlier_log, earlier_dir in snapshots:
        if (earlier_dir / "environment.json").read_bytes() != environment:
            raise ValueError(f"{earlier_dir}: different lab environment")
        count = 0
        with earlier_log.open("rb") as earlier, log.open("rb") as current:
            for line in earlier:
                if not line.endswith(b"\n") or line != next(current, None):
                    raise ValueError(f"{earlier_log}: log prefix mismatch")
                if line.startswith(b'{"cycle":'):
                    count += 1
                elif line.startswith(
                    (b'{"resources":', b"PASS management and forwarding ")
                ):
                    raise ValueError(f"{earlier_log}: expected unfinished snapshot")
        if not (verified[-1] if verified else 0) < count <= cycles:
            raise ValueError(
                f"{earlier_log}: expected increasing snapshot cycle counts"
            )
        with (
            gzip.open(earlier_dir / "metrics.jsonl.gz", "rb") as earlier,
            gzip.open(directory / "metrics.jsonl.gz", "rb") as current,
        ):
            for i in range(setup + count):
                record = next(earlier, None)
                if not record or record != next(current, None):
                    raise ValueError(
                        f"{earlier_dir}: scrape prefix mismatch at record {i + 1}"
                    )
            if next(earlier, None) is not None:
                raise ValueError(f"{earlier_dir}: extra snapshot scrapes")
        verified.append(count)
    return verified


def verify_scrapes(
    directory,
    samples,
    passed,
    duration,
    traffic,
    package_dir=None,
    require_scrape_clock=False,
):
    env = json.loads((directory / "environment.json").read_text())
    args = lab_arguments(env)
    if passed and (duration < args.seconds or traffic[0] != (args.seconds + 2) * 50):
        raise ValueError("duration or traffic count differs from requested run")

    setup = setup_scrapes(args)
    names = {
        "arca_router_config_version": "version",
        "arca_routerd_go_gc_cycles_total": "gc_cycles_total",
        "arca_routerd_go_heap_live_bytes": "heap_live_bytes",
        "arca_routerd_go_goroutines": "goroutines",
    }
    with gzip.open(directory / "metrics.jsonl.gz", "rt", encoding="utf-8") as stream:

        def read_scrape():
            line = next(stream, None)
            if not line:
                raise ValueError("fewer scrapes than expected for this log")
            return json.loads(line)

        initial = read_scrape()
        package = initial["package"]
        # Earlier labs recorded Prometheus alone. Never mix formats in one run.
        paired = "versions" in initial
        markers = "netconf_marker" in initial
        if package_dir:
            if not paired:
                raise ValueError(
                    "package verification requires per-API version records"
                )
            for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
                with (package_dir / relative).open("rb") as binary:
                    digest = hashlib.file_digest(binary, "sha256").hexdigest()
                if env["binaries"][f"{package}/{relative}"]["sha256"] != digest:
                    raise ValueError(f"{relative} does not match the supplied package")
        for _ in range(setup - 1):
            read_scrape()
        daemon = env["binaries"][package + "/usr/sbin/arca-routerd"]
        uptimes = []
        timestamps = []
        for row in samples:
            record = read_scrape()
            if require_scrape_clock:
                timestamps.append(record.get("unix"))
            if record["package"] != package:
                raise ValueError(f"unexpected package at cycle {row['cycle']}")
            if ("netconf_marker" in record) != markers or (
                markers and record["netconf_marker"] != f"cycle-{row['cycle'] - 1}"
            ):
                raise ValueError(f"NETCONF marker mismatch at cycle {row['cycle']}")
            if paired or "versions" in record:
                expected = dict.fromkeys(
                    (
                        "commit",
                        "telemetry",
                        "/api/status",
                        "/api/nms/v1/status",
                        "prometheus",
                    ),
                    row["version"],
                )
                if not paired or record.get("versions") != expected:
                    raise ValueError(
                        f"management version mismatch at cycle {row['cycle']}"
                    )
            pending = names.copy()
            uptime = None
            for line in record["metrics"].splitlines():
                name, _, value = line.partition(" ")
                if name == "arca_routerd_uptime_seconds":
                    if uptime is not None:
                        raise ValueError(f"duplicate uptime at cycle {row['cycle']}")
                    uptime = float(value)
                if name in names:
                    key = pending.pop(name, None)
                    if not key or int(value) != row[key]:
                        raise ValueError(f"{name} mismatch at cycle {row['cycle']}")
            uptimes.append(uptime)
            if pending:
                raise ValueError(
                    f"missing metrics at cycle {row['cycle']}: {list(pending)}"
                )
        if next(stream, None) is not None:
            raise ValueError("extra scrapes after last cycle")
    verified = {
        "daemon_uptime": clock_summary(samples, uptimes),
        "verified_scrapes": len(samples),
        "verified_management_cycles": len(samples) if paired else 0,
        "verified_netconf_cycles": len(samples) if markers else 0,
        "daemon_sha256": daemon["sha256"],
        "verified_package_binaries": bool(package_dir),
    }
    if require_scrape_clock:
        verified["scrape_clock"] = scrape_clock_summary(
            samples, timestamps, env.get("started_unix")
        )
    return verified


def verify_resources(samples, result):
    # The lab's final summary uses equal sample counts and includes stale
    # heap readings. Check it independently of the time-based quarters.
    window = len(samples) // 4
    if len(samples) < 12 or result["window"] != window:
        raise ValueError("invalid resource summary window")
    peaks = {}
    for key in (
        "rss_kib",
        "fds",
        "sockets",
        "goroutines",
        "heap_live_bytes",
        "gc_cycles_total",
        "sqlite_bytes",
    ):
        if (
            key == "sqlite_bytes"
            and key not in result
            and not any(key in row for row in samples)
        ):
            continue
        values = [row[key] for row in samples]
        if any(type(value) is not int or value < 0 for value in values):
            raise ValueError(f"invalid {key} sample")
        peaks[key] = max(values)
        if result[key] != {
            "peak": peaks[key],
            "second_quarter_median": statistics.median(values[window : 2 * window]),
            "last_quarter_median": statistics.median(values[-window:]),
        }:
            raise ValueError(f"{key} differs from final report")
    return peaks


def resource_window(rows, heap):
    result = {
        "samples": len(rows),
        "fresh_heap_samples": len(heap),
        "heap_live_bytes_median": statistics.median(heap) if heap else None,
    }
    for key in ("rss_kib", "fds", "sockets", "goroutines", "sqlite_bytes"):
        if rows and key in rows[0]:
            result[key + "_median"] = statistics.median(row[key] for row in rows)
    return result


def resource_trends(quarters):
    """Compare time-based windows after warm-up, never carrying GC values forward."""
    trends = {}
    for key in (
        "rss_kib",
        "heap_live_bytes",
        "fds",
        "sockets",
        "goroutines",
        "sqlite_bytes",
    ):
        values = [q.get(key + "_median") for q in quarters[1:]]
        if None in values:
            trends[key] = None
            continue
        trends[key] = {
            "delta": values[-1] - values[0],
            "increased_each_quarter": values[0] < values[1] < values[2],
        }
    return trends


def summarize(
    lines,
    partial,
    evidence=None,
    min_seconds=0,
    package_dir=None,
    *,
    require_scrape_clock=False,
):
    if require_scrape_clock and not evidence:
        raise ValueError("--require-scrape-clock requires --evidence-dir")
    samples = []
    collections = []
    result = None
    traffic = None
    ping_ms = None
    rtt = None
    passed = False
    for line in lines:
        if line.startswith('{"cycle":'):
            row = json.loads(line)
            if not math.isfinite(row["elapsed"]) or row["elapsed"] <= 0:
                raise ValueError("invalid elapsed time")
            if row["cycle"] != len(samples) + 1 or result is not None or traffic:
                raise ValueError("missing or out-of-order cycle")
            if type(row["version"]) is not int or row["version"] < 1:
                raise ValueError(
                    f"invalid configuration version at cycle {row['cycle']}"
                )
            if samples:
                prev = samples[-1]
                if row["version"] != prev["version"] + 1:
                    raise ValueError(
                        f"nonconsecutive configuration version at cycle {row['cycle']}: "
                        f"{prev['version']} -> {row['version']}"
                    )
                if row["elapsed"] <= prev["elapsed"]:
                    raise ValueError("elapsed time did not advance")
                if row["gc_cycles_total"] < prev["gc_cycles_total"]:
                    raise ValueError("GC counter reset during churn")
                if row["gc_cycles_total"] > prev["gc_cycles_total"]:
                    collections.append((row["elapsed"], row["heap_live_bytes"]))
            samples.append(row)
        elif samples and re.match(r"\d+ packets transmitted,", line):
            match = re.match(
                r"(\d+) packets transmitted, (\d+) received, 0% packet loss,", line
            )
            if not match or traffic is not None:
                raise ValueError("loss, duplicates, errors or multiple ping summaries")
            traffic = tuple(map(int, match.groups()))
            elapsed = re.fullmatch(r"time (\d+)ms", line[match.end() :].strip())
            if elapsed:
                ping_ms = int(elapsed[1])
        elif traffic and (
            match := re.match(r"rtt min/avg/max/mdev = ([\d./]+) ms", line)
        ):
            low, avg, high, mdev = map(float, match[1].split("/"))
            if rtt or not 0 <= low <= avg <= high or mdev < 0:
                raise ValueError("invalid or duplicate RTT summary")
            rtt = {"min": low, "avg": avg, "max": high, "mdev": mdev}
        elif line.startswith('{"resources":'):
            if result is not None:
                raise ValueError("multiple final resource reports")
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
    if not math.isfinite(duration) or duration < samples[-1]["elapsed"]:
        raise ValueError("invalid duration or shorter than last sample")
    times = [0, *(row["elapsed"] for row in samples), duration]
    max_gap = round(max(b - a for a, b in itertools.pairwise(times)), 3)
    if min_seconds and (
        not passed
        or not rtt
        or max_gap > 10
        or duration < min_seconds
        or samples[-1]["elapsed"] < min_seconds - 5
        or traffic[0] < (min_seconds + 2) * 50
    ):
        raise ValueError(f"insufficient completed churn coverage for {min_seconds}s")
    if min_seconds and (ping_ms is None or ping_ms < min_seconds * 1000):
        raise ValueError(f"missing or insufficient ping duration for {min_seconds}s")

    def window(lo, hi):
        return resource_window(
            [row for row in samples if lo < row["elapsed"] <= hi],
            [size for elapsed, size in collections if lo < elapsed <= hi],
        )

    quarters = [window(duration * i / 4, duration * (i + 1) / 4) for i in range(4)]
    # Keep the same boundaries across partial snapshots. Do not manufacture
    # empty hours from a malformed duration or include the fixed-count ping tail.
    hours = sorted({math.ceil(row["elapsed"] / 3600) for row in samples})
    hourly = [
        {"hour": hour, **window((hour - 1) * 3600, hour * 3600)}
        for hour in hours
        if hour * 3600 <= duration
    ]
    report = {
        "complete": passed,
        "seconds": duration,
        "cycles": len(samples),
        "first_churn_version": samples[0]["version"],
        "last_churn_version": samples[-1]["version"],
        "max_sample_gap_seconds": max_gap,
        "received": traffic[1] if traffic else None,
        "ping_elapsed_ms": ping_ms,
        "rtt_ms": rtt,
        "quarters": quarters,
        "hourly": hourly,
        "post_warmup": resource_trends(quarters),
    }
    if result:
        report["peaks"] = verify_resources(samples, result)
    for key in ("commit_ms", "management_ms"):
        if any(key in row for row in samples) or (result and key in result):
            values = sorted(row[key] for row in samples)
            if any(not math.isfinite(value) or value < 0 for value in values):
                raise ValueError(f"invalid {key} sample")
            report[key] = {
                f"p{p}": values[(p * len(values) + 99) // 100 - 1]
                for p in (50, 95, 99, 100)
            }
            if result and report[key] != result[key]:
                raise ValueError(f"{key} differs from final report")
    if evidence:
        report.update(
            verify_scrapes(
                evidence,
                samples,
                passed,
                duration,
                traffic,
                package_dir,
                require_scrape_clock,
            )
        )
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument(
        "--evidence-dir", type=Path, help="check archived Prometheus samples"
    )
    parser.add_argument(
        "--prior-snapshot",
        nargs=2,
        type=Path,
        action="append",
        metavar=("LOG", "EVIDENCE_DIR"),
        help="verify an earlier log and scrape prefix; repeat in increasing cycle order",
    )
    parser.add_argument(
        "--require-resource-windows",
        action="store_true",
        help="require all resource medians including fresh GC data in quarters 2–4",
    )
    parser.add_argument(
        "--require-commit-log",
        action="store_true",
        help="verify router.log commit versions and authors from bootstrap through churn",
    )
    parser.add_argument(
        "--require-scrape-clock",
        action="store_true",
        help="check archived Unix scrape timestamps against monotonic churn time",
    )
    parser.add_argument(
        "--require-uptime",
        action="store_true",
        help="require a consistent Prometheus daemon uptime for every churn cycle",
    )
    parser.add_argument(
        "--require-netconf",
        action="store_true",
        help="require the NETCONF running description for every churn commit",
    )
    parser.add_argument(
        "--package-dir",
        type=Path,
        help="require per-API versions and compare CLI and daemon hashes with an extracted package",
    )
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--partial", action="store_true", help="allow unfinished logs")
    mode.add_argument(
        "--min-seconds",
        type=int,
        default=0,
        help="require completed churn and traffic for at least this long",
    )
    args = parser.parse_args()
    if args.min_seconds < 0:
        parser.error("--min-seconds cannot be negative")
    if args.prior_snapshot and not args.evidence_dir:
        parser.error("--prior-snapshot requires --evidence-dir")
    if args.require_commit_log and not args.evidence_dir:
        parser.error("--require-commit-log requires --evidence-dir")
    if args.require_resource_windows and args.partial:
        parser.error("--require-resource-windows requires a completed run")
    if args.package_dir and not args.evidence_dir:
        parser.error("--package-dir requires --evidence-dir")
    if args.require_netconf and not args.evidence_dir:
        parser.error("--require-netconf requires --evidence-dir")
    if args.require_uptime and not args.evidence_dir:
        parser.error("--require-uptime requires --evidence-dir")
    try:
        with args.log.open() as stream:
            report = summarize(
                stream,
                args.partial,
                args.evidence_dir,
                args.min_seconds,
                args.package_dir,
                require_scrape_clock=args.require_scrape_clock,
            )
        if args.require_commit_log:
            env = json.loads((args.evidence_dir / "environment.json").read_text())
            with (args.evidence_dir / "router.log").open() as stream:
                report["verified_daemon_commits"] = verify_commits(
                    stream, lab_arguments(env), report
                )
        if args.prior_snapshot:
            report["verified_snapshot_cycles"] = verify_snapshots(
                args.log, args.evidence_dir, args.prior_snapshot, report["cycles"]
            )
        if args.require_uptime and not report["daemon_uptime"]:
            parser.error("missing per-cycle daemon uptime")
        if (
            args.require_netconf
            and report["verified_netconf_cycles"] != report["cycles"]
        ):
            parser.error("missing per-cycle NETCONF running descriptions")
        if args.require_resource_windows:
            missing = [
                key for key, value in report["post_warmup"].items() if value is None
            ]
            if missing:
                parser.error("missing post-warm-up medians: " + ", ".join(missing))
        print(json.dumps(report, indent=2))
    except (OSError, EOFError, ValueError, KeyError) as exc:
        parser.error(str(exc))
