"""TestCoreLab: three isolated FRR routers connected by two veth links."""

import grp
import json
import os
from pathlib import Path
import subprocess as sp
import sys
import time


def run(*args):
    return sp.run(args, check=True, text=True, stdout=sp.PIPE, timeout=10).stdout


def wait_for(check, what, timeout=45):
    deadline = time.monotonic() + timeout
    while not check():
        if time.monotonic() >= deadline:
            raise TimeoutError(what)
        time.sleep(0.25)


def router():
    for path in ("/run/frr", "/etc/frr", "/var/log/frr", "/var/tmp/frr"):
        if path == "/var/tmp/frr" and not Path(path).is_dir():
            continue
        run("mount", "-t", "tmpfs", "tmpfs", path)
        os.chown(path, 0, grp.getgrnam("frr").gr_gid)
        os.chmod(path, 0o770)
    Path("/etc/frr/vtysh.conf").touch()
    Path("/var/log/frr/frr.log").touch(mode=0o660)
    os.chown("/var/log/frr/frr.log", 0, grp.getgrnam("frr").gr_gid)
    os.chmod("/var/log/frr/frr.log", 0o660)
    run("ip", "link", "set", "lo", "up")
    run("sysctl", "-qw", "net.ipv4.ip_forward=1", "net.mpls.platform_labels=100000")
    print("ready", flush=True)
    Path("/etc/frr/frr.conf").write_text(json.loads(input()))
    daemons = []
    for name in ("zebra", "isisd", "ldpd"):
        daemons.append(sp.Popen(["/usr/lib/frr/" + name, "-P", "0", "-f", "/dev/null"],
                                stdin=sp.DEVNULL, stdout=sys.stderr))
        wait_for(lambda: Path(f"/run/frr/{name}.vty").exists(), name, 5)
    run("vtysh", "-f", "/etc/frr/frr.conf")
    print("configured", flush=True)
    sys.stdin.read()


if "--router" in sys.argv:
    if os.getppid() != 1 or not Path("/run/arca-core-private").exists():
        sys.exit("use TestCoreLab")
    router()
    sys.exit()

if os.getpid() != 1:
    sys.exit("use TestCoreLab")
configs = json.load(sys.stdin)
run("mount", "-t", "tmpfs", "tmpfs", "/run")
for directory in ("frr", "arca-core-private"):
    Path("/run", directory).mkdir()
nodes = [sp.Popen(["unshare", "--net", "--mount", "--propagation", "private",
                   sys.executable, __file__, "--router"], text=True, stdin=sp.PIPE,
                  stdout=sp.PIPE) for _ in configs]


def ns(i, *args):
    return run("nsenter", "-t", str(nodes[i].pid), "-m", "-n", *args)


def show(i, command):
    return ns(i, "vtysh", "-c", "show " + command)


for i, node in enumerate(nodes):
    assert node.stdout.readline().strip() == "ready"
    ns(i, "ip", "link", "add", "ge0-0-2", "type", "dummy")
    ns(i, "ip", "addr", "add", f"192.0.2.{i+1}/32", "dev", "ge0-0-2")
    ns(i, "ip", "link", "set", "ge0-0-2", "up")
for link, subnet in enumerate((12, 23)):
    run("ip", "link", "add", "left", "type", "veth", "peer", "name", "right")
    for side, dev in enumerate(("left", "right")):
        i = link + side
        name = "ge0-0-1" if i == 1 and link == 1 else "ge0-0-0"
        run("ip", "link", "set", dev, "netns", str(nodes[i].pid))
        ns(i, "ip", "link", "set", dev, "name", name)
        ns(i, "ip", "addr", "add", f"10.0.{subnet}.{side+1}/30", "dev", name)
        ns(i, "ip", "link", "set", name, "up")
        ns(i, "sysctl", "-qw", f"net.mpls.conf.{name}.input=1")
for node, config in zip(nodes, configs):
    print(json.dumps(config), file=node.stdin, flush=True)
for node in nodes:
    assert node.stdout.readline().strip() == "configured"
try:
    wait_for(lambda: "192.0.2.3/32" in show(0, "ip route isis") and
             "192.0.2.1/32" in show(2, "ip route isis"), "IS-IS convergence")
    print("PASS IS-IS reachability")
    for src, dst in ((0, 2), (2, 0)):
        target = f"192.0.2.{dst+1}"
        wait_for(lambda: "encap mpls" in ns(src, "ip", "route", "show", target), "LDP label push")
        print(ns(src, "ip", "route", "show", target))
        replies = ns(src, "ping", "-I", f"192.0.2.{src+1}", "-c3", "-W1", target)
        assert "3 received" in replies, replies
        print(replies)
finally:
    for i in range(3):
        for command in ("isis neighbor", "ip route isis", "mpls ldp neighbor", "mpls table"):
            print(i, command, show(i, command))
        print(ns(i, "ip", "-f", "mpls", "route"))
