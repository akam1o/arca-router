"""Isolated two-PE Ethernet segment, remote VTEP and two Linux CEs."""

import errno
import fcntl
import grp
import json
import os
import select
import socket
import subprocess as sp
import sys
import threading
import time
from pathlib import Path


def run(*args):
    return sp.check_output(args, timeout=8, text=True).strip()


def wait(check, what):
    stop = time.monotonic() + 35
    while not check():
        if time.monotonic() > stop:
            raise TimeoutError(what)
        time.sleep(0.2)


if not __debug__:
    sys.exit("assertions required")
if len(sys.argv) > 1:
    if os.getppid() != 1 or not Path("/run/private-mh").exists():
        sys.exit("lab only")
    for path in ("/run/vpp", "/dev/shm", "/tmp"):
        run("mount", "-t", "tmpfs", "tmpfs", path)
    run("mount", "-t", "sysfs", "sysfs", "/sys")
    # Keep Linux link-local DAD/MLD traffic off AF_PACKET access ports.
    for scope in ("all", "default"):
        Path(f"/proc/sys/net/ipv6/conf/{scope}/disable_ipv6").write_text("1")
    run("ip", "link", "set", "lo", "up")
    if sys.argv[1] in ("1", "2", "3"):
        for path in (
            "/run/frr",
            "/etc/frr",
            "/var/log/frr",
            "/var/tmp/frr",
            "/var/lib/frr",
        ):
            if not Path(path).is_dir():
                continue
            run("mount", "-t", "tmpfs", "tmpfs", path)
            os.chown(path, 0, grp.getgrnam("frr").gr_gid)
            os.chmod(path, 0o770)
        Path("/etc/frr/vtysh.conf").touch()
        Path(
            "/run/vpp/lab.conf"
        ).write_text("""unix { nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }
api-segment { prefix mh }
socksvr { socket-name /run/vpp/api.sock }
statseg { socket-name /run/vpp/stats.sock }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } }
""")
        child = sp.Popen(
            ["vpp", "-c", "/run/vpp/lab.conf"], stdin=sp.DEVNULL, stdout=sys.stderr
        )
        wait(Path("/run/vpp/api.sock").exists, "api")
        for daemon in ("mgmtd", "zebra", "bgpd"):
            args = ["/usr/lib/frr/" + daemon, "-P", "0"]
            if daemon != "mgmtd":
                args += ["-f", "/dev/null"]
            proc = sp.Popen(args, stdin=sp.DEVNULL, stdout=sys.stderr)
            wait(Path(f"/run/frr/{daemon}.vty").exists, daemon)
    print("ready", flush=True)
    sys.stdin.read()
    sys.exit()

if os.getpid() != 1:
    sys.exit("private namespaces only")
lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
run("mount", "-t", "tmpfs", "tmpfs", "/run")
for d in ("private-mh", "vpp", "frr"):
    Path("/run", d).mkdir()
nodes = {}
for i in range(1, 6):
    p = sp.Popen(
        [
            "unshare",
            "-nm",
            "--propagation",
            "private",
            sys.executable,
            __file__,
            str(i),
        ],
        stdin=sp.PIPE,
        stdout=sp.PIPE,
        text=True,
    )
    assert p.stdout.readline().strip() == "ready"
    nodes[i] = p


def ns(i, *args):
    return run("nsenter", "-t", str(nodes[i].pid), "-n", "-m", *args)


def ip(i, s):
    return ns(i, "ip", *s.split())


def cli(i, s):
    out = ns(i, "vppctl", "-s", "/run/vpp/cli", *s.split())
    if out and not s.startswith(("show", "create", "ping")):
        raise RuntimeError((i, s, out))
    return out


def move(dev, i, name):
    run("ip", "link", "set", dev, "netns", str(nodes[i].pid))
    ip(i, f"link set {dev} name {name}")
    ns(i, "ethtool", "-K", name, "tx", "off")
    ip(i, f"link set {name} up")


run("ip", "link", "add", "fabric", "type", "bridge")
run("ip", "link", "set", "fabric", "up")
ip(
    4,
    "link add ce type bond mode 802.3ad miimon 100 lacp_rate fast xmit_hash_policy layer3+4",
)
run("ip", "link", "add", "control", "type", "bridge")
run("ip", "link", "set", "control", "up")
workers = {}
mode = os.getenv("ARCA_MH_MODE", "all-active")
if mode not in ("all-active", "single-active"):
    sys.exit("invalid ARCA_MH_MODE")


def start_worker(i, resume=False):
    workers[i] = sp.Popen(
        [
            "nsenter",
            "-t",
            str(nodes[i].pid),
            "-n",
            "-m",
            str(Path(__file__).with_name("mh.test")),
            "-test.v",
            "-test.run",
            "^TestEVPNMultihomingLab$",
        ],
        env={
            **os.environ,
            "ARCA_MH_NODE": str(i),
            "ARCA_MH_MODE": mode,
            "ARCA_MH_REPLAY": str(int(resume)),
        },
    )


for i in (1, 2, 3):
    run("ip", "link", "add", f"ctrl{i}", "type", "veth", "peer", "name", "routing")
    run("ip", "link", "set", f"ctrl{i}", "master", "control", "up")
    move("routing", i, "underlay")
    ip(i, f"addr add 192.0.2.{i}/24 dev underlay")
    dev = f"leaf{i}"
    run("ip", "link", "add", dev, "type", "veth", "peer", "name", "core")
    run("ip", "link", "set", dev, "master", "fabric", "up")
    move("core", i, "uplink")
    run("ip", "link", "add", "left", "type", "veth", "peer", "name", "right")
    move("left", i, "edge")
    move("right", 4 if i != 3 else 5, "eth" + str(i))
    for port in ("uplink", "edge"):
        cli(i, f"create host-interface name {port}")
        cli(i, f"set interface state host-{port} up")
    cli(i, f"set interface ip address host-uplink 192.0.2.{i}/24")
    if i != 3:
        ip(4, f"link set eth{i} down")
        ip(4, f"link set eth{i} master ce")
        ip(4, f"link set eth{i} up")
    start_worker(i)
ip(4, "link set ce address 02:fe:00:00:12:34")
ip(4, "link set ce up")
ip(4, "addr add 10.1.0.1/24 dev ce")
ip(5, "link set eth3 address 02:fe:00:00:20:00")
ip(5, "addr add 10.1.0.2/24 dev eth3")


def status(i):
    if workers[i].poll() is not None:
        raise RuntimeError(f"leaf {i} exited")
    p = Path(f"/proc/{nodes[i].pid}/root/run/vpp/status")
    return p.read_text().strip() if p.exists() else ""


def dump():
    for i in workers:
        print(i, status(i))
        print(
            ns(
                i,
                "vtysh",
                "-c",
                "show evpn es detail json",
                "-c",
                "show evpn mac vni 10100 detail json",
            )
        )
        for command in ("show lacp", "show l2fib verbose", "show vxlan tunnel"):
            print(cli(i, command))


def ping(i):
    return (
        sp.run(
            [
                "nsenter",
                "-t",
                str(nodes[i].pid),
                "-n",
                "-m",
                "ping",
                "-c",
                "2",
                "-W",
                "1",
                "-i",
                "0.2",
                "10.1.0." + str(2 if i == 4 else 1),
            ],
            stdout=sp.DEVNULL,
            timeout=4,
            check=False,
        ).returncode
        == 0
    )


def sniff(node, dev):
    with (
        open("/proc/self/ns/net", "rb") as old,
        open(f"/proc/{nodes[node].pid}/ns/net", "rb") as target,
    ):
        os.setns(target.fileno(), 0)
        try:
            s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
            s.bind((dev, 0))
            s.settimeout(0.5)
            return s
        finally:
            os.setns(old.fileno(), 0)


def frame(sk):
    try:
        return sk.recvfrom(4096)
    except OSError as exc:
        if exc.errno != errno.ENETDOWN:
            raise
        return b"", None


def test(dst):
    with sniff(4, "eth1") as l, sniff(4, "eth2") as r, sniff(5, "eth3") as send:
        marker = os.urandom(60)
        for _ in range(3):
            send.send(bytes.fromhex(dst + "02fe0000200088b5") + marker)
        seen = [0, 0]
        deadline = time.monotonic() + 0.6
        while time.monotonic() < deadline:
            for sk in select.select([l, r], [], [], 0.05)[0]:
                if marker in frame(sk)[0]:
                    seen[int(sk is r)] += 1
        print("FRAMES", dst, seen)
        return seen


def remote_mac():
    return any(
        "02:fe:00:00:12:34" in line and "vxlan_tunnel" in line
        for line in cli(3, "show l2fib verbose").splitlines()
    )


def check_paths(active):
    entries = json.loads(
        ns(
            3,
            "vtysh",
            "-d",
            "bgpd",
            "-c",
            "show bgp l2vpn evpn es-evi vni 10100 json detail",
        )
    )
    paths = {
        vtep["vtep_ip"]
        for entry in entries
        if entry["esi"] == "03:02:00:00:00:00:01:00:00:64"
        for vtep in entry.get("vteps", [])
        if {"ead-per-es", "ead-per-evi"} <= set(vtep.get("flags", []))
    }
    return paths == {f"192.0.2.{leaf}" for leaf in active}


def verify(df):
    wait(lambda: ping(4) and ping(5), "bidirectional pings")
    for addr in ("ffffffffffff", "02fe00000099", "01005e000011"):
        assert test(addr) == ([3, 0] if df == 1 else [0, 3])
    wait(remote_mac, "remote MAC import")
    seen = test("02fe00001234")
    assert sum(seen) == 3
    if mode == "single-active":
        assert seen[df - 1] == 3
    print("PASS", mode, df, [status(i) for i in workers])


def measure(action, change, ready):
    # A distinct sequence number on every frame catches transient double
    # delivery even if both PEs have converged by the next CLI sample.
    with (
        sniff(4, "eth1") as left,
        sniff(4, "eth2") as right,
        sniff(5, "eth3") as source,
    ):
        key = os.urandom(48)
        received = {}
        sent = []
        echoes = []
        done = threading.Event()

        def transmit():
            while not done.is_set():
                seq = len(sent)
                sent.append(time.monotonic())
                source.send(
                    bytes.fromhex("ffffffffffff02fe0000200088b5")
                    + key
                    + seq.to_bytes(4, "big")
                )
                done.wait(0.05)

        def receive():
            while not done.is_set():
                for sk in select.select([left, right, source], [], [], 0.1)[0]:
                    packet, addr = frame(sk)
                    if packet[14:62] != key or addr[2] == socket.PACKET_OUTGOING:
                        continue
                    seq = int.from_bytes(packet[62:66], "big")
                    if sk is source:
                        echoes.append(seq)
                    else:
                        received.setdefault(seq, []).append(1 if sk is left else 2)

        threads = [threading.Thread(target=fn) for fn in (receive, transmit)]
        for thread in threads:
            thread.start()
        try:
            wait(lambda: len(received) >= 5, "baseline BUM")
            t = time.monotonic()
            change()
            wait(ready, action)
            elapsed = time.monotonic() - t
            wait(
                lambda: all(n in received for n in range(len(sent) - 7, len(sent) - 1)),
                "stable delivery",
            )
        finally:
            done.set()
            for thread in threads:
                thread.join()
        duplicates = {n: paths for n, paths in received.items() if len(paths) > 1}
        lost = [n for n in range(len(sent) - 1) if n not in received]
        print(
            "TRANSITION",
            action,
            round(elapsed, 3),
            "s, sent",
            len(sent),
            "lost",
            len(lost),
            "duplicates",
            duplicates,
            "echoes",
            echoes,
        )
        if duplicates or echoes:
            raise AssertionError("duplicate delivery or reflected BUM")


def change_links(leaf, action, isolate):
    # Remove all three paths for a leaf outage. Restore the core before
    # bringing up the CE so BGP can learn the surviving attachment.
    if action == "down":
        ip(4, f"link set eth{leaf} down")
    if isolate:
        for prefix in ("ctrl", "leaf"):
            run("ip", "link", "set", f"{prefix}{leaf}", action)
    if action == "up":
        ip(4, f"link set eth{leaf} up")


def exercise(winner, isolate):
    label = "leaf" if isolate else "link"
    for action in ("down", "up"):
        df = 3 - winner if action == "down" or mode == "single-active" else winner
        count = 1 if isolate and action == "down" else 2
        measure(
            f"{label}-{action}",
            lambda action=action: change_links(winner, action, isolate),
            lambda df=df, count=count: (
                "df=true" in status(df)
                and "df=false" in status(3 - df)
                and f"tunnels={count}" in status(3)
                and ping(4)
                and ping(5)
            ),
        )
        active = [df] if action == "down" or mode == "single-active" else [1, 2]
        wait(lambda active=active: check_paths(active), f"{label}-{action} active EADs")
        verify(df)
    return df


def verify_alias():
    # Learn this source only on PE1. Its hash selects PE2, the non-DF.
    with sniff(4, "eth1") as port:
        port.send(bytes.fromhex("02fe0000200002fe0000123d88b5") + os.urandom(60))
    wait(
        lambda: any(
            "02:fe:00:00:12:3d" in line and "vxlan_tunnel" in line
            for line in cli(3, "show l2fib verbose").splitlines()
        ),
        "ES alias import",
    )
    wait(lambda: test("02fe0000123d") == [0, 3], "known unicast via alias")
    print("PASS remote alias through non-learning PE")


try:
    wait(
        lambda: (
            any("df=true" in status(i) for i in (1, 2)) and "tunnels=2" in status(3)
        ),
        "initial DF",
    )
    winner = 1 if "df=true" in status(1) else 2
    verify(winner)
    for leaf in (winner, 3):
        workers[leaf].kill()
        workers[leaf].wait(timeout=5)
        ns(leaf, "rm", "/run/vpp/status")
        start_worker(leaf, True)
        wait(lambda leaf=leaf: bool(status(leaf)), "adopt forwarding state")
    verify(winner)
    print("PASS worker restart")
    winner = exercise(winner, False)
    winner = exercise(winner, True)
    if mode == "all-active":
        verify_alias()
    for leaf in (1, 2):
        ip(4, f"link set eth{leaf} down")
    wait(
        lambda: check_paths([]) and not remote_mac() and "remote=0 " in status(3),
        "final mass withdrawal",
    )
    print("PASS no stale remote MAC after final attachment withdrawal")
except Exception:
    dump()
    raise
for i in workers:
    ns(i, "touch", "/run/vpp/stop")
for worker in workers.values():
    assert worker.wait(timeout=15) == 0
for leaf in workers:
    assert not {"ara10100", "arm10100", "arb10100", "arv10100"} & {
        link["ifname"] for link in json.loads(ip(leaf, "-j link show"))
    }
    assert "vni 10100 " not in cli(leaf, "show vxlan tunnel")
print("PASS teardown")
