"""Exercise two overlapping dual-stack EVPN gateways across routerd SIGKILL."""

import argparse
import contextlib
import hashlib
import json
import os
import runpy
import signal
import subprocess as sp
import time
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, cli = (lab[name] for name in ("run", "cli"))


def configure():
    token = lab["prepare"]()
    with Path("hardware.yaml").open("a") as hw:
        hw.writelines(
            f"  - name: ge-0/0/{port - 1}\n    pci: '0000:0{port}:00.0'\n    driver: af_packet\n"
            for port in (3, 4, 5)
        )
    config = """set system host-name managed-irb
set routing-options autonomous-system 65000
set interfaces ge-0/0/4 unit 0 family inet address 192.0.2.1/24
"""
    for index, name in enumerate(("BLUE", "RED")):
        l2 = 11001 + index
        l3 = 20010 + index
        config += f"""set interfaces ge-0/0/{index} description {name}
set interfaces ge-0/0/{index + 2} unit 0 family inet address 172.23.2.1/24
set interfaces ge-0/0/{index + 2} unit 0 family inet6 address 2001:db8:2::1/64
set routing-instances {name} instance-type vrf
set routing-instances {name} route-distinguisher 65000:{l3}
set routing-instances {name} interface ge-0/0/{index + 2}
set protocols evpn vni {l2} type l2
set protocols evpn vni {l2} bridge-domain {name}
set protocols evpn vni {l2} access-interface ge-0/0/{index}
set protocols evpn vni {l2} gateway-address 172.23.1.1/24
set protocols evpn vni {l2} gateway-address-v6 2001:db8:1::1/64
set protocols evpn vni {l3} type l3
"""
        for vni in (l2, l3):
            config += f"""set protocols evpn vni {vni} routing-instance {name}
set protocols evpn vni {vni} source-interface ge-0/0/4
set protocols evpn vni {vni} source-address 192.0.2.1
"""
    Path("router.conf").write_text(config)
    return token


def snapshot():
    links = {
        i["ifname"]: i["ifindex"]
        for i in json.loads(run("ip", "-j", "link"))
        if i["ifname"].startswith(("arb", "arv", "ara"))
    }
    for vni in (11001, 11002, 20010, 20011):
        assert f"arb{vni}" in links and f"arv{vni}" in links, links
    return links


def probe(nodes, phase):
    for family, prefix in (("ip", "172.23.1.0/24"), ("ip6", "2001:db8:1::/64")):
        assert prefix not in cli(f"show {family} fib table 0")
        for table in (20010, 20011):
            fib = cli(f"show {family} fib table {table}")
            assert prefix in fib, fib
    for i, node in enumerate(nodes[:2]):
        ns = ["nsenter", "-t", str(node.pid), "-n"]
        run(*ns, "ip", "neigh", "flush", "dev", "edge")
        for addr in ("172.23.1.1", "2001:db8:1::1"):
            result = run(*ns, "ping", "-c", "3", "-i", "0.2", "-W", "1", addr)
            assert "3 packets transmitted, 3 received" in result, result
        neighbors = run(*ns, "ip", "neigh", "show", "dev", "edge")
        key = f"gateway/{11001 + i}/172.23.1.1/24"
        mac = "02:" + hashlib.sha256(key.encode()).digest()[:5].hex(":")
        assert neighbors.count(mac) == 2, neighbors
        print(phase, i, neighbors)
        # Each tenant has its own routed endpoint. A positive control for
        # every negative target prevents a disconnected CE from passing.
        for prefix in ("172.23.2.", "2001:db8:2::"):
            target = prefix + str(11 + i)
            run(*ns, "ping", "-c", "2", "-W", "1", target)
            result = run(*ns, "ping", "-c", "3", "-i", "0.2", "-W", "1", target)
            assert result.count("ttl=63") == 3, result
        for target in (f"172.23.2.{12 - i}", f"2001:db8:2::{12 - i}"):
            result = sp.run(
                [*ns, "ping", "-c", "1", "-W", "1", target],
                check=False,
                capture_output=True,
                text=True,
                timeout=5,
            )
            assert result.returncode == 1 and "0 received" in result.stdout, result


@contextlib.contextmanager
def previous_packages(frr_root, vpp_root):
    # The caller has already made this mount namespace recursively private.
    # Use the packaged absolute paths, including the tools routerd invokes.
    lib = Path("usr/lib/x86_64-linux-gnu")
    with contextlib.ExitStack() as stack:
        for root, paths in (
            (frr_root, ["usr/bin/vtysh", "usr/lib/frr", "usr/share/yang", lib / "frr"]),
            (
                vpp_root,
                [
                    "usr/bin/vpp",
                    "usr/bin/vppctl",
                    lib / "vpp_plugins",
                    lib / "vpp_api_test_plugins",
                ],
            ),
        ):
            for path in paths:
                dest = Path("/") / path
                run("mount", "--bind", root / path, dest)
                stack.callback(run, "umount", dest)
        saved = os.environ.get("LD_LIBRARY_PATH")
        os.environ["LD_LIBRARY_PATH"] = os.pathsep.join(
            str(root / lib) for root in (frr_root, vpp_root)
        )
        try:
            yield
        finally:
            if saved is None:
                del os.environ["LD_LIBRARY_PATH"]
            else:
                os.environ["LD_LIBRARY_PATH"] = saved


def start_stack():
    vpp = lab["start_vpp"]()
    for port in (3, 4, 5):
        cli(f"create host-interface name link{port} hw-addr 02:00:00:00:01:0{port}")
        cli(f"set interface tag host-link{port} pci=0000:0{port}:00.0")
    frr = lab["start_frr"]()
    versions = (cli("show version"), run("vtysh", "-c", "show version").splitlines()[0])
    print(*versions)
    return vpp, frr, versions


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument(
        "--upgrade-from", nargs=2, type=Path, metavar=("FRR_ROOT", "VPP_ROOT")
    )
    args = parser.parse_args()
    root = args.package.resolve()
    previous = (
        [path.resolve() for path in args.upgrade_from] if args.upgrade_from else None
    )
    lock = lab["isolate"]()
    nodes = lab["fabric"](4)
    run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=0")
    for i, node in enumerate(nodes):
        run("ip", "link", "set", f"link{i + 1}", "arp", "off")
        ns = ["nsenter", "-t", str(node.pid), "-n"]
        run(*ns, "ip", "addr", "flush", "dev", "edge")
        run(*ns, "sysctl", "-qw", "net.ipv6.conf.edge.disable_ipv6=0")
        subnet = 1 if i < 2 else 2
        host = 2 if i < 2 else 9 + i
        run(*ns, "ip", "addr", "add", f"172.23.{subnet}.{host}/24", "dev", "edge")
        run(
            *ns,
            "ip",
            "addr",
            "add",
            f"2001:db8:{subnet}::{host}/64",
            "dev",
            "edge",
            "nodad",
        )
        run(*ns, "ip", "route", "replace", "default", "via", f"172.23.{subnet}.1")
        run(
            *ns,
            "ip",
            "-6",
            "route",
            "replace",
            "default",
            "via",
            f"2001:db8:{subnet}::1",
        )
    run("ip", "link", "add", "link5", "type", "dummy")
    run("ip", "link", "set", "link5", "up")
    token = configure()
    try:
        if previous:
            with previous_packages(*previous):
                vpp, frr, old = start_stack()
                daemon = lab["start_router"](root)
                assert lab["commit"](token, "pre-upgrade")
                probe(nodes, "previous")
                daemon.terminate()
                assert daemon.wait(timeout=15) == 0
                for proc in [*reversed(frr), vpp]:
                    proc.terminate()
                    proc.wait(timeout=8)
                for path in [Path("/run/vpp/cli"), *Path("/run/frr").glob("*.vty")]:
                    path.unlink(missing_ok=True)
        vpp, frr, current = start_stack()
        if previous:
            assert all(a != b for a, b in zip(old, current, strict=True)), (
                old,
                current,
            )
        daemon = lab["start_router"](root)
        if previous:
            assert "pre-upgrade" in run(root / "usr/bin/arca", "show", "configuration")
        before = snapshot()
        print(
            before, cli("show interface address"), run("vtysh", "-c", "show evpn vni")
        )
        probe(nodes, "before")
        daemon.kill()
        assert daemon.wait(timeout=5) == -signal.SIGKILL
        probe(nodes, "outage")
        start = time.monotonic()
        daemon = lab["start_router"](root)
        assert "managed-irb" in run(root / "usr/bin/arca", "show", "configuration")
        print("ready_ms", round((time.monotonic() - start) * 1000))
        assert snapshot() == before
        assert lab["commit"](token, "adopted")
        probe(nodes, "after")
        assert all(p.poll() is None for p in [daemon, vpp, *frr])
        print("PASS overlapping IRB")
    except Exception:
        log = Path("router.log")
        for line in log.read_text().splitlines()[-15:] if log.exists() else []:
            if not any(
                k in line.lower() for k in ("token", "password", "ssh-key", "secret")
            ):
                print(line[:600])
        print(run("ip", "-br", "addr"))
        raise
    finally:
        os.close(lock)


if __name__ == "__main__":
    main()
