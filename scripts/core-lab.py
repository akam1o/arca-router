"""TestCoreLab: three isolated FRR routers connected by two veth links."""

import fcntl
import grp
import json
import os
import re
import subprocess as sp
import sys
import time
from pathlib import Path

if not __debug__:
    sys.exit("TestCoreLab requires Python assertions; remove -O and unset PYTHONOPTIMIZE")

vpp_transit = os.getenv("ARCA_CORE_VPP") == "1"
vpn = os.getenv("ARCA_CORE_VPN") == "1"
vpp_pe = os.getenv("ARCA_CORE_PE") == "1"
if vpp_pe and not (vpn and vpp_transit):
    sys.exit("ARCA_CORE_PE requires both ARCA_CORE_VPP and ARCA_CORE_VPN")


def run(*args):
    return sp.run(args, check=True, text=True, stdout=sp.PIPE, timeout=10).stdout


def wait_for(check, what, timeout=45):
    deadline = time.monotonic() + timeout
    while not check():
        if time.monotonic() >= deadline:
            raise TimeoutError(what)
        time.sleep(0.25)


def start_vpp(index):
    # Test a matching linux_nl backport only inside this private mount namespace.
    plugin = os.getenv("ARCA_CORE_LINUX_NL")
    if plugin:
        run("mount", "--bind", plugin, "/usr/lib/x86_64-linux-gnu/vpp_plugins/linux_nl_plugin.so")
    for path in ("/dev/shm", "/tmp", "/run/vpp"):
        run("mount", "-t", "tmpfs", "tmpfs", path)
    run("mount", "-t", "sysfs", "sysfs", "/sys")
    conf = Path("/run/vpp/startup.conf")
    conf.write_text("""unix { nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }
api-segment { prefix corelab }
socksvr { socket-name /run/vpp/api.sock }
statseg { socket-name /run/vpp/stats.sock }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } plugin linux_nl_plugin.so { enable } }
linux-cp { lcp-sync }
""")
    vpp = sp.Popen(["vpp", "-c", conf], stdin=sp.DEVNULL, stdout=sys.stderr)
    wait_for(lambda: Path("/run/vpp/api.sock").exists(), "VPP API", 10)
    sp.run([sys.argv[1], "-test.run", "^TestCoreLab$"], check=True, stdout=sys.stderr,
           env=dict(os.environ, ARCA_CORE_SETUP="1", ARCA_CORE_ID=str(index+1)), timeout=25)
    return vpp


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
    index, config = json.loads(input())
    Path("/etc/frr/frr.conf").write_text(config)
    daemons = []
    if vpp_pe or (vpp_transit and index == 1):
        daemons.append(start_vpp(index))
        run("sysctl", "-qw", "net.ipv4.ip_forward=0", "net.ipv4.conf.all.arp_announce=2")
    services = ["zebra", "isisd", "ldpd"]
    if vpn and index != 1:
        services.append("bgpd")
        run("sysctl", "-qw", f"net.ipv6.conf.all.forwarding={int(not vpp_pe)}", "net.ipv4.tcp_l3mdev_accept=1")
    for name in services:
        daemons.append(sp.Popen(["/usr/lib/frr/" + name, "-P", "0", "-f", "/dev/null"],
                                stdin=sp.DEVNULL, stdout=sys.stderr))
        wait_for(Path(f"/run/frr/{name}.vty").exists, name, 5)
    run("vtysh", "-f", "/etc/frr/frr.conf")
    def start_sync():
        return sp.Popen([sys.argv[1], "-test.run", "^TestCoreLab$"],
                        env=dict(os.environ, ARCA_CORE_SYNC="1", ARCA_CORE_ID=str(index+1)),
                        stdin=sp.DEVNULL, stdout=sys.stderr)

    if vpp_pe and index != 1:
        worker = start_sync()
    print("configured", flush=True)
    for command in sys.stdin:
        if vpp_pe and index != 1 and command.strip() == "restart":
            assert worker.poll() is None
            worker.terminate()
            worker.wait(timeout=10)
            worker = start_sync()
            print("restarted", flush=True)


if "--router" in sys.argv:
    if os.getppid() != 1 or not Path("/run/arca-core-private").exists():
        sys.exit("use TestCoreLab")
    router()
    sys.exit()

if os.getpid() != 1:
    sys.exit("use TestCoreLab")
# The routers have private network and mount namespaces, but share host RAM.
# Acquire the lock before replacing /run with the lab's private tmpfs.
lab_lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
try:
    fcntl.flock(lab_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit("another core lab is already running on this host")
configs = json.load(sys.stdin)
run("mount", "-t", "tmpfs", "tmpfs", "/run")
for directory in ("frr", "vpp", "arca-core-private"):
    Path("/run", directory).mkdir()
nodes = [sp.Popen(["unshare", "--net", "--mount", "--propagation", "private",
                   sys.executable, __file__, sys.argv[1], "--router"], text=True, stdin=sp.PIPE,
                  stdout=sp.PIPE) for _ in configs]


def ns(i, *args):
    return run("nsenter", "-t", str(nodes[i].pid), "-m", "-n", *args)


def show(i, command):
    return ns(i, "vtysh", "-c", "show " + command)


customers = {}


def customer(i, tenant, *args):
    return run("nsenter", "-t", str(customers[i, tenant].pid), "-n", *args)


def add_customer(i, tenant, vrf):
    proc = sp.Popen(["unshare", "-n", "cat"], stdin=sp.PIPE, stdout=sp.PIPE, text=True)
    print("ready", file=proc.stdin, flush=True)
    assert proc.stdout.readline().strip() == "ready"
    customers[i, tenant] = proc
    name = f"wire{tenant+3}" if vpp_pe else f"ge0-0-{tenant+3}"
    ns(i, "ip", "link", "add", vrf, "type", "vrf", "table", str((i+1)*100+tenant))
    ns(i, "ip", "link", "set", vrf, "up")
    ns(i, "ip", "link", "add", name, "type", "veth", "peer", "name", "ce")
    ns(i, "ip", "link", "set", "ce", "netns", str(proc.pid))
    if not vpp_pe:
        ns(i, "ip", "link", "set", name, "master", vrf)
    ns(i, "ip", "link", "set", name, "up")
    customer(i, tenant, "ip", "link", "set", "ce", "up")
    if vpp_pe:
        customer(i, tenant, "ethtool", "-K", "ce", "tx", "off")
    ttl = 64 + 64*tenant
    customer(i, tenant, "sysctl", "-qw", f"net.ipv4.ip_default_ttl={ttl}", f"net.ipv6.conf.ce.hop_limit={ttl}")
    for base, mask in ((f"10.100.{i+1}.", "/24"), (f"2001:db8:{i+1}::", "/64")):
        opts = ["nodad"] if ":" in base else []
        if not vpp_pe:
            ns(i, "ip", "addr", "add", base+"1"+mask, "dev", name, *opts)
        customer(i, tenant, "ip", "addr", "add", base+"2"+mask, "dev", "ce", *opts)
        customer(i, tenant, "ip", "route", "add", "default", "via", base+"1")


def vpn_imports(i):
    return tuple(sum(line.strip() == prefix for line in
                     ns(i, "vppctl", "-s", "/run/vpp/cli", "show", family, "fib").splitlines())
                 for family, prefix in (("ip", f"10.100.{3-i}.0/24"), ("ip6", f"2001:db8:{3-i}::/64")))


def verify_policy():
    # Change only BLUE on the left PE. The identically addressed RED
    # destination must never become a fallback for BLUE.
    def set_import(enable):
        args = ["vtysh", "-c", "configure terminal", "-c", "router bgp 65000 vrf BLUE"]
        for family in ("ipv4", "ipv6"):
            args += ["-c", f"address-family {family} unicast", "-c",
                     "import vpn" if enable else "no import vpn", "-c", "exit-address-family"]
        ns(0, *args)

    set_import(False)
    wait_for(lambda: vpn_imports(0) == (1, 1), "withdraw BLUE only")
    for addr in ("10.100.3.2", "2001:db8:3::2"):
        try:
            customer(0, 0, "ping", "-c2", "-W1", addr)
        except sp.CalledProcessError as err:
            assert err.returncode == 1 and "0 received" in err.stdout, err.stdout
        else:
            raise AssertionError(f"BLUE reached {addr} without a matching import")
        replies = customer(0, 1, "ping", "-c3", "-W1", addr)
        assert "3 received" in replies and replies.count("ttl=126") == 3, replies
    print("PASS BLUE isolated while RED continues forwarding")
    set_import(True)
    wait_for(lambda: vpn_imports(0) == (2, 2), "restore BLUE")
    print("PASS BLUE dual-stack imports restored")


def verify_vpn():
    before = {}
    for i in (0, 2):
        for vrf in ("BLUE", "RED"):
            for family, prefix in (("ip", f"10.100.{3-i}.0/24"), ("ipv6", f"2001:db8:{3-i}::/64")):
                wait_for(lambda prefix=prefix, i=i, cmd=f"{family} route vrf {vrf} bgp": prefix in show(i, cmd),
                         f"{vrf} {prefix}", 75)
        if vpp_pe:
            wait_for(lambda i=i: vpn_imports(i) == (2, 2), "VPP dual-stack VPN import")
            table = json.loads(show(i, "mpls table json"))
            services = {int(k) for k, row in table.items() if any(
                nh["type"] == "BGP" and nh.get("interface") in ("BLUE", "RED") for nh in row["nexthops"])}
            assert len(services) == 4, table
            wait_for(lambda services=services, i=i: services <= transit_counts(i).keys(), "VPP service labels")
            counts = transit_counts(i)
            before[i] = {label: counts[label] for label in services}
            for tenant in (0, 1):
                for addr in (f"10.100.{i+1}.1", f"2001:db8:{i+1}::1"):
                    customer(i, tenant, "ping", "-c2", "-W1", addr)
    for i in (0, 2):
        for tenant in (0, 1):
            for addr in (f"10.100.{3-i}.2", f"2001:db8:{3-i}::2"):
                replies = customer(i, tenant, "ping", "-c3", "-W1", addr)
                assert "3 received" in replies, replies
                # Identical addresses: distinguish the responding customer by
                # its independently configured initial TTL / hop limit.
                ttls = [int(t) for t in re.findall(r"ttl=(\d+)", replies)]
                assert len(ttls) == 3 and all(60+64*tenant <= t <= 64+64*tenant for t in ttls), replies
                print("PASS VRF", i, tenant, addr, ttls)
    for i, counts in before.items():
        after = transit_counts(i)
        delta = {k: after[k]-v for k, v in counts.items()}
        assert all(n >= 6 for n in delta.values()), delta
        print("PASS VPP VPN service label counters", i, delta)


def labels():
    result = []
    for src, dst in ((0, 2), (2, 0)):
        route = ns(src, "ip", "route", "show", f"192.0.2.{dst+1}")
        match = re.search(r"encap mpls\s+(\d+)", route)
        if not match:
            return []
        result.append(int(match[1]))
    return result


def transit_counts(i=1):
    fib = ns(i, "vppctl", "-s", "/run/vpp/cli", "show", "mpls", "fib")
    return {int(label): int(packets) for label, packets in re.findall(
        r"(?m)^(\d+):eos/[^\n]*\n(?:(?:[ \t][^\n]*)?\n)*?[ \t]+[^\n]*proto:mpls[^\n]*to:\[(\d+):", fib)}


def check_forwarding():
    start = time.monotonic()
    # LDP may back off while IS-IS is still restoring transport reachability.
    wait_for(labels, "LDP label push in both directions", 135)
    stack = labels()
    print("LDP labels", stack)
    if vpp_transit:
        wait_for(lambda: set(stack) <= transit_counts().keys(), "VPP MPLS FIB convergence")
        before = transit_counts()
        print("Label convergence in seconds", round(time.monotonic() - start, 2))
    else:
        wait_for(lambda: all(re.search(rf"^{label} via inet ", ns(1, "ip", "-f", "mpls", "route"), re.MULTILINE)
                             for label in stack), "Linux MPLS FIB convergence")
    for src, dst in ((0, 2), (2, 0)):
        target = f"192.0.2.{dst+1}"
        replies = ns(src, "ping", "-I", f"192.0.2.{src+1}", "-c3", "-W1", target)
        assert "3 received" in replies, replies
        print(replies)
    if vpp_transit:
        after = transit_counts()
        assert all(after[label] - before[label] >= 6 for label in stack), (before, after)
        print("PASS VPP MPLS packet counters", before, after)
    return stack


for i, node in enumerate(nodes):
    assert node.stdout.readline().strip() == "ready"
    if vpp_pe or (vpp_transit and i == 1):
        ns(i, "ip", "link", "add", "wire2", "type", "dummy")
        ns(i, "ip", "link", "set", "wire2", "up")
    else:
        ns(i, "ip", "link", "add", "ge0-0-2", "type", "dummy")
        ns(i, "ip", "addr", "add", f"192.0.2.{i+1}/32", "dev", "ge0-0-2")
        ns(i, "ip", "link", "set", "ge0-0-2", "up")
    if vpn and i != 1:
        for tenant, vrf in enumerate(("BLUE", "RED")):
            add_customer(i, tenant, vrf)
for link, subnet in enumerate((12, 23)):
    run("ip", "link", "add", "left", "type", "veth", "peer", "name", "right")
    for side, dev in enumerate(("left", "right")):
        i = link + side
        name = "ge0-0-1" if i == 1 and link == 1 else "ge0-0-0"
        if vpp_pe or (vpp_transit and i == 1):
            name = f"wire{link if i == 1 else 0}"
        run("ip", "link", "set", dev, "netns", str(nodes[i].pid))
        ns(i, "ip", "link", "set", dev, "name", name)
        if vpp_transit:
            # AF_PACKET sees veth packets before hardware checksum completion.
            ns(i, "ethtool", "-K", name, "tx", "off")
        if vpp_pe or (vpp_transit and i == 1):
            ns(i, "ip", "link", "set", name, "up")
            continue
        ns(i, "ip", "addr", "add", f"10.0.{subnet}.{side+1}/30", "dev", name)
        ns(i, "ip", "link", "set", name, "up")
        ns(i, "sysctl", "-qw", f"net.mpls.conf.{name}.input=1")
for i, (node, config) in enumerate(zip(nodes, configs)):
    print(json.dumps([i, config]), file=node.stdin, flush=True)
for node in nodes:
    assert node.stdout.readline().strip() == "configured"
try:
    wait_for(lambda: "192.0.2.3/32" in show(0, "ip route isis") and
             "192.0.2.1/32" in show(2, "ip route isis"), "IS-IS convergence")
    print("PASS IS-IS reachability")
    initial = check_forwarding()
    if vpn:
        verify_vpn()
    if vpp_transit:
        link_name = "wire0" if vpp_pe else "ge0-0-0"
        ns(2, "ip", "link", "set", link_name, "down")
        wait_for(lambda: "192.0.2.3/32" not in show(0, "ip route isis") and
                 initial[0] not in transit_counts(), "withdrawal of remote path and label", 65)
        print("PASS route and transit label withdrawal")
        if vpp_pe:
            wait_for(lambda: vpn_imports(0) == (0, 0), "VPP VPN withdrawal", 45)
            print("PASS both VRFs withdrew IPv4 and IPv6 remote prefixes")
        ns(2, "ip", "link", "set", link_name, "up")
        check_forwarding()
        if vpn:
            verify_vpn()
        print("PASS link recovery")
        if vpp_pe:
            verify_policy()
            for i in (0, 2):
                print("restart", file=nodes[i].stdin, flush=True)
                assert nodes[i].stdout.readline().strip() == "restarted"
            verify_policy()
            verify_vpn()
            print("PASS reconciliation worker restart")
finally:
    if vpp_transit:
        for command in ("show interface", "show lcp", "show errors", "show mpls fib", "show ip fib"):
            print(ns(1, "vppctl", "-s", "/run/vpp/cli", *command.split()))
        print(ns(1, "ip", "-br", "address"))
    for i in range(3):
        for command in ("isis neighbor", "ip route isis", "mpls ldp discovery", "mpls ldp neighbor", "mpls table"):
            print(i, command, show(i, command))
        print(ns(i, "ip", "-f", "mpls", "route"))
        if vpn and i != 1:
            if vpp_pe:
                for command in ("show mpls fib", "show ip fib", "show ip6 fib", "show errors"):
                    print(i, ns(i, "vppctl", "-s", "/run/vpp/cli", *command.split()))
            for command in ("running-config", "bgp summary", "bgp ipv4 vpn", "bgp ipv6 vpn", "ip route vrf BLUE", "ipv6 route vrf BLUE",
                            "mpls table json", "ipv6 route vrf BLUE bgp json", "bgp ipv6 vpn json", "bgp ipv4 vpn json"):
                print(i, command, show(i, command))
