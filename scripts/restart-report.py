#!/usr/bin/env python3
"""Replay readiness-lab restart probes against the original console log."""

import argparse
import hashlib
import json
import runpy
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
restart_summary = lab["interruption_summary"]


def check_package(directory, package_dir):
    env = json.loads((directory / "environment.json").read_text())
    args = env["arguments"]
    if not args or not args[0] or "--restarts" not in args:
        raise ValueError("expected restart capture with package root")
    root = Path(args[0])
    binaries = env["binaries"]
    paths = ("usr/bin/arca", "usr/sbin/arca-routerd")
    if not root.is_absolute():
        # Capture resolves the package before entering /run/lab. Replay can
        # run elsewhere, so the original working directory is unavailable.
        roots = {Path(name).parents[2] for name in binaries if Path(name).is_absolute()
                 and Path(name).match("usr/bin/arca")}
        if len(roots) != 1:
            raise ValueError("ambiguous restart package")
        root = roots.pop()
        if set(binaries) != {str(root / p) for p in paths}:
            raise ValueError("ambiguous restart package")
    for relative in paths:
        with (package_dir / relative).open("rb") as binary:
            digest = hashlib.file_digest(binary, "sha256").hexdigest()
        recorded = binaries.get(str(root / relative))
        if not recorded or recorded.get("sha256") != digest:
            raise ValueError(f"restart package mismatch: {relative}")


def replay(directory, lines, require_cleanup=False, *, require_vpp_500ms=False, package_dir=None):
    if package_dir is not None:
        check_package(directory, package_dir)
    records = []
    digests = []
    cleaned = complete = False
    for line in lines:
        if line.startswith('{"restart":'):
            records.append(json.loads(line))
        elif line.startswith("cleanup_sha256 "):
            digests.append(line.strip())
        elif line.startswith("PASS NETCONF candidate cleanup and unchanged"):
            cleaned = len(records) == 1
        elif line.startswith("PASS management and forwarding "):
            complete = len(records) == 3
    if len(records) != 3 or not cleaned or not complete:
        raise ValueError("expected three restarts, candidate cleanup and final PASS")
    path = directory / "cleanup.json"
    if require_cleanup or digests or path.exists():
        raw = path.read_bytes()
        if digests != ["cleanup_sha256 " + hashlib.sha256(raw).hexdigest()]:
            raise ValueError("cleanup evidence differs from console log")
        lab["verify_cleanup"](json.loads(raw))
    for name, record in zip(("routerd", "frr", "vpp"), records):
        timing = json.loads((directory / f"{name}.timing.json").read_text())
        summary = restart_summary(
            name, (directory / f"{name}.ping").read_text(), timing,
            require_vpp_500ms=require_vpp_500ms,
        )
        if summary != record:
            raise ValueError(f"{name}: replay differs from console log")
    env_path = directory / "environment.json"
    vpp = records[-1]
    if env_path.exists() or vpp.get("router_links") or "vpp_exit_code" in vpp:
        args = json.loads(env_path.read_text())["arguments"]
        for flag, field in (
            ("--crash-vpp", "vpp_exit_code"),
            ("--router-links", "router_links"),
            ("--lean-plugins", "lean_plugins"),
            ("--batch-restart-links", "batch_links"),
        ):
            if (flag in args) != (field in vpp):
                raise ValueError(f"restart evidence disagrees with {flag}")
        if "lean_plugins" in vpp:
            before = (directory / "restart-before.conf").read_text()
            after = (directory / "restart-after.conf").read_text()
            plugins = "plugin default { disable } " + " ".join(
                f"plugin {name}_plugin.so {{ enable }}" for name in vpp["lean_plugins"]
            )
            if before != after or f"plugins {{ {plugins} }}" not in before.splitlines():
                raise ValueError("VPP restart plugin configurations differ from profile")
    return records


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--package-dir", type=Path, help="verify CLI and routerd SHA256 against an extracted DEB")
    parser.add_argument(
        "--require-vpp-500ms", action="store_true",
        help="reject VPP restart reply gaps over 500 ms before rounding",
    )
    parser.add_argument(
        "--require-cleanup",
        action="store_true",
        help="require SQLite cleanup evidence even for older logs",
    )
    args = parser.parse_args()
    try:
        with args.log.open() as stream:
            print(
                json.dumps(
                    replay(
                        args.evidence_dir, stream, args.require_cleanup,
                        require_vpp_500ms=args.require_vpp_500ms,
                        package_dir=args.package_dir,
                    ), indent=2
                )
            )
    except (OSError, ValueError, TypeError, KeyError) as exc:
        parser.error(str(exc))
