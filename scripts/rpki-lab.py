"""TestRPKILab, --flowspec, --nat44 or --nat64 in private mount/PID/net namespaces.

For TestRPKILab, ARCA_RPKI_VPP=1 adds routed TAPs. ARCA_RPKI_LONG
selects a real five-minute refresh (timer) or a prolonged outage (expiry).
"""

import contextlib
import grp
import json
import os
import re
import shutil
import socket
import struct
import subprocess as sp
import sys
import tempfile
import time
from pathlib import Path

if not __debug__:
    sys.exit("TestRPKILab requires Python assertions; remove -O and unset PYTHONOPTIMIZE")


def read(sock, size):
    data = sock.recv(size, socket.MSG_WAITALL)
    if len(data) != size:
        raise ConnectionResetError("unexpected session closure")
    return data


def rtr(conn, serial, changes):
    version, kind, _, size = struct.unpack("!BBHI", read(conn, 8))
    if serial == 1 and kind == 1:
        # Cache restart: the old session is gone, request a full sync.
        read(conn, 4)
        conn.sendall(struct.pack("!BBHI", version, 8, 0, 8))
        version, kind, _, size = struct.unpack("!BBHI", read(conn, 8))
    assert kind == (2 if serial == 1 else 1)
    if kind == 1:
        assert size == 12 and read(conn, 4) == struct.pack("!I", serial - 1)
    data = struct.pack("!BBHI", version, 3, 1, 8)
    for announce, origin in changes:
        data += struct.pack("!BBHIBBBB4sI", version, 4, 0, 20, announce, 24, 24, 0,
                            socket.inet_aton("203.0.113.0"), origin)
        data += struct.pack("!BBHIBBBB16sI", version, 6, 0, 32, announce, 48, 48, 0,
                            socket.inet_pton(socket.AF_INET6, "2001:db8:2::"), origin)
    intervals = (300, 2, 600) if long_test == "expiry" else (3600, 2, 7200)
    timers = struct.pack("!III", *intervals) if version else b""
    conn.sendall(data + struct.pack("!BBHII", version, 7, 1, 12 + len(timers), serial) + timers)
    return version


def bgp(peer):
    def send(kind, payload=b""):
        peer.sendall(b"\xff" * 16 + struct.pack("!HB", 19 + len(payload), kind) + payload)

    def receive(kind):
        header = read(peer, 19)
        payload = read(peer, int.from_bytes(header[16:18], "big") - 19)
        assert header[-1] == kind, (header, payload)

    ipv6 = peer.family == socket.AF_INET6
    peer.bind(("2001:db8:1::2" if ipv6 else "192.0.2.2", 0))
    peer.connect(("2001:db8:1::1" if ipv6 else "192.0.2.1", 179))
    caps = bytes.fromhex("0206010400020001") if ipv6 else b""
    if flow:
        caps = bytes.fromhex("0206010400010085")
    send(1, struct.pack("!BHH4sB", 4, 65002, 180, socket.inet_aton("192.0.2.2"), len(caps)) + caps)
    receive(1)
    send(4)
    receive(4)
    if flow:
        # Destination, source and IP protocol = ICMP.
        nlri = b"".join(bytes.fromhex(f"0f 0120c6336401 0220c63364{n:02x} 038101") for n in (2, 5))
        print("established", flush=True)
        for cmd in sys.stdin:
            if cmd.strip() == "withdraw":
                attrs = bytes([128, 15, 3 + len(nlri)]) + bytes.fromhex("000185") + nlri
            else:
                rate = float(cmd)
                attrs = bytes.fromhex("40010100 4002040201fdea c0100880060000")
                attrs += struct.pack("!f", rate) + bytes([128, 14, 5 + len(nlri)]) + bytes.fromhex("0001850000") + nlri
            send(2, struct.pack("!HH", 0, len(attrs)) + attrs)
        return
    attrs = bytes.fromhex("40010100 4002040201fdea")
    nlri = bytes.fromhex("18cb0071")
    if ipv6:
        reach = bytes.fromhex("00020110") + socket.inet_pton(socket.AF_INET6, "2001:db8:1::2")
        reach += bytes.fromhex("00 3020010db80002")
        attrs += bytes([128, 14, len(reach)]) + reach
        nlri = b""
    else:
        attrs += bytes.fromhex("400304c0000202")
    send(2, struct.pack("!HH", 0, len(attrs)) + attrs + nlri)


def helper(**env):
    sp.run([sys.argv[1], "-test.run", "^TestRPKILab$"], check=True,
           env=dict(os.environ, **env), timeout=30)


def start_router(stack):
    """Exercise real commits against private VPP, FRR and SQLite instances."""
    root = Path(stack.enter_context(tempfile.TemporaryDirectory(dir="/run")))
    sp.run(["mount", "-t", "tmpfs", "tmpfs", "/tmp"], check=True)
    if long_test:
        # Record real vtysh calls in this mount namespace, without changing
        # the daemon's clock or calling its inbound refresh helper.
        binary = Path(shutil.which("vtysh")).resolve()
        shutil.copy2(binary, "/tmp/vtysh.real")
        wrapper = Path("/tmp/vtysh")
        wrapper.write_text(f"""#!/bin/sh
case "$*" in
  *"clear bgp "*" soft in") echo "$(cut -d' ' -f1 /proc/uptime) $*" >> {root}/refresh ;;
esac
exec /tmp/vtysh.real "$@"
""")
        wrapper.chmod(0o755)
        sp.run(["mount", "--bind", wrapper, binary], check=True)
    sp.run(["mount", "-t", "tmpfs", "tmpfs", "/dev/shm"], check=True)
    sp.run(["mount", "-t", "sysfs", "sysfs", "/sys"], check=True)
    extra = "plugin nat_plugin.so { enable }" if nat44 else ""
    if nat64:
        extra = "plugin nat64_plugin.so { enable }"
    if routed:
        extra = "plugin linux_nl_plugin.so { enable }"
    (root / "startup.conf").write_text(f"""unix {{ nodaemon nosyslog runtime-dir {root} cli-listen {root}/cli pidfile {root}/vpp.pid }}
api-segment {{ prefix {root.name} }}
socksvr {{ socket-name {root}/pending }}
statseg {{ socket-name {root}/stats }}
buffers {{ buffers-per-numa 4096 page-size 4K }}
plugins {{ plugin default {{ disable }} plugin ping_plugin.so {{ enable }} plugin tap_plugin.so {{ enable }} plugin linux_cp_plugin.so {{ enable }} plugin acl_plugin.so {{ enable }} plugin policer_plugin.so {{ enable }} {extra} }}
""")
    if routed:
        with (root / "startup.conf").open("a") as conf:
            conf.write("linux-cp { lcp-sync }\n")
    taps = ["spare", "external"] if nat44 or nat64 or routed else ["spare"]
    (root / "hardware.yaml").write_text("interfaces:\n" + "".join(
        f"  - {{ name: ge-0/0/{i}, pci: '0000:00:0{i+1}.0', driver: af_packet }}\n" for i in range(len(taps))))
    (root / "router.conf").write_text("set routing-options router-id 192.0.2.1\n")

    def wait(proc, socket_name):
        deadline = time.monotonic() + 15
        while not (root / socket_name).is_socket():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError(f"{socket_name} unavailable")
            time.sleep(0.1)

    def dataplane():
        for name in ("api", "pending", "stats", "cli"):
            (root / name).unlink(missing_ok=True)
        vpp = stack.enter_context(process(["vpp", "-c", root / "startup.conf"], stderr=sp.DEVNULL))
        wait(vpp, "pending")
        wait(vpp, "cli")
        vppctl = ["vppctl", "-s", root / "cli"]
        for i, name in enumerate(taps):
            tap = sp.check_output(vppctl + ["create", "tap", "host-if-name", name], text=True).strip()
            sp.run(vppctl + ["set", "interface", "tag", tap, f"pci=0000:00:0{i+1}.0"], check=True)
        (root / "pending").rename(root / "api")
        return vpp

    vpp = dataplane()
    args = [
        os.environ["ARCA_RPKI_DAEMON"], "--vpp-api-socket", root / "api",
        "--vpp-stats-socket", root / "stats", "--grpc-socket", root / "grpc",
        "--hardware", root / "hardware.yaml", "--config", root / "router.conf",
        "--datastore", root / "config.db", "--user-db", root / "users.db",
        "--host-key", root / "hostkey"]
    daemon = stack.enter_context(process(args, cwd=root))
    wait(daemon, "grpc")

    def restart(component):
        nonlocal daemon, vpp
        if component == "daemon":
            daemon.kill()
            daemon.wait()
            (root / "grpc").unlink(missing_ok=True)
            (root / "router.conf").unlink()
            daemon = stack.enter_context(process(args, cwd=root))
            wait(daemon, "grpc")
        else:
            vpp.kill()
            vpp.wait()
            vpp = dataplane()
            # The replacement was entered after the daemon. Close the
            # daemon first so its API socket is still usable at shutdown.
            stack.callback(daemon.wait, timeout=10)
            stack.callback(daemon.terminate)
    return [os.environ["ARCA_RPKI_CLI"], "--socket", root / "grpc"], restart


def routed_hosts(stack, peer):
    """Put the BGP speaker and a dual-stack probe host on opposite TAPs."""
    host = stack.enter_context(process(["unshare", "-n", "cat"], stdin=sp.PIPE, stdout=sp.PIPE))
    host.stdin.write(b"ready\n")
    host.stdin.flush()
    assert host.stdout.readline() == b"ready\n"
    for proc, dev, v4, v6, dst4, dst6 in [
            (peer, "external", "192.0.2", "2001:db8:1", "198.51.100.0/24", "2001:db8:3::/64"),
            (host, "spare", "198.51.100", "2001:db8:3", "203.0.113.0/24", "2001:db8:2::/48")]:
        sp.run(["ip", "link", "set", dev, "netns", str(proc.pid)], check=True)
        ns = ["nsenter", "-t", str(proc.pid), "-n"]

        def ip(*args, ns=ns):
            sp.run(ns + ["ip", *args], check=True)

        ip("link", "set", dev, "up")
        ip("addr", "add", v4 + ".2/24", "dev", dev)
        ip("addr", "add", v6 + "::2/64", "dev", dev, "nodad")
        ip("route", "add", dst4, "via", v4 + ".1")
        ip("-6", "route", "add", dst6, "via", v6 + "::1")
        if proc == peer:
            ip("addr", "add", "203.0.113.1/32", "dev", dev)
            ip("addr", "add", "2001:db8:2::1/128", "dev", dev, "nodad")
    return ["nsenter", "-t", str(host.pid), "-n"]


def exercise(cache, daemon, peer, cli, probe):
    started = time.monotonic()

    def configure(commands, expected):
        result = sp.run(cli, input="configure\n" + commands + "\nexit\n", text=True, check=False,
                        capture_output=True, timeout=25)
        if result.returncode or expected not in result.stdout or "Error:" in result.stderr:
            raise RuntimeError((result.stdout, result.stderr))
        if routed:
            # A reload (including rollback) can re-enable Linux forwarding.
            for setting in ("net.ipv4.ip_forward", "net.ipv6.conf.all.forwarding"):
                sp.run(["sysctl", "-w", setting + "=0"], check=True)

    def show(command):
        return sp.check_output(["vtysh", "-d", "bgpd", "-c", command],
                               text=True, timeout=4)

    def forwarding(prefix, target, rejected):
        if routed:
            setting = "net.ipv6.conf.all.forwarding" if ":" in prefix else "net.ipv4.ip_forward"
            assert sp.check_output(["sysctl", "-n", setting], text=True).strip() == "0", setting
            cmd = ["vppctl", "-s", cli[-1].parent / "cli", "show",
                   "ip6" if ":" in prefix else "ip", "fib", prefix]
            deadline = time.monotonic() + 8
            while True:
                fib = sp.check_output(cmd, text=True)
                if (prefix in fib) != rejected:
                    break
                if time.monotonic() > deadline:
                    raise RuntimeError((prefix, fib))
                time.sleep(0.2)
        for _ in range(1 if rejected else 4):
            ping = sp.run(probe + ["ping", "-c1", "-W1", target], capture_output=True, text=True, check=False)
            if ping.returncode == 0:
                break
        if rejected and not routed:
            # A local sender with no BGP route gets ENETUNREACH; a host
            # behind the TAP still has its own route to the VPP gateway.
            assert ping.returncode != 0, ping
        else:
            assert ping.returncode == int(rejected), (ping, fib if routed else "")
        if routed:
            print("PASS VPP", prefix, "blocked" if rejected else "forwarded", flush=True)

    def verify_family(state, rejected, family, address, prefix, target, offline):
        base = f"show bgp {family} unicast neighbors {address} "
        end = time.monotonic() + 15
        while time.monotonic() < end:
            received = show(base + "received-routes")
            filtered = show(base + "filtered-routes")
            accepted = show(base + "routes")
            route = sp.check_output(["ip", "-" + family[-1], "route", "show", prefix], text=True)
            if (prefix in received and (rejected or any(prefix in line and line.lstrip().startswith(state) for line in accepted.splitlines()))
                    and (prefix in filtered) == rejected and (prefix in accepted) != rejected
                    and ("proto bgp" in route) != rejected):
                forwarding(prefix, target, rejected)
                expected = {"I": "invalid", "V": "valid", "N": "unknown"}[state]
                if cli:
                    if not offline:
                        result = sp.check_output(cli + ["show", "bgp", "validation", prefix, "65002"], text=True)
                        assert result.strip() == f"{prefix} AS65002: {expected}", result
                    view = "filtered-routes" if rejected else "routes"
                    assert prefix in sp.check_output(cli + ["show", "bgp", "neighbor", address, view], text=True)
                else:
                    helper(ARCA_RPKI_EXPECT=expected, ARCA_RPKI_PREFIX=prefix)
                print("PASS", family, expected, "rejected" if rejected else "accepted", flush=True)
                return
            time.sleep(0.25)
        raise RuntimeError((received, filtered, accepted, route, show("show rpki cache-connection")))

    def verify(state, allow_invalid=False, offline=False):
        rejected = state == "I" and not allow_invalid
        verify_family(state, rejected, "ipv4", "192.0.2.2", "203.0.113.0/24", "203.0.113.1", offline)
        verify_family(state, rejected, "ipv6", "2001:db8:1::2", "2001:db8:2::/48", "2001:db8:2::1", offline)

    def sync(count):
        end = time.monotonic() + 12
        while time.monotonic() < end:
            # 8.4 can return an empty response and 10.3 a warning before sync.
            try:
                raw = show("show rpki prefix-table json")
            except sp.CalledProcessError as exc:
                raw = exc.output
            table = json.loads(raw) if raw.lstrip().startswith("{") else {}
            if table.get("ipv4PrefixCount") == table.get("ipv6PrefixCount") == count:
                return
            time.sleep(0.1)
        raise TimeoutError(f"VRP update not visible: {raw}")

    def check_refresh(tick=1):
        log = cli[-1].parent / "refresh"
        calls = log.read_text().splitlines() if log.exists() else []
        for family, addr in (("ipv4", "192.0.2.2"), ("ipv6", "2001:db8:1::2")):
            assert any(line.endswith(f"clear bgp {family} unicast {addr} soft in")
                       and abs(float(line.split()[0]) - started - tick * 300) < 15 for line in calls), calls
        print("PASS scheduled soft-in", calls, flush=True)

    def expiry(last):
        # Refuse all reconnects until after the RFC 8210 expiry interval.
        cache.close()
        for offset in (310, 585):
            time.sleep(max(0, last + offset - time.monotonic()))
            verify("I", offline=True)
            print("PASS invalid paths remain filtered during outage at", offset, flush=True)
        check_refresh()
        # The second timer may precede expiry: the RTR records were
        # delivered after the daemon started. Leave the cache offline
        # until the first full revalidation after the 600-second expiry.
        time.sleep(max(0, started + 908 - time.monotonic()))
        check_refresh(2)
        check_refresh(3)
        verify("N", offline=True)
        with socket.create_server(("127.0.0.1", 3323)) as resumed:
            resumed.settimeout(45)
            with resumed.accept()[0] as new:
                new.settimeout(10)
                header = new.recv(8, socket.MSG_PEEK | socket.MSG_WAITALL)
                assert len(header) == 8 and header[1] == 2, header  # Reset Query, not Serial Query
                print("PASS expired VRPs: Reset Query after", time.monotonic() - last, flush=True)
                rtr(new, 1, [(1, 65002)])
                sync(1)
                verify("V")
                print("PASS cache recovery after expiry", flush=True)

    cache.settimeout(12)
    if cli:
        ports = """set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:3::1/64
set interfaces ge-0/0/1 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:1::1/64
""" if routed else ""
        configure(sys.stdin.read() + ports + "commit and-quit", "commit complete")
    else:
        helper(ARCA_RPKI_ACTION="apply")
    servers = json.loads(show("show rpki cache-server json"))["servers"]
    assert len(servers) == 1 and servers[0]["host"] == "127.0.0.1" and int(servers[0]["port"]) == 3323, servers
    with cache.accept()[0] as conn:
        conn.settimeout(10)
        version = rtr(conn, 1, [(1, 65002)])
        if long_test:
            assert version == 1 and cli
        sync(1)
        deadline = time.monotonic() + 10
        while "192.0.2.2" not in show("show bgp summary"):
            if time.monotonic() >= deadline:
                raise TimeoutError("bgpd not ready")
            time.sleep(0.1)
        peer.stdin.write(b"start\n")
        peer.stdin.flush()
        verify("V")
        for serial, changes, state in [(2, [(0, 65002), (1, 65003)], "I"),
                                       (3, [(0, 65003)], "N"), (4, [(1, 65002)], "V")]:
            conn.sendall(struct.pack("!BBHII", version, 0, 1, 12, serial))
            rtr(conn, serial, changes)
            last = time.monotonic()
            if state == "N":
                # Only the fast path invokes the soft-in helper directly.
                sync(0)
                if long_test == "timer":
                    time.sleep(max(0, started + 308 - time.monotonic()))
                    check_refresh()
                else:
                    helper(ARCA_RPKI_ACTION="refresh")
            verify(state)
            if long_test == "expiry":
                conn.close()
                expiry(last)
                return
        if long_test == "timer":
            return
    with cache.accept()[0] as conn:
        conn.settimeout(10)
        # The retry has reached the cache, but no new data has been sent.
        # The original VRPs have not expired during this short interruption.
        for target in ("203.0.113.1", "2001:db8:2::1"):
            sp.run(probe + ["ping", "-c1", "-W1", target], check=True, capture_output=True)
        print("PASS IPv4/IPv6 reachability before RTR resync", flush=True)
        rtr(conn, 1, [(1, 65003)])
        verify("I")
        assert daemon.poll() is None and peer.poll() is None
        print("PASS RTR reconnect with changed origin", flush=True)
        if cli:
            configure("set policy-options policy-statement ROV term BAD then accept\ncommit and-quit",
                      "commit complete")
            verify("I", allow_invalid=True)
            configure("rollback 1\ncommit", "commit complete")
            verify("I")
            print("PASS live policy change and rollback", flush=True)


@contextlib.contextmanager
def process(args, **kwargs):
    with sp.Popen(args, **kwargs) as proc:
        try:
            yield proc
        finally:
            proc.terminate()


def exercise_flow(peer, cli, restart):
    commands = """configure
set routing-options autonomous-system 65001
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/24
set firewall family inet filter EDGE term deny from source-address 198.51.100.3/32
set firewall family inet filter EDGE term deny then discard
set firewall family inet filter EDGE term rest then accept
set interfaces ge-0/0/0 unit 0 family inet filter input EDGE
set class-of-service traffic-control-profiles WAN policing-rate 10000000
set class-of-service traffic-control-profiles WAN burst-size 16000
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 192.0.2.2 peer-as 65002
set protocols bgp flowspec neighbor 192.0.2.2 input-interface ge-0/0/0
commit and-quit
exit
"""
    result = sp.run(cli, input=commands, text=True, capture_output=True, timeout=25, check=True)
    if "commit complete" not in result.stdout:
        raise RuntimeError((result.stdout, result.stderr))
    ns = ["nsenter", "-t", str(peer.pid), "-n"]
    def attach():
        sp.run(["ip", "link", "set", "spare", "netns", str(peer.pid)], check=True)
        sp.run(ns + ["ip", "link", "set", "spare", "up"], check=True)
        for n in (2, 3, 4, 5):
            sp.run(ns + ["ip", "addr", "add", f"198.51.100.{n}/24", "dev", "spare"], check=True)
    attach()

    def send(message):
        peer.stdin.write(message + b"\n")
        peer.stdin.flush()

    def ping(n):
        rc = sp.run(ns + ["ping", "-I", f"198.51.100.{n}", "-c1", "-W1", "198.51.100.1"], check=False,
                    capture_output=True, timeout=3).returncode
        assert rc in (0, 1), rc
        return rc == 0

    def burst(n):
        out = sp.check_output(ns + ["ping", "-I", f"198.51.100.{n}", "-c100", "-i0.01",
                                    "-s1024", "-W1", "198.51.100.1"], text=True, timeout=6)
        result = re.search(r"100 packets transmitted, (\d+) received, .*time (\d+)ms", out)
        return int(result[1]), int(result[2])

    def vpp(*args):
        return sp.check_output(["vppctl", "-s", cli[-1].parent / "cli", *args], text=True)

    def violations():
        rows = vpp("show", "policer").split('Name "')
        return sum(int(re.search(r"violate (\d+) packets", row)[1]) for row in rows if row.startswith("arca:fs:"))

    send(b"start")
    assert peer.stdout.readline() == b"established\n"
    changes = [(None, True), (b"0", False), (b"8000", True), (b"daemon", True), (b"32000", True),
                            (b"vpp", True),
                            (b"withdraw", True), (b"0", False), (b"withdraw", True),
                            (b"8000", True), (b"disable", True)]
    for denied, (change, allowed) in enumerate(changes, 1):
        if change in (b"daemon", b"vpp"):
            restart(change.decode())
            if change == b"vpp":
                attach()
        elif change == b"disable":
            result = sp.run(cli, input="configure\ndelete protocols bgp flowspec\ncommit and-quit\nexit\n", check=True,
                            text=True, capture_output=True, timeout=25)
            if "commit complete" not in result.stdout:
                raise RuntimeError((result.stdout, result.stderr))
            running = sp.check_output(["vtysh", "-c", "show running-config"], text=True)
            assert "address-family ipv4 flowspec" not in running, running
        elif change:
            send(change)
        wanted = {b"8000": 64, b"32000": 256, b"daemon": 64, b"vpp": 256}.get(change, 0)
        deadline = time.monotonic() + 12
        while True:
            policers = vpp("show", "policer")
            if policers.count("arca:fs:") == (2 if wanted else 0) and (not wanted or policers.count(f" cir {wanted} ") == 2):
                break
            if time.monotonic() > deadline:
                raise RuntimeError((policers, vpp("show", "classify", "policer", "type", "ip4")))
            time.sleep(0.2)
        assert "arca:out:" in policers, policers
        deadline = time.monotonic() + 12
        while ping(2) != allowed:
            if time.monotonic() > deadline:
                sp.run(["vtysh", "-c", "show bgp ipv4 flowspec json detail"], check=False)
                sp.run(["vppctl", "-s", cli[-1].parent / "cli", "show", "acl"], check=False)
                raise RuntimeError(f"unexpected FlowSpec forwarding after {change}")
            time.sleep(0.2)
        # First echo to a new source can be lost to VPP neighbor resolution.
        static = ping(3), ping(4) or ping(4)
        if static != (False, True):
            sp.run(cli + ["show", "interfaces", "ge-0/0/0"], check=False)
            raise RuntimeError(f"unexpected static deny/permit: {static}")
        state = sp.check_output(cli + ["show", "interfaces", "ge-0/0/0"], text=True)
        assert f"input/inet/EDGE/deny: {denied} packets" in state, state
        if allowed:
            assert "@flowspec/" not in state, state
            if wanted == 64 and change == b"8000" and denied == 3:
                result = sp.run(cli, input="configure\nset class-of-service traffic-control-profiles WAN policing-rate 12000000\ncommit and-quit\nexit\n", check=True,
                                text=True, capture_output=True, timeout=25)
                if "commit complete" not in result.stdout:
                    raise RuntimeError((result.stdout, result.stderr))
            source = 5 if change in (b"daemon", b"vpp") else 2
            if source == 5:
                assert ping(5) or ping(5)
                time.sleep(0.3)
            before = violations()
            received, ms = burst(source)
            control, _ = burst(4)
            print("FlowSpec kbit/s", wanted, "received", received, "ms", ms, "control", control, flush=True)
            assert control == 100
            if wanted:
                # VPP counts 1024 bytes of data, ICMP and IPv4, excluding Ethernet.
                expected = (2048 + wanted * ms / 8) / 1052
                drops = violations() - before
                assert 0 < drops == 100 - received and abs(received - expected) <= 3, vpp("show", "policer")
            else:
                assert received == 100
        else:
            assert re.search(r"input/inet/@flowspec/fs-\w+: [1-9]\d* packets", state), state
        print("PASS FlowSpec", change, "allowed", allowed, "static denies", denied, flush=True)


def exercise_nat(stack, cli, restart):
    def commit(commands):
        result = sp.run(cli, input=f"configure\n{commands}\ncommit and-quit\nexit\n", check=True,
                        capture_output=True, text=True, timeout=25)
        if "commit complete" not in result.stdout or "Error:" in result.stderr:
            raise RuntimeError((result.stdout, result.stderr))

    def show(name):
        out = sp.check_output(cli + ["show", "nat64" if nat64 else "nat44", name], text=True, stderr=sp.STDOUT)
        print(out, flush=True)
        return out

    if nat64:
        commit("""set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:64::1/64
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat64 inside-interface ge-0/0/0
set forwarding-options nat64 outside-interface ge-0/0/1
set forwarding-options nat64 pool-address 198.51.100.10
set forwarding-options nat64 udp-timeout 8""")
    else:
        commit("""set interfaces ge-0/0/0 unit 0 family inet address 10.0.0.1/24
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat44 inside-interface ge-0/0/0
set forwarding-options nat44 outside-interface ge-0/0/1
set forwarding-options nat44 pool-address 198.51.100.10
set forwarding-options nat44 session-limit 64
set forwarding-options nat44 udp-timeout 8""")
    hosts = []
    for _ in range(2):
        proc = stack.enter_context(process(["unshare", "-n", "cat"], stdin=sp.PIPE, stdout=sp.PIPE))
        proc.stdin.write(b"ready\n")
        proc.stdin.flush()
        assert proc.stdout.readline() == b"ready\n"
        hosts.append(["nsenter", "-t", str(proc.pid), "-n"])

    def attach():
        for ns, dev, addr in [(hosts[0], "spare", "2001:db8:64::2" if nat64 else "10.0.0.2"),
                              (hosts[1], "external", "198.51.100.2")]:
            sp.run(["ip", "link", "set", dev, "netns", ns[2]], check=True)
            sp.run(ns + ["ip", "link", "set", dev, "up"], check=True)
            if ":" in addr:
                sp.run(ns + ["ip", "addr", "add", addr + "/64", "dev", dev, "nodad"], check=True)
            else:
                sp.run(ns + ["ip", "addr", "add", addr + "/24", "dev", dev], check=True)
        if nat64:
            sp.run(hosts[0] + ["ip", "-6", "route", "add", "64:ff9b::/96", "via", "2001:db8:64::1"], check=True)
        else:
            sp.run(hosts[0] + ["ip", "route", "add", "default", "via", "10.0.0.1"], check=True)
    attach()
    server = stack.enter_context(process(hosts[1] + [sys.executable, "-u", "-c", """
import socket
s = socket.socket(type=socket.SOCK_DGRAM)
s.bind(("198.51.100.2", 9000))
print("ready")
while True:
    msg, peer = s.recvfrom(1024)
    assert peer[0] == "198.51.100.10", peer
    s.sendto(msg, peer)
"""], stdout=sp.PIPE))
    assert server.stdout.readline() == b"ready\n"
    if nat64:
        exercise_nat64(hosts[0], cli, restart, commit, show, attach)
        return
    sp.run(hosts[0] + [sys.executable, "-c", """
import socket
s = socket.socket(type=socket.SOCK_DGRAM)
s.bind(("10.0.0.2", 8000))
s.settimeout(1)
for i in range(4):
    s.sendto(b"nat44", ("198.51.100.2", 9000))
    try:
        assert s.recvfrom(1024) == (b"nat44", ("198.51.100.2", 9000))
        break
    except TimeoutError:
        if i == 3:
            raise
"""], check=True)
    assert re.search(r"198\.51\.100\.10\s+1 [2-9]\d* [1-9]", show("pool"))
    sessions = show("sessions")
    assert "10.0.0.2:8000" in sessions and "198.51.100.2:9000" in sessions
    restart("daemon")
    assert "10.0.0.2:8000" in show("sessions")
    time.sleep(9)
    assert "10.0.0.2:8000" not in show("sessions")
    assert re.search(r"198\.51\.100\.10\s+0 0 0", show("pool"))
    commit("set forwarding-options nat44 udp-timeout 30")
    assert "timeout 30s" in show("pool")
    sp.run(hosts[0] + [sys.executable, "-c", """
import socket
for port in range(8100, 8165):
    with socket.socket(type=socket.SOCK_DGRAM) as s:
        s.bind(("10.0.0.2", port))
        s.settimeout(1)
        s.sendto(b"limit", ("198.51.100.2", 9000))
        try:
            assert s.recv(1024) == b"limit" and port < 8164, port
        except TimeoutError:
            assert port == 8164, port
"""], check=True)
    assert re.search(r"198\.51\.100\.10\s+64 ", show("pool"))
    if "--exhaust" in sys.argv:
        # Single VPP thread, one external address and one remote UDP
        # endpoint. Fill all translated ports before the session ceiling.
        commit("set forwarding-options nat44 session-limit 65536\n"
               "set forwarding-options nat44 udp-timeout 300")
        sp.run(hosts[0] + ["ip", "addr", "add", "10.0.0.3/24", "dev", "spare"], check=True)
        sp.run(hosts[0] + [sys.executable, "-c", """
import socket
def probe(host,port):
    with socket.socket(type=socket.SOCK_DGRAM) as s:
        s.bind((host,port))
        s.settimeout(0.25)
        for _ in range(3):
            s.sendto(b"pool", ("198.51.100.2",9000))
            try:
                return s.recv(1024) == b"pool"
            except TimeoutError:
                continue
        return False
for port in range(1024,65536):
    assert probe("10.0.0.2",port),port
assert not probe("10.0.0.3",8000)
assert probe("10.0.0.2",8000)
"""], check=True, timeout=150)
        assert re.search(r"198\.51\.100\.10\s+64512 ", show("pool"))
        detail = sp.check_output(cli + ["show", "nat44", "sessions"], text=True)
        assert detail.count("10.0.0.2:") == 256 and "Showing first 256" in detail
        errors = sp.check_output(["vppctl", "-s", cli[-1].parent / "cli", "show", "errors"], text=True)
        assert "out of ports" in errors.lower(), errors
        print("PASS NAT44 UDP port exhaustion, existing translation retained")
        commit("set forwarding-options nat44 session-limit 64\n"
               "set forwarding-options nat44 udp-timeout 30")
    depth = 3 if "--exhaust" in sys.argv else 1
    result = sp.run(cli, input=f"configure\nrollback {depth}\ncommit\nexit\nexit\n", text=True, check=True,
                    capture_output=True, timeout=25)
    assert "commit complete" in result.stdout, result
    assert "timeout 8s" in show("pool")
    restart("vpp")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        try:
            if re.search(r"198\.51\.100\.10\s+0 0 0", show("pool")):
                break
        except sp.CalledProcessError as exc:
            if "VPP NAT44 state unavailable" not in exc.output:
                raise
        time.sleep(1)
    else:
        raise TimeoutError("NAT44 configuration not restored")
    commit("delete forwarding-options nat44")
    assert "disabled" in show("pool")
    print("PASS NAT44 translation, reply, counters, restart, expiry, limit, rollback, VPP replay and removal")


def exercise_nat64(ns, cli, restart, commit, show, attach):
    probe = """
import socket
def echo(port):
    with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:
        s.bind(("2001:db8:64::2", port))
        s.settimeout(0.5)
        for _ in range(4):
            s.sendto(b"nat64", ("64:ff9b::c633:6402", 9000))
            try:
                data, peer = s.recvfrom(1024)
                assert data == b"nat64" and peer[:2] == ("64:ff9b::c633:6402", 9000), peer
                return True
            except TimeoutError:
                continue
        return False
"""
    def run(code):
        sp.run(ns + [sys.executable, "-c", probe + code], check=True, timeout=150)

    run("assert echo(8000)")
    assert re.search(r"198\.51\.100\.10\s+1 1", show("pool"))
    state = show("sessions")
    assert "[2001:db8:64::2]:8000" in state and "198.51.100.2" in state
    restart("daemon")
    assert state == show("sessions")
    run("assert echo(8000)")
    # VPP's expiration process walks the session table every ten seconds.
    time.sleep(20)
    assert re.search(r"198\.51\.100\.10\s+0 0", show("pool"))
    assert "[2001:db8:64::2]" not in show("sessions")
    commit("set forwarding-options nat64 udp-timeout 300")
    assert "timeout 300s" in show("pool")
    run("assert echo(8000)")
    if "--exhaust" in sys.argv:
        run("""for port in range(1024, 65535):
    assert echo(port), port
assert not echo(65535)
assert echo(8000)
""")
        assert re.search(r"198\.51\.100\.10\s+64511 64511", show("pool"))
        detail = sp.check_output(cli + ["show", "nat64", "sessions"], text=True)
        assert detail.count("[2001:db8:64::2]") == 256 and "Showing first 256" in detail
        print("PASS NAT64 port exhaustion and existing translation")
    result = sp.run(cli, input="configure\nrollback 1\ncommit\nexit\nexit\n", text=True, check=True,
                    capture_output=True, timeout=25)
    assert "commit complete" in result.stdout, result
    assert "timeout 8s" in show("pool")
    run("assert echo(8000)")
    restart("vpp")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        try:
            if re.search(r"198\.51\.100\.10\s+0 0", show("pool")):
                break
        except sp.CalledProcessError as exc:
            if "VPP NAT64 state unavailable" not in exc.output:
                raise
        time.sleep(1)
    else:
        raise TimeoutError("NAT64 configuration not restored")
    attach()
    run("assert echo(8000)")
    assert re.search(r"198\.51\.100\.10\s+1 1", show("pool"))
    commit("delete forwarding-options nat64")
    assert "not configured" in show("pool")
    print("PASS NAT64 translation, reply, stats, restart, expiry, change, rollback, VPP replay and removal")


long_test = os.getenv("ARCA_RPKI_LONG", "")
routed = os.getenv("ARCA_RPKI_VPP") == "1"
nat64 = "--nat64" in sys.argv[1:]
nat44 = "--nat44" in sys.argv[1:]
flow = "--flowspec" in sys.argv[1:]
if "--peer" in sys.argv[1:]:
    print("ready", flush=True)
    assert sys.stdin.readline() == "start\n"
    with contextlib.ExitStack() as peers:
        sessions = []
        for family in ([socket.AF_INET] if flow else [socket.AF_INET, socket.AF_INET6]):
            deadline = time.monotonic() + 10
            while True:
                sock = peers.enter_context(socket.socket(family))
                sock.settimeout(10)
                try:
                    bgp(sock)
                    sessions.append(sock)
                    break
                except (ConnectionResetError, ConnectionRefusedError, BrokenPipeError):
                    sock.close()
                    if time.monotonic() > deadline:
                        raise
                    time.sleep(0.25)
        if long_test:
            while True:
                time.sleep(30)
                for session in sessions:
                    session.sendall(b"\xff" * 16 + struct.pack("!HB", 19, 4))
        sys.stdin.read()
    sys.exit(0)

if os.getpid() != 1:
    sys.exit("Run via TestRPKILab only")
if long_test not in ("", "timer", "expiry"):
    sys.exit("ARCA_RPKI_LONG must be timer or expiry")
if (long_test or routed) and (
    flow or nat44 or nat64 or not all(os.getenv(k) for k in ("ARCA_RPKI_DAEMON", "ARCA_RPKI_CLI"))
):
    sys.exit("Routed and long RPKI tests require TestRPKILab with both daemon and CLI")

with socket.socket() as listener, contextlib.ExitStack() as stack:
    for directory in ("/run/frr", "/etc/frr", "/var/log/frr", "/var/tmp/frr"):
        if directory == "/var/tmp/frr" and not Path(directory).is_dir():
            continue
        sp.run(["mount", "-t", "tmpfs", "tmpfs", directory], check=True)
        os.chown(directory, 0, grp.getgrnam("frr").gr_gid)
        os.chmod(directory, 0o770)
    Path("/run/frr/arca-rpki-lab").touch()
    Path("/etc/frr/vtysh.conf").touch()
    # bgpd (-S) and the unprivileged zebra may open this in either order.
    log = Path("/var/log/frr/frr.log")
    log.touch()
    os.chown(log, 0, grp.getgrnam("frr").gr_gid)
    log.chmod(0o660)
    sp.run(["ip", "link", "set", "lo", "up"], check=True)
    client = stack.enter_context(process(["unshare", "-n", sys.executable, __file__, "--peer"] +
                                         (["--flowspec"] if flow else []),
                                         stdin=sp.PIPE, stdout=sp.PIPE))
    assert client.stdout.readline() == b"ready\n"
    if not routed:
        sp.run(["ip", "link", "add", "wan", "type", "veth", "peer", "name", "remote"], check=True)
        sp.run(["ip", "addr", "add", "192.0.2.1/24", "dev", "wan"], check=True)
        sp.run(["ip", "-6", "addr", "add", "2001:db8:1::1/64", "dev", "wan", "nodad"], check=True)
        sp.run(["ip", "link", "set", "wan", "up"], check=True)
        sp.run(["ip", "link", "set", "remote", "netns", str(client.pid)], check=True)
        ns = ["nsenter", "-t", str(client.pid), "-n", "ip"]
        for addr in ("192.0.2.2/24", "203.0.113.1/32", "2001:db8:1::2/64", "2001:db8:2::1/128"):
            sp.run(ns + ["addr", "add", addr, "dev", "remote"] + (["nodad"] if ":" in addr else []), check=True)
        sp.run(ns + ["link", "set", "remote", "up"], check=True)
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(("127.0.0.1", 3323))
    listener.listen()
    directory = "/run/frr"
    path = Path(directory)
    zapi = str(path / "zserv.api")
    stack.enter_context(process(["/usr/lib/frr/zebra", "-P", "0", "--vty_socket", directory,
                                 "-i", str(path / "zebra.pid"), "-z", zapi, "-f", "/dev/null"]))
    deadline = time.monotonic() + 5
    while not Path(zapi).exists():
        if time.monotonic() > deadline:
            raise TimeoutError("zebra not ready")
        time.sleep(0.05)
    args = ["/usr/lib/frr/bgpd", "-S", "-z", zapi, "-P", "0", "--vty_socket", directory,
            "-i", str(path / "bgpd.pid"), "-f", "/dev/null"]
    if not flow and not nat44 and not nat64:
        args += ["-M", "rpki"]
    if os.getenv("FRR_MODULE_DIR"):
        args[1:1] = ["--moduledir", os.environ["FRR_MODULE_DIR"]]
    with process(args) as proc:
        try:
            deadline = time.monotonic() + 5
            while not (path / "bgpd.vty").exists():
                if time.monotonic() > deadline:
                    raise TimeoutError("bgpd not ready")
                time.sleep(0.05)
            cli, restart = start_router(stack) if os.getenv("ARCA_RPKI_DAEMON") else (None, None)
            if nat44 or nat64:
                exercise_nat(stack, cli, restart)
            elif flow:
                exercise_flow(client, cli, restart)
            else:
                exercise(listener, proc, client, cli, routed_hosts(stack, client) if routed else [])
        except Exception:
            if Path("/var/log/frr/frr.log").exists():
                print(Path("/var/log/frr/frr.log").read_text()[-1800:])
            raise
