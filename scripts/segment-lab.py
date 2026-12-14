"""Disposable SR lab: A-B-D and A-C-D plus one customer at each end."""

import fcntl
import grp
import ipaddress
import os
import socket
import subprocess as sp
import sys
import time
from pathlib import Path


def run(*args):
    return sp.check_output(args, text=True, timeout=10)


def wait(check, label):
    stop = time.monotonic() + 45
    while not check():
        if time.monotonic() > stop:
            raise TimeoutError(label)
        time.sleep(0.15)


if not __debug__:
    sys.exit("assertions required")
if len(sys.argv) > 1:
    if os.getppid() != 1 or not Path("/run/arca-sr-private").exists():
        sys.exit("node must be started by the private lab supervisor")
    for path in ("/dev/shm", "/tmp", "/run/vpp"):
        run("mount", "-t", "tmpfs", "tmpfs", path)
    run("mount", "-t", "sysfs", "sysfs", "/sys")
    run("ip", "link", "set", "lo", "up")
    run("sysctl", "-qw", "net.ipv4.ip_forward=0", "net.ipv6.conf.all.forwarding=0")
    if sys.argv[1] in "ABCD":
        Path(
            "/run/vpp/lab.conf"
        ).write_text("""unix { nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }
api-segment { prefix srtest }
socksvr { socket-name /run/vpp/api.sock }
statseg { socket-name /run/vpp/stats.sock }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } plugin linux_nl_plugin.so { enable } }
linux-cp { lcp-sync }
""")
        vpp = sp.Popen(
            ["vpp", "-c", "/run/vpp/lab.conf"], stdin=sp.DEVNULL, stdout=sys.stderr
        )
        wait(lambda: Path("/run/vpp/api.sock").exists(), "VPP")
    print("ready", flush=True)
    if sys.argv[1] in "ABCD":
        for path in ("/run/frr", "/etc/frr", "/var/log/frr", "/var/tmp/frr"):
            if not Path(path).is_dir():
                continue
            run("mount", "-t", "tmpfs", "tmpfs", path)
            os.chown(path, 0, grp.getgrnam("frr").gr_gid)
            os.chmod(path, 0o770)
        Path("/etc/frr/vtysh.conf").touch()
        config = input().replace("|", "\n")
        Path("/etc/frr/frr.conf").write_text(config)
        services = []
        for name in ("zebra", "ospfd", "ospf6d"):
            services.append(
                sp.Popen(
                    ["/usr/lib/frr/" + name, "-P", "0", "-f", "/dev/null"],
                    stdin=sp.DEVNULL,
                    stdout=sys.stderr,
                )
            )
            wait(Path(f"/run/frr/{name}.vty").exists, name)
        run("vtysh", "-f", "/etc/frr/frr.conf")
        print("configured", flush=True)
    sys.stdin.read()
    sys.exit()

if os.getpid() != 1:
    sys.exit("start in private namespaces")
lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
run("mount", "-t", "tmpfs", "tmpfs", "/run")
for path in ("vpp", "frr", "arca-sr-private"):
    Path("/run", path).mkdir()
nodes = {}
for node in "ABCDXY":
    proc = sp.Popen(
        ["unshare", "-nm", "--propagation", "private", sys.executable, __file__, node],
        stdin=sp.PIPE,
        stdout=sp.PIPE,
        text=True,
    )
    assert proc.stdout.readline().strip() == "ready"
    nodes[node] = proc


def ns(n, *args):
    return run("nsenter", "-t", str(nodes[n].pid), "-m", "-n", *args)


def cli(n, s):
    out = ns(n, "vppctl", "-s", "/run/vpp/cli", *s.split()).strip()
    if out and not s.startswith(("show ", "create ", "ping ")):
        raise RuntimeError((n, s, out))
    return out


def route(n, prefix, via):
    cli(n, f"ip route add {prefix} via {via}")


configs = {}
for node in "ABCD":
    cli(node, "mpls table add 0")
    rid = "192.0.2." + str("ABCD".index(node) + 1)
    configs[node] = [
        "router ospf",
        f" ospf router-id {rid}",
        "exit",
        "router ospf6",
        f" ospf6 router-id {rid}",
        "exit",
    ]
for link, num in (
    ("AB", 12),
    ("AC", 13),
    ("BD", 24),
    ("CD", 34),
    ("AX", 15),
    ("DY", 46),
):
    run("ip", "link", "add", "left", "type", "veth", "peer", "name", "right")
    for i, (n, dev) in enumerate(zip(link, ("left", "right"))):
        name = "to" + link[1 - i]
        run("ip", "link", "set", dev, "netns", str(nodes[n].pid))
        ns(n, "ip", "link", "set", dev, "name", name)
        ns(n, "ethtool", "-K", name, "tx", "off")
        ns(n, "ip", "link", "set", name, "allmulticast", "on", "up")
        if n in "XY":
            ns(n, "ip", "address", "add", f"10.0.{num}.2/24", "dev", name)
            ns(n, "ip", "address", "add", f"2001:db8:{num}::2/64", "dev", name, "nodad")
            ns(n, "ip", "route", "add", "default", "via", f"10.0.{num}.1")
            ns(n, "ip", "route", "add", "default", "via", f"2001:db8:{num}::1")
            continue
        cli(n, "create host-interface name " + name)
        host = "host-" + name
        cli(n, "set interface state " + host + " up")
        # Match the L3 MTU vector used by the production AF_PACKET client.
        # Individual protocol CLI writes reset the other three slots.
        cli(n, f"set interface mtu packet 1500 {host}")
        cli(n, f"lcp create {host} host-if cp{name}")
        cli(n, f"set interface ip address {host} 10.0.{num}.{i + 1}/24")
        cli(n, f"set interface ip address {host} 2001:db8:{num}::{i + 1}/64")
        cli(n, "set interface mpls " + host + " enable")
        cost = 30 if "C" in link else 10
        configs[n].extend(
            [
                f"interface cp{name}",
                " ip ospf area 0.0.0.0",
                " ipv6 ospf6 area 0.0.0.0",
                f" ip ospf cost {cost}",
                f" ipv6 ospf6 cost {cost}",
            ]
        )
        for p in ("ip ospf", "ipv6 ospf6"):
            if link[1] in "XY":
                configs[n].append(f" {p} passive")
            else:
                configs[n].extend(
                    [
                        f" {p} network point-to-point",
                        f" {p} hello-interval 1",
                        f" {p} dead-interval 4",
                    ]
                )
        configs[n].append("exit")

ns("Y", "ip", "addr", "add", "10.0.46.130/24", "dev", "toD")
ns("Y", "ip", "addr", "add", "2001:db8:46::130/64", "dev", "toD", "nodad")
for node in "ABCD":
    print("|".join(configs[node]) + "|", file=nodes[node].stdin, flush=True)
for node in "ABCD":
    assert nodes[node].stdout.readline().strip() == "configured"


def converged(via):
    return all(
        "cpto" + via in ns(n, "ip", "-6" if ":" in dst else "-4", "route", "show", dst)
        for n, target in [("A", 46), ("D", 15)]
        for dst in (f"10.0.{target}.0/24", f"2001:db8:{target}::/64")
    )


def check_igp(via):
    try:
        wait(lambda: converged(via), "OSPF via " + via)
        if via == "B":
            wait(
                lambda: all(
                    ns(n, "vtysh", "-c", cmd).count("Full/") == 2
                    for n in "AC"
                    for cmd in ("show ip ospf neighbor", "show ipv6 ospf6 neighbor")
                ),
                "standby adjacency",
            )
    except Exception:
        for node in "ABCD":
            print(node, ns(node, "ip", "-br", "addr"))
            print(cli(node, "show errors"), cli(node, "show interface"))
            for cmd in (
                "show ip ospf neighbor",
                "show ipv6 ospf6 neighbor",
                "show ip route ospf",
                "show ipv6 route ospf6",
            ):
                print(ns(node, "vtysh", "-c", cmd))
        raise
    print("PASS OSPFv2/v3 converged via", via)


check_igp("B")
route("A", "2001:db8:300::/48", "2001:db8:13::2 host-toC")
route("C", "2001:db8:400::/48", "2001:db8:34::2 host-toD")


def configure(operation):
    for node in "ACD" if operation == "delete" else "DCA":
        print(
            ns(
                node,
                "env",
                f"ARCA_SR_NODE={node}",
                f"ARCA_SR_OP={operation}",
                str(Path(__file__).with_name("segment.test")),
                "-test.run=^TestSegmentLab$",
                "-test.v",
            )
        )


configure("add")
for node in "ABCD":
    print(node, cli(node, "show interface address"))


def probe(addr, size=56, count=3):
    try:
        r = ns(
            "X",
            "ping",
            "-c",
            str(count),
            "-i",
            "0.2",
            "-W1",
            "-M",
            "probe",
            "-s",
            str(size),
            addr,
        )
    except sp.CalledProcessError as e:
        r = e.output
    return f"{count} received" in r


def capture(node):
    with (
        open("/proc/self/ns/net", "rb") as old,
        open(f"/proc/{nodes[node].pid}/ns/net", "rb") as target,
    ):
        os.setns(target.fileno(), 0)
        try:
            s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
            s.bind(("toA", 0))
            s.setblocking(False)
            return s
        finally:
            os.setns(old.fileno(), 0)


def frames(sock, addr):
    ip = ipaddress.ip_address(addr)
    result = []
    while True:
        try:
            data, meta = sock.recvfrom(65536)
        except BlockingIOError:
            return result
        if meta[2] == socket.PACKET_OUTGOING:
            continue
        if addr == "10.0.46.130":
            if data[12:14] != b"\x88\x47" or data[38:42] != ip.packed:
                continue
            assert [int.from_bytes(data[i : i + 4], "big") >> 12 for i in (14, 18)] == [
                16003,
                16004,
            ]
        elif addr == "2001:db8:46::130":
            if data[12:14] != b"\x86\xdd" or data[118:134] != ip.packed:
                continue
            assert data[20] == 43 and data[56] == 4
            assert data[38:54] == ipaddress.ip_address("2001:db8:300::1").packed
            assert data[62:78] == ipaddress.ip_address("2001:db8:400::1").packed
        elif ip.version == 4:
            if data[12:14] != b"\x08\x00" or data[30:34] != ip.packed:
                continue
        elif data[12:14] != b"\x86\xdd" or data[38:54] != ip.packed:
            continue
        result.append(len(data) - 14)


def verify(via):
    for addr, extra in [
        ("10.0.46.2", 0),
        ("2001:db8:46::2", 0),
        ("10.0.46.130", 8),
        ("2001:db8:46::130", 80),
    ]:
        probe(addr, 56, 2)
        path = "C" if extra else via
        header = 48 if ":" in addr else 28
        with capture("B") as b, capture("C") as c:
            ok = probe(addr)
            seen = {n: frames(s, addr) for n, s in (("B", b), ("C", c))}
            print("PASS" if ok else "FAIL", addr, seen)
            assert (
                ok
                and seen[path] == [56 + header + extra] * 3
                and not seen["B" if path == "C" else "C"]
            )
            mtu = 1500 - extra
            assert probe(addr, mtu - header, 1)
            assert frames(c if path == "C" else b, addr) == [1500]
            assert not probe(addr, mtu - header + 1, 1), (addr, "oversize delivered")
            assert probe(addr, 56, 1), (addr, "no forwarding after oversize probe")
            print("MTU", addr, "1500-byte budget", mtu)


verify("B")
configure("resume")
print("PASS persisted replay on running VPP")
ns("B", "ip", "link", "set", "toD", "down")
check_igp("C")
verify("C")
ns("B", "ip", "link", "set", "toD", "up")
check_igp("B")
verify("B")
for node in "ABCD":
    print(node, cli(node, "show errors"))
    print(node, cli(node, "show sr localsids"))
print(cli("A", "show ip fib 10.0.46.130"))
print(cli("C", "show mpls fib"))
configure("delete")
assert "24001" not in cli("A", "show sr mpls policies")
assert "2001:db8:100::10" not in cli("A", "show sr policies")
for addr in ("10.0.46.130", "2001:db8:46::130"):
    assert probe(addr)
print("PASS forwarding after policy removal")
