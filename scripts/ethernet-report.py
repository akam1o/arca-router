#!/usr/bin/env python3
"""Replay three-leaf output ACL state and counter checks from one Ethernet lab log."""

import argparse
import json
import re
from pathlib import Path

FEATURE = re.compile(
    r"(\S+) (ip[46])-output: acl-plugin-out-\2-fa enabled=(true|false)"
)
COUNTER = re.compile(r"(\S+) output/(inet6?)/OUT/probe discard hits: (\d+) -> (\d+)")


def check_leaf(lines):
    events = []
    taps = set()
    hits = {}
    for line in lines:
        if line == "=== RUN   TestEthernetLab":
            events.append("start")
        elif line.startswith(("--- FAIL:", "--- SKIP:")):
            raise ValueError(line)
        elif line.startswith("--- PASS: TestEthernetLab ("):
            events.append("test passed")
        elif line == "PASS":
            events.append("passed")
        elif match := re.fullmatch(r"ethernet_lab_test\.go:\d+: (.*)", line):
            message = match[1]
            if feature := FEATURE.fullmatch(message):
                taps.add(feature[1])
                events.append(f"{feature[2]} {feature[3]}")
            elif counter := COUNTER.fullmatch(message):
                taps.add(counter[1])
                delta = int(counter[4]) - int(counter[3])
                if delta != 3:
                    raise ValueError(f"expected three discard hits: {message}")
                hits[counter[2]] = delta
                events.append(counter[2])
            elif (
                message
                == "foreign ACL preserved, partial apply reversed, output filters rolled back"
            ):
                events.append("rollback")
            elif "discard hits:" in message or "acl-plugin-out-" in message:
                raise ValueError(f"malformed output evidence: {message}")
    if len(taps) != 1 or events != [
        "start",
        "ip4 false",
        "ip6 false",
        "ip4 true",
        "ip6 true",
        "inet",
        "inet6",
        "ip4 false",
        "ip6 false",
        "rollback",
        "test passed",
        "passed",
    ]:
        raise ValueError(f"incomplete or inconsistent output ACL evidence: {events}")
    return {"tap": taps.pop(), "feature_checks": 6, "discard_hits": hits}


def replay(lines):
    leaves = {f"leaf{i}": [] for i in range(1, 4)}
    for line in lines:
        name, _, text = line.partition(" ")
        if name in leaves:
            leaves[name].append(text.strip())
    results = {}
    for name, output in leaves.items():
        try:
            results[name] = check_leaf(output)
        except ValueError as exc:
            raise ValueError(f"{name}: {exc}") from exc
    return results


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(json.dumps(replay(stream), indent=2))
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
