#!/usr/bin/env python3
"""Replay three-leaf output ACL state and counter checks from one Ethernet lab log."""

import argparse
import json
import re
import runpy
from pathlib import Path

check_punt_nodes = runpy.run_path(str(Path(__file__).with_name("irb-lab.py")))[
    "check_punt_nodes"
]
FEATURE = re.compile(
    r"(\S+) (ip[46])-output: acl-plugin-out-\2-fa enabled=(true|false)"
)
COUNTER = re.compile(r"(\S+) output/(inet6?)/OUT/probe discard hits: (\d+) -> (\d+)")


def check_leaf(lines, punt):
    events = []
    taps = set()
    hits = {}
    arcs = []
    for line in lines:
        if punt and line.startswith(("ip4-punt:", "ip6-punt:")):
            if events:
                raise ValueError("punt order recorded after test start")
            arc, _, nodes = line.partition(":")
            check_punt_nodes(arc, nodes.split(), policer=punt == "policer")
            arcs.append(arc)
        elif line == "=== RUN   TestEthernetLab":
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
    result = {"tap": taps.pop(), "feature_checks": 6, "discard_hits": hits}
    if punt:
        if arcs != ["ip4-punt", "ip6-punt"]:
            raise ValueError(f"incomplete or repeated punt order: {arcs}")
        result["verified_punt_order"] = punt
    return result


def replay(lines, *, punt=None):
    leaves = {f"leaf{i}": [] for i in range(1, 4)}
    for line in lines:
        name, _, text = line.partition(" ")
        if name in leaves:
            leaves[name].append(text.strip())
    results = {}
    for name, output in leaves.items():
        try:
            results[name] = check_leaf(output, punt)
        except (ValueError, RuntimeError) as exc:
            raise ValueError(f"{name}: {exc}") from exc
    return results


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument(
        "--require-punt-order",
        choices=("policer", "without-policer"),
        help="verify both reduced-profile punt arcs before each leaf test",
    )
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(json.dumps(replay(stream, punt=args.require_punt_order), indent=2))
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
