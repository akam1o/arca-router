#!/usr/bin/env python3
"""Exercise dual-stack eBGP on the isolated readiness fabric."""

import argparse
import gzip
import hashlib
import ipaddress
import json
import os
import re
import runpy
import select
import signal
import socket
import struct
import subprocess as sp
import sys
import time
from contextlib import ExitStack
from itertools import pairwise
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, cli = lab["run"], lab["cli"]
MAX_PREFIXES = 100_000  # IPv4 destinations stay inside 198.18.0.0/15.
BUFFER_MODES = ("default", "4m", "8m", "16m", "32m", "64m")


def edge(family, index):
    return f"10.42.2.{index}" if family == 4 else f"2001:db8:2::{index}"


def destination(family, index):
    base = "198.18.0.1" if family == 4 else "2001:db8:100::1"
    return ipaddress.ip_address(base) + index


def updates(family, old, new):
    # Alternate destinations between directly connected next hops. Each
    # UPDATE carries just one NEXT_HOP and stays below the 4096-byte limit.
    lo, hi = sorted((old, new))
    for parity in (0, 1):
        indexes = range(lo + (lo + parity) % 2, hi, 2)
        hop = ipaddress.ip_address(edge(family, parity + 2)).packed
        for offset in range(0, len(indexes), 200):
            nlri = b"".join(
                bytes([len(hop) * 8]) + destination(family, i).packed
                for i in indexes[offset : offset + 200]
            )
            attrs = bytes.fromhex("40010100 4002040201fdea") if new > old else b""
            withdraw = b""
            if family == 6:
                mp = bytes.fromhex("000201")
                if new > old:
                    mp += b"\x10" + hop + b"\0"
                mp += nlri
                attrs += (
                    struct.pack("!BBH", 0x90, 14 if new > old else 15, len(mp)) + mp
                )
                nlri = b""
            elif new > old:
                attrs += bytes.fromhex("400304") + hop
            else:
                withdraw, nlri = nlri, b""
            yield (
                struct.pack("!H", len(withdraw))
                + withdraw
                + struct.pack("!H", len(attrs))
                + attrs
                + nlri
            )


def receive_message(sock, expected):
    def read_exact(size):
        data = bytearray()
        while len(data) < size:
            chunk = sock.recv(size - len(data))
            if not chunk:
                raise ConnectionError("BGP peer closed the session")
            data.extend(chunk)
        return data

    header = read_exact(19)
    length, kind = struct.unpack("!HB", header[16:])
    if header[:16] != b"\xff" * 16 or not 19 <= length <= 4096:
        raise ValueError(f"invalid BGP header: {header!r}")
    payload = read_exact(length - 19)
    if kind not in expected or (kind == 4 and payload):
        raise ValueError(f"unexpected BGP message {kind}: {payload[:32].hex()}")


def speaker(family):
    with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6) as sock:
        sock.settimeout(15)
        sock.bind((edge(family, 2), 0))
        sock.connect((edge(family, 1), 179))

        def send(kind, data=b""):
            sock.sendall(b"\xff" * 16 + struct.pack("!HB", len(data) + 19, kind) + data)

        cap = bytes.fromhex("0206010400020001") if family == 6 else b""
        send(
            1,
            struct.pack("!BHH4sB", 4, 65002, 0, socket.inet_aton("10.42.2.2"), len(cap))
            + cap,
        )
        receive_message(sock, (1,))
        send(4)
        receive_message(sock, (4,))
        print("ready", flush=True)
        old = 0
        # The parent submits one level at a time. While it verifies the FIBs,
        # drain FRR's advertisements so TCP backpressure cannot stall bgpd.
        while True:
            ready, _, _ = select.select([sock, sys.stdin], [], [])
            if sock in ready:
                receive_message(sock, (2, 4))
            if sys.stdin not in ready:
                continue
            line = sys.stdin.readline()
            if not line:
                return
            new = int(line)
            for payload in updates(family, old, new):
                send(2, payload)
            old = new
            print(new, flush=True)


def setup(nodes, root, evidence):
    for i, node in enumerate(nodes, 1):
        ns = ["nsenter", "-t", str(node.pid), "-n"]
        run(*ns, "sysctl", "-qw", "net.ipv6.conf.edge.disable_ipv6=0")
        run(*ns, "ip", "addr", "add", f"2001:db8:{i}::2/64", "dev", "edge", "nodad")
        run(*ns, "ip", "-6", "route", "add", "default", "via", f"2001:db8:{i}::1")
        run(
            *ns,
            "ip",
            "-6",
            "neigh",
            "replace",
            f"2001:db8:{i}::1",
            "lladdr",
            f"02:00:00:00:01:0{i}",
            "dev",
            "edge",
        )
    run(*ns, "ip", "addr", "add", "10.42.2.3/24", "dev", "edge")
    run(*ns, "ip", "addr", "add", "2001:db8:2::3/64", "dev", "edge", "nodad")
    run(*ns, "ip", "link", "set", "lo", "up")
    run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=0")
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    lab["record_environment"](evidence, [root])
    lab["prepare"]()
    with Path("router.conf").open("a") as conf:
        conf.write("""set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64
set routing-options router-id 10.42.1.1
set routing-options autonomous-system 65001
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 10.42.2.2 peer-as 65002
set protocols bgp group FEED neighbor 2001:db8:2::2 peer-as 65002
""")
    daemon = lab["start_router"](root, "--route-watch=10.42.2.2,2001:db8:2::2")
    lab["wait"](
        lambda: "Idle" not in run("vtysh", "-c", "show bgp summary"),
        "BGP peers to leave Idle",
        daemon,
    )
    print(run("vtysh", "-c", "show bgp summary"))
    print(cli("show interface address"))
    for i in (1, 2):
        for n in (2,) if i == 1 else (2, 3):
            for addr in (f"10.42.{i}.{n}", f"2001:db8:{i}::{n}"):
                cli(f"set ip neighbor host-link{i} {addr} 02:00:00:00:00:0{i} static")
                run(
                    "ip",
                    "neigh",
                    "replace",
                    addr,
                    "lladdr",
                    f"02:00:00:00:00:0{i}",
                    "nud",
                    "permanent",
                    "dev",
                    f"ge0-0-{i - 1}",
                )
    procs = {"vpp": vpp, "routerd": daemon}
    for proc in frr:
        procs[Path(proc.args[0]).name] = proc
    return procs


def tables(family):
    af = "ip" if family == 4 else "ipv6"
    # A full 100k IPv6 JSON dump can take more than the 12 s used for
    # short lab commands in a nested guest. Keep its cost in verified_ms.
    def dump(*args):
        return sp.check_output(args, text=True, timeout=45).strip()

    return {
        "session": run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"),
        "zebra": dump("vtysh", "-d", "zebra", "-c", f"show {af} route bgp json"),
        "linux": dump("ip", "-j", f"-{family}", "route", "show", "proto", "186"),
        "vpp": dump("vppctl", "-s", "/run/vpp/cli", "show ip fib" if family == 4 else "show ip6 fib"),
    }


def verify(data, family, count):
    if "session" in data:
        summary = json.loads(data["session"])
        peer = summary[f"ipv{family}Unicast"]["peers"][edge(family, 2)]
        if (
            peer.get("state") != "Established"
            or peer.get("pfxRcd") != count
            or peer.get("connectionsDropped", 0) != 0
        ):
            raise ValueError(f"unexpected BGP session v{family}: {peer}")
    bits = 32 if family == 4 else 128
    expected = {
        f"{destination(family, i)}/{bits}": edge(family, 2 + i % 2)
        for i in range(count)
    }
    rib = json.loads(data["zebra"])
    if rib.keys() != expected.keys():
        raise ValueError(f"zebra v{family}: {len(rib)}/{count}")
    for key, entries in rib.items():
        (route,) = entries
        (hop,) = route["nexthops"]
        if not (
            route["selected"]
            and route["installed"]
            and route["protocol"] == "bgp"
            and hop["active"]
            and hop["fib"]
            and hop["ip"] == expected[key]
            and hop["interfaceName"] == "ge0-0-1"
        ):
            raise ValueError(f"bad zebra path: {route}")
    linux = json.loads(data["linux"])
    if len(linux) != count:
        raise ValueError(f"linux v{family}: {len(linux)}/{count}")
    seen = set()
    for row in linux:
        key = str(ipaddress.ip_network(row["dst"]))
        if (
            key in seen
            or key not in expected
            or row.get("gateway") != expected[key]
            or row["dev"] != "ge0-0-1"
            or row.get("flags")
        ):
            raise ValueError(f"bad kernel path: {row}")
        seen.add(key)
    seen.clear()
    pattern = r"^(198\.1[89]\.[\d.]+/\d+|2001:db8:100:[a-f0-9:]+/\d+)[^\n]*((?:\n[ \t]+[^\n]*)*)"
    if family == 4 and not re.search(r"^10\.42\.2\.0/24\b", data["vpp"], re.MULTILINE):
        raise ValueError("missing connected IPv4 route")
    if family == 6 and not re.search(r"^2001:db8:2::/64\b", data["vpp"], re.MULTILINE):
        raise ValueError("missing connected IPv6 route")
    rewrite = "020000000002020000000102" + ("0800" if family == 4 else "86dd")
    for key, body in re.findall(pattern, data["vpp"], re.MULTILINE):
        if (
            key not in expected
            or key in seen
            or "buckets:1 " not in body
            or not re.search(
                rf"ipv{family} via {re.escape(expected[key])} host-link2: [^\n]* {rewrite}[ \t]*$",
                body,
                re.MULTILINE,
            )
        ):
            raise ValueError(f"bad VPP path: {key}{body}")
        seen.add(key)
    if len(seen) != count:
        raise ValueError(f"VPP v{family}: {len(seen)}/{count}")


def save_tables(path, data):
    with gzip.open(path, "wt", compresslevel=1) as f:
        json.dump(data, f)


def stage(count, peers, procs, evidence):
    started = time.time()
    start = time.monotonic()
    for peer in peers:
        print(count, file=peer.stdin, flush=True)
    for peer in peers:
        assert peer.stdout.readline().strip() == str(count)
    snapshots = {}
    for family in (4, 6):
        while True:
            data = tables(family)
            try:
                verify(data, family, count)
                break
            except (ValueError, KeyError) as exc:
                if time.monotonic() - start > 45:
                    # Retain the specific unresolved paths, not just the
                    # first few console lines of a large FIB.
                    snapshots[family] = data
                    for af, snapshot in snapshots.items():
                        save_tables(
                            evidence / f"failed-{count}-v{af}.json.gz", snapshot
                        )
                    (evidence / "failure.json").write_text(
                        json.dumps(
                            {
                                "per_family": count,
                                "family": family,
                                "error": str(exc),
                                "started": started,
                                "failed": time.time(),
                            },
                            indent=2,
                        )
                        + "\n"
                    )
                    raise
                print(str(exc)[:200])
                time.sleep(0.5)
        snapshots[family] = data
    result = {
        "started": started,
        "ended": time.time(),
        "per_family": count,
        "verified_ms": round((time.monotonic() - start) * 1000, 3),
        "rss_kib": {
            name: lab["resources"](proc)["rss_kib"] for name, proc in procs.items()
        },
    }
    print(json.dumps(result))
    for family, data in snapshots.items():
        save_tables(evidence / f"{count}-v{family}.json.gz", data)
    return result


def report(evidence, root, *, require_sessions=False):
    if (evidence / "failure.json").exists() or (
        evidence / "partial-stages.json"
    ).exists():
        raise ValueError("incomplete BGP run; inspect the partial evidence")
    from ha_quorum import ping_trace

    env = json.loads((evidence / "environment.json").read_text())
    for relative in ("usr/bin/arca", "usr/sbin/arca-routerd"):
        with (root / relative).open("rb") as binary:
            digest = hashlib.file_digest(binary, "sha256").hexdigest()
        matches = [
            meta["sha256"]
            for path, meta in env["binaries"].items()
            if path.endswith("/" + relative)
        ]
        if matches != [digest]:
            raise ValueError(f"package mismatch: {relative}")
    stages = json.loads((evidence / "stages.json").read_text())
    counts = [stage["per_family"] for stage in stages]
    if (
        len(counts) < 2
        or any(type(count) is not int for count in counts)
        or counts[-1] != 0
        or counts[:-1] != sorted(set(counts[:-1]))
        or not 2 <= counts[0] <= counts[-2] <= MAX_PREFIXES
    ):
        raise ValueError("invalid levels or missing withdrawal")
    last = 0
    sessions = []
    for stage in stages:
        count = stage["per_family"]
        elapsed = 1000 * (stage["ended"] - stage["started"])
        if not (
            last < stage["started"] < stage["ended"]
            and stage["verified_ms"] > 0
            and abs(elapsed - stage["verified_ms"]) < 20
        ):
            raise ValueError("invalid timing")
        last = stage["ended"]
        for name in ("vpp", "routerd", "zebra", "bgpd"):
            if not stage["rss_kib"][name] > 0:
                raise ValueError(f"invalid RSS: {name}")
        for family in (4, 6):
            with gzip.open(evidence / f"{count}-v{family}.json.gz", "rt") as f:
                data = json.load(f)
                sessions.append("session" in data)
                verify(data, family, count)
            if count:
                for n in sorted({0, 1, count - 1}):
                    path = evidence / f"{count}-v{family}-{n}.probe"
                    check_probe(path.read_text(), str(destination(family, n)))
    if (require_sessions or any(sessions)) and not all(sessions):
        raise ValueError("missing BGP session evidence")
    traffic = {}
    for family in (4, 6):
        trace = ping_trace(evidence / f"v{family}.ping", edge(family, 2))
        if not trace["first"] < stages[0]["started"] < last < trace["last"]:
            raise ValueError("traffic does not span all stages")
        traffic[f"v{family}"] = trace
    with gzip.open(evidence / "netlink.json.gz", "rt") as f:
        trace = json.load(f)
    before, after = trace["before"], trace["after"]
    mode = trace.get("mode", "default")
    expected = {
        key: 2 * lab["NETLINK_BUFFER_BYTES"][key] for key in BUFFER_MODES if key != "default"
    }
    expected["default"] = before["initial_bytes"]
    if (
        mode not in expected
        or before["effective_bytes"] != expected[mode]
        or before["inode"] != after["inode"]
        or before["effective_bytes"] != after["effective_bytes"]
        or after["drops"]
        or before["drops"]
        or not trace["samples"]
        or any(s[2] or s[3] != before["inode"] for s in trace["samples"])
    ):
        peak = max((s[2] for s in trace["samples"]), default=0)
        raise ValueError(
            f"Netlink loss or socket change: peak sampled drops={peak}, "
            f"inode={before['inode']}->{after['inode']}, "
            f"bytes={before['effective_bytes']}->{after['effective_bytes']}"
        )
    samples = trace["samples"]
    gaps = [b[0] - a[0] for a, b in pairwise(samples)]
    duration = last - stages[0]["started"]
    if not gaps or min(gaps) <= 0 or samples[-1][0] - samples[0][0] < duration - 0.1:
        raise ValueError("incomplete or reordered Netlink observations")
    return {
        "os": env["os"],
        "max_per_family": counts[-2],
        "stages": stages,
        "traffic": traffic,
        "netlink": before,
        "max_netlink_sample_gap_ms": round(max(gaps) * 1000, 3),
        "verified_sessions": all(sessions),
        "buffer_mode": mode,
    }


def check_probe(text, target):
    replies = re.findall(
        rf"^\d+ bytes from {re.escape(target)}: icmp_seq=(\d+) ttl=63 ",
        text,
        re.MULTILINE,
    )
    if replies != ["1", "2"] or "2 packets transmitted, 2 received," not in text:
        raise ValueError(f"failed forwarding probe: {target}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--levels", nargs="+", type=int, default=[100, 1000, 10000])
    parser.add_argument("--replay", action="store_true")
    parser.add_argument(
        "--require-sessions",
        action="store_true",
        help="reject historical snapshots without bgpd peer state",
    )
    parser.add_argument(
        "--netlink-buffer",
        choices=BUFFER_MODES,
        default="default",
        help="default observes startup; sizes force only the disposable socket",
    )
    args = parser.parse_args()
    if (
        not 2 <= min(args.levels) <= max(args.levels) <= MAX_PREFIXES
        or sorted(set(args.levels)) != args.levels
    ):
        parser.error(f"levels must increase from 2 to at most {MAX_PREFIXES}")
    root, evidence = args.package.resolve(), args.evidence_dir.resolve()
    if args.replay:
        print(
            json.dumps(
                report(evidence, root, require_sessions=args.require_sessions), indent=2
            )
        )
        return
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    procs = setup(nodes, root, evidence)
    ce = ["nsenter", "-t", str(nodes[1].pid), "-n"]
    client = ["nsenter", "-t", str(nodes[0].pid), "-n"]
    peers, pings, results = [], [], []
    with ExitStack() as stack:
        for family in (4, 6):
            for n in {0, 1, *(level - 1 for level in args.levels)}:
                addr = destination(family, n)
                run(
                    *ce,
                    "ip",
                    "addr",
                    "add",
                    f"{addr}/{addr.max_prefixlen}",
                    "dev",
                    "lo",
                )
            print(
                run(*client, "ping", "-c", "3", "-i", "0.2", "-W", "1", edge(family, 2))
            )
            peer = sp.Popen(
                [
                    *ce,
                    sys.executable,
                    "-u",
                    Path(__file__).resolve(),
                    "--speaker",
                    str(family),
                ],
                stdin=sp.PIPE,
                stdout=sp.PIPE,
                text=True,
            )
            assert peer.stdout.readline().strip() == "ready"
            peers.append(peer)
        before = lab["netlink_sample"](procs["vpp"], args.netlink_buffer)
        print(before)
        for family in (4, 6):
            log = stack.enter_context((evidence / f"v{family}.ping").open("w"))
            pings.append(
                sp.Popen(
                    [*client, "ping", "-D", "-n", "-i", "0.05", edge(family, 2)],
                    stdout=log,
                    env={**os.environ, "LC_ALL": "C"},
                )
            )
        samples = []
        try:
            time.sleep(1)
            with lab["watch_netlink"](procs["vpp"], before, True) as samples:
                for count in [*args.levels, 0]:
                    results.append(stage(count, peers, procs, evidence))
                    if count:
                        for family in (4, 6):
                            for n in sorted({0, 1, count - 1}):
                                text = run(
                                    *client,
                                    "ping",
                                    "-c",
                                    "2",
                                    "-i",
                                    "0.1",
                                    "-W",
                                    "1",
                                    str(destination(family, n)),
                                    env={**os.environ, "LC_ALL": "C"},
                                )
                                (evidence / f"{count}-v{family}-{n}.probe").write_text(
                                    text + "\n"
                                )
                                check_probe(text, str(destination(family, n)))
            time.sleep(1)
        except Exception:
            (evidence / "partial-stages.json").write_text(
                json.dumps(results, indent=2) + "\n"
            )
            raise
        finally:
            for ping in pings:
                ping.send_signal(signal.SIGINT)
                ping.wait(timeout=3)
            with gzip.open(evidence / "netlink.json.gz", "wt") as f:
                json.dump(
                    {
                        "mode": args.netlink_buffer,
                        "before": before,
                        "after": lab["netlink_sample"](procs["vpp"]),
                        "samples": samples,
                    },
                    f,
                )
        assert all(peer.poll() is None for peer in peers)
        (evidence / "stages.json").write_text(json.dumps(results, indent=2) + "\n")
    print(json.dumps(report(evidence, root, require_sessions=True)["traffic"]))
    os.close(lock)


if __name__ == "__main__":
    if sys.argv[1:2] == ["--speaker"]:
        speaker(int(sys.argv[2]))
    else:
        main()
