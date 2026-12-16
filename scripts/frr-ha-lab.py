"""Isolated two-router FRR IPv6 VRRP, neighbor learning and BGP GR trial."""

import argparse
import json
import os
import runpy
import subprocess as sp
import sys
import time
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, wait = lab["run"], lab["wait"]
vip = "2001:db8:42::1"
prefix = "198.51.100.3/32"


def configure(*commands):
    run("vtysh", "-c", "configure terminal", *(arg for cmd in commands for arg in ("-c", cmd)))


def bgp(n):
    configure(
        f"router bgp {65000+n}", f"bgp router-id 192.0.2.{n}",
        "no bgp ebgp-requires-policy", "bgp graceful-restart",
        "bgp graceful-restart select-defer-time 2",
        f"neighbor 192.0.2.{5-n} remote-as {65005-n}",
        "address-family ipv4 unicast", f"network 198.51.100.{n}/32",
    )


def node(n):
    lock = lab["isolate"](f"frr-ha-{n}.lock")
    print("links", flush=True)
    assert input() == "start"
    run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=0",
        "net.ipv6.conf.lan.disable_ipv6=0", "net.ipv6.conf.default.accept_dad=0",
        "net.ipv6.conf.lan.accept_dad=0")
    run("ip", "link", "set", "lan", "up")
    run("ip", "addr", "add", f"192.0.2.{n}/24", "dev", "lan")
    run("ip", "addr", "add", f"198.51.100.{n}/32", "dev", "lo")
    run("ip", "-6", "addr", "add", f"2001:db8:42::{n}/64", "dev", "lan", "nodad")
    run("ip", "link", "add", "vip6", "link", "lan", "type", "macvlan", "mode", "bridge")
    run("ip", "link", "set", "vip6", "addrgenmode", "random")
    run("ip", "link", "set", "vip6", "address", "00:00:5e:00:02:0a")
    run("ip", "-6", "addr", "add", vip + "/128", "dev", "vip6", "nodad")
    run("ip", "link", "set", "vip6", "up")
    procs = lab["start_frr"]("vrrpd")
    daemon = next(p for p in procs if Path(p.args[0]).name == "bgpd")
    configure("interface lan", "vrrp 10 version 3", "vrrp 10 priority 110",
              "vrrp 10 advertisement-interval 100", "vrrp 10 ipv6 " + vip)
    bgp(n)
    print("ready", flush=True)
    for line in sys.stdin:
        cmd = line.strip()
        if cmd == "stop":
            daemon.kill()
            daemon.wait(timeout=3)
            print("stopped", flush=True)
        elif cmd == "restart":
            Path("/run/frr/bgpd.vty").unlink(missing_ok=True)
            daemon = sp.Popen(daemon.args, stdout=sys.stderr)
            wait(Path("/run/frr/bgpd.vty").exists, "new bgpd", daemon)
            bgp(n)
            print("ready", flush=True)
        elif cmd == "vrrp":
            print(json.dumps(json.loads(run("vtysh", "-c", "show vrrp json"))), flush=True)
        elif cmd == "path":
            path = json.loads(run("vtysh", "-c", f"show bgp ipv4 unicast {prefix} json"))
            route = run("ip", "route", "show", "exact", prefix)
            print(json.dumps({"bgp": path, "fib": route}), flush=True)
    os.close(lock)


def ask(proc, command):
    print(command, file=proc.stdin, flush=True)
    line = proc.stdout.readline()
    if not line:
        raise RuntimeError(f"node exited during {command}")
    return line.strip()


def launch(n):
    p = sp.Popen(["unshare", "-nm", "--propagation", "private", "-pf", "--kill-child",
                  "--mount-proc", sys.executable, "-u", Path(__file__).resolve(), "--node", str(n)],
                 stdin=sp.PIPE, stdout=sp.PIPE, text=True)
    assert p.stdout.readline().strip() == "links"
    run("ip", "link", "add", f"r{n}", "type", "veth", "peer", "name", "lan", "netns", str(p.pid))
    run("ip", "link", "set", f"r{n}", "master", "br0", "up")
    assert ask(p, "start") == "ready"
    return p


def main(directory):
    lock = lab["isolate"]()
    directory.mkdir(mode=0o700)
    run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=0")
    run("ip", "link", "add", "br0", "type", "bridge", "mcast_snooping", "0")
    run("ip", "link", "set", "br0", "up")
    run("ip", "-6", "addr", "add", "2001:db8:42::10/64", "dev", "br0", "nodad")
    nodes = {n: launch(n) for n in (2, 3)}

    def snapshot(name, value):
        (directory / (name + ".json")).write_text(json.dumps(value, indent=2))

    def route(phase, stale):
        result = json.loads(ask(nodes[2], "path"))
        snapshot(phase, result)
        paths = result["bgp"].get("paths", [])
        return ("via 192.0.2.3" in result["fib"] and len(paths) == 1
                and paths[0].get("stale", False) is stale)

    wait(lambda: route("before", False), "initial BGP route")
    assert ask(nodes[3], "stop") == "stopped"
    wait(lambda: route("during", True), "stale path retained in FIB")
    time.sleep(1)
    assert route("held", True)
    assert ask(nodes[3], "restart") == "ready"
    wait(lambda: route("after", False), "fresh path after GR")
    print("PASS BGP GR: fresh -> stale in Linux FIB -> fresh", flush=True)

    def roles():
        states = {n: json.loads(ask(proc, "vrrp"))[0] for n, proc in nodes.items()}
        snapshot("roles" if len(nodes) == 2 else "survivor", states)
        return {n: group["v6"]["status"].lower() for n, group in states.items()}

    wait(lambda: sorted(roles().values()) == ["backup", "master"], "IPv6 VRRP election")
    master = next(n for n, role in roles().items() if role == "master")
    for phase in ("before", "after"):
        if phase == "after":
            old = nodes.pop(master)
            old.kill()
            old.wait(timeout=3)
            wait(lambda: roles() == {5-master: "master"}, "IPv6 takeover")
        run("ip", "-6", "neigh", "flush", "to", vip)
        run("ping", "-6", "-c", "3", "-i", "0.2", "-W", "1", vip)
        entry = run("ip", "-6", "neigh", "show", "to", vip)
        assert "00:00:5e:00:02:0a" in entry, entry
        snapshot(phase + "-ndp", entry)
    print("PASS IPv6 VRRP and fresh NDP", master, "->", 5-master)
    os.close(lock)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--node", type=int, choices=(2, 3))
    mode.add_argument("--evidence-dir", type=Path)
    args = parser.parse_args()
    if args.node:
        node(args.node)
    else:
        main(args.evidence_dir.absolute())
