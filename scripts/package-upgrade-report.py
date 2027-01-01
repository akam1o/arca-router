#!/usr/bin/env python3
"""Cross-check a single package-upgrade-guest serial console capture."""

import argparse
import hashlib
import json
import math
import re
import runpy
from itertools import pairwise
from pathlib import Path


def report(
    text,
    target,
    require_online=False,
    require_netlink=False,
    require_diagnostics=False,
    *,
    require_scale=False,
    require_bgp=None,
    require_flap=False,
    legacy_netlink=False,
    require_upgrade_trace=False,
    require_recovery=False,
    require_vpp_phases=False,
    require_independent=False,
):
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
    schema3_sources = ("1.6.0", "1.6.1", "1.6.2", "1.6.3", "1.7.0", "1.8.0", "1.8.1", "1.8.2")
    sources = ("0.20.0",) if rpm else (
        "0.20.0", "1.0.0", "1.0.1", "1.1.0", "1.2.0", "1.2.1", "1.5.2",
        *schema3_sources,
    )
    if (
        len(versions) != 3
        or versions[0] != versions[2]
        or versions[0][0] not in sources
        or versions[0][0] == versions[1][0]
        or not versions[1][0].startswith("1.")
    ):
        raise ValueError(
            "expected a supported upgrade source, a distinct v1 build, then original build"
        )
    retained = versions[0][0] in schema3_sources
    converted = False
    if retained:
        source = tuple(map(int, versions[0][0].split(".")[1:]))
        candidate = re.fullmatch(r"1\.([678])\.(\d+)(?:~[\w.+-]+)?", versions[1][0])
        if not candidate or tuple(map(int, candidate.groups())) <= source:
            raise ValueError("expected a newer 1.6, 1.7 or 1.8 build for schema 3 retention")
        # 1.8 renamed statements that these sources store.
        converted = source[0] < 8 <= int(candidate[1])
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
    if converted:
        expect("set system services snmp community package-lab")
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
            snapshot["schema"] != (3 if retained else 2)
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
            or not re.fullmatch(
                r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}", snapshot["commit_id"]
            )
            or snapshot["commit_id"][:8] != commits[0][0]
        ):
            raise ValueError("snapshot schema, digest or pre-upgrade commit mismatch")
        expect(f"PASS online SQLite snapshot {digest}")
    stage("before-upgrade", 1)
    migration = not rpm and not retained and versions[1][0].startswith(("1.6.", "1.7.", "1.8."))
    retention_marker = "PASS SQLite schema 3 retained without rebuild"
    migration_marker = "PASS automatic SQLite upgrade, matching pre-upgrade snapshot and active worker"
    conversion_marker = "PASS earlier statements read in the Junos MX hierarchy"
    if lines.count(retention_marker) != int(retained) or lines.count(migration_marker) != int(migration):
        raise ValueError("inconsistent SQLite upgrade evidence")
    if lines.count(conversion_marker) != int(converted):
        raise ValueError("inconsistent statement conversion evidence")
    if migration or retained:
        if not digest:
            raise ValueError("expected pre-upgrade snapshot")
        expect(r"SQLite schema: 3\s+Running version: 2")
        expect(r"Worker running: true\s+GC deleted: 0\s+Vacuum reclaimed: 0 bytes")
        expect(migration_marker if migration else retention_marker)
    if converted:
        expect(r"configuration backup written to /root/upgraded\.conf")
        expect("set snmp disable")
        expect("set snmp community package-lab authorization read-only")
        expect(conversion_marker)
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
    trace = {}
    markers = [line for line in lines if line.startswith("PASS upgrade trace")]
    if markers or require_upgrade_trace:
        if rpm or len(markers) != 1:
            raise ValueError("expected one Debian upgrade trace")
        match = expect(r"PASS upgrade trace ([a-f0-9]{32})" + r" (\d+\.\d{6})" * 4 + r" ([a-f0-9]{64})")
        times = [float(t) for t in match.groups()[1:5]]
        if not 0 < times[0] < times[1] < times[2] < times[3]:
            raise ValueError("invalid upgrade phase order")
        trace["upgrade_trace"] = {
            "vpp_invocation": match[1], "boundaries": times, "sha256": match[6],
        }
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
    if migration:
        expect("PASS unsupported layout refused without restart or source modification")
    diagnostics = "PASS packaged route watch IPv4 IPv6 Netlink" in lines
    if require_diagnostics or diagnostics:
        if rpm:
            raise ValueError("expected Debian diagnostics")
        expect(r"\s*IPv6 output ACL on .+: local ip6-punt order: ok")
        for addr, prefix in (
            ("10.42.2.2", "10.42.2.0/24"),
            ("2001:db8:2::2", "2001:db8:2::/64"),
        ):
            expect(
                re.escape(
                    f"Route watch {addr}: ok (zebra={prefix} linux={prefix} vpp={prefix})"
                )
            )
        expect("PASS packaged route watch IPv4 IPv6 Netlink")
    recovery = {}
    phases = ("PASS VPP replay and forwarding ", "PASS FRR restart and forwarding ",
              "PASS packaged recovery sequence rollback=")
    records = [line for line in lines if line.startswith(phases)]
    timings = [line for line in lines if line.startswith("VPP phases")]
    probes = [line for line in lines if line.startswith("VPP independent")]
    if require_independent or probes:
        require_vpp_phases = True
    if require_recovery or require_vpp_phases or timings or records or "package-recovery.py: OK" in lines:
        if not diagnostics or lines.count("package-recovery.py: OK") != 1 or len(records) != 3:
            raise ValueError("incomplete guest recovery evidence")
        if require_vpp_phases or timings:
            if len(timings) != 1:
                raise ValueError("expected one VPP recovery timeline")
            keys = ("replacement", "config", "routes", "forwarding")
            match = expect("VPP phases" + "".join(f" {key}=" + r"(\d+\.\d{3})" for key in keys))
            values = list(map(float, match.groups()))
            if not all(math.isfinite(t) and t > 0 for t in values) or values != sorted(values):
                raise ValueError("invalid VPP recovery timeline")
            recovery["vpp_elapsed_seconds"] = dict(zip(keys, values))
            if require_independent or probes:
                if len(probes) != 1:
                    raise ValueError("expected one independent VPP probe record")
                match = expect(r"VPP independent direct=(\d+\.\d{3}) replies=(\d+\.\d{3})")
                times = recovery["vpp_elapsed_seconds"]
                for key, raw in zip(("direct", "replies"), match.groups()):
                    # Neither probe depends on the route-watch observation.
                    if not times["config"] <= float(raw) <= times["forwarding"]:
                        raise ValueError("independent probe outside recovery window")
                    times[key] = float(raw)
        recovery["vpp_restore"] = expect(r"VPP restored by (daemon restart|live replay)")[1]
        for phase, key in zip(phases, ("vpp_seconds", "frr_seconds", "rollback_seconds")):
            seconds = float(expect(re.escape(phase) + r"(\d+\.\d{2})s")[1])
            if not math.isfinite(seconds) or seconds <= 0:
                raise ValueError("invalid recovery duration")
            recovery[key] = seconds
        if timings and recovery["vpp_elapsed_seconds"]["forwarding"] > recovery["vpp_seconds"] + 0.005:
            raise ValueError("VPP forwarding time exceeds rounded recovery duration")
        if not 59 <= recovery["rollback_seconds"] < 80:
            raise ValueError("unexpected confirmed commit rollback time")
    buffers = []
    scale = None
    scale_records = [
        line for line in lines if line.startswith("PASS packaged default ")
    ]
    bgp_records = [line for line in lines if line.startswith("PASS packaged BGP ")]
    split_cpu = "bgp-split: OK" in lines
    if lines.count("PASS split CPU VPP=1 zebra=0 reader=0") != int(split_cpu) or (
        split_cpu and not bgp_records
    ):
        raise ValueError("missing or unexpected split CPU evidence")
    if len(bgp_records) > 1 or ((require_bgp or require_flap) and not bgp_records):
        raise ValueError("expected exactly one packaged BGP result")
    bgp = None
    if len(scale_records) > 1 or ((require_scale or bgp_records) and not scale_records):
        raise ValueError("expected exactly one packaged route-scale result")
    startup = [line for line in lines if line.startswith("PASS VPP Netlink startup")]
    if startup or require_netlink or scale_records:
        if rpm or len(startup) != 2:
            raise ValueError("expected two Debian VPP startup checks")
        floor = (4 if legacy_netlink else 8) << 20
        for initial, limit in ((212992, floor), (2 * floor, 2 * floor)):
            match = expect(
                rf"PASS VPP Netlink startup initial={initial} limit={limit} effective=(\d+)"
            )
            size = int(match[1])
            if not 2 * floor <= size <= 2 * limit:
                raise ValueError("unexpected effective VPP Netlink buffer")
            buffers.append(size)
            if initial == 212992 and scale_records:
                times = expect(
                    r"PASS packaged default 10000 routes ([1-9]\d*) ([1-9]\d*)"
                )
                scale = {"add": int(times[1]), "withdraw": int(times[2])}
                if bgp_records:
                    match = expect(r"PASS packaged BGP (10000|20000|25000|50000|100000) per family( cycles=3)?")
                    bgp = int(match[1])
                    if bool(match[2]) != require_flap or (require_flap and bgp != 25000):
                        raise ValueError("unexpected packaged BGP flap profile")
                    if require_bgp and bgp != require_bgp:
                        raise ValueError("unexpected packaged BGP scale")
    expect("PASS package upgrade and rollback")
    return {
        "target": target,
        "packages": packages,
        "old_commit": versions[0][1],
        "new_commit": versions[1][1],
        "online_snapshot_sha256": digest,
        **({"sqlite_migration": "2 to 3"} if migration else {}),
        **({"sqlite_schema_retained": 3} if retained else {}),
        **({"statements_converted": True} if converted else {}),
        "netlink_startup_bytes": buffers,
        "packaged_diagnostics": diagnostics,
        **({"recovery": recovery} if recovery else {}),
        "default_10k_ms": scale,
        "default_bgp_per_family": bgp,
        **({"split_cpu": True} if split_cpu else {}),
        **({"flap_cycles": 3} if require_flap else {}),
        "received": count,
        "max_reply_gap_ms": gap,
        **trace,
    }


def replay_upgrade_ping(result, path):
    trace = result["upgrade_trace"]
    raw = path.read_bytes()
    if hashlib.sha256(raw).hexdigest() != trace["sha256"]:
        raise ValueError("upgrade ping digest differs from console")
    replies = re.findall(
        rb"^\[(\d+\.\d{6})\] \d+ bytes from 10\.42\.2\.2: icmp_seq=(\d+) ttl=63 ",
        raw, re.MULTILINE,
    )
    if [int(seq) for _, seq in replies] != list(range(1, result["received"] + 1)):
        raise ValueError("incomplete or reordered upgrade traffic")
    stamps = [float(t) for t, _ in replies]
    boundaries = trace["boundaries"]
    gaps = [b - a for a, b in pairwise(stamps)]
    if not (stamps[0] < boundaries[0] and boundaries[-1] < stamps[-1]) or min(gaps) < 0:
        raise ValueError("upgrade traffic does not span the operation")
    if abs(max(gaps) * 1000 - result["max_reply_gap_ms"]) > 0.0051:
        raise ValueError("upgrade reply gap differs from console")
    index = gaps.index(max(gaps))
    phases = ("baseline", "snapshot and stop", "upgrade", "rollback", "after rollback")
    return {
        "gap_ending_sequence": index + 2,
        "gap_phases": [phases[sum(t >= b for b in boundaries)] for t in stamps[index:index + 2]],
    }


def replay_scale(result, directory, package):
    """Bind guest-side PASS markers to the actual installed binary and captures."""
    env = json.loads((directory / "run/environment.json").read_text())
    release = result["target"].removeprefix("debian")
    build = env["binaries"]["/usr/bin/arca"]["version"]
    if not env["os"].startswith(f"Debian GNU/Linux {release} ") or (
        f"(commit {result['new_commit']}, built " not in build
    ):
        raise ValueError("guest OS or build differs from the console")
    static = runpy.run_path(str(Path(__file__).with_name("route-scale-report.py")))
    records = static["replay"](
        directory / "run",
        (directory / "scale.log").read_text().splitlines(),
        package_dir=package,
        require_default_10k=True,
    )
    size = result["netlink_startup_bytes"][0]
    if {r["action"]: r["converged_ms"] for r in records} != result[
        "default_10k_ms"
    ] or any(r["netlink"]["before_bytes"] != size for r in records):
        raise ValueError("static scale capture differs from the console")
    summary = {"static_traffic": records[-1]["traffic_in_run"]}
    if "upgrade_trace" in result:
        summary["upgrade_traffic"] = replay_upgrade_ping(result, directory / "upgrade.ping")
    elif (directory / "upgrade.ping").exists():
        raise ValueError("upgrade trace missing from console")
    maximum = result["default_bgp_per_family"]
    if bool(maximum) != (directory / "bgp").is_dir():
        raise ValueError("BGP capture and console disagree")
    if maximum:
        bgp_env = json.loads((directory / "bgp/environment.json").read_text())
        for key in ("os", "kernel", "vpp", "frr", "binaries"):
            if env[key] != bgp_env[key]:
                raise ValueError(f"BGP and static environments differ: {key}")
        bgp = runpy.run_path(str(Path(__file__).with_name("bgp-scale-lab.py")))
        cycles = result.get("flap_cycles", 0)
        data = bgp["report"](directory / "bgp", package, require_sessions=True, flap_cycles=cycles)
        levels = [100, 1000, *range(10000, maximum + 1, 5000), 0]
        if cycles:
            levels = [100, 1000] + [10000, 25000] * 4 + [0]
        if (
            data["buffer_mode"] != "default"
            or data.get("split_cpu") != result.get("split_cpu")
            or data["netlink"]["effective_bytes"] != size
            or [s["per_family"] for s in data["stages"]] != levels
        ):
            raise ValueError("BGP profile differs from the console")
        summary["bgp"] = data
    return summary


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log", type=Path)
    parser.add_argument(
        "--scale-dir",
        type=Path,
        help="replay extracted guest evidence against this console",
    )
    parser.add_argument(
        "--package-dir", type=Path, help="unpacked candidate for --scale-dir"
    )
    parser.add_argument("--require-netlink", action="store_true")
    parser.add_argument("--require-upgrade-trace", action="store_true", help="require VPP continuity and upgrade ping evidence")
    parser.add_argument("--legacy-netlink", action="store_true", help="replay the previous 4 MiB ceiling profile")
    parser.add_argument("--require-diagnostics", action="store_true")
    parser.add_argument("--require-recovery", action="store_true")
    parser.add_argument("--require-vpp-phases", action="store_true",
                        help="require recovery and cumulative VPP phase timings")
    parser.add_argument("--require-independent", action="store_true",
                        help="also require direct route checks and independent ICMP timings")
    parser.add_argument("--require-flap", action="store_true", help="require three 10k/25k BGP cycles")
    parser.add_argument(
        "--require-bgp",
        type=int,
        choices=(10000, 20000, 25000, 50000, 100000),
        help="require the guest BGP run at this scale per family; replay the archive separately",
    )
    parser.add_argument(
        "--require-scale",
        action="store_true",
        help="require the guest-side default 10k result; replay its archive separately",
    )
    parser.add_argument(
        "--require-online",
        action="store_true",
        help="require online SQLite backup and restore evidence",
    )
    parser.add_argument(
        "--target", required=True, choices=("debian12", "debian13", "el10")
    )
    args = parser.parse_args()
    if bool(args.scale_dir) != bool(args.package_dir):
        parser.error("specify --scale-dir and --package-dir together")
    if args.require_upgrade_trace and not args.scale_dir:
        parser.error("--require-upgrade-trace needs --scale-dir and --package-dir")
    try:
        result = report(
            args.log.read_text(errors="replace"),
            args.target,
            args.require_online,
            args.require_netlink,
            args.require_diagnostics,
            require_scale=args.require_scale or bool(args.scale_dir),
            require_bgp=args.require_bgp,
            require_flap=args.require_flap,
            legacy_netlink=args.legacy_netlink,
            require_upgrade_trace=args.require_upgrade_trace,
            require_recovery=args.require_recovery,
            require_vpp_phases=args.require_vpp_phases,
            require_independent=args.require_independent,
        )
        if args.scale_dir:
            result["replay"] = replay_scale(result, args.scale_dir, args.package_dir)
        print(json.dumps(result, indent=2))
    except (OSError, ValueError, KeyError, TypeError) as exc:
        parser.error(str(exc))
