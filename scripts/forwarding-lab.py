"""Compare forwarding-path diagnostics with isolated FRR/VPP and packet traces."""

import fcntl
import grp
import os
import socket
import subprocess as sp
import sys
import time
from pathlib import Path


def run(*args):
    return sp.check_output(args, text=True, timeout=8).strip()


def wait(path):
    end = time.monotonic() + 10
    while not Path(path).exists():
        if time.monotonic() > end:
            raise TimeoutError(path)
        time.sleep(0.1)


if not __debug__ or os.getpid() != 1:
    sys.exit("run only in a disposable network, mount and PID namespace")
lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
for path in (
    "/run",
    "/dev/shm",
    "/tmp",
    "/etc/frr",
    "/var/log/frr",
    "/var/lib/frr",
    "/var/tmp/frr",
):
    run("mount", "-t", "tmpfs", "tmpfs", path)
run("mount", "-t", "sysfs", "sysfs", "/sys")
for name in ("vpp", "frr", "private-path-lab"):
    Path("/run", name).mkdir()
for path in ("/run/frr", "/etc/frr", "/var/log/frr", "/var/lib/frr", "/var/tmp/frr"):
    os.chown(path, 0, grp.getgrnam("frr").gr_gid)
    os.chmod(path, 0o770)
Path("/etc/frr/vtysh.conf").touch()
run("ip", "link", "set", "lo", "up")
run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=1")
run("ip", "link", "add", "rib", "type", "dummy")
run("ip", "link", "set", "rib", "up")
run("ip", "addr", "add", "198.51.100.1/24", "dev", "rib")
for daemon in ("mgmtd", "zebra"):
    sp.Popen(["/usr/lib/frr/" + daemon, "-P", "0"])
    wait(f"/run/frr/{daemon}.vty")
Path(
    "/run/vpp/lab.conf"
).write_text("""unix { nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }
api-segment { prefix path }
socksvr { socket-name /run/vpp/api.sock }
statseg { socket-name /run/vpp/stats.sock }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } plugin srmpls_plugin.so { enable } }
""")
sp.Popen(["vpp", "-c", "/run/vpp/lab.conf"])
wait("/run/vpp/cli")


def cli(cmd):
    return run("vppctl", "-s", "/run/vpp/cli", cmd)


nodes = []
for i, (name, subnet) in enumerate((("left", "192.0.2"), ("right", "198.51.100")), 1):
    node = sp.Popen(["unshare", "-n", "cat"], stdin=sp.PIPE)
    nodes.append(node)
    end = time.monotonic() + 3
    while os.readlink(f"/proc/{node.pid}/ns/net") == os.readlink("/proc/self/ns/net"):
        if time.monotonic() > end:
            raise TimeoutError(name)
        time.sleep(0.01)
    ns = ["nsenter", "-t", str(node.pid), "-n"]
    run("ip", "link", "add", name, "type", "veth", "peer", "name", "edge")
    run("ip", "link", "set", "edge", "netns", str(node.pid))
    run("ip", "link", "set", name, "up")
    run(*ns, "sysctl", "-qw", "net.ipv6.conf.edge.disable_ipv6=1")
    mac = f"02:00:00:00:00:0{i}"
    run(*ns, "ip", "link", "set", "edge", "address", mac, "up")
    run(*ns, "ethtool", "-K", "edge", "tx", "off")
    run(*ns, "ip", "addr", "add", f"{subnet}.2/24", "dev", "edge")
    if i == 2:
        run(*ns, "ip", "addr", "add", f"{subnet}.3/24", "dev", "edge")
    run(*ns, "ip", "route", "add", "default", "via", f"{subnet}.1")
    gateway = f"02:00:00:00:01:0{i}"
    cli(f"create host-interface name {name} hw-addr {gateway}")
    run(*ns, "ip", "neigh", "replace", f"{subnet}.1", "lladdr", gateway, "dev", "edge")
    cli(f"set interface tag host-{name} pci=0000:0{i}:00.0")
    cli(f"set interface state host-{name} up")
    cli(f"set interface mtu packet 1500 host-{name}")
    cli(f"set interface ip address host-{name} {subnet}.1/24")
    for j in range(2, 2 + i):
        cli(f"set ip neighbor host-{name} {subnet}.{j} {mac} static")
    run(*ns, "ping", "-c", "2", "-i", "0.2", "-W", "1", f"{subnet}.1")

cli("mpls table add 0")
cli("set interface mpls host-right enable")
cli("set interface ip address host-right 2001:db8:1::1/64")
cli("set ip neighbor host-right 2001:db8:1::2 02:00:00:00:00:02 static")
print(run("vtysh", "-c", "show ip route 198.51.100.2 json"))
print(cli("show ip neighbors"))


def egress_capture():
    # AF_PACKET can bypass the host qdisc. Observe actual delivery at the CE.
    with (
        open("/proc/self/ns/net", "rb") as local,
        open(f"/proc/{nodes[1].pid}/ns/net", "rb") as peer,
    ):
        os.setns(peer.fileno(), os.CLONE_NEWNET)
        try:
            capture = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
            capture.bind(("edge", 0))
            return capture
        finally:
            os.setns(local.fileno(), os.CLONE_NEWNET)


with egress_capture() as capture:
    capture.setblocking(False)
    sp.run(
        [
            str(Path(__file__).with_name("path.test")),
            "-test.v",
            "-test.run",
            "^TestForwardingLab$",
        ],
        env={**os.environ, "ARCA_PATH_LAB": "1", "ARCA_PATH_SOURCE": str(nodes[0].pid)},
        check=True,
        timeout=35,
    )
    requests = []
    arps = []
    stacks = []
    sids = []
    while True:
        try:
            frame = capture.recv(2048)
        except BlockingIOError:
            break
        if frame[12:14] == b"\x08\x00" and frame[23] == 1 and frame[34] == 8:
            requests.append(socket.inet_ntoa(frame[30:34]))
        if frame[12:14] == b"\x08\x06" and frame[20:22] == b"\x00\x01":
            arps.append(socket.inet_ntoa(frame[38:42]))
        if frame[12:14] == b"\x88\x47":
            stacks.append(
                [int.from_bytes(frame[j : j + 4], "big") >> 12 for j in (14, 18)]
            )
        if frame[12:14] == b"\x86\xdd" and frame[20] == 43 and frame[56] == 4:
            sids.append(socket.inet_ntop(socket.AF_INET6, frame[38:54]))
    print("ICMP egress:", requests, "ARP targets:", arps)
    assert requests == ["198.51.100.2"] * 3
    assert "198.51.100.99" in arps
    print("MPLS:", stacks, "SRv6:", sids)
    assert stacks == [[16003, 16004]]
    assert sids == ["2001:db8:1::2"]
