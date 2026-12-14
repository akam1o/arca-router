#!/usr/bin/env python3
"""Cross-check a single package-upgrade-guest serial console capture."""

import argparse
import json
import math
import re
from pathlib import Path


def report(text, target, require_online=False, require_netlink=False):
    # Serial output may contain CRLF and unrelated kernel/systemd messages.
    lines = text.splitlines()
    normalized = "\n".join(lines)
    if any(
        line.startswith(("FAIL package", "FAIL backup", "sequence gap:"))
        for line in lines
    ):
        raise ValueError("guest reported a failure")
    packages = [
        line.removesuffix(": OK")
        for line in lines
        if line.startswith(("arca-router_", "arca-router-")) and line.endswith(": OK")
    ]
    rpm = target == "el10"
    # GitHub release publishing replaces the local Debian release separator
    # "~" with "."; the guest can receive a mix of both filenames.
    suffixes = (
        (".el10.x86_64.rpm",)
        if rpm
        else (f".{target}_amd64.deb", f"~{target}_amd64.deb")
    )
    if len(packages) != 2 or not all(name.endswith(suffixes) for name in packages):
        raise ValueError(f"expected two checked packages for {target}")
    versions = re.findall(
        r"^arca (\S+) \(commit ([0-9a-f]{7,40}), built .+\)$", normalized, re.MULTILINE
    )
    if (
        len(versions) != 3
        or versions[0] != versions[2]
        or versions[0][0] != "0.20.0"
        or not versions[1][0].startswith("1.")
    ):
        raise ValueError(
            "expected v0.20.0, development or release build, then original build"
        )
    for version, _ in versions[:2]:
        prefix = ("arca-router-" if rpm else "arca-router_") + version + "-1"
        if not any(prefix + suffix in packages for suffix in suffixes):
            raise ValueError(f"missing package for CLI {version}")

    # A fresh database starts at version 1. Returning to version 3 after
    # version 5 distinguishes the saved database from a hostname-only edit.
    commits = re.findall(
        r"^commit complete \(id: (\w+), version: (\d+)\)$", normalized, re.MULTILINE
    )
    if [int(v) for _, v in commits] != [2, 3, 4, 5, 3] or len(
        {key for key, _ in commits}
    ) != 5:
        raise ValueError("unexpected commit history across rollback")
    stream = iter(lines)

    def expect(pattern):
        for line in stream:
            if match := re.fullmatch(pattern, line):
                return match
        raise ValueError(f"missing or out of order: {pattern}")

    def stage(hostname, index):
        expect("set system host-name " + hostname)
        if rpm:
            expect("Enforcing")
        version, commit = versions[index]
        expect(re.escape(f"arca {version} (commit {commit}, built ") + r".+\)")
        for _ in range(3):
            expect("active")
        expect("enabled")
        for path in (
            "arca-router/hardware.yaml",
            "arca-router/arca-router.conf",
            "vpp/startup.conf",
        ):
            expect(re.escape(f"/etc/{path}: OK"))
        expect(r"State\s+consistent")
        expect(r"Pairs\s+2")
        expect(r"3 packets transmitted, 3 received, 0% packet loss,.*")

    def committed(index, hostname):
        key, version = commits[index]
        expect(re.escape(f"commit complete (id: {key}, version: {version})"))
        if hostname:
            expect("set system host-name " + hostname)
            expect(r"\s*rollback archive validation: ok")

    stage("package-lab", 0)
    committed(0, "before-upgrade")
    expect(r"configuration backup written to /root/before\.conf")
    expect("set system host-name before-upgrade")
    snapshots = [
        line
        for line in lines
        if line.startswith(('{"schema":', "PASS online SQLite", "PASS restored SQLite"))
    ]
    digest = None
    if snapshots or require_online or "backup-sqlite.py: OK" in lines:
        if len(snapshots) != 3 or lines.count("backup-sqlite.py: OK") != 1:
            raise ValueError("expected one verified online SQLite snapshot and restore")
        snapshot = json.loads(expect(r'\{"schema":.*\}')[0])
        digest = snapshot["sha256"]
        if (
            snapshot["schema"] != 2
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
            or not re.fullmatch(
                r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}", snapshot["commit_id"]
            )
            or snapshot["commit_id"][:8] != commits[0][0]
        ):
            raise ValueError("snapshot schema, digest or pre-upgrade commit mismatch")
        expect(f"PASS online SQLite snapshot {digest}")
    stage("before-upgrade", 1)
    committed(1, "after-upgrade")
    expect(r"configuration backup written to /root/after\.conf")
    expect("set system host-name after-upgrade")
    expect(r"configuration restored to candidate from /root/before\.conf")
    expect("configuration check succeeds")
    committed(2, None)
    expect(r"configuration backup written to /root/roundtrip\.conf")
    expect("set system host-name before-upgrade")
    expect(r"/root/after\.conf: OK")
    expect("PASS configuration backup round trip and overwrite protection")
    committed(3, "before-rollback")
    if digest:
        expect(f"PASS restored SQLite snapshot {digest}")
    stage("before-upgrade", 2)
    committed(4, "restored")
    count = 4500 if rpm else 1500
    if (
        sum(line.startswith("max_reply_gap_ms ") for line in lines) != 1
        or lines.count("PASS package upgrade and rollback") != 1
        or sum(bool(re.match(r"^\d+ packets transmitted,", line)) for line in lines)
        != 5
    ):
        raise ValueError("expected a single complete traffic and rollback report")
    summary = expect(
        f"{count} packets transmitted, {count} received, 0% packet loss,.*"
    )
    gap = float(expect(r"max_reply_gap_ms (\d+\.\d{2})")[1])
    if not math.isfinite(gap) or gap <= 0:
        raise ValueError("invalid reply gap")
    expect(re.escape(summary[0]))
    buffers = []
    startup = [line for line in lines if line.startswith("PASS VPP Netlink startup")]
    if startup or require_netlink:
        if rpm or len(startup) != 2:
            raise ValueError("expected two Debian VPP startup checks")
        for initial, limit in ((212992, 4194304), (8388608, 8388608)):
            match = expect(
                rf"PASS VPP Netlink startup initial={initial} limit={limit} effective=(\d+)"
            )
            size = int(match[1])
            if not 8388608 <= size <= 2 * limit:
                raise ValueError("unexpected effective VPP Netlink buffer")
            buffers.append(size)
    expect("PASS package upgrade and rollback")
    return {
        "target": target,
        "packages": packages,
        "old_commit": versions[0][1],
        "new_commit": versions[1][1],
        "online_snapshot_sha256": digest,
        "netlink_startup_bytes": buffers,
        "received": count,
        "max_reply_gap_ms": gap,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument("--require-netlink", action="store_true")
    parser.add_argument(
        "--require-online",
        action="store_true",
        help="require online SQLite backup and restore evidence",
    )
    parser.add_argument(
        "--target", required=True, choices=("debian12", "debian13", "el10")
    )
    args = parser.parse_args()
    try:
        print(
            json.dumps(
                report(
                    args.log.read_text(errors="replace"),
                    args.target,
                    args.require_online,
                    args.require_netlink,
                ),
                indent=2,
            )
        )
    except (OSError, ValueError, KeyError, TypeError) as exc:
        parser.error(str(exc))
