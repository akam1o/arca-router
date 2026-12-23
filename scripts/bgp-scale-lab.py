#!/usr/bin/env python3
"""Exercise dual-stack eBGP on the isolated readiness fabric."""

import argparse
import gzip
import hashlib
import ipaddress
import json
import multiprocessing
import os
import re
import runpy
import select
import signal
import socket
import statistics
import struct
import subprocess as sp
import sys
import tempfile
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager
from itertools import pairwise
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, cli = lab["run"], lab["cli"]
MAX_PREFIXES = 250_000
POOLS = {
    4: (ipaddress.ip_network("198.18.0.0/15"), ipaddress.ip_network("172.30.0.0/15")),
    6: (ipaddress.ip_network("2001:db8:100::/110"),),
}
RSS_PROCESSES = ("vpp", "routerd", "zebra", "bgpd")
LAB_MAC_PAIR = "020000000002020000000102"
BUFFER_MODES = ("default", "4m", "8m", "16m", "32m", "64m")


def edge(family, index):
    return f"10.42.2.{index}" if family == 4 else f"2001:db8:2::{index}"


def destination(family, index):
    # Preserve all legacy addresses; the second IPv4 pool is lab-only.
    if not 0 <= index < MAX_PREFIXES:
        raise ValueError("destination outside isolated BGP pools")
    for pool in POOLS[family]:
        if index < pool.num_addresses - 1:
            return pool.network_address + index + 1
        index -= pool.num_addresses - 1
    raise ValueError("insufficient BGP address space")


def pages(family):
    return [net for pool in POOLS[family] for net in pool.subnets(new_prefix=pool.max_prefixlen - 14)]


def zebra_pages(family, *, target=None):
    af = "ip" if family == 4 else "ipv6"

    def query(selector):
        return sp.check_output(["vtysh", "-d", "zebra", "-c", f"show {af} route {selector} json"],
                               text=True, timeout=45)

    # Read even empty ranges so withdrawals cannot leave unobserved paths.
    data = {"zebra_summary": query("summary")}
    if target is not None:
        try:
            verify_summary(data, target)
        except ValueError:
            # Incomplete summary is sufficient to reject this observation.
            return data
    for net in pages(family):
        data[f"zebra:{net}"] = query(f"{net} longer-prefixes")
    return data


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


def speaker(family, liveness=None):
    with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6) as sock:
        if liveness == "keepalive":
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE, 1)
            sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_KEEPIDLE, 10)
            sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_KEEPINTVL, 3)
            sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_KEEPCNT, 4)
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
        if liveness:
            active = sock.getsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE)
            timers = [sock.getsockopt(socket.IPPROTO_TCP, option) for option in
                      (socket.TCP_KEEPIDLE, socket.TCP_KEEPINTVL, socket.TCP_KEEPCNT)] if active else []
            print(json.dumps(dict(at=time.time(), family=family, port=sock.getsockname()[1],
                                  timers=timers)), flush=True)
        old = 0
        # The parent submits one level at a time. While it verifies the FIBs,
        # drain FRR's advertisements so TCP backpressure cannot stall bgpd.
        while True:
            ready, _, _ = select.select([sock, sys.stdin], [], [])
            if sock in ready:
                try:
                    receive_message(sock, (2, 4))
                except (OSError, ValueError) as error:
                    if liveness:
                        print(json.dumps(dict(at=time.time(), error=type(error).__name__,
                                              reason=str(error))), flush=True)
                    raise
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


CORE_PROFILES = {"auto": None, **{f"cpu{i}": i for i in range(4)}}
# (messages per batch, queued notification timeout in ms, keep FRR off CPU 3)
PATH_PROFILES = {
    **dict.fromkeys(CORE_PROFILES, (None, None, False)),
    "shared": (None, None, False),
    "pinned": (None, None, True),
    "2048-50": (2048, 50, False),
    "2048-1": (2048, 1, False),
    "256-1": (256, 1, False),
}


def check_profile(evidence, arguments, stages, expected=None):
    options = []
    for i, arg in enumerate(arguments):
        if arg == "--path-profile":
            options.append(arguments[i + 1] if i + 1 < len(arguments) else None)
        elif arg.startswith("--path-profile="):
            options.append(arg.split("=", 1)[1])
    conf = evidence / "path-startup.conf"
    if not options and expected is None and not conf.exists():
        return None
    if (len(options) != 1 or options[0] not in PATH_PROFILES or "--probe-paths" not in arguments
            or (expected is not None and options[0] != expected) or not conf.is_file()):
        raise ValueError("missing or inconsistent path profile")
    size, delay, pinned = PATH_PROFILES[options[0]]
    lines = conf.read_text().splitlines()
    settings = [line for line in lines if "linux-nl" in line]
    expected_settings = [lab["netlink_config"](None, size, delay)] if size else []
    if "linux-cp { lcp-sync }" not in lines or settings != expected_settings:
        raise ValueError("unexpected VPP path startup configuration")
    shared = [0, 1, 2, 3]
    reader = [0, 1, 2] if pinned else shared
    core = CORE_PROFILES.get(options[0], 3)
    if core is None:
        observed = stages[0].get("cpu_affinity", {}).get("vpp")
        if not isinstance(observed, list) or len(observed) != 1 or type(observed[0]) is not int or observed[0] not in shared:
            raise ValueError("invalid automatic VPP CPU affinity")
        core = observed[0]
    affinity = {"vpp": [core], "zebra": reader, "reader": reader}
    if any(stage.get("cpu_affinity") != affinity for stage in stages):
        raise ValueError("unexpected path CPU affinity")
    return options[0]


def setup(nodes, root, evidence, *, split_cpu=False, metrics=True, path_profile=None, zebra_log=None,
          watch_test_route=False, zebra_rcvbuf=None):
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
    if split_cpu:
        if os.sched_getaffinity(0) != {0, 1}:
            raise RuntimeError("split CPU comparison requires CPUs 0 and 1 only")
        os.sched_setaffinity(0, {1})
    size, delay, pinned = PATH_PROFILES.get(path_profile, (None, None, False))
    if path_profile and os.sched_getaffinity(0) != {0, 1, 2, 3}:
        raise RuntimeError("path profile comparison requires CPUs 0-3")
    if path_profile in CORE_PROFILES:
        baseline = [core_ticks()]
        time.sleep(1)
        baseline.append(core_ticks())
    if path_profile and path_profile != "auto":
        # Otherwise VPP can choose a different main CPU on each launch.
        os.sched_setaffinity(0, {CORE_PROFILES.get(path_profile, 3)})
    vpp = lab["start_vpp"](nl_batch_size=size, nl_delay_ms=delay)
    if path_profile:
        os.sched_setaffinity(0, {0, 1, 2} if pinned else {0, 1, 2, 3})
    if split_cpu:
        # The FRR children and each table reader inherit CPU 0. This
        # changes only the private lab processes, not the host scheduler.
        os.sched_setaffinity(0, {0})
    frr = lab["start_frr"](zebra_log=zebra_log, zebra_rcvbuf=zebra_rcvbuf)
    lab["record_environment"](evidence, [root])
    if path_profile:
        (evidence / "path-startup.conf").write_bytes(Path("vpp.conf").read_bytes())
    if path_profile in CORE_PROFILES:
        (evidence / "core-baseline.json").write_text(json.dumps(baseline))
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
    extra = [] if metrics else ["--metrics-listen="]
    watch = "--route-watch=10.42.2.2,2001:db8:2::2"
    daemon = lab["start_router"](root, watch + (",10.42.2.99" if watch_test_route else ""), *extra)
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


def pressure():
    values = {}
    for resource in ("memory", "cpu", "io"):
        path = Path("/proc/pressure") / resource
        if path.exists():
            for line in path.read_text().splitlines():
                kind, *fields = line.split()
                values[f"{resource}_{kind}_us"] = int(fields[-1].split("=")[1])
    return values


@contextmanager
def measure(name, family, count):
    before = pressure()
    started = time.time()
    try:
        yield
    finally:
        ended = time.time()
        after = pressure()
        print(json.dumps({
            "dump": name, "family": family, "target": count,
            "started": started, "ended": ended,
            "pressure_delta": {k: after[k] - v for k, v in before.items() if k in after},
        }))


def fib_counts(text, family):
    if not text.startswith(f"ipv{family}-VRF:0,") or text.count("-VRF:") != 1:
        raise ValueError(f"expected a single IPv{family} FIB")
    rows = re.findall(r"^[ \t]*(\d+)[ \t]+(\d+)[ \t]*$", text, re.MULTILINE)
    counts = {int(k): int(v) for k, v in rows}
    connected, host = (24, 32) if family == 4 else (64, 128)
    if len(rows) != len(counts) or not counts.get(connected) or not counts.get(host):
        raise ValueError(f"invalid IPv{family} FIB summary")
    return counts


def check_fib_counts(data, family, count):
    expected = fib_counts(data["fib_baseline"], family)
    expected[32 if family == 4 else 128] += count
    for name in ("fib_before", "fib_after"):
        actual = fib_counts(data[name], family)
        if actual != expected:
            raise ValueError(f"IPv{family} FIB counts: {actual} expected {expected}")


def bounded_fib(family, count):
    """Keep each CLI request small; retain only the actual forwarding chain."""
    af = "ip" if family == 4 else "ip6"
    bits = 32 if family == 4 else 128

    def query(keys):
        command = "\n".join(f"show {af} fib {key}" for key in keys)
        text = sp.check_output(["vppctl", "-s", "/run/vpp/cli", command], text=True, timeout=15)
        sections = text.split(f"ipv{family}-VRF:0,")
        if sections[0].strip() or len(sections) != len(keys) + 1:
            raise ValueError(f"incomplete IPv{family} lookup batch")
        for key, section in zip(keys, sections[1:]):
            header, sep, chain = section.partition(" forwarding:")
            if not sep or not header.partition("\n")[2].startswith(key + " fib:0 "):
                raise ValueError(f"unexpected IPv{family} lookup for {key}")
            yield key + "\n " + chain

    rows = list(query(["10.42.2.0/24" if family == 4 else "2001:db8:2::/64"]))
    for start in range(0, count, 512):
        rows.extend(query([f"{destination(family, i)}/{bits}" for i in range(start, min(start + 512, count))]))
    return "".join(rows)


def tables(family, count, *, complete=False, spool=None, paged=False, baseline=None):
    af = "ip" if family == 4 else "ipv6"
    # A full 100k IPv6 JSON dump can take more than the 12 s used for
    # short lab commands in a nested guest. Keep its cost in verified_ms.
    def dump(name, *args):
        with measure(name, family, count):
            if spool is not None and name == "zebra":
                # Avoid accumulating a second copy of a large JSON response
                # in Python while zebra is still serializing its routing table.
                with tempfile.TemporaryFile(dir=spool, mode="w+t") as output:
                    sp.run(args, stdout=output, check=True, timeout=45)
                    output.seek(0)
                    return output.read()
            return sp.check_output(args, text=True, timeout=45).strip()

    data = {"session": run("vtysh", "-d", "bgpd", "-c", "show bgp summary json")}
    if paged:
        with measure("zebra", family, count):
            data.update(zebra_pages(family, target=None if complete else count))
    else:
        data["zebra"] = dump("zebra", "vtysh", "-d", "zebra", "-c", f"show {af} route bgp json")
    # Avoid running a full FIB dump on the forwarding thread when the
    # upstream table already proves that this sample cannot pass.
    if not complete and paged and not any(key.startswith("zebra:") for key in data):
        return data
    if not complete and not paged:
        rib = json.loads(data["zebra"])
        if len(rib) != count or any(
            not any(route.get("installed") for route in routes) for routes in rib.values()
        ):
            return data
        del rib
    data["linux"] = dump("linux", "ip", "-j", f"-{family}", "route", "show", "proto", "186")
    if baseline and count >= 50000 and not complete:
        with measure("vpp-bounded", family, count):
            summary = "show ip fib summary" if family == 4 else "show ip6 fib summary"
            data["fib_baseline"] = baseline[family]
            data["fib_before"] = cli(summary)
            data["vpp"] = bounded_fib(family, count)
            data["fib_after"] = cli(summary)
        return data
    data["vpp"] = dump(
        "vpp", "vppctl", "-s", "/run/vpp/cli",
        "show ip fib" if family == 4 else "show ip6 fib",
    )
    return data


def verify_summary(data, count):
    routes = json.loads(data["zebra_summary"])["routes"]
    bgp = [r for r in routes if r["type"] in ("ebgp", "ibgp", "bgp")]
    if any(sum(r[key] for r in bgp) != count for key in ("rib", "fib")):
        raise ValueError(f"zebra BGP summary expected {count}: {bgp}")


def verify(data, family, count, *, uninterrupted=False, reconnected=False, mac_pair=LAB_MAC_PAIR):
    if uninterrupted and reconnected:
        raise ValueError("incompatible BGP session expectations")
    if (uninterrupted or reconnected) and "session" not in data:
        raise ValueError("missing BGP session evidence")
    if "session" in data:
        summary = json.loads(data["session"])
        peer = summary[f"ipv{family}Unicast"]["peers"][edge(family, 2)]
        if (
            peer.get("state") != "Established"
            or peer.get("pfxRcd") != count
            or peer.get("connectionsDropped", 0) != int(reconnected)
            or (reconnected and peer.get("connectionsEstablished") != 2)
            or (uninterrupted and (
                peer.get("connectionsEstablished") != 1 or peer.get("connectionsDropped") != 0
            ))
        ):
            raise ValueError(f"unexpected BGP session v{family}: {peer}")
    if "zebra_summary" in data:
        verify_summary(data, count)
    expected = expected_paths(family, count)
    if "zebra_summary" in data:
        nets = pages(family)
        if {k for k in data if k.startswith("zebra:")} != {f"zebra:{n}" for n in nets} or "zebra" in data:
            raise ValueError("incomplete or mixed zebra pages")
        seen = set()
        for net in nets:
            rib = json.loads(data[f"zebra:{net}"])
            if any(k not in expected or k in seen or ipaddress.ip_address(k.split("/")[0]) not in net for k in rib):
                raise ValueError(f"unexpected route in zebra page {net}")
            verify_rib(rib, expected)
            seen.update(rib)
            del rib
        if seen != expected.keys():
            raise ValueError(f"zebra v{family}: {len(seen)}/{count}")
        del seen
    elif any(k.startswith("zebra:") for k in data):
        raise ValueError("missing zebra summary")
    else:
        rib = json.loads(data["zebra"])
        if rib.keys() != expected.keys():
            raise ValueError(f"zebra v{family}: {len(rib)}/{count}")
        verify_rib(rib, expected)
        del rib
    verify_forwarding(data, family, expected, mac_pair=mac_pair)


def verify_rib(rib, expected):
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


def expected_paths(family, count):
    bits = 32 if family == 4 else 128
    hops = (edge(family, 2), edge(family, 3))
    return {
        f"{destination(family, i)}/{bits}": hops[i % 2]
        for i in range(count)
    }


def linux_rows(text):
    """Decode one iproute2 row at a time while retaining strict array syntax."""
    decoder = json.JSONDecoder()
    space = re.compile(r"[ \t\r\n]*")
    pos = space.match(text).end()
    if not text.startswith("[", pos):
        raise ValueError("expected Linux route array")
    pos = space.match(text, pos + 1).end()
    if not text.startswith("]", pos):
        while True:
            row, pos = decoder.raw_decode(text, pos)
            if not isinstance(row, dict):
                raise ValueError("expected Linux route object")
            yield row
            pos = space.match(text, pos).end()
            if not text.startswith(",", pos):
                break
            pos = space.match(text, pos + 1).end()
    if not text.startswith("]", pos) or space.fullmatch(text, pos + 1) is None:
        raise ValueError("invalid Linux route array ending")


def verify_forwarding(data, family, expected, *, mac_pair=LAB_MAC_PAIR):
    count = len(expected)
    if any(key.startswith("fib_") for key in data):
        check_fib_counts(data, family, count)
    bits = 32 if family == 4 else 128
    seen = set()
    for row in linux_rows(data["linux"]):
        # iproute2 emits canonical host addresses, usually without a mask.
        dst = row["dst"]
        key = dst if "/" in dst else f"{dst}/{bits}"
        if (
            key in seen
            or key not in expected
            or row.get("gateway") != expected[key]
            or row["dev"] != "ge0-0-1"
            or row.get("flags")
        ):
            raise ValueError(f"bad kernel path: {row}")
        seen.add(key)
    if len(seen) != count:
        raise ValueError(f"linux v{family}: {len(seen)}/{count}")
    del seen
    verify_fib(data["vpp"], family, expected, mac_pair=mac_pair)


def verify_fib(fib, family, expected, *, mac_pair=LAB_MAC_PAIR):
    seen = set()
    pattern = r"^((?:198\.1[89]|172\.3[01])\.[\d.]+/\d+|2001:db8:100:[a-f0-9:]+/\d+)[^\n]*((?:\n[ \t]+[^\n]*)*)"
    if family == 4 and not re.search(r"^10\.42\.2\.0/24\b", fib, re.MULTILINE):
        raise ValueError("missing connected IPv4 route")
    if family == 6 and not re.search(r"^2001:db8:2::/64\b", fib, re.MULTILINE):
        raise ValueError("missing connected IPv6 route")
    if not re.fullmatch("[0-9a-f]{24}", mac_pair):
        raise ValueError("invalid expected Ethernet addresses")
    rewrite = mac_pair + ("0800" if family == 4 else "86dd")
    for match in re.finditer(pattern, fib, re.MULTILINE):
        key, body = match.groups()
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
    if len(seen) != len(expected):
        raise ValueError(f"VPP v{family}: {len(seen)}/{len(expected)}")


def split_fib(stream, outputs):
    """Split VPP's unsorted pool view into the two lab address families."""
    if stream.readline().strip() != "FIB Entries:":
        raise ValueError("missing FIB entry header")
    target = None
    for line in stream:
        if line.strip() and not line[0].isspace():
            index, sep, line = line.partition("@")
            if not sep or not index.isdecimal():
                raise ValueError("invalid FIB entry index")
            target = outputs[6 if ":" in line.split()[0] else 4]
        if target is not None:
            target.write(line)


def save_tables(path, data, *, multiline=False):
    # Each value is raw command output. Escape it incrementally to avoid
    # allocating an entire additional JSON string and UTF-8 buffer per table.
    with gzip.open(path, "wt", compresslevel=1) as f:
        f.write("{")
        for index, (name, text) in enumerate(data.items()):
            if multiline:
                f.write("\n")
            if index:
                f.write(",")
            f.write(json.dumps(name) + ':"')
            for offset in range(0, len(text), 65536):
                f.write(json.dumps(text[offset:offset + 65536])[1:-1])
            f.write('"')
        f.write("\n}" if multiline else "}")


def load_tables(path):
    # The guest can have a full GiB reserved for VPP. Decode a single
    # command at a time instead of duplicating the whole escaped dump.
    with gzip.open(path, "rt") as stream:
        if stream.read(2) != "{\n":
            stream.seek(0)
            return json.load(stream)
        data = {}
        for line in stream:
            if line == "}":
                return data
            if data:
                if not line.startswith(","):
                    raise ValueError("missing table separator")
                line = line[1:]
            pairs = json.loads("{" + line + "}", object_pairs_hook=list)
            if len(pairs) != 1 or pairs[0][0] in data or not isinstance(pairs[0][1], str):
                raise ValueError("expected a single unique command output")
            name, text = pairs[0]
            data[name] = text
        raise ValueError("truncated table evidence")


def received_both(text, count):
    summary = json.loads(text)
    for family in (4, 6):
        peer = summary[f"ipv{family}Unicast"]["peers"][edge(family, 2)]
        if peer.get("state") != "Established" or peer.get("pfxRcd") != count:
            return False
    return True


def rss(procs):
    return {name: lab["resources"](proc)["rss_kib"] for name, proc in procs.items()}


def ready_to_reconnect(summary):
    for family in (4, 6):
        peer = summary[f"ipv{family}Unicast"]["peers"][edge(family, 2)]
        if (peer.get("state") not in ("Active", "Connect") or peer.get("connectionsDropped") != 1
                or peer.get("connectionsEstablished") != 1):
            return False
    return True


def path_match(source, text, family, index):
    addr = destination(family, index)
    prefix = f"{addr}/{addr.max_prefixlen}"
    hop = edge(family, 2 + index % 2)
    if source == "zebra":
        return any(r.get("selected") and r.get("protocol") == "bgp" and
                   any(h.get("ip") == hop and h.get("active") and h.get("interfaceName") == "ge0-0-1"
                       for h in r.get("nexthops", []))
                   for r in json.loads(text).get(prefix, []))
    if source == "linux":
        return any(r.get("dst") in (prefix, str(addr)) and r.get("gateway") == hop
                   and r.get("dev") == "ge0-0-1" and r.get("protocol") == "bgp"
                   and not r.get("flags") for r in json.loads(text))
    header, sep, chain = text.partition(" forwarding:")
    rewrite = "020000000002020000000102" + ("0800" if family == 4 else "86dd")
    return bool(sep and header.startswith(f"ipv{family}-VRF:0,")
                and header.partition("\n")[2].startswith(prefix + " fib:0 ")
                and "buckets:1 " in chain and re.search(
                    rf"ipv{family} via {re.escape(hop)} host-link2: [^\n]* {rewrite}[ \t]*$",
                    chain, re.MULTILINE))


def poll_path(source, family, index):
    addr = destination(family, index)
    af = "ip" if family == 4 else "ipv6"
    fib = "ip" if family == 4 else "ip6"
    command = {
        "zebra": ["vtysh", "-d", "zebra", "-c", f"show {af} route {addr} json"],
        "linux": ["ip", "-j", f"-{family}", "route", "get", "fibmatch", str(addr)],
        "vpp": ["vppctl", "-s", "/run/vpp/cli", f"show {fib} fib {addr}/{addr.max_prefixlen}"],
    }[source]
    rows = []
    deadline = time.monotonic() + 35
    while time.monotonic() < deadline:
        begin = time.monotonic()
        p = sp.run(command, capture_output=True, text=True, timeout=5, env={**os.environ, "LC_ALL": "C"})
        end = time.monotonic()
        if p.returncode and not (source == "linux" and "Network is unreachable" in p.stderr):
            raise RuntimeError(f"{command}: {p.stderr} {p.stdout[:200]}")
        text = "[]" if p.returncode else p.stdout
        rows.append([begin, end, text])
        if path_match(source, text, family, index):
            break
        time.sleep(0.1)
    return rows


def cpu_ticks(procs):
    """Sum utime and stime (fields 14 and 15 after skipping pid and comm)."""
    result = {}
    for name in RSS_PROCESSES:
        fields = Path(f"/proc/{procs[name].pid}/stat").read_text().rsplit(")", 1)[1].split()
        result[name] = int(fields[11]) + int(fields[12])
    return result


PATH_SOURCES = ("zebra", "linux", "vpp")


def core_ticks():
    # guest and guest_nice are already included in user and nice.
    with open("/proc/stat") as stream:
        return {fields[0]: list(map(int, fields[1:9])) for line in stream
                if (fields := line.split()) and re.fullmatch(r"cpu\d+", fields[0])}


def scheduler_sample(vpp):
    # The leader is VPP's main thread; schedstat values are nanoseconds.
    return {"cores": core_ticks(), "affinity": sorted(os.sched_getaffinity(vpp.pid)),
            "schedstat": list(map(int, Path(f"/proc/{vpp.pid}/schedstat").read_text().split()))}


def core_load(before, after):
    cores = {f"cpu{i}" for i in range(4)}
    if set(before) != cores or set(after) != cores:
        raise ValueError("expected CPU 0-3 counters")
    result = {}
    for key in sorted(cores):
        a, b = before[key], after[key]
        if len(a) != 8 or len(b) != 8 or any(type(x) is not int or x < 0 for x in a + b):
            raise ValueError("invalid CPU counters")
        delta = [y - x for x, y in zip(a, b)]
        delta[4] = max(0, delta[4])  # Linux iowait can decrease.
        total = sum(delta)
        if min(delta) < 0 or not total:
            raise ValueError("invalid CPU tick delta")
        busy = total - delta[3] - delta[4] - delta[7]
        result[key] = {"busy_pct": round(100 * busy / total, 2),
                       "steal_pct": round(100 * delta[7] / total, 2)}
    return result


def scheduler_report(trace, baseline, affinity):
    if len(trace.get("scheduler", [])) != 2 or len(baseline) != 2:
        raise ValueError("missing CPU observation endpoints")
    a, b = trace["scheduler"]
    if a["affinity"] != affinity or b["affinity"] != affinity:
        raise ValueError("VPP CPU changed during observation")
    for sample in (a, b):
        values = sample["schedstat"]
        if len(values) != 3 or any(type(x) is not int or x < 0 for x in values):
            raise ValueError("invalid schedstat")
    run, wait, slices = [y - x for x, y in zip(a["schedstat"], b["schedstat"])]
    # The most recent scheduling interval can straddle either snapshot.
    if run <= 0 or wait < 0 or slices < 0 or run + wait > (trace["end"] - trace["start"] + 0.1) * 1e9:
        raise ValueError("invalid VPP scheduling delta")
    return {"vpp_cpu": affinity[0], "before_vpp": core_load(*baseline),
            "during": core_load(a["cores"], b["cores"]),
            "run_ms": round(run / 1e6, 3), "wait_ms": round(wait / 1e6, 3),
            "timeslices": slices}


@contextmanager
def observe_paths(index, start, procs, evidence, record_scheduler=False, *, confirm_vpp=False):
    if index is None:
        yield
        return
    trace = {"start": start, "index": index, "hz": os.sysconf("SC_CLK_TCK"), "before": cpu_ticks(procs)}
    if record_scheduler:
        trace["scheduler"] = [scheduler_sample(procs["vpp"])]
    with ThreadPoolExecutor(max_workers=6) as pool:
        tasks = {f"v{family}_{source}": pool.submit(poll_path, source, family, index)
                 for family in (4, 6) for source in PATH_SOURCES}
        if confirm_vpp:
            # During an FRR restart the old VPP route may still answer
            # before the replacement has even reached the kernel.
            def confirm(family):
                tasks[f"v{family}_linux"].result()
                return poll_path("vpp", family, index)

            confirmations = {f"v{af}_vpp_confirm": pool.submit(confirm, af) for af in (4, 6)}
        yield
        trace["queries"] = {key: future.result() for key, future in tasks.items()}
        if confirm_vpp:
            trace["queries"].update({key: future.result() for key, future in confirmations.items()})
    if record_scheduler:
        trace["scheduler"].append(scheduler_sample(procs["vpp"]))
    trace.update(after=cpu_ticks(procs), end=time.monotonic())
    with gzip.open(evidence / "paths.json.gz", "wt") as f:
        json.dump(trace, f)
    for family in (4, 6):
        for source in PATH_SOURCES:
            rows = trace["queries"][f"v{family}_{source}"]
            if not rows or not path_match(source, rows[-1][2], family, index):
                raise ValueError(f"IPv{family} {source} did not converge")


def path_report(trace, stage, samples, index):
    start, end = trace["start"], trace["end"]
    if not (trace["index"] == index and stage["path_start"] == start and
            0 < end - start <= stage["verified_ms"] / 1000 and trace["hz"] > 0):
        raise ValueError("invalid path observation window")
    window = [s for s in samples if start <= s[0] <= end]
    if len(window) < 2:
        raise ValueError("insufficient Netlink samples during path observations")
    cpu = {}
    for name in RSS_PROCESSES:
        ticks = trace["after"][name] - trace["before"][name]
        if type(ticks) is not int or ticks < 0 or trace["before"][name] < 0:
            raise ValueError("invalid CPU counter")
        cpu[name] = round(100 * ticks / trace["hz"] / (end - start), 2)
    result = {"cpu_percent": cpu, "peak_netlink_bytes": max(s[1] for s in window),
              "max_sample_gap_ms": round(max(b[0] - a[0] for a, b in pairwise(window)) * 1000, 3),
              "window_ms": round((end - start) * 1000, 3)}
    for family in (4, 6):
        for source in PATH_SOURCES:
            key = f"v{family}_{source}"
            rows = trace["queries"][key]
            if not rows:
                raise ValueError(f"missing {key} observation")
            previous = start
            for i, (begin, finish, text) in enumerate(rows):
                if not previous <= begin <= finish <= end or (
                        path_match(source, text, family, index) != (i == len(rows) - 1)):
                    raise ValueError(f"invalid {key} observation")
                previous = finish
            result[key] = {"match_ms": round((previous - start) * 1000, 3),
                           "last_miss_start_ms": round((rows[-2][0] - start) * 1000, 3) if len(rows) > 1 else None,
                           "queries": len(rows)}
    return result


def stage(count, peers, procs, evidence, *, record_affinity=False, reconnected=False, restart=None, paged=False,
          baseline=None, path_index=None, record_scheduler=False, commit_probe=None, confirm_vpp=False):
    initial = rss(procs)
    started = time.time()
    start = time.monotonic()
    if restart:
        for peer in peers:
            peer.terminate()
        for peer in peers:
            peer.wait(timeout=5)
            peer.stdin.close()
            peer.stdout.close()
        # A new OPEN while FRR is clearing the old peer can be reset.
        while True:
            summary = json.loads(run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"))
            if ready_to_reconnect(summary):
                (evidence / "disconnected.json").write_text(json.dumps(summary))
                break
            if time.monotonic() - start > 30:
                raise TimeoutError(f"peers did not return to Active/Connect: {summary}")
            time.sleep(0.2)
        peers[:] = [restart(family) for family in (4, 6)]
    with observe_paths(path_index, start, procs, evidence, record_scheduler, confirm_vpp=confirm_vpp):
        for peer in peers:
            print(count, file=peer.stdin, flush=True)
        if commit_probe:
            import bgp_commit
            arca, client, state = commit_probe
            bgp_commit.during_updates(arca, count, state)
        for peer in peers:
            assert peer.stdout.readline().strip() == str(count)
        # Avoid competing with installation until the cheap checks finish.
        received_ms = None
        while peers and time.monotonic() - start < 40:
            if received_both(run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"), count):
                received_ms = round((time.monotonic() - start) * 1000, 3)
                break
            time.sleep(0.2)
    if commit_probe:
        if received_ms is None:
            raise TimeoutError("BGP receipt during confirmed commit")
        bgp_commit.finish(arca, client, [str(destination(f, count - 1)) for f in (4, 6)], evidence, state)
    before_dump = rss(procs)
    for family in (4, 6):
        while True:
            data = None
            try:
                data = tables(family, count, spool=evidence, paged=paged, baseline=baseline)
                with measure("verify", family, count):
                    verify(data, family, count, reconnected=reconnected)
                break
            except (ValueError, KeyError) as exc:
                if time.monotonic() - start > 45:
                    # Retain the specific unresolved paths, not just the
                    # first few console lines of a large FIB.
                    if not data or "vpp" not in data:
                        # Preserve the failed observation and separately capture
                        # downstream state for diagnosis; never pass on this retry.
                        if data:
                            save_tables(evidence / f"pending-{count}-v{family}.json.gz", data)
                        data = tables(family, count, complete=True, spool=evidence, paged=paged)
                    save_tables(evidence / f"failed-{count}-v{family}.json.gz", data)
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
                del data
                time.sleep(0.5)
        # Release IPv4 before collecting IPv6. The two table snapshots
        # together can otherwise retain over 200 MB during the next dump.
        with measure("compress", family, count):
            save_tables(evidence / f"{count}-v{family}.json.gz", data)
        del data
    zebra_status = Path(f"/proc/{procs['zebra'].pid}/status").read_text()
    result = {
        "started": started,
        "ended": time.time(),
        "per_family": count,
        "verified_ms": round((time.monotonic() - start) * 1000, 3),
        "received_ms": received_ms,
        "before_rss_kib": initial,
        "before_dump_rss_kib": before_dump,
        "rss_kib": rss(procs),
        "zebra_hwm_kib": int(re.search(r"VmHWM:\s+(\d+)", zebra_status)[1]),
    }
    if path_index is not None:
        result["path_start"] = start
    if baseline and count >= 50000:
        result["bounded_fib"] = True
    if record_affinity:
        result["cpu_affinity"] = {
            "reader": sorted(os.sched_getaffinity(0)),
            "zebra": sorted(os.sched_getaffinity(procs["zebra"].pid)),
            "vpp": sorted(os.sched_getaffinity(procs["vpp"].pid)),
        }
    print(json.dumps(result))
    return result


def stage_plan(levels, cycles):
    if (
        not levels
        or any(type(n) is not int or not 2 <= n <= MAX_PREFIXES for n in levels)
        or levels != sorted(set(levels))
        or type(cycles) is not int
        or not 0 <= cycles <= 20
        or (cycles and len(levels) < 2)
    ):
        raise ValueError("expected increasing levels and 0-20 cycles over the last two levels")
    return levels + levels[-2:] * cycles + [0]


def vpp_snapshot(evidence, label):
    """Save raw heap and log output outside the timed table checks."""
    for command in ("memory", "logging"):
        (evidence / f"{label}-{command}.txt").write_text(cli(f"show {command}") + "\n")


def netlink_loss_counts(trace):
    # Each socket has a cumulative counter. Samples may miss its last
    # updates before replacement, so the sum of maxima is a lower bound.
    before, after = trace["before"], trace["after"]
    current = before["inode"]
    peaks = {current: before["drops"]}
    changes = 0
    for _, _, drops, inode in trace["samples"]:
        changes += inode != current
        current = inode
        peaks[inode] = max(peaks.get(inode, 0), drops)
    changes += after["inode"] != current
    peaks[after["inode"]] = max(peaks.get(after["inode"], 0), after["drops"])
    return max(peaks.values()), changes, sum(peaks.values()) - before["drops"]


def netlink_loss_summary(trace):
    peak, changes, minimum = netlink_loss_counts(trace)
    return (
        f"peak sampled drops={peak}, "
        f"observed socket changes={changes}, "
        f"minimum new drops={minimum}"
    )


def bgp_samples(text):
    samples = {}
    for line in text.splitlines():
        if line.startswith("arca_router_frr_bgp_"):
            key, value = line.split()
            if key in samples or not value.isdecimal():
                raise ValueError(f"invalid BGP metric {key}")
            samples[key] = int(value)
    return samples


def check_bgp_metrics(text, count, started, observed):
    samples = bgp_samples(text)
    for family in ("ipv4", "ipv6"):
        for name, expected in (("configured_peers", 1), ("available", 1),
                               ("established_peers", 1), ("received_prefixes", count),
                               ("last_success_timestamp_seconds", None)):
            key = f'arca_router_frr_bgp_{name}{{family="{family}"}}'
            value = samples.get(key)
            if expected is None:
                if value is None or not max(int(started), observed - 8) <= value <= observed:
                    raise ValueError(f"missing or stale {key}: {value}")
            elif value != expected:
                raise ValueError(f"{key}: got {value}, expected {expected}")


MANAGEMENT = ("cli", "netconf", "metrics")


def management_read(root, name):
    if name == "cli":
        text = sp.check_output([root / "usr/bin/arca", "show", "configuration"], text=True, timeout=5)
        if not re.search(r"\bhost-name readiness(?:;|\s|$)", text):
            raise ValueError("unexpected CLI hostname")
        return "readiness"
    if name == "netconf":
        command, data = lab["netconf_request"](
            "<get-config><source><running/></source></get-config>", "<close-session/>")
        reply = sp.run(command, input=data, text=True, capture_output=True, check=True, timeout=5)
        lab["check_netconf"](reply.stdout, None)
        return "readiness"
    with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as reply:
        samples = bgp_samples(reply.read().decode())
    return [samples[f'arca_router_frr_bgp_received_prefixes{{family="ipv{af}"}}'] for af in (4, 6)]


def management_worker(root, evidence, ready, stop):
    rows = {name: [] for name in MANAGEMENT}

    def probe(name):
        while not stop.is_set():
            started = time.time()
            before = time.monotonic()
            value = management_read(root, name)
            elapsed = time.monotonic() - before
            rows[name].append([started, elapsed, value])
            stop.wait(0.25)

    with ThreadPoolExecutor(max_workers=len(MANAGEMENT)) as pool:
        tasks = [pool.submit(probe, name) for name in MANAGEMENT]
        ready.set()
        for task in tasks:
            task.result()
    (evidence / "management.json").write_text(json.dumps(rows))


@contextmanager
def management_probes(root, evidence, enabled):
    if not enabled:
        yield
        return
    # Large JSON dumps and Python table verification can hold the GIL.
    # Keep the latency clock and all three clients in a separate process.
    ctx = multiprocessing.get_context("spawn")
    ready, stop = ctx.Event(), ctx.Event()
    worker = ctx.Process(target=management_worker, args=(root, evidence, ready, stop))
    worker.start()
    try:
        if not ready.wait(10):
            raise RuntimeError("management probes failed to start")
        yield
    finally:
        stop.set()
        worker.join(10)
        if worker.is_alive():
            worker.kill()
            worker.join()
    if worker.exitcode:
        raise RuntimeError("management probes failed")


def management_report(rows, stages):
    if set(rows) != set(MANAGEMENT):
        raise ValueError("unexpected management probe set")
    limit = stages[0]["per_family"]
    intervals = []
    for stage in stages:
        start = stage["started"]
        if not stage["received_ms"]:
            raise ValueError("missing bgpd count observation")
        split = start + stage["received_ms"] / 1000
        intervals.append((start, split, "add" if stage["per_family"] else "withdraw"))
        intervals.append((split, stage["ended"], "audit"))
        if not stage["per_family"]:
            intervals.append((stage["metrics_observed"], stage["idle_at"], "idle"))
    result = {}
    for name in MANAGEMENT:
        groups = {key: [] for key in ("add", "withdraw", "audit", "idle", "other")}
        previous = None
        for start, elapsed, value in rows[name]:
            if (not 0 < elapsed <= 5 or not stages[0]["started"] - 2 <= start <= stages[-1]["idle_at"] + 2
                    or (previous is not None and not 0.2 <= start - previous <= 2)):
                raise ValueError(f"invalid {name} probe timing")
            previous = start + elapsed
            if name == "metrics":
                if not isinstance(value, list) or len(value) != 2 or any(
                        type(n) is not int or not 0 <= n <= limit for n in value):
                    raise ValueError("invalid management BGP counts")
            elif value != "readiness":
                raise ValueError(f"invalid {name} result")
            phase = next((key for lo, hi, key in intervals if lo <= start < hi), "other")
            groups[phase].append(elapsed * 1000)
        if (previous is None or rows[name][0][0] > stages[0]["started"] + 1
                or previous < stages[-1]["idle_at"] - 2 or any(
                    not any(lo <= row[0] < hi for row in rows[name])
                    for lo, hi, key in intervals if key != "audit")):
            raise ValueError(f"incomplete {name} probes")
        result[name] = {
            key: {"count": len(values), **{p: round(ms, 3) for p, ms in lab["latency_summary"](values).items()}}
            for key, values in groups.items() if values
        }
    return result


def capture_bgp_metrics(directory, result):
    deadline = time.monotonic() + 15
    count = result["per_family"]
    while True:
        with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as reply:
            text = reply.read().decode()
        observed = time.time()
        try:
            check_bgp_metrics(text, count, result["started"], observed)
        except ValueError:
            if time.monotonic() < deadline:
                time.sleep(0.5)
                continue
            (directory / f"{count}-failed.metrics").write_text(text)
            raise
        (directory / f"{count}.metrics").write_text(text)
        result["metrics_observed"] = observed
        return


def full_plan(levels, cycles):
    if len(levels) != 1 or type(cycles) is not int or not 2 <= cycles <= 20:
        raise ValueError("full withdrawals require one level and 2-20 cycles")
    return stage_plan(levels, 0) * cycles


def runtime_sample(text, metric):
    matches = re.findall(rf"^arca_routerd_go_{metric} ([0-9]+)$", text, re.MULTILINE)
    if len(matches) != 1:
        raise ValueError(f"missing or duplicate {metric}")
    return int(matches[0])


def memory_windows(idle, scrapes, collections):
    """Group by complete burst/withdrawal pairs, not by wall time."""
    cycles = len(idle)
    if cycles < 8 or len(scrapes) != 2 * cycles:
        raise ValueError("memory windows require at least eight cycles with metrics")
    goroutines = [runtime_sample(text, "goroutines") for text in scrapes[1::2]]
    if min(goroutines) < 1:
        raise ValueError("invalid goroutine count")
    windows = []
    for q in range(4):
        lo, hi = q * cycles // 4, (q + 1) * cycles // 4
        # The first scrape can describe startup, before any routes arrived.
        # Count only advances seen after that baseline, never interpolating
        # skipped GC cycles or carrying the last heap into the next window.
        heap = [c["heap_live_bytes"] for c in collections if max(1, 2 * lo) <= c["step"] < 2 * hi]
        windows.append({
            "first_cycle": lo + 1, "last_cycle": hi,
            "idle_rss_kib_median": statistics.median(idle[lo:hi]),
            "idle_rss_kib_max": max(idle[lo:hi]),
            "withdrawal_goroutines_median": statistics.median(goroutines[lo:hi]),
            "fresh_heap_samples": len(heap),
            "heap_live_bytes_median": statistics.median(heap) if heap else None,
        })
    return windows


def memory_summary(stages, scrapes, *, windows=False):
    """Compare equivalent empty-table checkpoints, keeping warm-up separate."""
    result = {}
    for name in RSS_PROCESSES:
        idle = []
        for stage in stages:
            keys = ["before_rss_kib", "before_dump_rss_kib", "rss_kib"]
            if not stage["per_family"]:
                keys.append("idle_rss_kib")
            for key in keys:
                value = stage.get(key, {}).get(name)
                if type(value) is not int or value <= 0:
                    raise ValueError(f"invalid {key}: {name}")
            if not stage["per_family"]:
                idle.append(stage["idle_rss_kib"][name])
        result[name] = {
            "initial_kib": stages[0]["before_rss_kib"][name],
            "idle_kib": idle,
            "first_to_last_idle_delta_kib": idle[-1] - idle[0],
        }
    if scrapes:
        if len(scrapes) != len(stages):
            raise ValueError("incomplete Go metrics")
        previous = None
        collections = []
        for index, text in enumerate(scrapes):
            gc = runtime_sample(text, "gc_cycles_total")
            heap = runtime_sample(text, "heap_live_bytes")
            if previous is not None and (gc < previous[0] or (gc == previous[0] and heap != previous[1])):
                raise ValueError("inconsistent Go collection samples")
            # A repeated scrape of the same collection adds no new heap data.
            if gc and (previous is None or gc > previous[0]):
                collections.append({"step": index, "gc_cycles": gc, "heap_live_bytes": heap})
            previous = gc, heap
        result["observed_collections"] = collections
    if windows:
        result["routerd_windows"] = memory_windows(result["routerd"]["idle_kib"], scrapes,
                                                    result.get("observed_collections", []))
    return result


def advertised_ends(old, count):
    """First and last new NLRI in updates() order (even indices before odd)."""
    if count <= old:
        return []
    if count == old + 1:
        return [old]
    return [old + old % 2, count - 1 - count % 2]


@contextmanager
def forwarding_probes(client, directory, indices):
    with ExitStack() as stack:
        probes = []
        for family in (4, 6):
            for n in indices:
                log = stack.enter_context((directory / f"onset-v{family}-{n}.ping").open("w"))
                ping = stack.enter_context(sp.Popen(
                    [*client, "ping", "-D", "-O", "-n", "-i", "0.05", str(destination(family, n))],
                    stdout=log, env={**os.environ, "LC_ALL": "C"},
                ))
                stack.callback(ping.send_signal, signal.SIGINT)
                probes.append(ping)
        if probes:
            time.sleep(0.25)
        yield
        if probes:
            time.sleep(0.25)
            if any(p.poll() is not None for p in probes):
                raise RuntimeError("forwarding probe exited early")


def forwarding_onset(text, target, stage):
    start = stage["started"]
    pattern = rf"\[(\d+\.\d+)\] \d+ bytes from {re.escape(target)}: icmp_seq=(\d+) ttl=63 "
    replies = [(float(t), int(n)) for t, n in re.findall("^" + pattern, text, re.MULTILINE)]
    misses = re.findall(r"^\[(\d+\.\d+)\] (?:no answer yet for |From .* )icmp_seq=\d+", text, re.MULTILINE)
    summary = re.search(r"^(\d+) packets transmitted, (\d+) received,", text, re.MULTILINE)
    if (not any(start - 1 < float(t) < start for t in misses)
            or not summary or int(summary[2]) != len(replies) or not replies
            or not start <= replies[0][0] <= replies[-1][0] <= stage["ended"] + 1
            or not 0 < replies[0][1] <= replies[-1][1] <= int(summary[1])
            or any(t > u or i >= j for (t, i), (u, j) in pairwise(replies))):
        raise ValueError(f"invalid forwarding trace: {target}")
    for i in range(2, len(replies)):
        if replies[i][1] == replies[i - 2][1] + 2:
            return {"target": target, "first_ms": round((replies[0][0] - start) * 1000, 3),
                    "third_consecutive_ms": round((replies[i][0] - start) * 1000, 3)}
    raise ValueError(f"no three consecutive replies: {target}")


def report(evidence, root, *, require_sessions=False, flap_cycles=0, require_metrics=False, reconnect=False,
           full_cycles=0, require_forwarding=False, require_paths=False, path_profile=None,
           summarize_memory=False, require_management=False, require_commits=False):
    if (evidence / "failure.json").exists() or (
        evidence / "partial-stages.json"
    ).exists():
        raise ValueError("incomplete BGP run; inspect the partial evidence")
    from ha_quorum import ping_trace

    env = json.loads((evidence / "environment.json").read_text())
    commits = "--probe-commits" in env.get("arguments", [])
    if commits != (evidence / "commits.json").exists() or (require_commits and not commits):
        raise ValueError("missing or inconsistent commit capture")
    if commits:
        require_sessions = require_metrics = True
    management = "--probe-management" in env.get("arguments", [])
    if (management != (evidence / "management.json").exists() or (require_management and not management)
            or (management and not full_cycles)):
        raise ValueError("missing or inconsistent management capture")
    paths = "--probe-paths" in env.get("arguments", [])
    if paths != (evidence / "paths.json.gz").exists():
        raise ValueError("missing or unexpected path observations")
    if require_paths and not paths:
        raise ValueError("missing path capture")
    forwarding = paths or "--probe-forwarding" in env.get("arguments", [])
    if require_forwarding and not forwarding:
        raise ValueError("missing forwarding capture")
    onset = []
    if reconnect != ("--reconnect" in env.get("arguments", [])) or (reconnect and (require_sessions or flap_cycles)):
        raise ValueError("replay reconnect trials separately with --reconnect")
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
    require_metrics = require_metrics or management or summarize_memory or "--check-bgp-metrics" in env.get("arguments", [])
    split_cpu = "--split-cpu" in env.get("arguments", [])
    expected_affinity = {"vpp": [1], "zebra": [0], "reader": [0]} if split_cpu else None
    profile = check_profile(evidence, env.get("arguments", []), stages, path_profile)
    if profile and split_cpu:
        raise ValueError("incompatible CPU profiles")
    if not profile and any(stage.get("cpu_affinity") != expected_affinity for stage in stages):
        raise ValueError("BGP CPU affinity differs from the recorded profile")
    counts = [stage["per_family"] for stage in stages]
    plan_path = evidence / "flap-plan.json"
    if full_cycles:
        plan = json.loads((evidence / "full-plan.json").read_text())
        if plan["cycles"] != full_cycles or flap_cycles or reconnect:
            raise ValueError("wrong full withdrawal plan")
        expected_counts = full_plan(plan["levels"], full_cycles)
        require_sessions = True
    elif (evidence / "full-plan.json").exists():
        raise ValueError("specify the recorded --full-cycles for replay")
    elif reconnect:
        expected_counts = stage_plan(counts[:1], 0) * 2
        if not ready_to_reconnect(json.loads((evidence / "step-1/disconnected.json").read_text())):
            raise ValueError("missing BGP disconnect")
    elif plan_path.exists():
        plan = json.loads(plan_path.read_text())
        if not flap_cycles or plan["cycles"] != flap_cycles:
            raise ValueError("specify the recorded --flap-cycles for replay")
        expected_counts = stage_plan(plan["levels"], plan["cycles"])
    elif flap_cycles:
        raise ValueError("missing BGP flap plan")
    else:
        expected_counts = stage_plan(counts[:-1], 0)
    if counts != expected_counts or any(type(count) is not int for count in counts):
        raise ValueError("invalid levels or missing withdrawal")
    if commits:
        import bgp_commit
        if len(stages) != 2:
            raise ValueError("commit probes require one burst")
        commit_summary = bgp_commit.replay(evidence, stages[0], [str(destination(f, counts[0] - 1)) for f in (4, 6)])
    last = 0
    sessions = []
    scrapes = []
    for index, stage in enumerate(stages):
        directory = evidence / f"step-{index}" if flap_cycles or reconnect or full_cycles else evidence
        count = stage["per_family"]
        elapsed = 1000 * (stage["ended"] - stage["started"])
        if not (
            last < stage["started"] < stage["ended"]
            and stage["verified_ms"] > 0
            and abs(elapsed - stage["verified_ms"]) < 20
        ):
            raise ValueError("invalid timing")
        last = stage["ended"]
        if require_metrics:
            observed = stage["metrics_observed"]
            if not last <= observed <= last + 21:
                raise ValueError("invalid BGP metrics timestamp")
            text = (directory / f"{count}.metrics").read_text()
            check_bgp_metrics(text, count, stage["started"], observed)
            if full_cycles:
                scrapes.append(text)
            last = observed
        if full_cycles and not count:
            if not last + 10 <= stage["idle_at"] <= last + 15:
                raise ValueError("invalid withdrawal observation time")
            last = stage["idle_at"]
        if stage.get("received_ms") is not None and not 0 < stage["received_ms"] <= stage["verified_ms"]:
            raise ValueError("invalid BGP receipt timing")
        if forwarding:
            indices = advertised_ends(counts[index - 1] if index else 0, count)
            if indices:
                onset.append({"stage": index, "per_family": count, "probes": [
                    forwarding_onset((directory / f"onset-v{family}-{n}.ping").read_text(),
                                     str(destination(family, n)), stage)
                    for family in (4, 6) for n in indices
                ]})
        for name in RSS_PROCESSES:
            if not stage["rss_kib"][name] > 0 or (
                "before_rss_kib" in stage and not stage["before_rss_kib"][name] > 0
            ):
                raise ValueError(f"invalid RSS: {name}")
        for family in (4, 6):
            with gzip.open(directory / f"{count}-v{family}.json.gz", "rt") as f:
                data = json.load(f)
                if stage.get("bounded_fib") and "fib_baseline" not in data:
                    raise ValueError("missing bounded FIB evidence")
                sessions.append("session" in data)
                verify(data, family, count, uninterrupted=require_sessions or bool(flap_cycles) or
                       (reconnect and index == 0), reconnected=reconnect and index > 0)
            if count:
                for n in sorted({0, 1, count - 1}):
                    path = directory / f"{count}-v{family}-{n}.probe"
                    check_probe(path.read_text(), str(destination(family, n)))
    if (require_sessions or any(sessions)) and not all(sessions):
        raise ValueError("missing BGP session evidence")
    traffic = {}
    errors = []
    for family in (4, 6):
        try:
            trace = ping_trace(evidence / f"v{family}.ping", edge(family, 2))
            if not trace["first"] < stages[0]["started"] < last < trace["last"]:
                raise ValueError("traffic does not span all stages")
            traffic[f"v{family}"] = trace
        except ValueError as exc:
            # A long reply gap can coincide with a Netlink resync.
            errors.append(f"IPv{family}: {exc}")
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
        errors.append(
            f"Netlink loss or socket change: {netlink_loss_summary(trace)}, "
            f"inode={before['inode']}->{after['inode']}, "
            f"bytes={before['effective_bytes']}->{after['effective_bytes']}"
        )
    samples = trace["samples"]
    gaps = [b[0] - a[0] for a, b in pairwise(samples)]
    duration = last - stages[0]["started"]
    if not gaps or min(gaps) <= 0 or samples[-1][0] - samples[0][0] < duration - 0.1:
        errors.append("incomplete or reordered Netlink observations")
    if errors:
        raise ValueError("; ".join(errors))
    if paths:
        if len(stages) != 2:
            raise ValueError("path probes require a single burst")
        with gzip.open(evidence / "paths.json.gz", "rt") as f:
            path_trace = json.load(f)
        path_summary = path_report(path_trace, stages[0], samples, advertised_ends(0, counts[0])[-1])
        if profile in CORE_PROFILES:
            baseline = json.loads((evidence / "core-baseline.json").read_text())
            path_summary["scheduler"] = scheduler_report(path_trace, baseline, stages[0]["cpu_affinity"]["vpp"])
        elif "scheduler" in path_trace or (evidence / "core-baseline.json").exists():
            raise ValueError("unexpected scheduler evidence")
    return {
        "os": env["os"],
        **({"commits": commit_summary} if commits else {}),
        **({"management_ms": management_report(json.loads((evidence / "management.json").read_text()), stages)}
           if management else {}),
        **({"path_observations": path_summary} if paths else {}),
        **({"path_profile": profile} if profile else {}),
        "max_per_family": counts[-2],
        "stages": stages,
        **({"forwarding_onset": onset} if forwarding else {}),
        **({"memory": memory_summary(stages, scrapes, windows=summarize_memory)} if full_cycles else {}),
        "traffic": traffic,
        "netlink": before,
        "peak_sampled_netlink_bytes": max(s[1] for s in samples),
        "max_netlink_sample_gap_ms": round(max(gaps) * 1000, 3),
        "verified_sessions": all(sessions),
        "verified_reconnect": reconnect,
        **({"verified_bgp_metrics": True} if require_metrics else {}),
        "buffer_mode": mode,
        **({"split_cpu": True} if split_cpu else {}),
    }


def collection_timings(lines, stages):
    """Match the serial collector's timed operations to replayed stages."""
    records = (json.loads(line) for line in lines if line.startswith('{"dump":'))
    result = []
    for stage in stages:
        count = stage["per_family"]
        fib = "vpp-bounded" if stage.get("bounded_fib") else "vpp"
        totals = {}
        previous = stage["started"]
        attempts = 0
        for family in (4, 6):
            # A short zebra summary can reject the attempt before Linux/VPP
            # are queried. Only a successful verification reaches compression.
            expected = ("zebra",)
            full_read = False
            while expected:
                row = next(records, None)
                if (not row or row.get("family") != family or row.get("target") != count
                        or row.get("dump") not in expected
                        or not isinstance(row.get("started"), (int, float))
                        or not isinstance(row.get("ended"), (int, float))
                        or not previous <= row["started"] <= row["ended"] <= stage["ended"]):
                    raise ValueError(f"invalid collector timing for IPv{family} at {count}: expected {expected}")
                name = row["dump"]
                previous = row["ended"]
                totals[name] = totals.get(name, 0.0) + (previous - row["started"]) * 1000
                if name == "zebra":
                    attempts += 1
                    expected = ("linux", "verify")
                elif name == "linux":
                    expected = (fib,)
                elif name == fib:
                    expected = ("verify",)
                elif name == "verify":
                    expected = ("zebra", "compress") if full_read else ("zebra",)
                else:
                    expected = ()
                full_read = name == fib
        result.append({
            "per_family": count,
            "retries": attempts - 2,
            "operation_ms": {key: round(value, 3) for key, value in totals.items()},
        })
    if next(records, None) is not None:
        raise ValueError("unexpected trailing collector timings")
    return result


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
    parser.add_argument(
        "--flap-cycles", type=int, default=0,
        help="withdraw and restore the last increment N times; repeat this option on replay",
    )
    parser.add_argument("--replay", action="store_true")
    parser.add_argument("--probe-forwarding", action="store_true",
                        help="measure or require first and third consecutive learned-route replies")
    parser.add_argument("--probe-management", action="store_true",
                        help="probe CLI, fresh NETCONF sessions and metrics during --full-cycles")
    parser.add_argument("--probe-commits", action="store_true",
                        help="test confirmed timeout, commit, rollback and history GC during one burst")
    parser.add_argument("--probe-paths", action="store_true",
                        help="observe zebra, Linux and VPP for the final prefix of one burst; includes forwarding")
    parser.add_argument("--path-profile", choices=PATH_PROFILES,
                        help="capture or verify a four-CPU VPP comparison with --probe-paths")
    parser.add_argument("--timing-log", type=Path,
                        help="on replay, summarize collector operations from the original lab log")
    parser.add_argument("--full-cycles", type=int, default=0,
                        help="repeat a single burst and complete withdrawal with 10 s idle RSS samples")
    parser.add_argument("--memory-windows", action="store_true",
                        help="on replay, compare routerd RSS, goroutines and live heap across four cycle groups")
    parser.add_argument("--reconnect", action="store_true",
                        help="drop both speakers at a single level, verify removal, restore and withdraw")
    parser.add_argument("--check-bgp-metrics", action="store_true", help="compare Prometheus with every BGP stage")
    parser.add_argument("--vpp-diagnostics", action="store_true",
                        help="save VPP heap and log snapshots before updates and after each stage")
    parser.add_argument(
        "--split-cpu", action="store_true",
        help="compare VPP on CPU 1 with FRR and the table reader on CPU 0",
    )
    parser.add_argument(
        "--require-sessions",
        action="store_true",
        help="require original bgpd sessions with one establishment and no drops",
    )
    parser.add_argument(
        "--netlink-buffer",
        choices=BUFFER_MODES,
        default="default",
        help="default observes startup; sizes force only the disposable socket",
    )
    args = parser.parse_args()
    if args.probe_commits:
        if (args.full_cycles or args.flap_cycles or args.reconnect or args.probe_paths or args.probe_forwarding
                or (not args.replay and len(args.levels) != 1)):
            parser.error("--probe-commits requires one burst without other probes")
        args.check_bgp_metrics = True
    if args.probe_management:
        if not args.full_cycles:
            parser.error("--probe-management requires --full-cycles")
        args.check_bgp_metrics = True
    if args.memory_windows and (not args.replay or args.full_cycles < 8):
        parser.error("--memory-windows requires --replay and at least eight --full-cycles")
    if args.path_profile and (args.split_cpu or not args.probe_paths):
        parser.error("--path-profile requires --probe-paths and excludes --split-cpu")
    if args.probe_paths:
        args.probe_forwarding = True
        if not args.replay and (len(args.levels) != 1 or args.full_cycles or args.flap_cycles or args.reconnect):
            parser.error("--probe-paths requires one burst")
    if args.timing_log and not args.replay:
        parser.error("--timing-log requires --replay")
    if args.reconnect and (args.require_sessions or args.flap_cycles or (not args.replay and len(args.levels) != 1)):
        parser.error("--reconnect requires one level and excludes --require-sessions and --flap-cycles")
    try:
        counts = stage_plan(args.levels, args.flap_cycles)
        if args.full_cycles:
            if args.reconnect or args.flap_cycles:
                parser.error("--full-cycles excludes --reconnect and --flap-cycles")
            if not args.replay:
                counts = full_plan(args.levels, args.full_cycles)
    except ValueError as exc:
        parser.error(str(exc))
    root, evidence = args.package.resolve(), args.evidence_dir.resolve()
    if args.replay:
        result = report(evidence, root, require_sessions=args.require_sessions, require_metrics=args.check_bgp_metrics,
                        flap_cycles=args.flap_cycles, reconnect=args.reconnect, full_cycles=args.full_cycles,
                        require_forwarding=args.probe_forwarding, require_paths=args.probe_paths,
                        path_profile=args.path_profile, summarize_memory=args.memory_windows, require_commits=args.probe_commits,
                        require_management=args.probe_management)
        if args.timing_log:
            with args.timing_log.open() as log:
                result["collection_timings"] = collection_timings(log, result["stages"])
        print(json.dumps(result, indent=2))
        return
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    procs = setup(nodes, root, evidence, split_cpu=args.split_cpu, path_profile=args.path_profile)
    if args.full_cycles:
        (evidence / "full-plan.json").write_text(
            json.dumps({"cycles": args.full_cycles, "levels": args.levels}) + "\n"
        )
    if args.flap_cycles:
        (evidence / "flap-plan.json").write_text(
            json.dumps({"cycles": args.flap_cycles, "levels": args.levels}) + "\n"
        )
    ce = ["nsenter", "-t", str(nodes[1].pid), "-n"]
    client = ["nsenter", "-t", str(nodes[0].pid), "-n"]
    peers, pings, results = [], [], []

    def connect(family):
        peer = sp.Popen([*ce, sys.executable, "-u", Path(__file__).resolve(), "--speaker", str(family)],
                        stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        assert peer.stdout.readline().strip() == "ready"
        return peer

    if args.reconnect:
        counts *= 2
    probes = [advertised_ends(old, count) if args.probe_forwarding else []
              for old, count in pairwise([0, *counts])]
    with ExitStack() as stack:
        for family in (4, 6):
            addresses = {0, 1, *(level - 1 for level in args.levels)}
            addresses.update(n for indices in probes for n in indices)
            for n in addresses:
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
            peers.append(connect(family))
        if args.probe_management:
            capture_bgp_metrics(evidence, {"per_family": 0, "started": time.time()})
        commit_probe = None
        if args.probe_commits:
            import bgp_commit
            arca = root / "usr/bin/arca"
            commit_probe = (arca, client, bgp_commit.begin(arca))
        before = lab["netlink_sample"](procs["vpp"], args.netlink_buffer)
        baseline = None
        if max(args.levels) >= 50000:
            baseline = {4: cli("show ip fib summary"), 6: cli("show ip6 fib summary")}
        print(before)
        if args.vpp_diagnostics:
            vpp_snapshot(evidence, "initial")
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
            with (lab["watch_netlink"](procs["vpp"], before, True) as samples,
                  management_probes(root, evidence, args.probe_management)):
                for index, count in enumerate(counts):
                    directory = evidence
                    if args.flap_cycles or args.reconnect or args.full_cycles:
                        directory = evidence / f"step-{index}"
                        directory.mkdir()
                    with forwarding_probes(client, directory, probes[index]):
                        results.append(stage(count, peers, procs, directory,
                                             commit_probe=commit_probe if count else None,
                                             record_affinity=args.split_cpu or bool(args.path_profile),
                                             record_scheduler=args.path_profile in CORE_PROFILES,
                                             path_index=probes[index][-1] if args.probe_paths and count else None,
                                             paged=max(args.levels) >= 50000,
                                             baseline=baseline,
                                             reconnected=args.reconnect and index > 0,
                                             restart=connect if args.reconnect and index == 1 else None))
                    if args.check_bgp_metrics:
                        capture_bgp_metrics(directory, results[-1])
                    if args.vpp_diagnostics:
                        vpp_snapshot(directory, str(count))
                    if args.full_cycles and not count:
                        time.sleep(10)
                        results[-1]["idle_rss_kib"] = rss(procs)
                        results[-1]["idle_at"] = time.time()
                        print("idle RSS (KiB)", results[-1]["idle_rss_kib"])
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
                                (directory / f"{count}-v{family}-{n}.probe").write_text(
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
            if args.vpp_diagnostics and len(results) < len(counts):
                try:
                    vpp_snapshot(evidence, "failure")
                except (OSError, sp.SubprocessError, RuntimeError) as exc:
                    print(f"VPP diagnostics unavailable: {exc}", file=sys.stderr)
        assert all(peer.poll() is None for peer in peers)
        (evidence / "stages.json").write_text(json.dumps(results, indent=2) + "\n")
    result = report(evidence, root, require_sessions=not args.reconnect, flap_cycles=args.flap_cycles,
                    reconnect=args.reconnect, full_cycles=args.full_cycles, require_forwarding=args.probe_forwarding,
                    require_paths=args.probe_paths, path_profile=args.path_profile,
                    require_management=args.probe_management, require_commits=args.probe_commits)
    print(json.dumps(result["traffic"]))
    os.close(lock)


if __name__ == "__main__":
    if sys.argv[1:2] == ["--speaker"]:
        speaker(int(sys.argv[2]), sys.argv[3] if len(sys.argv) == 4 else None)
    else:
        main()
