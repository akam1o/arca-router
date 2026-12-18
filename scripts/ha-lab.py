"""Two isolated FRR/VPP routers sharing one disposable etcd datastore."""

import argparse
import gzip
import json
import os
import runpy
import socket
import struct
import subprocess as sp
import sys
import threading
import time
import urllib.error
import urllib.request
from itertools import pairwise
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, wait, cli = (lab[name] for name in ("run", "wait", "cli"))
endpoint = "http://10.99.0.1:2379"
quorum_endpoints = [f"http://10.99.0.{i}:2379" for i in (11, 12, 13)]
config = f"""set system host-name readiness
set chassis cluster enabled true
set chassis cluster node node0 address 10.99.0.2
set chassis cluster node node1 address 10.99.0.3
set chassis cluster sync etcd endpoint {endpoint}
set interfaces ge-0/0/0 description shared-lan
set interfaces ge-0/0/1 description external
set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 10.42.1.1
set protocols vrrp group 10 priority 110
"""


def router(root, number, evidence, quorum=False, interval=None, track=False, ipv6=False):
    if os.getpid() != 1 or not __debug__:
        sys.exit("router must be PID 1")
    # Outer namespace already holds the host lock. Each node gets its own /run.
    lock = lab["isolate"](f"node{number}.lock")
    print("links", flush=True)
    assert input() == "start"
    for link in ("mgmt", "link1", "link2"):
        run("ip", "link", "set", link, "up")
    # Mirror the host-netdev preparation done by the AF_PACKET driver.
    for link in ("link1", "link2"):
        run("ip", "link", "set", "dev", link, "arp", "off")
    run("ip", "addr", "add", f"10.99.0.{number}/24", "dev", "mgmt")
    if ipv6:
        run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=0",
            "net.ipv6.conf.default.accept_dad=0")
    vpp = lab["start_vpp"](number)
    for i in (1, 2):
        cli(f"set interface state host-link{i} up")
        cli(f"lcp create host-link{i} host-if ge0-0-{i - 1}")
        cli(f"set interface ip address host-link{i} 10.42.{i}.{number}/24")
        if ipv6:
            cli(f"set interface ip address host-link{i} 2001:db8:{i}::{number}/64")
    frr = lab["start_frr"]("vrrpd", *(["bfdd"] if track else []))
    if evidence:
        lab["record_environment"](evidence, [root])
    run("sysctl", "-qw", "net.ipv4.conf.ge0-0-0.arp_ignore=1")
    # The VIP macvlan receives ARP from peers routed via its LCP parent.
    # New macvlans on EL inherit strict reverse-path checks by default.
    run("sysctl", "-qw", "net.ipv4.conf.default.rp_filter=2")
    token = lab["prepare"]()
    endpoints = quorum_endpoints if quorum else [endpoint]
    text = config.replace(
        f"set chassis cluster sync etcd endpoint {endpoint}",
        "\n".join(f"set chassis cluster sync etcd endpoint {url}" for url in endpoints),
    )
    if interval is not None:
        text += f"\nset protocols vrrp group 10 advertisement-interval-ms {interval}\n"
    extra = []
    if ipv6:
        text = text.replace("virtual-address 10.42.1.1", "virtual-address 2001:db8:1::1")
    if track:
        run("ip", "link", "add", "wan0", "type", "dummy")
        run("ip", "link", "set", "wan0", "up")
        run("ip", "route", "add", "198.51.100.0/24", "dev", "mgmt")
        text += f"""set protocols bfd peer 10.99.0.1 receive-interval {track}
set protocols bfd peer 10.99.0.1 transmit-interval {track}
set protocols bfd peer 10.99.0.1 detect-multiplier 3
"""
        extra.append("--vrrp-track=group=10,interface=ge0-0-0,bfd=10.99.0.1,link=wan0,route=198.51.100.0/24,hold=2s")
    Path("router.conf").write_text(text)
    try:
        daemon = lab["start_router"](
            root, "--datastore-backend=etcd", "--etcd-endpoints=" + ",".join(endpoints), *extra
        )
        macs = "show interface secondary-mac-address host-link1"
        selectors = ("ff02::1:ff00:1", "2001:db8:1::1") if ipv6 else ("10.42.1.1",)
        vmac = "00:00:5e:00:02:0a" if ipv6 else "00:00:5e:00:01:0a"
        def filters():
            return run("tc", "-j", "filter", "show", "dev", "link1", "ingress")

        assert all(selector in filters() for selector in selectors)
        assert vmac in cli(macs)
        if interval is not None:
            running = run("vtysh", "-d", "vrrpd", "-c", "show running-config")
            lines = [
                line.strip() for line in running.splitlines()
                if line.strip().startswith("vrrp 10 advertisement-interval ")
            ]
            # FRR may omit the default one-second interval.
            if lines or interval != 1000:
                assert lines == [f"vrrp 10 advertisement-interval {interval}"], lines
            if evidence:
                (evidence / "vrrp-interval.txt").write_text("\n".join(lines) + "\n")
        print("ready", flush=True)
        for command in sys.stdin:
            assert all(p.poll() is None for p in [vpp, daemon, *frr])
            if track and command.strip() in ("link-down", "link-up", "route-down", "route-up", "tracked"):
                action = command.strip()
                if action.startswith("link-"):
                    run("ip", "link", "set", "wan0", action.split("-")[1])
                if action.startswith("route-"):
                    run("ip", "route", "del" if action == "route-down" else "add", "198.51.100.0/24", "dev", "mgmt")
                print(run("vtysh", "-c", "show vrrp json").replace("\n", " "), flush=True)
                continue
            if command.strip() == "preempt":
                # Temporary priority override on the disposable rejoined node.
                run("vtysh", "-d", "vrrpd", "-c", "configure terminal",
                    "-c", "interface ge0-0-0", "-c", "vrrp 10 preempt",
                    "-c", "vrrp 10 priority 150")
                print("preempting", flush=True)
                continue
            if command.strip() == "withdraw":
                Path("router.conf").write_text(text.split("set protocols vrrp")[0])
                print(lab["commit"](token, "withdraw"), flush=True)
                continue
            if command.strip() == "removed":
                wait(
                    lambda: (
                        all(selector not in filters() for selector in selectors)
                        and vmac not in cli(macs)
                    ),
                    "withdraw VRRP access",
                    daemon,
                )
                print("removed", flush=True)
                continue
            if command.strip() == "inspect":
                for sub in ("ha", "vrrp", "lcp"):
                    output = run(root / "usr/bin/arca", "show", sub)
                    print(number, sub, output, file=sys.stderr)
                    fields = " ".join(output.split())
                    if sub == "ha":
                        assert "Converged yes" in fields
                    elif sub == "lcp":
                        assert "State consistent" in fields and "Pairs 2" in fields
                print("inspected", flush=True)
                continue
            if command.strip() == "diagnose":
                for value in (
                    run("ip", "-br", "addr"),
                    run("vtysh", "-c", "show vrrp json"),
                    run("tc", "-s", "filter", "show", "dev", "link1", "ingress"),
                    cli("show hardware-interfaces host-link1"),
                    cli("show errors"),
                    cli("show ip neighbors"),
                ):
                    print(value, file=sys.stderr)
                print("done", flush=True)
                continue
            if quorum and command.strip() == "isolated":
                try:
                    lab["commit"](token, "isolated")
                except urllib.error.HTTPError as exc:
                    if exc.code not in (500, 503, 504):
                        raise
                    print(exc.code, flush=True)
                    continue
                raise RuntimeError("commit succeeded without etcd quorum")
            if command.strip() in ("replicated", "takeover"):
                print(lab["commit"](token, command.strip()), flush=True)
                continue
            request = urllib.request.Request(
                "http://127.0.0.1:8080/api/status",
                headers={"Authorization": "Bearer " + token},
            )
            with urllib.request.urlopen(request, timeout=5) as response:
                state = json.load(response)
            groups = state["frr"]["vrrp"].get("groups", [])
            if not state["config_sync"]["healthy"]:
                print(
                    "unhealthy",
                    state["config_sync"],
                    run("ip", "neigh"),
                    file=sys.stderr,
                )
                for line in Path("router.log").read_text().splitlines()[-4:]:
                    if "etcd" in line:
                        print(line[:350], file=sys.stderr)
            status = {
                "id": number,
                "role": groups[0]["state"].lower() if groups else "unknown",
                "ha": state["ha"],
                "sync": state["config_sync"]["healthy"],
                "revision": state["config_sync"].get("running_revision", 0),
                "version": state["config_version"],
            }
            if evidence:
                with urllib.request.urlopen(
                    "http://127.0.0.1:9090/metrics", timeout=5
                ) as response:
                    lab["record_metrics"](
                        root, response.read(), status=status, monotonic=time.monotonic()
                    )
            print(json.dumps(status), flush=True)
    except Exception:
        if Path("router.log").exists():
            for line in Path("router.log").read_text().splitlines()[-8:]:
                if not any(
                    word in line.lower()
                    for word in ("token", "ssh-key", "password", "secret")
                ):
                    print(line[:500], file=sys.stderr)
        raise
    finally:
        os.close(lock)


def exchange(proc, cmd):
    print(cmd, file=proc.stdin, flush=True)
    line = proc.stdout.readline()
    if not line:
        raise RuntimeError(f"router {proc.pid} stopped")
    return line.strip()


def launch(root, number, evidence=None, *, quorum=False, interval=None, track=False, ipv6=False):
    proc = sp.Popen(
        [
            "unshare",
            "-nm",
            "--propagation",
            "private",
            "-pf",
            "--kill-child",
            "--mount-proc",
            sys.executable,
            "-u",
            Path(__file__).resolve(),
            root,
            "--node",
            str(number),
            *(["--quorum"] if quorum else []),
            *(["--ipv6"] if ipv6 else []),
            *(["--track-test", str(track)] if track else []),
            *(["--interval-ms", str(interval)] if interval is not None else []),
            *(["--evidence-dir", evidence] if evidence else []),
        ],
        stdin=sp.PIPE,
        stdout=sp.PIPE,
        text=True,
    )
    assert proc.stdout.readline().strip() == "links"
    for bridge, link in enumerate(("mgmt", "link1", "link2")):
        port = f"r{number}p{bridge}"
        run(
            "ip",
            "link",
            "add",
            port,
            "type",
            "veth",
            "peer",
            "name",
            link,
            "netns",
            str(proc.pid),
        )
        run("ip", "link", "set", port, "master", f"br{bridge}", "up")
        if bridge == 1:
            # Do not deliver unknown unicast to the standby when the
            # failed port disappears and its learned entries are flushed.
            run("bridge", "link", "set", "dev", port, "flood", "off")
    assert exchange(proc, "start") == "ready"
    return proc


def client():
    proc = sp.Popen(["unshare", "-n", "cat"], stdin=sp.PIPE)
    wait(
        lambda: (
            os.readlink(f"/proc/{proc.pid}/ns/net") != os.readlink("/proc/self/ns/net")
        ),
        "client",
        proc,
    )
    run(
        "ip",
        "link",
        "add",
        "ce",
        "type",
        "veth",
        "peer",
        "name",
        "eth0",
        "netns",
        str(proc.pid),
    )
    run("ip", "link", "set", "ce", "master", "br1", "up")
    ns = ["nsenter", "-t", str(proc.pid), "-n"]
    run(*ns, "ip", "link", "set", "eth0", "up")
    run(*ns, "ethtool", "-K", "eth0", "tx", "off")
    run(*ns, "ip", "addr", "add", "10.42.1.10/24", "dev", "eth0")
    run(*ns, "ip", "route", "add", "default", "via", "10.42.1.1")
    run("ip", "addr", "add", "10.42.2.10/24", "dev", "br2")
    return proc, ns


def converge(nodes, version=1, *, stable=False):
    end = time.monotonic() + 20
    while True:
        states = [json.loads(exchange(p, "status")) for p in nodes.values()]
        roles = ["master"] if len(nodes) == 1 else ["backup", "master"]
        if (
            sorted(s["role"] for s in states) == roles
            and all(
                s["ha"]["converged"]
                and s["sync"]
                and s["version"] >= version
                and s["revision"]
                for s in states
            )
            and len({s["revision"] for s in states}) == 1
        ):
            print("converged", states)
            return next(s["id"] for s in states if s["role"] == "master")
        if stable or time.monotonic() > end:
            print(
                "etcd", Path("etcd.log").read_text().splitlines()[-5:], file=sys.stderr
            )
            raise RuntimeError(f"election or config sync failed: {states}")
        time.sleep(0.5)


def receive(sock, stop, packets):
    while not stop.is_set():
        try:
            data = sock.recv(1500)
        except TimeoutError:
            continue
        if len(data) >= 50 and data[42:46] == b"ARCA" and data[22] == 63:
            packets.append(
                (time.monotonic(), struct.unpack("!I", data[46:50])[0], data[10])
            )


def verify(ns, root, nodes, hold, evidence=None, interval=None, track=False, preempt=False):
    sender = """import socket,struct,time,itertools
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)
for i in itertools.count():
    s.sendto(b'ARCA'+struct.pack('!I',i),('10.42.2.10',49001))
    time.sleep(0.05)
"""
    packets = []
    events = {"hold_seconds": hold}
    stop = threading.Event()
    with (
        socket.socket(
            socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x0800)
        ) as capture,
        socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sink,
    ):
        capture.bind(("br2", 0))
        capture.settimeout(0.2)
        sink.bind(("10.42.2.10", 49001))
        thread = threading.Thread(
            target=receive, args=(capture, stop, packets), daemon=True
        )
        thread.start()
        master = converge(nodes)
        proc = sp.Popen([*ns, sys.executable, "-c", sender])
        try:
            try:
                wait(lambda: len(packets) >= 25, "initial UDP", proc)
            except TimeoutError:
                print(
                    run(*ns, "ip", "neigh"), run("bridge", "fdb", "show", "br", "br1")
                )
                for node in nodes.values():
                    exchange(node, "diagnose")
                raise
            assert converge(nodes) == master
            assert all(p[2] == master for p in packets)
            assert "00:00:5e:00:01:0a" in run(*ns, "ip", "neigh", "show", "10.42.1.1")
            if track:
                verify_tracking(nodes, packets, proc, evidence)
                return
            version = int(exchange(nodes[master], "replicated"))
            assert converge(nodes, version) == master
            failed = nodes.pop(master)
            start = time.monotonic()
            failed.kill()
            events.update(failed_node=master, failure=start)
            failed.wait(timeout=3)
            backup = converge(nodes, version)
            status_delay = time.monotonic() - start
            events.update(survivor=backup, healthy=start + status_delay)
            print("failover", backup, packets[-1], run(*ns, "ip", "neigh"))
            wait(lambda: packets[-1][2] == backup, "UDP failover", proc)
            first = next(p for p in packets if p[0] > start and p[2] == backup)
            print("failover_ms", round((first[0] - start) * 1000))
            print("status_ms", round(status_delay * 1000))
            assert first[0] - start <= 5, "gateway failover exceeded five seconds"
            assert status_delay <= 15, "HA status recovery exceeded fifteen seconds"
            updated = int(exchange(nodes[backup], "takeover"))
            assert updated > version
            for phase in ("outage", "rejoin"):
                if phase == "rejoin":
                    nodes[master] = launch(
                        root,
                        master,
                        evidence / f"node{master}-rejoin" if evidence else None,
                        interval=interval,
                    )
                assert converge(nodes, updated) == backup
                for node in nodes.values():
                    assert exchange(node, "inspect") == "inspected"
                run(*ns, "ip", "neigh", "flush", "to", "10.42.1.1")
                before = len(packets)
                wait(
                    lambda before=before: len(packets) > before + 10, "fresh ARP", proc
                )
                assert "00:00:5e:00:01:0a" in run(
                    *ns, "ip", "neigh", "show", "10.42.1.1"
                )
                events[phase] = time.monotonic()
                end = events[phase] + hold
                while True:
                    assert converge(nodes, updated, stable=True) == backup
                    assert time.monotonic() - packets[-1][0] < 1
                    if time.monotonic() >= end:
                        break
                    time.sleep(max(0, min(5, end - time.monotonic())))
                events[phase + "_end"] = time.monotonic()
            proc.kill()
            proc.wait()
            stop.set()
            thread.join(timeout=1)
            seq = {p[1] for p in packets}
            assert len(seq) == len(packets)
            assert all(p[2] == backup for p in packets if p[0] >= first[0])
            assert all(p[2] == master for p in packets if p[0] < first[0])
            # Exclude only the transition itself. A later outage shorter than
            # the status sampling interval must not pass unnoticed.
            for left, right in pairwise(packets):
                if right == first:
                    assert right[1] > left[1], (left, right)
                else:
                    assert right[1] == left[1] + 1, (left, right)
            if preempt:
                # After the UDP window, observe both directions without killing
                # the current master or applying a new shared configuration.
                events["preempt"] = time.monotonic()
                assert exchange(nodes[master], "preempt") == "preempting"
                wait(lambda: converge(nodes, updated) == master, "VRRP preemption")
                assert converge(nodes, updated, stable=True) == master
                events["preempt_end"] = time.monotonic()
            assert int(exchange(nodes[backup], "withdraw")) > updated
            for node in nodes.values():
                assert exchange(node, "removed") == "removed"
            events["withdrawn"] = time.monotonic()
            print(
                "PASS HA",
                len(seq),
                "received",
                max(seq) - min(seq) + 1 - len(seq),
                "missing",
            )
        finally:
            proc.kill()
            proc.wait()
            stop.set()
            thread.join(timeout=1)
            if evidence:
                if interval is not None:
                    events["interval_ms"] = interval
                (evidence / "events.json").write_text(
                    json.dumps(events, indent=2) + "\n"
                )
                with gzip.open(evidence / "udp.csv.gz", "wt", encoding="ascii") as log:
                    log.write("monotonic,sequence,node\n")
                    for timestamp, sequence, number in packets:
                        log.write(f"{timestamp},{sequence},{number}\n")


def verify_tracking(nodes, packets, proc, evidence):
    results = []
    for fault in ("link", "route", "bfd"):
        master = converge(nodes)
        standby = 5 - master
        assert packets[-1][2] == master
        port = f"r{master}p0"
        if fault == "bfd":
            run("tc", "qdisc", "add", "dev", port, "clsact")
        start = time.monotonic()
        if fault == "bfd":
            run("tc", "filter", "add", "dev", port, "egress", "protocol", "ip",
                "flower", "ip_proto", "udp", "dst_port", "3784", "action", "drop")
        else:
            exchange(nodes[master], fault + "-down")
        wait(lambda standby=standby: packets[-1][2] == standby, f"{fault} takeover", proc)
        first = next(p for p in packets if p[0] >= start and p[2] == standby)
        assert first[0] - start <= 5
        state = json.loads(exchange(nodes[master], "tracked"))
        assert state[0]["shutdown"] is True, state
        if fault == "bfd":
            run("tc", "qdisc", "del", "dev", port, "clsact")
        else:
            exchange(nodes[master], fault + "-up")
        restored = time.monotonic()
        time.sleep(1)
        assert json.loads(exchange(nodes[master], "tracked"))[0]["shutdown"] is True
        assert converge(nodes) == standby
        assert time.monotonic() - restored >= 2
        samples = [p for p in packets if p[0] >= first[0]]
        assert len(samples) >= 30 and all(p[2] == standby for p in samples)
        assert all(b[1] == a[1] + 1 for a, b in pairwise(samples))
        results.append({"fault": fault, "from": master, "to": standby,
                        "failure": start, "first": first, "ms": (first[0]-start)*1000,
                        "shutdown": state, "restored": restored, "joined": time.monotonic()})
        (evidence / "track.json").write_text(json.dumps(results, indent=2))
        print("PASS", fault, results[-1]["ms"], flush=True)


def ipv6_takeover(ns, nodes, master, evidence):
    # Timestamp on receipt, not after waiting for FRR status convergence.
    sender = """import itertools,socket,struct,time
s=socket.socket(socket.AF_INET6,socket.SOCK_DGRAM)
for i in itertools.count():
    s.sendto(b'HA6!'+struct.pack('!I',i),('2001:db8:2::10',49001))
    time.sleep(0.01)
"""
    standby = 5 - master
    events = {"failed_node": master, "survivor": standby}
    packets = []
    with (
        socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x86DD)) as capture,
        socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as sink,
    ):
        capture.bind(("br2", 0))
        capture.settimeout(0.2)
        sink.bind(("2001:db8:2::10", 49001))
        sink.settimeout(0.2)
        proc = sp.Popen([*ns, sys.executable, "-c", sender])
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                try:
                    packet = capture.recv(1500)
                except TimeoutError:
                    continue
                if packet[62:66] != b"HA6!":
                    continue
                node = packet[10]
                assert packet[21] == 63 and packet[6:12] == bytes([2, 0, 0, 0, node, 2])
                data, source = sink.recvfrom(1500)
                now = time.monotonic()
                assert data == packet[62:70] and source[0] == "2001:db8:1::10"
                seq = struct.unpack("!I", data[4:])[0]
                packets.append((now, seq, node))
                if len(packets) == 50:
                    assert all(p[2] == master for p in packets)
                    failed = nodes.pop(master)
                    events["failure"] = time.monotonic()
                    failed.kill()
                if node == standby:
                    events.setdefault("first", now)
                    if now - events["first"] >= 1:
                        events["end"] = now
                        break
            else:
                raise TimeoutError("IPv6 UDP takeover")
            failed.wait(timeout=3)
        finally:
            proc.kill()
            proc.wait()
            (evidence / "ipv6-events.json").write_text(json.dumps(events, indent=2))
            with gzip.open(evidence / "udp.csv.gz", "wt", encoding="ascii") as log:
                log.write("monotonic,sequence,node\n")
                for timestamp, sequence, number in packets:
                    log.write(f"{timestamp},{sequence},{number}\n")
    print("IPv6 failover_ms", 1000 * (events["first"] - events["failure"]))


def verify_ipv6(ns, nodes, evidence):
    vip = "2001:db8:1::1"
    run(*ns, "sysctl", "-qw", "net.ipv6.conf.eth0.disable_ipv6=0")
    run(*ns, "ip", "-6", "addr", "add", "2001:db8:1::10/64", "dev", "eth0", "nodad")
    run(*ns, "ip", "-6", "route", "add", "default", "via", vip)
    run("sysctl", "-qw", "net.ipv6.conf.br2.disable_ipv6=0")
    run("ip", "-6", "addr", "add", "2001:db8:2::10/64", "dev", "br2", "nodad")
    sender = """import socket,time
s=socket.socket(socket.AF_INET6,socket.SOCK_DGRAM)
for i in range(50):
    s.sendto(b'ARCA6'+bytes([i]),('2001:db8:2::10',49001))
    time.sleep(0.05)
"""
    try:
        master = converge(nodes)
        for phase in ("before", "after"):
            if phase == "after":
                ipv6_takeover(ns, nodes, master, evidence)
                assert converge(nodes) == 5 - master
            active = master if phase == "before" else 5 - master
            run(*ns, "ip", "-6", "neigh", "flush", "to", vip)
            with (
                socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x86DD)) as capture,
                socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as sink,
            ):
                capture.bind(("br2", 0))
                capture.settimeout(0.3)
                sink.bind(("2001:db8:2::10", 49001))
                sink.settimeout(0.3)
                run(*ns, sys.executable, "-c", sender)
                seq = []
                while True:
                    try:
                        packet = capture.recv(1500)
                    except TimeoutError:
                        break
                    if packet[62:67] == b"ARCA6":
                        assert packet[21] == 63 and packet[6:12] == bytes([2, 0, 0, 0, active, 2])
                        seq.append(packet[67])
                neighbor = run(*ns, "ip", "-6", "neigh", "show", "to", vip)
                assert "00:00:5e:00:02:0a" in neighbor and seq[-20:] == list(range(30, 50)), (neighbor, seq)
                for number in seq:
                    data, source = sink.recvfrom(1500)
                    assert data == b"ARCA6" + bytes([number]) and source[0] == "2001:db8:1::10"
                run(*ns, "ip", "-6", "neigh", "replace", vip, "lladdr", "00:00:5e:00:02:0a",
                    "nud", "probe", "dev", "eth0")
                wait(lambda: "REACHABLE" in run(*ns, "ip", "-6", "neigh", "show", "to", vip),
                     "unicast NDP confirmation")
                (evidence / f"{phase}.json").write_text(json.dumps(
                    {"router": active, "neighbor": neighbor, "sequence": seq,
                     "unicast": run(*ns, "ip", "-6", "neigh", "show", "to", vip)}))
                print("PASS IPv6 VRRP", phase, active, neighbor, len(seq))
        survivor = nodes[5-master]
        assert int(exchange(survivor, "withdraw")) > 1
        assert exchange(survivor, "removed") == "removed"
        print("PASS IPv6 VRRP withdrawal")
    except Exception:
        for p in nodes.values():
            exchange(p, "diagnose")
        raise


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("package", type=Path)
    parser.add_argument("--node", type=int, choices=(2, 3))
    parser.add_argument("--quorum", action="store_true")
    parser.add_argument("--ipv6", action="store_true")
    parser.add_argument("--preempt", action="store_true", help="exercise a live role reversal after IPv4 rejoin")
    parser.add_argument("--impair", action="store_true", help="add 25 ms delay and 2%% netem loss on majority links")
    parser.add_argument("--track-test", type=int, nargs="?", const=100, choices=(50, 100),
                        metavar="BFD_MS", help="exercise link, route and BFD failures (50 or 100 ms BFD)")
    parser.add_argument("--hold", type=int, default=5)
    parser.add_argument("--interval-ms", type=int, help="VRRPv3 advertisement interval")
    parser.add_argument("--etcd", type=Path, default=Path("/usr/bin/etcd"))
    parser.add_argument(
        "--evidence-dir", type=Path, help="new private directory outside lab mounts"
    )
    args = parser.parse_args()
    if args.preempt and (args.node or args.ipv6 or args.quorum or args.track_test or not args.evidence_dir):
        parser.error("--preempt requires the IPv4 failover lab with --evidence-dir")
    if args.ipv6 and (args.quorum or args.track_test or not args.evidence_dir):
        parser.error("--ipv6 requires --evidence-dir without --quorum or --track-test")
    if args.impair and not args.quorum:
        parser.error("--impair requires --quorum")
    if args.track_test and (args.quorum or not args.evidence_dir or not args.interval_ms):
        parser.error("--track-test requires --evidence-dir and --interval-ms without --quorum")
    if args.interval_ms is not None and (
        args.quorum or not 10 <= args.interval_ms <= 40950 or args.interval_ms % 10
    ):
        parser.error("--interval-ms requires failover mode and 10-40950 in steps of 10")
    if args.hold < 1:
        parser.error("--hold must be positive")
    root = args.package.resolve()
    evidence = args.evidence_dir.absolute() if args.evidence_dir else None
    if args.node:
        router(root, args.node, evidence, args.quorum, args.interval_ms, args.track_test, args.ipv6)
        return
    etcd = args.etcd.resolve()
    lock = lab["isolate"]()
    if evidence:
        evidence.mkdir(mode=0o700)
        (evidence / "etcd-version.txt").write_text(run(etcd, "--version") + "\n")
        Path("etcd.log").symlink_to(evidence / "etcd.log")
    for i in range(3):
        run("ip", "link", "add", f"br{i}", "type", "bridge", "mcast_snooping", "0")
        # Do not inherit the lowest port MAC: removing a router would
        # otherwise change the etcd endpoint's MAC mid-session.
        run("ip", "link", "set", f"br{i}", "address", f"02:00:00:ff:00:0{i}", "up")
    run("ip", "addr", "add", "10.99.0.1/24", "dev", "br0")
    if args.quorum:
        if not evidence:
            parser.error("--quorum requires --evidence-dir")
        from ha_quorum import verify_quorum

        verify_quorum(
            etcd, quorum_endpoints, root, evidence, launch, client, converge, exchange,
            impair=args.impair,
        )
        os.close(lock)
        return
    with open("etcd.log", "w") as log:
        store = sp.Popen(
            [
                etcd,
                "--listen-client-urls",
                endpoint,
                "--advertise-client-urls",
                endpoint,
                "--data-dir",
                "/run/lab/db",
            ],
            stdout=log,
            stderr=sp.STDOUT,
        )
    wait(lambda: "2379" in run("ss", "-ltn"), "etcd", store)
    if args.track_test:
        peers = lab["start_frr"]("bfdd")
        for node in (2, 3):
            run("vtysh", "-c", "configure terminal", "-c", "bfd",
                "-c", f"peer 10.99.0.{node}", "-c", f"receive-interval {args.track_test}",
                "-c", f"transmit-interval {args.track_test}", "-c", "detect-multiplier 3",
                "-c", "no shutdown")
        assert all(p.poll() is None for p in peers)
    nodes = {
        i: launch(root, i, evidence / f"node{i}" if evidence else None, interval=args.interval_ms,
                  track=args.track_test, ipv6=args.ipv6)
        for i in (2, 3)
    }
    ce, ns = client()
    if args.ipv6:
        verify_ipv6(ns, nodes, evidence)
    else:
        verify(ns, root, nodes, args.hold, evidence, args.interval_ms, args.track_test, args.preempt)
    assert ce.poll() is None
    os.close(lock)


if __name__ == "__main__":
    main()
