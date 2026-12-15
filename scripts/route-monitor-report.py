#!/usr/bin/env python3
"""Replay independent route-watch and Netlink fault captures."""

import argparse
import gzip
import hashlib
import json
from datetime import UTC, datetime
from pathlib import Path


def stamp(value):
    return datetime.fromtimestamp(value, UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_metrics(text, name):
    metrics = {}
    for line in text.splitlines():
        if line.startswith(("arca_router_vpp_netlink_", "arca_router_route_watch_")):
            key, value = line.split()
            if key in metrics:
                raise ValueError(f"{name}: duplicate metric {key}")
            metrics[key] = int(value)
    return metrics


def snapshot(directory, name):
    lines = (directory / f"{name}.lcp").read_text().splitlines()
    return lines, parse_metrics((directory / f"{name}.metrics").read_text(), name)


def check_watch_cycles(records, event, cycles):
    """Prove the monitor continued sampling after the route fault cleared."""
    count = 0
    ages = {"watch": 0, "netlink": 0}
    previous = {}
    last_scrape = event["recovered"]

    def fresh(metrics, now, key, kind, limit):
        checked = metrics[key]
        age = now - checked
        if (
            checked < previous.get(key, event["recovered"] - limit)
            or not 0 <= age <= limit
        ):
            raise ValueError(f"cycle {count}: stale or reordered {key}")
        previous[key] = checked
        ages[kind] = max(ages[kind], age)

    for record in records:
        if record.get("netconf_marker") is None:
            if count:
                raise ValueError("missing watch cycle marker")
            continue
        if record["netconf_marker"] != f"cycle-{count}":
            raise ValueError("missing or reordered watch cycle")
        count += 1
        metrics = parse_metrics(record["metrics"], f"cycle {count}")
        if not record["unix"] > last_scrape:
            raise ValueError(f"cycle {count}: stale or reordered scrape")
        last_scrape = record["unix"]
        now = int(last_scrape)

        netlink = "arca_router_vpp_netlink_"
        fresh(metrics, now, netlink + "last_sample_timestamp_seconds", "netlink", 4)
        for key in (
            "available",
            "observed_drops_total",
            "replacements_total",
            "socket_drops",
        ):
            if metrics[netlink + key] != int(key == "available"):
                raise ValueError(f"cycle {count}: unexpected Netlink {key}")
        prefix = "arca_router_route_watch_"
        for address in ("10.42.2.99", "10.42.2.2"):
            label = f'destination="{address}"'
            fresh(
                metrics,
                now,
                f"{prefix}checked_timestamp_seconds{{{label}}}",
                "watch",
                10,
            )
            for state in ("ok", "pending", "mismatch", "unavailable"):
                if metrics[f'{prefix}state{{{label},state="{state}"}}'] != int(
                    state == "ok"
                ):
                    raise ValueError(
                        f"cycle {count}: unexpected route state for {address}"
                    )
            for key, field in (
                ("last_mismatch", "mismatch"),
                ("last_recovery", "recovered"),
            ):
                expected = event[field] if address == "10.42.2.99" else 0
                if metrics[f"{prefix}{key}_timestamp_seconds{{{label}}}"] != expected:
                    raise ValueError(
                        f"cycle {count}: changed incident history for {address}"
                    )
    if not count or count != cycles:
        raise ValueError("incomplete route watch cycle evidence")
    return {"cycles": count, "max_age_seconds": ages}


def check_watch(directory, event):
    start, mismatch, removed, recovered = (
        event[k] for k in ("watch_start", "mismatch", "removed", "recovered")
    )
    if not 0 < start <= mismatch < removed <= recovered:
        raise ValueError("invalid injection and recovery times")
    network = "10.42.2.0/24"
    for stage in ("before", "fault", "after"):
        lines, metrics = snapshot(directory, f"watch-{stage}")
        for address in ("10.42.2.99", "10.42.2.2"):
            target = address == "10.42.2.99"
            fault = target and stage == "fault"
            state = "mismatch" if fault else "ok"
            route = address + "/32" if fault else network
            label = f'destination="{address}"'
            prefix = "arca_router_route_watch_"
            for kind in ("ok", "mismatch", "pending", "unavailable"):
                if metrics[f'{prefix}state{{{label},state="{kind}"}}'] != int(
                    kind == state
                ):
                    raise ValueError(f"{stage}: inconsistent state for {address}")
            row = f"Route watch {address}: {state} (zebra={network} linux={network} vpp={route})"
            if lines.count(row) != 1:
                raise ValueError(f"{stage}: expected {row}")
            index = lines.index(row)
            actual = []
            for line in lines[index + 1 :]:
                if not line.startswith("  "):
                    break
                actual.append(line.split())
            expected = []
            for key, field, value in (
                (
                    "last_mismatch",
                    "Mismatch",
                    mismatch if target and stage != "before" else 0,
                ),
                (
                    "last_recovery",
                    "Recovered",
                    recovered if target and stage == "after" else 0,
                ),
            ):
                if metrics[f"{prefix}{key}_timestamp_seconds{{{label}}}"] != value:
                    raise ValueError(f"{stage}: incorrect {field} for {address}")
                if value:
                    expected.append([field, stamp(value)])
            # The CLI and metrics requests may straddle a periodic check.
            if not actual or actual[0][0] != "Checked" or actual[1:] != expected:
                raise ValueError(f"{stage}: CLI timestamps disagree for {address}")
    return event


def check_loss(directory, event):
    old, stalled, new = (event[k] for k in ("before", "stalled", "after"))
    drops = stalled["drops"]
    if not (
        old["inode"] == stalled["inode"] != new["inode"]
        and old["drops"] == new["drops"] == 0 < drops
        and 0 < old["effective_bytes"] <= 131072
    ):
        raise ValueError("invalid kernel loss or socket replacement")
    for stage, count, changes in (("before", 0, 0), ("after", drops, 1)):
        lines, metrics = snapshot(directory, f"loss-{stage}")
        prefix = "arca_router_vpp_netlink_"
        for key, value in (
            ("available", 1),
            ("socket_drops", 0),
            ("observed_drops_total", count),
            ("replacements_total", changes),
        ):
            if metrics[prefix + key] != value:
                raise ValueError(f"{stage}: unexpected {key}")
        if (
            f"{'Since baseline':18} {count} observed drops, {changes} socket changes"
            not in lines
            or f"{'Route Netlink':18} 0 drops on current socket" not in lines
        ):
            raise ValueError(f"{stage}: CLI loss counters disagree")
        drop = metrics[prefix + "last_drop_timestamp_seconds"]
        changed = metrics[prefix + "last_replacement_timestamp_seconds"]
        if not changes:
            if drop or changed:
                raise ValueError("nonzero initial incident timestamps")
        elif not (
            event["start"]
            <= drop
            <= changed
            <= metrics[prefix + "last_sample_timestamp_seconds"]
            and f"{'Drop observed':18} {stamp(drop)}" in lines
            and f"{'Socket changed':18} {stamp(changed)}" in lines
        ):
            raise ValueError("invalid loss or replacement timestamps")
    if (
        "3 packets transmitted, 3 received,"
        not in (directory / "loss-after.ping").read_text()
    ):
        raise ValueError("missing recovery traffic")
    return {"drops": drops, "observed": drop, "replaced": changed}


def replay(log, directory, package):
    env = json.loads((directory / "environment.json").read_text())
    for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
        with (package / relative).open("rb") as binary:
            digest = hashlib.file_digest(binary, "sha256").hexdigest()
        if [
            v["sha256"]
            for k, v in env["binaries"].items()
            if k.endswith("/" + relative)
        ] != [digest]:
            raise ValueError(f"package mismatch: {relative}")
    lines = log.read_text().splitlines()
    (end,) = [
        i
        for i, line in enumerate(lines)
        if line.startswith("PASS management and forwarding ")
    ]
    result = {"os": env["os"]}
    for flag, key, check in (
        ("--check-route-watch", "watch_start", check_watch),
        ("--check-netlink-loss", "before", check_loss),
    ):
        if flag in env["arguments"]:
            (index,) = [
                i for i, line in enumerate(lines) if line.startswith('{"' + key + '":')
            ]
            if index >= end:
                raise ValueError("fault result after final PASS")
            result[flag.removeprefix("--check-").replace("-", "_")] = check(
                directory, json.loads(lines[index])
            )
    if len(result) == 1:
        raise ValueError("no diagnostic fault selected")
    options = argparse.ArgumentParser(add_help=False)
    options.add_argument("--seconds", type=int, default=0)
    seconds = options.parse_known_args(env["arguments"])[0].seconds
    if "route_watch" in result and seconds:
        cycles = [
            json.loads(line)["cycle"]
            for line in lines[:end]
            if line.startswith('{"cycle":')
        ]
        if not cycles or cycles != list(range(1, len(cycles) + 1)):
            raise ValueError("missing or reordered watch log cycles")
        with gzip.open(directory / "metrics.jsonl.gz", "rt") as stream:
            result["monitoring"] = check_watch_cycles(
                map(json.loads, stream), result["route_watch"], len(cycles)
            )
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--package-dir", type=Path, required=True)
    args = parser.parse_args()
    print(json.dumps(replay(args.log, args.evidence_dir, args.package_dir), indent=2))
