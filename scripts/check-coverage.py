#!/usr/bin/env python3
"""Check statement coverage from a single `go test -coverprofile` run."""

import argparse
import re
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/akam1o/arca-router/"
GENERATED = re.compile(rb"// Code generated .* DO NOT EDIT\.")


def generated(path):
    with path.open("rb") as source:
        for line in source:
            if line.startswith(b"package "):
                break
            if GENERATED.fullmatch(line.rstrip()):
                return True
    return False


def summarize(lines, root=ROOT):
    lines = iter(lines)
    if next(lines, "").strip() not in ("mode: set", "mode: count", "mode: atomic"):
        raise ValueError("missing or invalid Go coverage header")
    files = {}
    total = covered = manual = manual_covered = 0
    for number, line in enumerate(lines, 2):
        match = re.fullmatch(r"([^:]+):\d+\.\d+,\d+\.\d+ (\d+) (\d+)", line.strip())
        if not match:
            raise ValueError(f"invalid coverage block at line {number}")
        name, statements, hits = match.groups()
        path = Path(name.removeprefix(MODULE))
        if not name.startswith(MODULE) or path.is_absolute() or ".." in path.parts:
            raise ValueError(f"unexpected source path at line {number}")
        if path not in files:
            files[path] = generated(root / path)
        count = int(statements)
        executed = count if int(hits) else 0
        total += count
        covered += executed
        if not files[path]:
            manual += count
            manual_covered += executed
    if not manual:
        raise ValueError("no hand-written statements in profile")
    return (covered, total), (manual_covered, manual)


def check(profile, minimum, manual_minimum):
    overall, manual = summarize(profile)
    passed = True
    for label, (hits, count), floor in (
        ("All Go", overall, minimum),
        ("Hand-written Go", manual, manual_minimum),
    ):
        ok = hits * 100 >= count * floor
        print(f"{label}: {hits}/{count} ({hits / count:.2%}), minimum {floor}%: {'PASS' if ok else 'FAIL'}")
        passed &= ok
    return passed


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", type=Path)
    parser.add_argument("--minimum", type=int, default=40)
    parser.add_argument("--manual-minimum", type=int, default=69)
    args = parser.parse_args()
    try:
        with args.profile.open(encoding="utf-8") as profile:
            if not check(profile, args.minimum, args.manual_minimum):
                raise SystemExit(1)
    except (OSError, ValueError) as error:
        parser.error(str(error))
