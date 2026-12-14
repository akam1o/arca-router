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
PROFILES = ("standard", "policer", "without-policer")


def check_leaf(lines, punt, probes, expected_digest):
    events = []
    taps = set()
    hits = {}
    arcs = []
    digest = None
    profile = None
    for line in lines:
        if line.startswith("mapped libvnet"):
            match = re.fullmatch(r"mapped libvnet sha256: ([0-9a-f]{64})", line)
            if not match or digest or events or arcs:
                raise ValueError("invalid, repeated or late libvnet digest")
            digest = match[1]
        elif line.startswith("ethernet profile:"):
            profile_name = line.removeprefix("ethernet profile: ")
            if profile or events or arcs or profile_name not in PROFILES:
                raise ValueError("invalid, repeated or late Ethernet profile")
            if punt and punt != profile_name:
                raise ValueError("unexpected Ethernet profile")
            profile = punt = profile_name
        elif line.startswith(("ip4-punt:", "ip6-punt:")):
            if events:
                raise ValueError("punt order recorded after test start")
            arc, _, nodes = line.partition(":")
            if punt:
                check_punt_nodes(arc, nodes.split(), policer=punt != "without-policer")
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
            elif " output probe " in message:
                tap, _, probe = message.partition(" output probe ")
                taps.add(tap)
                events.append(probe)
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

    def expected_probes(phase):
        if not probes:
            return []
        counts = "0 received, 100%" if phase == "blocked" else "3 received, 0%"
        return [
            f"{phase} {dst}: 3 packets transmitted, {counts} packet loss"
            for dst in ("198.51.100.2", "2001:db8:2::2")
        ]

    if len(taps) != 1 or events != [
        "start",
        "ip4 false",
        "ip6 false",
        *expected_probes("baseline"),
        "ip4 true",
        "ip6 true",
        *expected_probes("blocked"),
        "inet",
        "inet6",
        "ip4 false",
        "ip6 false",
        *expected_probes("restored"),
        "rollback",
        "test passed",
        "passed",
    ]:
        raise ValueError(f"incomplete or inconsistent output ACL evidence: {events}")
    result = {"tap": taps.pop(), "feature_checks": 6, "discard_hits": hits}
    if expected_digest is not None and digest != expected_digest:
        raise ValueError("missing or unexpected mapped libvnet digest")
    if digest:
        result["libvnet_sha256"] = digest
    if probes:
        result["probe_replies"] = {"baseline": 6, "blocked": 0, "restored": 6}
    if punt == "standard" and not profile:
        raise ValueError("missing standard Ethernet profile")
    if profile:
        result["ethernet_profile"] = profile
    if punt:
        if arcs != ["ip4-punt", "ip6-punt"]:
            raise ValueError(f"incomplete or repeated punt order: {arcs}")
        result["verified_punt_order"] = punt
    return result


def replay(lines, *, punt=None, require_probes=False, expected_digest=None):
    leaves = {f"leaf{i}": [] for i in range(1, 4)}
    for line in lines:
        name, _, text = line.partition(" ")
        if name in leaves:
            leaves[name].append(text.strip())
            if "output probe " in text:
                require_probes = True
    results = {}
    for name, output in leaves.items():
        try:
            results[name] = check_leaf(output, punt, require_probes, expected_digest)
        except (ValueError, RuntimeError) as exc:
            raise ValueError(f"{name}: {exc}") from exc
    if len({result.get("libvnet_sha256") for result in results.values()}) != 1:
        raise ValueError("inconsistent libvnet digests across leaves")
    if len({result.get("ethernet_profile") for result in results.values()}) != 1:
        raise ValueError("inconsistent Ethernet profiles across leaves")
    return results


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument(
        "--expect-libvnet-sha256",
        help="require the same expected mapped library SHA256 on all leaves",
    )
    parser.add_argument(
        "--require-probes",
        action="store_true",
        help="require dual-stack ping summaries before, during and after output ACLs",
    )
    parser.add_argument(
        "--require-punt-order",
        choices=PROFILES,
        help="verify both punt arcs before each leaf test for the selected profile",
    )
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            results = replay(
                stream,
                punt=args.require_punt_order,
                require_probes=args.require_probes,
                expected_digest=args.expect_libvnet_sha256,
            )
            print(json.dumps(results, indent=2))
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
