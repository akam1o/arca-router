#!/usr/bin/env python3
"""Replay readiness-lab restart probes against the original console log."""

import argparse
import json
import runpy
from pathlib import Path

restart_summary = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))[
    "restart_summary"
]


def replay(directory, lines):
    records = []
    cleaned = complete = False
    for line in lines:
        if line.startswith('{"restart":'):
            records.append(json.loads(line))
        elif line.startswith("PASS NETCONF candidate cleanup and unchanged"):
            cleaned = len(records) == 1
        elif line.startswith("PASS management and forwarding "):
            complete = len(records) == 3
    if len(records) != 3 or not cleaned or not complete:
        raise ValueError("expected three restarts, candidate cleanup and final PASS")
    for name, record in zip(("routerd", "frr", "vpp"), records):
        timing = json.loads((directory / f"{name}.timing.json").read_text())
        summary = restart_summary(
            name, (directory / f"{name}.ping").read_text(), timing
        )
        if summary != record:
            raise ValueError(f"{name}: replay differs from console log")
    return records


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(json.dumps(replay(args.evidence_dir, stream), indent=2))
    except (OSError, ValueError, TypeError, KeyError) as exc:
        parser.error(str(exc))
