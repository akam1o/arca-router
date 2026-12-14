#!/usr/bin/env python3
"""Recalculate HA timing and validate the two observation windows offline."""

import argparse
import csv
import gzip
import json
import math
from pathlib import Path


def check_packets(directory, events):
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
    if not previous or abs(events["rejoin_end"] - previous[0]) >= 1:
        raise ValueError("missing end-of-test traffic")
    return {
        "received": received,
        "missing": missing,
        "failover_ms": round(1000 * (first - start)),
    }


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
            and status["id"] == node
            and status["role"] == role
            and status["sync"]
            and status["ha"]["converged"]
            and status["version"] >= 3
            and status["revision"] > 0
        ):
            raise ValueError(f"invalid {phase} status or polling gap on node {node}")
        metrics = set(record["metrics"].splitlines())
        for expected in (
            "arca_router_ha_converged 1",
            "arca_router_config_sync_etcd_healthy 1",
            f"arca_router_config_version {status['version']}",
        ):
            if expected not in metrics:
                raise ValueError(f"node {node} {phase}: expected {expected}")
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
    return version, revision


def report(directory):
    events = json.loads((directory / "events.json").read_text())
    hold = events["hold_seconds"]
    old, new = events["failed_node"], events["survivor"]
    if not (
        {old, new} == {2, 3}
        and hold > 0
        and events["failure"] <= events["healthy"] <= events["outage"]
        and events["outage"] + hold <= events["outage_end"] <= events["rejoin"]
        and events["rejoin"] + hold <= events["rejoin_end"] <= events["withdrawn"]
    ):
        raise ValueError("invalid HA event order or hold duration")
    delay = events["healthy"] - events["failure"]
    if delay > 15:
        raise ValueError("HA status recovery exceeded fifteen seconds")
    result = check_packets(directory, events)
    revisions = set()
    for phase, node, role, suffix in (
        ("outage", new, "master", ""),
        ("rejoin", new, "master", ""),
        ("rejoin", old, "backup", "-rejoin"),
    ):
        path = directory / f"node{node}{suffix}" / "metrics.jsonl.gz"
        with gzip.open(path, "rt", encoding="utf-8") as stream:
            revisions.add(
                check_window(map(json.loads, stream), events, phase, node, role)
            )
    if len(revisions) != 1:
        raise ValueError(
            "final configuration version or revision differs between windows or nodes"
        )
    version, revision = revisions.pop()
    return dict(
        result,
        status_ms=round(delay * 1000),
        hold_seconds=hold,
        version=version,
        revision=revision,
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        print(json.dumps(report(args.directory), indent=2))
    except (OSError, EOFError, ValueError, KeyError) as exc:
        parser.error(str(exc))
