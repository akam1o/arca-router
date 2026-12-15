#!/usr/bin/env python3
"""Check static route installation and withdrawal against saved lab tables."""

import argparse
import gzip
import hashlib
import json
import re
import runpy
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))


def arp_replay(directory, action):
    base = directory / f"routes-{action}"
    before, committed, final = [
        Path(f"{base}-{stage}.txt").read_text()
        for stage in ("before", "committed", "neighbors")
    ]
    if not lab["dynamic_neighbors"](before) or not lab["dynamic_neighbors"](final):
        raise ValueError(f"{action}: missing dynamic CE neighbors")
    if any(
        "PERMANENT" in text or re.search(r"\sS\s+02:00:00:00:00:", text)
        for text in (before, committed, final)
    ):
        raise ValueError(f"{action}: static neighbor in dynamic run")
    output = Path(f"{base}-arp.ping").read_text()
    probes = re.findall(r"^PING (\S+)", output, re.MULTILINE)
    counts = re.findall(
        r"^1 packets transmitted, ([01]) received,", output, re.MULTILINE
    )
    if not counts or counts[-1] != "1" or probes != ["10.42.2.2"] * len(counts):
        raise ValueError(f"{action}: invalid ARP warm-up probes")
    return {
        "both_dynamic_at_commit": lab["dynamic_neighbors"](committed),
        "warmup_sent": len(counts),
        "warmup_lost": counts.count("0"),
    }


def verify_build(directory, env, package_dir, versions):
    # Route changes precede any optional upgrade. The first management
    # scrape identifies the resolved package path even for relative argv.
    with gzip.open(directory / "metrics.jsonl.gz", "rt") as stream:
        root = json.loads(stream.readline())["package"]
    binaries = env["binaries"]
    if not root or versions != [binaries[str(Path(root) / "usr/bin/arca")]["version"]]:
        raise ValueError("route lab CLI version differs from console")
    for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
        with (package_dir / relative).open("rb") as binary:
            digest = hashlib.file_digest(binary, "sha256").hexdigest()
        if binaries[str(Path(root) / relative)]["sha256"] != digest:
            raise ValueError(f"{relative} does not match the supplied package")


def netlink_replay(samples, mode):
    if not isinstance(samples, dict) or set(samples) != {"before", "after"}:
        raise ValueError("expected Netlink socket measurements before and after")
    for sample in samples.values():
        if not isinstance(sample, dict) or set(sample) != {
            "inode",
            "initial_bytes",
            "effective_bytes",
            "drops",
        }:
            raise ValueError("invalid Netlink sample fields")
        for key, value in sample.items():
            if type(value) is not int or value < (0 if key == "drops" else 1):
                raise ValueError(f"invalid Netlink {key}")
    before, after = samples["before"], samples["after"]
    startup = lab["NETLINK_STARTUP_BYTES"].get(mode)
    requested = None if startup else lab["NETLINK_BUFFER_BYTES"][mode]
    expected = 2 * requested if requested is not None else before["initial_bytes"]
    if (
        before["effective_bytes"] != expected
        or after["initial_bytes"] != after["effective_bytes"]
    ):
        raise ValueError("Netlink buffer differs from requested mode")
    replaced = before["inode"] != after["inode"]
    if not replaced and (
        after["effective_bytes"] != expected or after["drops"] < before["drops"]
    ):
        raise ValueError("inconsistent Netlink measurements on the same socket")
    summary = {
        "mode": mode,
        "before_bytes": expected,
        "after_bytes": after["effective_bytes"],
        "socket_replaced": replaced,
        "drop_delta": None if replaced else after["drops"] - before["drops"],
    }
    if startup:
        summary["startup_request_bytes"] = startup
        summary["below_requested_size"] = expected < 2 * startup
    return summary


def netlink_trace(data, replaced, *, through_convergence=False):
    """Report lower bounds; a socket can disappear between observations."""
    rows = data.get("netlink_samples")
    if not isinstance(rows, list) or not rows:
        raise ValueError("missing Netlink observations")
    end = data["committed"]
    if through_convergence:
        followup = data["netlink_followup"]
        if not isinstance(followup, list) or len(rows[0]) != 4:
            raise ValueError("invalid Netlink follow-up format")
        if followup and (not followup[0] or followup[0][0] <= end):
            raise ValueError("Netlink follow-up must start after commit")
        rows = rows + followup
        end = data["finished"]
    before = data["netlink"]["before"]
    previous = data["start"]
    drops = before["drops"]
    inode = before["inode"]
    seen = {inode}
    width = len(rows[0])
    windows = []
    peak = gap = total = 0
    for row in rows:
        if width not in (3, 4) or len(row) != width:
            raise ValueError("inconsistent Netlink observation format")
        stamp, queued, count = row[:3]
        if type(stamp) not in (int, float) or not previous < stamp <= end:
            raise ValueError("invalid Netlink observation time")
        if width == 4:
            current = row[3]
            if type(current) is not int or current <= 0:
                raise ValueError("invalid Netlink socket inode")
            if current != inode:
                if not replaced or current in seen:
                    raise ValueError("inconsistent Netlink socket sequence")
                # The pre-commit snapshot has no sample timestamp.
                windows.append(
                    {
                        "old_inode": inode,
                        "new_inode": current,
                        "last_old_ms": round(1000 * (previous - data["committed"]), 3)
                        if previous != data["start"]
                        else None,
                        "first_new_ms": round(1000 * (stamp - data["committed"]), 3),
                    }
                )
                seen.add(current)
                inode, drops = current, 0
        if not (
            type(queued) is int
            and queued >= 0
            and type(count) is int
            and count >= drops
        ):
            raise ValueError("invalid Netlink observation")
        peak = max(peak, queued)
        total += count - drops
        gap = max(gap, stamp - previous)
        previous, drops = stamp, count
    after = data["netlink"]["after"]
    if after["inode"] in seen and after["inode"] != inode:
        raise ValueError("inconsistent final Netlink socket")
    if inode == after["inode"] and drops > after["drops"]:
        raise ValueError("observed drops exceed the same socket's final counter")
    return {
        "samples": len(rows),
        "peak_rmem_bytes": peak,
        "observed_drops": total,
        "sampled_replacements": len(seen) - 1 if width == 4 else None,
        **({"replacement_windows": windows} if windows else {}),
        "max_sample_gap_ms": round(1000 * gap, 3),
        "unsampled_tail_ms": round(1000 * (end - previous), 3),
    }


def netlink_error_type(line):
    match = re.search(r"Error (polling|reading) netlink socket\b", line)
    return match[1] if match else None


def check_clean_netlink(snapshots, errors, steps=1):
    if errors:
        raise ValueError("Netlink socket errors: " + ", ".join(sorted(errors)))
    if len(snapshots) != 2 * steps:
        raise ValueError("clean Netlink check requires --netlink-buffer evidence")
    # Include intervals between commits, not just each delta.
    inode = snapshots[0]["before"]["inode"]
    for snapshot in snapshots:
        for sample in snapshot.values():
            if sample["inode"] != inode:
                raise ValueError("Netlink socket replaced during route test")
            if sample["drops"]:
                raise ValueError("nonzero Netlink drop counter")


def gap_recoveries(timing, trace, actions):
    """Locate the first reply after each gap, not the time of packet loss."""
    marks = timing["route_marks"]
    expected = [
        (action, phase)
        for action in actions
        for phase in ("start", "committed", "converged")
    ]
    if not isinstance(marks, list) or len(marks) != len(expected):
        raise ValueError("incomplete route traffic marks")
    previous = timing["before"]
    for mark, (action, phase) in zip(marks, expected, strict=True):
        if (
            not isinstance(mark, list)
            or len(mark) != 3
            or mark[:2] != [action, phase]
            or type(mark[2]) is not int
            or not previous <= mark[2] <= timing["at_ready"]
        ):
            raise ValueError(f"invalid route traffic mark: {action} {phase}")
        previous = mark[2]

    seq = [int(n) for _, _, n in lab["ping_replies"](trace)]
    gaps = []
    for index, number in enumerate(seq[1:], 1):
        missing = number - seq[index - 1] - 1
        if missing:
            # A mark counts replies already visible in the ping output.
            boundary = next((m[:2] for m in marks if m[2] > index), None)
            gaps.append(
                {"missing": missing, "resumed_seq": number, "next_mark": boundary}
            )
    return gaps


def route_traffic(directory, logged, start, end, require_lossless, actions=()):
    timing = json.loads((directory / "route-traffic.timing.json").read_text())
    if not timing["start_ns"] / 1e9 <= start <= end <= timing["ready_ns"] / 1e9:
        raise ValueError("route traffic does not cover all changes")
    trace = (directory / "route-traffic.ping").read_text()
    summary = lab["interruption_summary"]("route-traffic", trace, timing)
    if logged != [summary]:
        raise ValueError("route traffic differs from console log")
    result = summary["route_traffic"]
    # SIGINT may race the last echo reply. Keep the unobserved tail visible
    # and don't accept a long outage at shutdown as a lossless trace.
    sent = int(re.search(r"^(\d+) packets transmitted,", trace, re.MULTILINE)[1])
    result["transmitted"] = sent
    result["unanswered_tail"] = (
        sent - result["received"] - result["lost_between_replies"]
    )
    if "route_marks" in timing:
        result["gap_recoveries"] = gap_recoveries(timing, trace, actions)
    if require_lossless and result["lost_between_replies"]:
        raise ValueError("missing continuous route traffic replies")
    if require_lossless and result["unanswered_tail"] > 1:
        raise ValueError("multiple unanswered requests at shutdown")
    return result


def check_10k(settings, mode):
    if settings.routes != 10000 or settings.route_steps != 1:
        raise ValueError("expected 10000 routes in one commit per direction")
    if not settings.dynamic_arp:
        raise ValueError("expected dynamic ARP, got pinned neighbors")
    if (
        settings.netlink_buffer != mode
        or settings.netlink_batch_size is not None
        or settings.netlink_batch_delay_ms is not None
    ):
        raise ValueError(f"expected {mode} Netlink settings without batch overrides")


def check_startup_capacity(snapshots):
    # SO_RCVBUF is capped before Linux doubles it. A clean run alone
    # cannot tell us whether the startup request was honored.
    target = 2 * lab["NETLINK_STARTUP_BYTES"]["vpp-4m"]
    for snapshot in snapshots:
        for sample in snapshot.values():
            if sample["effective_bytes"] != target:
                raise ValueError(f"expected effective Netlink buffer of {target} bytes")


def replay(
    directory,
    lines,
    require_pinned_baseline=False,
    package_dir=None,
    expect_netlink_buffer=None,
    require_netlink_samples=False,
    require_clean_netlink=False,
    expect_netlink_batch_size=None,
    require_netlink_followup=False,
    require_kernel_routes=False,
    expect_route_steps=1,
    require_lossless_traffic=False,
    expect_netlink_batch_delay_ms=None,
    *,
    require_default_10k=False,
    require_startup_10k=False,
):
    if require_default_10k and require_startup_10k:
        raise ValueError("select only one 10k profile")
    if require_default_10k or require_startup_10k:
        if not package_dir:
            raise ValueError("10k verification requires --package-dir")
        require_kernel_routes = True
        require_netlink_followup = True
        require_clean_netlink = True
        require_lossless_traffic = True
    records = []
    traffic = []
    snapshots = []
    versions = []
    netlink_errors = set()
    completed_records = None
    for line in lines:
        # VPP can emit both the original error and a callback message.
        # Console order alone cannot attribute the event to a specific commit.
        if operation := netlink_error_type(line):
            netlink_errors.add(operation)
        if not records and line.startswith("arca "):
            versions.append(line.strip())
        elif line.startswith('{"routes":'):
            records.append(json.loads(line))
        elif line.startswith('{"route_traffic":'):
            traffic.append(json.loads(line))
        elif line.startswith("PASS management and forwarding "):
            if completed_records is not None:
                raise ValueError("duplicate final PASS")
            completed_records = len(records)
    if completed_records != len(records):
        raise ValueError("missing final PASS after route changes")
    env = json.loads((directory / "environment.json").read_text())
    if package_dir:
        verify_build(directory, env, package_dir, versions)
    args = env["arguments"]
    options = argparse.ArgumentParser(add_help=False)
    options.add_argument("--routes", required=True, type=int)
    options.add_argument("--route-traffic", action="store_true")
    options.add_argument(
        "--route-steps", type=int, choices=lab["ROUTE_STEPS"], default=1
    )
    options.add_argument("--dynamic-arp", action="store_true")
    options.add_argument("--netlink-buffer", choices=lab["NETLINK_MODES"])
    options.add_argument(
        "--netlink-batch-size", type=int, choices=lab["NETLINK_BATCH_SIZES"]
    )
    options.add_argument(
        "--netlink-batch-delay-ms", type=int, choices=lab["NETLINK_BATCH_DELAYS_MS"]
    )
    options.add_argument("--sample-netlink", action="store_true")
    settings = options.parse_known_args(args)[0]
    if require_default_10k or require_startup_10k:
        check_10k(settings, "default" if require_default_10k else "vpp-4m")
    if require_lossless_traffic and not settings.route_traffic:
        raise ValueError("missing --route-traffic evidence")
    if not settings.route_traffic and (
        traffic or any(directory.glob("route-traffic.*"))
    ):
        raise ValueError("unexpected continuous route traffic evidence")
    startup = lab["NETLINK_STARTUP_BYTES"].get(settings.netlink_buffer)
    batch = settings.netlink_batch_size
    delay = settings.netlink_batch_delay_ms
    if (batch or delay) and not settings.netlink_buffer:
        raise ValueError("Netlink batch settings require a buffer mode")
    if expect_netlink_batch_size and batch != expect_netlink_batch_size:
        raise ValueError("missing or unexpected Netlink batch size")
    if (
        expect_netlink_batch_delay_ms is not None
        and delay != expect_netlink_batch_delay_ms
    ):
        raise ValueError("missing or unexpected Netlink batch delay")
    conf = directory / "route-startup.conf"
    if startup or batch or delay:
        lines = [
            line
            for line in conf.read_text().splitlines()
            if "linux-nl" in line or "nl-rx-buffer-size" in line or "nl-batch-" in line
        ]
        if lines != [lab["netlink_config"](startup, batch, delay)]:
            raise ValueError(
                "Netlink startup configuration differs from requested mode"
            )
    elif conf.exists():
        raise ValueError("unexpected Netlink startup configuration")
    if settings.sample_netlink and not settings.netlink_buffer:
        raise ValueError("Netlink sampling requires a buffer mode")
    if (
        require_netlink_samples or require_netlink_followup
    ) and not settings.sample_netlink:
        raise ValueError("expected Netlink sampling")
    if expect_netlink_buffer and settings.netlink_buffer != expect_netlink_buffer:
        raise ValueError("missing or unexpected Netlink buffer mode")
    if require_pinned_baseline and settings.dynamic_arp:
        raise ValueError("expected a pinned run, got dynamic ARP")
    count = settings.routes
    if settings.route_steps != expect_route_steps:
        raise ValueError(
            f"recorded --route-steps {settings.route_steps}, expected {expect_route_steps}"
        )
    if len(records) != 2 * expect_route_steps:
        raise ValueError("incomplete or repeated route stages")
    _, probes = lab["route_batch"](count)
    stages = lab["route_stages"](count, settings.route_steps)
    previous = 0
    first_start = None
    for (action, target), record in zip(stages, records, strict=True):
        if (
            record["action"] != action
            or record["routes"] != count
            or record.get(
                "target_routes", target if settings.route_steps == 1 else None
            )
            != target
        ):
            raise ValueError("unexpected route count or action")
        record["verified_package_binaries"] = bool(package_dir)
        record["netlink_error_in_run"] = bool(netlink_errors)
        record["netlink_error_types_in_run"] = sorted(netlink_errors)
        with gzip.open(directory / f"routes-{action}.json.gz", "rt") as stream:
            data = json.load(stream)
        if settings.netlink_buffer:
            record["netlink"] = netlink_replay(
                data.get("netlink"), settings.netlink_buffer
            )
            snapshots.append(data["netlink"])
            if batch:
                record["netlink"]["batch_size"] = batch
            if delay:
                record["netlink"]["batch_delay_ms"] = delay
        elif "netlink" in data or "netlink" in record:
            raise ValueError("unexpected Netlink measurements without --netlink-buffer")
        if settings.sample_netlink:
            netlink = record["netlink"]
            replaced = netlink["socket_replaced"]
            netlink["trace"] = netlink_trace(data, replaced)
            if require_netlink_followup and not data.get("netlink_followup"):
                raise ValueError(f"{action}: missing post-commit Netlink observations")
            if "netlink_followup" in data:
                netlink["through_convergence"] = netlink_trace(
                    data, replaced, through_convergence=True
                )
        elif "netlink_samples" in data or "netlink_followup" in data:
            raise ValueError("unexpected Netlink samples")
        start, committed, finished = data["start"], data["committed"], data["finished"]
        if first_start is None:
            first_start = start
        if not (
            previous < start <= committed <= finished
            and round(1000 * (committed - start)) == record["commit_ms"]
            and round(1000 * (finished - start)) == record["converged_ms"]
        ):
            raise ValueError(f"{action}: inconsistent timing")
        previous = finished
        if settings.dynamic_arp:
            record["arp"] = arp_replay(directory, action)
        else:
            before = directory / f"routes-{action}-before.txt"
            final = directory / f"routes-{action}-neighbors.txt"
            if not lab["pinned_neighbors"](final.read_text()):
                raise ValueError(f"{action}: invalid pinned CE neighbors")
            # Older pinned runs only captured the final tables.
            record["verified_pinned_baseline"] = before.exists()
            if (
                require_pinned_baseline or record["verified_pinned_baseline"]
            ) and not lab["pinned_neighbors"](before.read_text()):
                raise ValueError(f"{action}: invalid baseline pinned CE neighbors")
        expected = lab["route_batch"](target)[0] if target else set()
        if not lab["routes_match"](data["rib"], data["fib"], expected):
            raise ValueError(f"{action}: unexpected zebra or VPP routes")
        record["verified_kernel_routes"] = "kernel_routes" in data
        if "kernel_routes" in data:
            if not lab["kernel_routes_match"](data["kernel_routes"], expected):
                raise ValueError(f"{action}: unexpected Linux main table")
        elif require_kernel_routes or settings.route_steps > 1:
            raise ValueError(f"{action}: missing Linux main table")
        for addr in probes:
            output = (directory / f"routes-{action}-{addr}.ping").read_text()
            lab["check_route_probe"](output, addr, addr + "/32" in expected)
    if len({record["verified_kernel_routes"] for record in records}) != 1:
        raise ValueError("incomplete Linux main table evidence")
    if settings.route_traffic:
        # One run-wide trace, not a separate loss count for every stage.
        records[-1]["traffic_in_run"] = route_traffic(
            directory,
            traffic,
            first_start,
            previous,
            require_lossless_traffic,
            [record["action"] for record in records],
        )
    if require_clean_netlink:
        check_clean_netlink(snapshots, netlink_errors, settings.route_steps)
    if require_default_10k:
        records[-1]["verified_default_10k"] = True
    if require_startup_10k:
        check_startup_capacity(snapshots)
        records[-1]["verified_startup_10k"] = True
    return records


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument(
        "--require-startup-10k",
        action="store_true",
        help="apply the 10k checks with vpp-4m startup and an effective 8 MiB socket",
    )
    parser.add_argument(
        "--require-default-10k",
        action="store_true",
        help="require single-burst 10k dynamic ARP, default Netlink settings, package, kernel routes, clean socket and lossless CE traffic",
    )
    parser.add_argument(
        "--require-lossless-traffic",
        action="store_true",
        help="require continuous CE ping without holes between replies",
    )
    parser.add_argument(
        "--expect-route-steps",
        type=int,
        choices=lab["ROUTE_STEPS"],
        default=1,
        help="expected separate commits per direction (default: one)",
    )
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument(
        "--require-kernel-routes",
        action="store_true",
        help="require matching Linux main table snapshots after every change",
    )
    parser.add_argument(
        "--require-clean-netlink",
        action="store_true",
        help="require one socket, zero drop counters and no logged Netlink errors",
    )
    parser.add_argument(
        "--require-netlink-followup",
        action="store_true",
        help="require observations during and after every route commit",
    )
    parser.add_argument(
        "--require-netlink-samples",
        action="store_true",
        help="require Netlink socket observations during each commit",
    )
    parser.add_argument(
        "--expect-netlink-batch-size",
        type=int,
        choices=lab["NETLINK_BATCH_SIZES"],
        help="require the recorded linux-nl batch size and matching startup configuration",
    )
    parser.add_argument(
        "--expect-netlink-batch-delay-ms",
        type=int,
        choices=lab["NETLINK_BATCH_DELAYS_MS"],
        help="require the recorded linux-nl notification delay and matching startup configuration",
    )
    parser.add_argument(
        "--expect-netlink-buffer",
        choices=lab["NETLINK_MODES"],
        help="require socket evidence from the specified lab mode",
    )
    parser.add_argument(
        "--package-dir",
        type=Path,
        help="compare CLI and daemon SHA256 against an extracted package",
    )
    parser.add_argument(
        "--require-pinned-baseline",
        action="store_true",
        help="require pinned Linux and VPP neighbors before and after both changes",
    )
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(
                json.dumps(
                    replay(
                        args.evidence_dir,
                        stream,
                        args.require_pinned_baseline,
                        args.package_dir,
                        args.expect_netlink_buffer,
                        args.require_netlink_samples,
                        args.require_clean_netlink,
                        args.expect_netlink_batch_size,
                        args.require_netlink_followup,
                        args.require_kernel_routes,
                        args.expect_route_steps,
                        args.require_lossless_traffic,
                        args.expect_netlink_batch_delay_ms,
                        require_default_10k=args.require_default_10k,
                        require_startup_10k=args.require_startup_10k,
                    ),
                    indent=2,
                )
            )
    except (OSError, EOFError, ValueError, KeyError, TypeError, OverflowError) as exc:
        parser.error(str(exc))
