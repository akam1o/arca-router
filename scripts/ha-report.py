#!/usr/bin/env python3
"""Recalculate HA timing and validate the two observation windows offline."""

import argparse
import csv
import gzip
import hashlib
import json
import math
import re
from pathlib import Path


def check_packets(directory, events, *, require_one_second=False, require_500ms=False):
    start = events["failure"]
    old, new = events["failed_node"], events["survivor"]
    first = None
    previous = None
    received = missing = 0
    with gzip.open(directory / "udp.csv.gz", "rt", encoding="ascii") as stream:
        for row in csv.DictReader(stream):
            now = float(row["monotonic"])
            seq, node = int(row["sequence"]), int(row["node"])
            if not math.isfinite(now) or (previous and now < previous[0]):
                raise ValueError("invalid UDP timestamp")
            if not previous and now >= start:
                raise ValueError("missing pre-failure traffic")
            if first is None and node == new:
                if now <= start or previous is None:
                    raise ValueError("standby forwarded before failure")
                if start - previous[0] >= 1:
                    raise ValueError("traffic stopped before failure")
                first = now
                missing = seq - previous[1] - 1
                if missing < 0:
                    raise ValueError("duplicate or reversed sequence at takeover")
            elif node != (old if first is None else new):
                raise ValueError(f"unexpected forwarding node at sequence {seq}")
            elif previous and seq != previous[1] + 1:
                raise ValueError(f"sequence discontinuity at {seq}")
            elif previous and now - previous[0] >= 1:
                raise ValueError(f"traffic paused before sequence {seq}")
            received += 1
            previous = now, seq
    if first is None or first - start > 5:
        raise ValueError("no takeover within five seconds")
    if "first" in events and first != events["first"]:
        raise ValueError("first standby packet differs from recorded time")
    if "end" in events and (not previous or previous[0] != events["end"]):
        raise ValueError("last standby packet differs from recorded time")
    if require_one_second and first - start > 1:
        raise ValueError(f"VRRP takeover exceeded one second: {first - start:.6f} s")
    if require_500ms and first - start > 0.5:
        raise ValueError(f"VRRP takeover exceeded 500 ms: {first - start:.6f} s")
    if not previous or abs(events["rejoin_end"] - previous[0]) >= 1:
        raise ValueError("missing end-of-test traffic")
    return {
        "received": received,
        "missing": missing,
        "failover_ms": round(1000 * (first - start)),
    }


def check_metrics(record, phase, node):
    status = record["status"]
    required = {
        "arca_router_ha_configured": 1,
        "arca_router_ha_converged": 1,
        "arca_router_ha_vrrp_groups": 1,
        "arca_router_ha_convergence_issues": 0,
        "arca_router_frr_vrrp_observed_groups": 1,
        "arca_router_frr_vrrp_error": 0,
        "arca_router_vpp_lcp_pairs": 2,
        "arca_router_vpp_lcp_inconsistencies": 0,
        "arca_router_vpp_lcp_reconcile_error": 0,
        "arca_router_config_sync_etcd_healthy": 1,
        "arca_router_config_version": status["version"],
    }
    # During the outage the watch can advance between the two HTTP reads.
    if phase in ("rejoin", "no-quorum"):
        required["arca_router_config_sync_running_revision"] = status["revision"]
    if phase == "no-quorum":
        required.update(
            arca_router_config_sync_etcd_healthy=0,
            arca_router_config_sync_error=1,
            arca_router_ha_converged=0,
            arca_router_ha_convergence_issues=1,
        )
    seen = set()
    for line in record["metrics"].splitlines():
        key, _, value = line.partition(" ")
        if key not in required:
            continue
        if key in seen or value != str(required[key]):
            raise ValueError(f"node {node} {phase}: invalid or duplicate {key}")
        seen.add(key)
    if missing := required.keys() - seen:
        raise ValueError(f"node {node} {phase}: missing {sorted(missing)}")


def check_package(directory, old, new, package_dir, *, quorum=False, interval=None, track=None, ipv6=False):
    expected = {}
    for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
        with (package_dir / relative).open("rb") as binary:
            expected[relative] = hashlib.file_digest(binary, "sha256").hexdigest()
    root = None
    nodes = [(old, ""), (new, "")]
    if not quorum and not track and not ipv6:
        nodes.append((old, "-rejoin"))
    for node, suffix in nodes:
        name = f"node{node}{suffix}"
        env = json.loads((directory / name / "environment.json").read_text())
        args = env["arguments"]
        flags = ["--node", str(node)]
        if quorum:
            flags.append("--quorum")
        if ipv6:
            flags.append("--ipv6")
        if track:
            flags.extend(["--track-test", str(track)])
        if interval is not None:
            flags.extend(["--interval-ms", str(interval)])
        if args[1:-1] != [*flags, "--evidence-dir"] or Path(args[-1]).name != name:
            raise ValueError(f"{name}: incorrect node or evidence directory")
        if root is None:
            root = args[0]
        if not root or args[0] != root:
            raise ValueError(f"{name}: inconsistent package path")
        for relative, digest in expected.items():
            if env["binaries"][f"{root}/{relative}"]["sha256"] != digest:
                raise ValueError(
                    f"{name}: {relative} does not match the supplied package"
                )
    return root


def records(stream, package):
    for record in map(json.loads, stream):
        if package and record["package"] != package:
            raise ValueError("HA sample refers to a different package")
        yield record


def role_metrics(record):
    prefix = "arca_router_frr_vrrp_"
    fields = ("master_transitions_total", "backup_transitions_total",
              "last_master_transition_timestamp_seconds", "last_backup_transition_timestamp_seconds")
    values = {}
    for line in record["metrics"].splitlines():
        name, _, value = line.partition(" ")
        if not name.startswith(prefix) or name[len(prefix):] not in fields:
            continue
        if name in values or not re.fullmatch(r"[0-9]+", value):
            raise ValueError(f"invalid or duplicate {name}")
        values[name] = int(value)
    if len(values) != len(fields):
        raise ValueError("missing VRRP transition metrics")
    master, backup, tm, tb = (values[prefix + field] for field in fields)
    if bool(master) != bool(tm) or bool(backup) != bool(tb) or max(tm, tb) > record["unix"]:
        raise ValueError("inconsistent VRRP transition timestamps")
    return master, backup, tm, tb


def check_role_change(before, after, role):
    master, backup, tm, tb = role_metrics(before)
    new_master, new_backup, new_tm, new_tb = role_metrics(after)
    if role == "master":
        valid = (new_master, new_backup, new_tb) == (master + 1, backup, tb)
        stamp = new_tm
    else:
        valid = (new_master, new_backup, new_tm) == (master, backup + 1, tm)
        stamp = new_tb
    if (not valid or before["status"]["role"] != ("backup" if role == "master" else "master")
            or after["status"]["role"] != role or stamp < int(before["unix"])):
        raise ValueError(f"unexpected VRRP transition to {role}")
    return stamp


def check_role_metrics(directory, events, *, ipv6=False):
    new, old = events["survivor"], events["failed_node"]

    def samples(node, suffix=""):
        with gzip.open(directory / f"node{node}{suffix}/metrics.jsonl.gz", "rt") as stream:
            rows = list(map(json.loads, stream))
        if not rows or any(r["status"]["id"] != node for r in rows):
            raise ValueError(f"invalid VRRP samples on node {node}")
        return rows

    def last(rows, start, end):
        selected = [r for r in rows if start < r["monotonic"] <= end]
        if not selected:
            raise ValueError("missing VRRP observation window")
        return selected[-1]

    rows = samples(new)
    before = last(rows, 0, events["failure"])
    promoted = rows[-1] if ipv6 else last(rows, events["failure"], events["rejoin_end"])
    if promoted["monotonic"] <= events["failure"]:
        raise ValueError("missing post-failure VRRP sample")
    result = {"survivor_master_unix": check_role_change(before, promoted, "master")}
    if "preempt" in events:
        start, end = events["preempt"], events["preempt_end"]
        if not events["rejoin_end"] <= start < end <= events["withdrawn"]:
            raise ValueError("invalid preemption timeline")
        rejoined = samples(old, "-rejoin")
        baseline = last(rejoined, events["rejoin"], start)
        result["survivor_backup_unix"] = check_role_change(promoted, last(rows, start, end), "backup")
        result["rejoined_master_unix"] = check_role_change(baseline, last(rejoined, start, end), "master")
    return result


def check_transition(directory, events, package=None):
    old, new = events["failed_node"], events["survivor"]
    failure, healthy = events["failure"], events["healthy"]
    baseline = set()
    takeover = None
    for node, role in ((old, "master"), (new, "backup")):
        last = None
        previous = None
        with gzip.open(directory / f"node{node}" / "metrics.jsonl.gz", "rt") as stream:
            for record in records(stream, package):
                now = record["monotonic"]
                if not math.isfinite(now) or (previous is not None and now <= previous):
                    raise ValueError(f"invalid transition timestamp on node {node}")
                previous = now
                if now > healthy:
                    break
                status = record["status"]
                if status["id"] != node:
                    raise ValueError(f"invalid transition sample on node {node}")
                if now <= failure:
                    last = record
                elif node == old:
                    raise ValueError("failed node still reporting after failure")
                elif takeover is not None:
                    raise ValueError(
                        "recovery event does not follow first healthy master"
                    )
                elif (
                    status["role"] == "master"
                    and status["sync"]
                    and status["ha"]["converged"]
                ):
                    takeover = record
        if last is None or failure - last["monotonic"] > 1:
            raise ValueError(f"missing pre-failure status on node {node}")
        status = last["status"]
        if (
            status["role"] != role
            or not status["sync"]
            or not status["ha"]["converged"]
        ):
            raise ValueError(f"unexpected pre-failure state on node {node}")
        check_metrics(last, "before", node)
        baseline.add((status["version"], status["revision"]))
    if len(baseline) != 1 or takeover is None or healthy - takeover["monotonic"] > 1:
        raise ValueError("inconsistent baseline or missing healthy takeover sample")
    version, revision = baseline.pop()
    status = takeover["status"]
    if not (
        version >= 2
        and version == status["version"]
        and 0 < revision <= status["revision"]
    ):
        raise ValueError("unexpected configuration at takeover")
    check_metrics(takeover, "takeover", new)
    return version, revision


def check_window(records, events, phase, node, role):
    start, end = events[phase], events[phase + "_end"]
    last = start
    revision = version = None
    count = 0
    for record in records:
        now = record["monotonic"]
        if not start <= now <= end:
            continue
        status = record["status"]
        if not (
            last <= now <= last + 10
            and (not count or last < now)
            and status["id"] == node
            and status["role"] == role
            and status["sync"]
            and status["ha"]["configured"]
            and status["ha"]["converged"]
            and status["ha"]["vrrp_groups"] == 1
            and status["ha"]["issue_count"] == 0
            and status["version"] >= 3
            and status["revision"] > 0
        ):
            raise ValueError(f"invalid {phase} status or polling gap on node {node}")
        check_metrics(record, phase, node)
        # Local commit visibility can precede the etcd watch callback.
        # During outage the revision may advance while the version stays put.
        if version is not None and (
            version != status["version"]
            or status["revision"] < revision
            or (phase == "rejoin" and revision != status["revision"])
        ):
            raise ValueError(f"unexpected configuration change on node {node}")
        version, revision = status["version"], status["revision"]
        last = now
        count += 1
    if count < 2 or end - last > 10:
        raise ValueError(f"incomplete {phase} evidence on node {node}")
    return version, revision, count


def report(directory, min_hold=0, package_dir=None, *, require_one_second=False, require_500ms=False,
           require_roles=False):
    events = json.loads((directory / "events.json").read_text())
    hold = events["hold_seconds"]
    old, new = events["failed_node"], events["survivor"]
    if not (
        {old, new} == {2, 3}
        and hold > 0
        and hold >= min_hold
        and events["failure"] <= events["healthy"] <= events["outage"]
        and events["outage"] + hold <= events["outage_end"] <= events["rejoin"]
        and events["rejoin"] + hold <= events["rejoin_end"] <= events["withdrawn"]
    ):
        raise ValueError("invalid HA event order or hold duration")
    delay = events["healthy"] - events["failure"]
    if delay > 15:
        raise ValueError("HA status recovery exceeded fifteen seconds")
    result = check_packets(directory, events, require_one_second=require_one_second, require_500ms=require_500ms)
    interval = events.get("interval_ms")
    if interval is not None:
        if type(interval) is not int or not 10 <= interval <= 40950 or interval % 10:
            raise ValueError("invalid VRRP interval")
        for name in (f"node{old}", f"node{new}", f"node{old}-rejoin"):
            value = (directory / name / "vrrp-interval.txt").read_text().strip()
            if not value and interval == 1000:
                continue
            if value != f"vrrp 10 advertisement-interval {interval}":
                raise ValueError(f"{name}: unexpected running VRRP interval")
        result["interval_ms"] = interval
    package = (
        check_package(directory, old, new, package_dir, interval=interval)
        if package_dir else None
    )
    previous_version, previous_revision = check_transition(directory, events, package)
    if require_roles or "preempt" in events:
        result["role_metrics"] = check_role_metrics(directory, events)
    revisions = set()
    samples = {}
    for phase, node, role, suffix in (
        ("outage", new, "master", ""),
        ("rejoin", new, "master", ""),
        ("rejoin", old, "backup", "-rejoin"),
    ):
        path = directory / f"node{node}{suffix}" / "metrics.jsonl.gz"
        with gzip.open(path, "rt", encoding="utf-8") as stream:
            version, revision, count = check_window(
                records(stream, package), events, phase, node, role
            )
            revisions.add((version, revision))
            samples[f"{phase}_node{node}"] = count
    if len(revisions) != 1:
        raise ValueError(
            "final configuration version or revision differs between windows or nodes"
        )
    version, revision = revisions.pop()
    if version <= previous_version or revision <= previous_revision:
        raise ValueError("takeover commit did not advance version and revision")
    return dict(
        result,
        status_ms=round(delay * 1000),
        hold_seconds=hold,
        previous_version=previous_version,
        previous_revision=previous_revision,
        version=version,
        revision=revision,
        status_samples=samples,
        verified_package_binaries=bool(package),
    )


def check_log(log, result):
    expected = [
        f"failover_ms {result['failover_ms']}",
        f"status_ms {result['status_ms']}",
        f"PASS HA {result['received']} received {result['missing']} missing",
    ]
    actual = [
        line.strip()
        for line in log
        if re.match(r"^(failover_ms|status_ms|PASS HA)\b", line)
    ]
    if actual != expected:
        raise ValueError(
            f"console results differ from HA evidence: expected {expected}, got {actual}"
        )


def ipv6_report(directory, package_dir, require_500ms, *, require_roles=False):
    events = json.loads((directory / "ipv6-events.json").read_text())
    old, new = events["failed_node"], events["survivor"]
    if {old, new} != {2, 3} or not events["failure"] < events["first"] <= events["end"] - 1:
        raise ValueError("invalid IPv6 transition")
    for phase, node in (("before", old), ("after", new)):
        data = json.loads((directory / f"{phase}.json").read_text())
        if (data["router"] != node or data["sequence"][-20:] != list(range(30, 50))
                or "00:00:5e:00:02:0a" not in data["neighbor"]
                or "REACHABLE" not in data["unicast"]):
            raise ValueError(f"invalid IPv6 {phase} forwarding evidence")
    if package_dir:
        args = json.loads((directory / f"node{old}/environment.json").read_text())["arguments"]
        interval = int(args[args.index("--interval-ms") + 1]) if "--interval-ms" in args else None
        check_package(directory, old, new, package_dir, ipv6=True, interval=interval)
    result = check_packets(directory, {**events, "rejoin_end": events["end"]}, require_500ms=require_500ms)
    if require_roles:
        result["role_metrics"] = check_role_metrics(directory, events, ipv6=True)
    return result


def tracking_report(directory, package_dir, bfd_ms, require_500ms):
    events = json.loads((directory / "events.json").read_text())
    interval = events["interval_ms"]
    check_package(directory, 2, 3, package_dir, interval=interval, track=bfd_ms)
    trials = json.loads((directory / "track.json").read_text())
    if [r["fault"] for r in trials] != ["link", "route", "bfd"]:
        raise ValueError("missing or reordered tracking trials")
    with gzip.open(directory / "udp.csv.gz", "rt", encoding="ascii") as stream:
        packets = [(float(row["monotonic"]), int(row["sequence"]), int(row["node"]))
                   for row in csv.DictReader(stream)]
    results = {}
    node = trials[0]["from"]
    last = None
    for trial in trials:
        old, new = trial["from"], trial["to"]
        start, restored, joined = trial["failure"], trial["restored"], trial["joined"]
        state = trial["shutdown"][0]
        if (old != node or {old, new} != {2, 3} or not start < restored <= joined - 2
                or state["shutdown"] is not True or state["vrid"] != 10
                or state["advertisementInterval"] != interval or state["interface"] != "ge0-0-0"):
            raise ValueError("inconsistent shutdown, role or hold time")
        first = None
        while packets and packets[0][0] <= joined:
            now, seq, observed = packets.pop(0)
            if not math.isfinite(now) or (last and (now < last[0] or seq <= last[1])):
                raise ValueError("invalid packet order")
            if observed != node:
                if first or observed != new or not start < now <= restored or not last or last[0] < start - 1:
                    raise ValueError("unexpected forwarding transition")
                first = [now, seq, observed]
                node = new
            elif last and seq != last[1] + 1:
                raise ValueError("packet loss outside takeover")
            last = now, seq
        if not first or first != trial["first"] or joined - last[0] >= 1:
            raise ValueError("incomplete tracking evidence")
        delay = first[0] - start
        if require_500ms and delay > 0.5:
            raise ValueError(f"{trial['fault']} takeover exceeded 500 ms: {delay:.6f} s")
        results[trial["fault"]] = delay * 1000
    return {"bfd_ms": bfd_ms, "interval_ms": interval, "failover_ms": results}


def quorum_report(directory, package_dir):
    from ha_quorum import replay

    result = replay(directory)
    package = check_package(directory, 2, 3, package_dir, quorum=True)
    events = json.loads((directory / "quorum.json").read_text())
    for index, node in enumerate((2, 3)):
        with gzip.open(directory / f"node{node}/metrics.jsonl.gz", "rt") as stream:
            samples = list(records(stream, package))
        for event in events:
            phase = event["phase"]
            matches = [
                record
                for record in samples
                if event["start"] <= record["unix"] <= event["end"]
                and record["status"] == event["states"][index]
            ]
            if not matches:
                raise ValueError(f"{phase}: missing node {node} status evidence")
            check_metrics(
                matches[-1], "no-quorum" if phase == "no-quorum" else "rejoin", node
            )
    result["verified_package_binaries"] = True
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--quorum", action="store_true")
    parser.add_argument("--ipv6", action="store_true")
    parser.add_argument("--check-role-metrics", action="store_true", help="verify VRRP role counters and timestamps")
    parser.add_argument("--track-test", type=int, choices=(50, 100), metavar="BFD_MS")
    parser.add_argument("--require-500ms", action="store_true", help="check the unrounded HA failover target")
    parser.add_argument(
        "--require-one-second", action="store_true",
        help="require a UDP reply via the survivor within one second of failure",
    )
    parser.add_argument(
        "--package-dir",
        type=Path,
        help="verify both nodes and the rejoined node against an extracted package",
    )
    parser.add_argument(
        "--min-hold", type=int, default=0, help="minimum seconds per observation window"
    )
    parser.add_argument(
        "--log",
        type=Path,
        help="compare timings and packet counts with the console log",
    )
    args = parser.parse_args()
    if args.check_role_metrics and (args.quorum or args.track_test):
        parser.error("--check-role-metrics requires IPv4 or IPv6 takeover evidence")
    if args.min_hold < 0:
        parser.error("--min-hold cannot be negative")
    try:
        if args.ipv6:
            if args.track_test or args.quorum or args.min_hold or args.log or args.require_one_second:
                parser.error("--ipv6 accepts --package-dir, --require-500ms and --check-role-metrics")
            result = ipv6_report(args.directory, args.package_dir, args.require_500ms,
                                 require_roles=args.check_role_metrics)
        elif args.track_test:
            if not args.package_dir or args.quorum or args.min_hold or args.log or args.require_one_second:
                parser.error("--track-test requires --package-dir and optionally --require-500ms")
            result = tracking_report(args.directory, args.package_dir, args.track_test, args.require_500ms)
        elif args.quorum:
            if not args.package_dir or args.min_hold or args.log or args.require_one_second or args.require_500ms:
                parser.error(
                    "--quorum requires --package-dir without failover options"
                )
            result = quorum_report(args.directory, args.package_dir)
        else:
            result = report(
                args.directory, args.min_hold, args.package_dir,
                require_one_second=args.require_one_second,
                require_500ms=args.require_500ms,
                require_roles=args.check_role_metrics,
            )
        if args.log:
            with args.log.open() as log:
                check_log(log, result)
        print(json.dumps(result, indent=2))
    except (OSError, EOFError, ValueError, KeyError) as exc:
        parser.error(str(exc))
