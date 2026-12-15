#!/usr/bin/env python3
"""Replay independent route-watch and Netlink fault captures."""

import argparse
import hashlib
import json
from datetime import UTC, datetime
from pathlib import Path


def stamp(value):
    return datetime.fromtimestamp(value, UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def snapshot(directory, name):
    lines = (directory / f"{name}.lcp").read_text().splitlines()
    metrics = {}
    for line in (directory / f"{name}.metrics").read_text().splitlines():
        if line.startswith(("arca_router_vpp_netlink_", "arca_router_route_watch_")):
            key, value = line.split()
            if key in metrics:
                raise ValueError(f"{name}: duplicate metric {key}")
            metrics[key] = int(value)
    return lines, metrics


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
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--package-dir", type=Path, required=True)
    args = parser.parse_args()
    print(json.dumps(replay(args.log, args.evidence_dir, args.package_dir), indent=2))
