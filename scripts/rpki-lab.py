"""Run via TestRPKILab in a fresh network namespace with FRR 10.3."""

import contextlib
import grp
import os
from pathlib import Path
import socket
import struct
import subprocess as sp
import sys
import tempfile
import time


def read(sock, size):
    data = sock.recv(size, socket.MSG_WAITALL)
    if len(data) != size:
        raise RuntimeError("unexpected session closure")
    return data


def rtr(conn, serial, changes):
    version, kind, _, size = struct.unpack("!BBHI", read(conn, 8))
    assert kind == (2 if serial == 1 else 1)
    if kind == 1:
        assert size == 12 and read(conn, 4) == struct.pack("!I", serial - 1)
    data = struct.pack("!BBHI", version, 3, 1, 8)
    for announce, origin in changes:
        data += struct.pack("!BBHIBBBB4sI", version, 4, 0, 20, announce, 24, 24, 0,
                            socket.inet_aton("203.0.113.0"), origin)
    timers = struct.pack("!III", 3600, 600, 7200) if version else b""
    conn.sendall(data + struct.pack("!BBHII", version, 7, 1, 12 + len(timers), serial) + timers)
    return version


def bgp(peer):
    def send(kind, payload=b""):
        peer.sendall(b"\xff" * 16 + struct.pack("!HB", 19 + len(payload), kind) + payload)

    def receive(kind):
        header = read(peer, 19)
        payload = read(peer, int.from_bytes(header[16:18], "big") - 19)
        assert header[-1] == kind, (header, payload)

    peer.bind(("192.0.2.2", 0))
    peer.connect(("192.0.2.1", 179))
    send(1, struct.pack("!BHH4sB", 4, 65002, 180, socket.inet_aton("192.0.2.2"), 0))
    receive(1)
    send(4)
    receive(4)
    # ORIGIN, AS_SEQUENCE, NEXT_HOP; advertise the /24 exactly once.
    attrs = bytes.fromhex("40010100 4002040201fdea 400304c0000202")
    send(2, struct.pack("!HH", 0, len(attrs)) + attrs + bytes.fromhex("18cb0071"))


def exercise(tmp, cache, daemon, peer):
    def show(command):
        return sp.check_output(["vtysh", "--vty_socket", tmp, "-d", "bgpd", "-c", command],
                               text=True, timeout=4)

    def verify(state, rejected):
        end = time.monotonic() + 15
        while time.monotonic() < end:
            received = show("show bgp ipv4 unicast neighbors 192.0.2.2 received-routes")
            filtered = show("show bgp ipv4 unicast neighbors 192.0.2.2 filtered-routes")
            accepted = show("show bgp ipv4 unicast neighbors 192.0.2.2 routes")
            prefix = "203.0.113.0/24"
            route = sp.check_output(["ip", "route", "show", prefix], text=True)
            if (prefix in received and (rejected or any(prefix in line and line.lstrip().startswith(state) for line in accepted.splitlines()))
                    and (prefix in filtered) == rejected and (prefix in accepted) != rejected
                    and ("via 192.0.2.2" in route) != rejected):
                ping = sp.run(["ping", "-c1", "-W1", "203.0.113.1"], capture_output=True)
                assert (ping.returncode == 0) != rejected
                expected = {"I": "invalid", "V": "valid", "N": "unknown"}[state]
                sp.run([sys.argv[1], "-test.run", "^TestRPKILab$"], check=True,
                       env=dict(os.environ, ARCA_RPKI_EXPECT=expected), timeout=20)
                print("PASS", expected, "rejected" if rejected else "accepted", flush=True)
                return
            time.sleep(0.25)
        raise RuntimeError((received, filtered, accepted, route, show("show rpki cache-connection")))

    cache.settimeout(12)
    with cache.accept()[0] as conn:
        conn.settimeout(10)
        peer.settimeout(10)
        version = rtr(conn, 1, [(1, 65002)])
        deadline = time.monotonic() + 10
        while "192.0.2.2" not in show("show bgp summary"):
            if time.monotonic() >= deadline:
                raise TimeoutError("bgpd not ready")
            time.sleep(0.1)
        bgp(peer)
        verify("V", False)
        for serial, changes, state in [(2, [(0, 65002), (1, 65003)], "I"),
                                       (3, [(0, 65003)], "N"), (4, [(1, 65002)], "V")]:
            conn.sendall(struct.pack("!BBHII", version, 0, 1, 12, serial))
            rtr(conn, serial, changes)
            if state == "N":
                # Exercise the daemon's periodic soft-in pass after withdrawal
                # of the only covering VRP, without waiting five minutes.
                end = time.monotonic() + 10
                while '"ipv4PrefixCount":0' not in show("show rpki prefix-table json").replace(" ", ""):
                    if time.monotonic() > end:
                        raise TimeoutError("VRP withdrawal not visible")
                    time.sleep(0.1)
                sp.run([sys.argv[1], "-test.run", "^TestRPKILab$"], check=True,
                       env=dict(os.environ, ARCA_RPKI_REFRESH="1"), timeout=15)
            verify(state, state == "I")
        assert daemon.poll() is None


@contextlib.contextmanager
def process(args):
    with sp.Popen(args) as proc:
        try:
            yield proc
        finally:
            proc.terminate()


with tempfile.TemporaryDirectory() as directory, socket.socket() as listener, contextlib.ExitStack() as stack:
    os.unshare(os.CLONE_NEWNS)
    sp.run(["mount", "--make-rprivate", "/"], check=True)
    sp.run(["mount", "-t", "tmpfs", "tmpfs", "/run/frr"], check=True)
    sp.run(["ip", "link", "set", "lo", "up"], check=True)
    sp.run(["ip", "link", "add", "wan", "type", "veth", "peer", "name", "remote"], check=True)
    sp.run(["ip", "addr", "add", "192.0.2.1/24", "dev", "wan"], check=True)
    sp.run(["ip", "link", "set", "wan", "up"], check=True)
    with open("/proc/self/ns/net", "rb") as original:
        os.unshare(os.CLONE_NEWNET)
        holder = stack.enter_context(process(["sleep", "120"]))
        os.setns(original.fileno())
        sp.run(["ip", "link", "set", "remote", "netns", str(holder.pid)], check=True)
        with open(f"/proc/{holder.pid}/ns/net", "rb") as other:
            os.setns(other.fileno())
        sp.run(["ip", "addr", "add", "192.0.2.2/24", "dev", "remote"], check=True)
        sp.run(["ip", "addr", "add", "203.0.113.1/32", "dev", "remote"], check=True)
        sp.run(["ip", "link", "set", "remote", "up"], check=True)
        client = stack.enter_context(socket.socket())
        os.setns(original.fileno())
    listener.bind(("127.0.0.1", 3323))
    listener.listen()
    path = Path(directory)
    Path("/run/frr/bgpd.vty").symlink_to(path / "bgpd.vty")
    config = sys.stdin.read().replace("/var/log/frr/frr.log", str(path / "bgpd.log"))
    (path / "bgpd.conf").write_text(config)
    os.chown(directory, 0, grp.getgrnam("frr").gr_gid)
    os.chmod(directory, 0o770)
    zapi = str(path / "zserv.api")
    stack.enter_context(process(["/usr/lib/frr/zebra", "-P", "0", "--vty_socket", directory,
                                 "-i", str(path / "zebra.pid"), "-z", zapi, "-f", "/dev/null"]))
    deadline = time.monotonic() + 5
    while not Path(zapi).exists():
        if time.monotonic() > deadline:
            raise TimeoutError("zebra not ready")
        time.sleep(0.05)
    args = ["/usr/lib/frr/bgpd", "-S", "-z", zapi, "-P", "0", "--vty_socket", directory,
            "-i", str(path / "bgpd.pid"), "-f", str(path / "bgpd.conf"), "-M", "rpki"]
    if os.getenv("FRR_MODULE_DIR"):
        args[1:1] = ["--moduledir", os.environ["FRR_MODULE_DIR"]]
    with process(args) as proc:
        try:
            exercise(directory, listener, proc, client)
        except Exception:
            if (path / "bgpd.log").exists():
                print((path / "bgpd.log").read_text()[-1800:])
            raise
