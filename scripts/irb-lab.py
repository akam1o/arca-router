"""Run three disposable VPP/FRR leaves on one Linux host, with a private underlay."""

import argparse
import contextlib
import fcntl
import hashlib
import os
import runpy
import subprocess as sp
import sys
import time
from pathlib import Path


def run(*args):
    sp.run(args, check=True)


def check_punt_nodes(arc, nodes, *, policer):
    expected = [arc + "-acl", arc + "-redirect", "error-punt"]
    if policer:
        expected.insert(1, arc + "-policer")
    if (
        not nodes or nodes[-1] != "error-punt"
        or [n for n in nodes if n in expected] != expected
        or (not policer and arc + "-policer" in nodes)
    ):
        raise RuntimeError(f"unexpected {arc} feature order: {nodes}")


def check_punt_order(features, *, policer=True):
    # Without the policer dependency, VPP 26.10 can place the ACL after
    # the terminal error-punt node. Check registration before sending probes.
    for family in ("ip4", "ip6"):
        arc = family + "-punt"
        nodes = []
        active = False
        for line in features.splitlines():
            if not line.strip():
                continue
            if not line[0].isspace():
                active = line.strip() == arc + ":"
            elif active:
                nodes.append(line.strip())
        check_punt_nodes(arc, nodes, policer=policer)
        print(f"{arc}: {' '.join(nodes)}", flush=True)


def mapped_libvnet_digest(library, maps):
    """Match the open library to VPP's executable file mapping before hashing."""
    with library.open("rb") as stream:
        stat = os.fstat(stream.fileno())
        identity = (os.major(stat.st_dev), os.minor(stat.st_dev), stat.st_ino)
        mapped = set()
        for line in maps.splitlines():
            fields = line.split(maxsplit=5)
            if len(fields) != 6 or "x" not in fields[1]:
                continue
            if Path(fields[5]).name.startswith("libvnet.so"):
                major, minor = fields[3].split(":")
                mapped.add((int(major, 16), int(minor, 16), int(fields[4])))
        if mapped != {identity}:
            raise RuntimeError("expected one matching executable libvnet mapping")
        return hashlib.file_digest(stream, "sha256").hexdigest()


def leaf(binary, index):
    for path in ("/run/vpp", "/run/frr", "/run/netns"):
        run("mount", "-t", "tmpfs", "tmpfs", path)
    run("chown", "frr:frr", "/run/frr")
    run("ip", "link", "set", "lo", "up")
    run("ip", "link", "set", "uplink", "up")
    conf = Path("/run/vpp/startup.conf")
    # Exercise the packaged feature graph for routed filters. The EL10
    # 26.10 build faults in ip6-punt-acl with the reduced EVPN plugin set.
    ethernet = os.environ.get("ARCA_ETHERNET_LAB") == "1"
    reduced = os.environ.get("ARCA_REDUCED_ETHERNET") == "1"
    plugins = ("plugin dpdk_plugin.so { disable } plugin vrrp_plugin.so { disable } "
               "plugin linux_nl_plugin.so { enable }" if ethernet and not reduced else
               "plugin default { disable } plugin ping_plugin.so { enable } "
               "plugin af_packet_plugin.so { enable } plugin vxlan_plugin.so { enable } "
               "plugin tap_plugin.so { enable }")
    policer = os.environ.get("ARCA_WITHOUT_POLICER") != "1"
    if reduced and policer:
        plugins += " plugin policer_plugin.so { enable }"
    conf.write_text(f"""unix {{ nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli.sock pidfile /run/vpp/lab.pid }}
api-segment {{ prefix irb{index} }}
socksvr {{ socket-name /run/vpp/api.sock }}
statseg {{ socket-name /run/vpp/stats.sock }}
buffers {{ buffers-per-numa 4096 page-size 4K }}
plugins {{ {plugins} plugin linux_cp_plugin.so {{ enable }} plugin acl_plugin.so {{ enable }} plugin lacp_plugin.so {{ enable }} }}
""")
    vpp = sp.Popen(["nice", "-n", "10", "vpp", "-c", conf], stdin=sp.DEVNULL, stdout=sys.stderr)
    try:
        limit = time.monotonic() + 10
        while not Path("/run/vpp/api.sock").exists():
            if vpp.poll() is not None or time.monotonic() > limit:
                raise RuntimeError("private VPP did not start")
            time.sleep(0.1)
        if library := os.environ.get("ARCA_LAB_LIBVNET"):
            digest = mapped_libvnet_digest(Path(library), Path(f"/proc/{vpp.pid}/maps").read_text())
            print(f"mapped libvnet sha256: {digest}", flush=True)
        if ethernet and os.environ.get("ARCA_IPFIX_LAB") != "1" and os.environ.get("ARCA_HTB_LAB") != "1":
            profile = "standard" if not reduced else ("policer" if policer else "without-policer")
            print(f"ethernet profile: {profile}", flush=True)
            check_punt_order(sp.check_output(["vppctl", "show", "features"], text=True),
                             policer=policer)
        run("vppctl", "create", "host-interface", "name", "uplink")
        run("vppctl", "set", "interface", "state", "host-uplink", "up")
        run("vppctl", "set", "interface", "ip", "address", "host-uplink", f"10.97.0.{index}/24")
        os.environ.update(LC_ALL="C", ARCA_VXLAN_LAB="1", ARCA_EVPN_LAB="1", ARCA_EVPN_IRB="1",
                          LOCAL_VTEP=f"10.97.0.{index}", LAB_VTEPS="10.97.0.1,10.97.0.2,10.97.0.3",
                          VPP_PORT="host-uplink")
        test = "TestEthernetLab" if ethernet else "TestVXLANLab"
        if os.environ.get("ARCA_IPFIX_LAB") == "1":
            test = "TestIPFIXLab"
        if os.environ.get("ARCA_HTB_LAB") == "1":
            test = "TestHTBLab"
        cycles = int(os.environ["ARCA_IRB_CYCLES"])
        run(binary, "-test.v", "-test.run", f"^{test}$", "-test.timeout", f"{300+cycles*50}s")
    finally:
        vpp.terminate()
        vpp.wait(timeout=5)


def fabric(binary, stability, mobility):
    lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    for path in ("/tmp", "/var/lib/arca-router", "/var/lib/frr", "/var/log/frr"):
        if Path(path).is_dir():
            run("mount", "-t", "tmpfs", "tmpfs", path)
    run("mount", "-t", "tmpfs", "tmpfs", "/run")
    run("mount", "-t", "tmpfs", "tmpfs", "/var/tmp")
    run("mount", "-t", "tmpfs", "tmpfs", "/etc/frr")
    run("mount", "-t", "tmpfs", "tmpfs", "/dev/shm")
    for path in ("/run/vpp", "/run/frr", "/run/netns"):
        Path(path).mkdir()
    run("ip", "link", "add", "fabric", "type", "bridge")
    run("ip", "link", "set", "fabric", "up")
    os.environ.update(ARCA_EVPN_STABILITY=str(int(stability)), ARCA_EVPN_MOBILITY=str(int(mobility)))
    peers = {}
    with contextlib.ExitStack() as stack:
        for i in range(1, 4):
            ns = f"leaf{i}"
            run("ip", "netns", "add", ns)
            run("ip", "link", "add", ns, "type", "veth", "peer", "name", "uplink", "netns", ns)
            run("ip", "link", "set", ns, "master", "fabric", "up")
            proc = stack.enter_context(sp.Popen(
                ["ip", "netns", "exec", ns, "unshare", "--mount", "--propagation", "private",
                 sys.executable, "-c", "import runpy,sys; runpy.run_path(sys.argv[1])['leaf'](sys.argv[2],int(sys.argv[3]))",
                 __file__, binary, str(i)], stdin=sp.PIPE, stdout=sp.PIPE))
            peers[ns] = proc
        opts = argparse.Namespace(evpn=True, irb=True, third=True, mobility=mobility, stability=stability,
                                  cycles=int(os.environ["ARCA_IRB_CYCLES"]))
        try:
            if os.environ.get("ARCA_ETHERNET_LAB") != "1":
                runpy.run_path(str(Path(__file__).with_name("vxlan-lab.py")))["synchronize"](opts, peers)
        finally:
            for proc in peers.values():
                proc.stdin.close()
            for name, proc in peers.items():
                for line in proc.stdout:
                    print(name, line.decode().rstrip(), flush=True)
        if any(proc.wait() for proc in peers.values()):
            raise SystemExit("IRB lab failed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--stability", action="store_true")
    parser.add_argument("--cycles", type=int, default=1, help="dual-stack Type 5 withdrawal/restore cycles")
    parser.add_argument("--mobility", action="store_true")
    parser.add_argument("--ethernet", action="store_true", help="run routed VLAN, LACP and filter tests instead of EVPN")
    parser.add_argument("--libvnet", type=Path, help="verify and hash the libvnet mapped by each Ethernet leaf")
    parser.add_argument("--reduced-ethernet", action="store_true",
                        help="with --ethernet, test the reduced plugin set plus policer")
    parser.add_argument("--without-policer", action="store_true",
                        help="with --reduced-ethernet, require correct punt ordering without policer")
    parser.add_argument("--ipfix", action="store_true", help="compare VPP flowprobe records with traffic")
    parser.add_argument("--htb", action="store_true", help="measure competing AF_PACKET flows")
    parser.add_argument("--trunk", action="store_true", help="share a TAP between 802.1Q and QinQ access circuits")
    args = parser.parse_args()
    if args.libvnet and not args.ethernet:
        parser.error("--libvnet requires --ethernet")
    os.environ["ARCA_LAB_LIBVNET"] = str(args.libvnet.absolute()) if args.libvnet else ""
    if args.without_policer and not args.reduced_ethernet:
        parser.error("--without-policer requires --reduced-ethernet")
    os.environ["ARCA_WITHOUT_POLICER"] = str(int(args.without_policer))
    if args.reduced_ethernet and (
        not args.ethernet or args.ipfix or args.htb or args.trunk
        or args.mobility or args.stability
    ):
        parser.error("--reduced-ethernet requires --ethernet alone")
    os.environ["ARCA_REDUCED_ETHERNET"] = str(int(args.reduced_ethernet))
    if not 1 <= args.cycles <= 1000:
        parser.error("--cycles must be 1..1000")
    os.environ["ARCA_IRB_CYCLES"] = str(args.cycles)
    os.environ["ARCA_ETHERNET_LAB"] = str(int(args.ethernet or args.ipfix or args.htb))
    os.environ["ARCA_HTB_LAB"] = str(int(args.htb))
    os.environ["ARCA_IPFIX_LAB"] = str(int(args.ipfix))
    os.environ["ARCA_EVPN_TRUNK"] = str(int(args.trunk))
    run("unshare", "--mount", "--propagation", "private", "--pid", "--fork", "--kill-child",
        "--mount-proc", "--net", sys.executable, "-c",
        "import runpy,sys; runpy.run_path(sys.argv[1])['fabric'](sys.argv[2],sys.argv[3]=='1',sys.argv[4]=='1')",
        __file__, args.binary.resolve(), str(int(args.stability)), str(int(args.mobility)))
