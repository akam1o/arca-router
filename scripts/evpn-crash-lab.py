"""Debian 13: python3 evpn-crash-lab.py DAEMON [PREVIOUS_DAEMON NEW_CLI] as root, binaries outside /tmp."""

import json
import os
import re
import signal
import socket
import struct
import subprocess as sp
import sys
import tempfile
import time
from pathlib import Path


def run(*args):
    return sp.check_output(args, text=True, timeout=5).strip()


def wait(proc, condition):
    end = time.monotonic() + 15
    while time.monotonic() < end:
        if proc.poll() is not None:
            raise RuntimeError(f"{proc.args[0]} exited: {proc.returncode}")
        if condition():
            return
        time.sleep(0.15)
    raise TimeoutError(proc.args[0])


def lab(root, daemon, previous=None, client=None):
    run("mount", "-t", "tmpfs", "-o", "mode=0700", "tmpfs", root)
    os.chdir(root)
    # Hide host configuration and sockets before starting either process.
    for dest in ("/run/frr", "/etc/frr", "/dev/shm"):
        run("mount", "-t", "tmpfs", "tmpfs", dest)
    Path("vtysh").write_text("""#!/bin/sh
case "$*" in
  *"show evpn mac"*) echo '{"numMacs":1,"macs":{"02:00:00:00:00:02":{"type":"remote","remoteVtep":"192.0.2.2"}}}' ;;
  *"show evpn vni"*)
    if test -e empty; then
      echo '{"vni":10020,"type":"L2","vtepIP":"192.0.2.1","numMacs":0,"numRemoteVteps":0}'
    else
      echo '{"vni":10020,"type":"L2","vtepIP":"192.0.2.1","numMacs":1,"numRemoteVteps":1,"remoteVteps":[{"ip":"192.0.2.2","flood":"HER"}]}'
    fi ;;
esac
""")
    Path("reload").write_text("#!/bin/sh\nexit 0\n")
    for name, dest in [("vtysh", "/usr/bin/vtysh"), ("reload", "/usr/lib/frr/frr-reload.py")]:
        Path(name).chmod(0o755)
        run("mount", "--bind", name, dest)
    run("ip", "link", "set", "lo", "up")
    Path("startup.conf").write_text(f"""unix {{ nodaemon nosyslog runtime-dir {root} cli-listen {root}/cli pidfile {root}/vpp.pid }}
api-segment {{ prefix {root.name} }}
socksvr {{ socket-name {root}/api }}
statseg {{ socket-name {root}/stats }}
buffers {{ buffers-per-numa 4096 page-size 4K }}
plugins {{ plugin default {{ disable }} plugin ping_plugin.so {{ enable }} plugin vxlan_plugin.so {{ enable }} plugin tap_plugin.so {{ enable }} plugin linux_cp_plugin.so {{ enable }} plugin lacp_plugin.so {{ enable }} plugin acl_plugin.so {{ enable }} }}
""")
    Path("hardware.yaml").write_text("""interfaces:
  - { name: ge-0/0/0, pci: '0000:00:01.0', driver: af_packet }
  - { name: ge-0/0/1, pci: '0000:00:02.0', driver: af_packet }
""")
    Path("router.conf").write_text("""set routing-options autonomous-system 65000
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 description tenant
set protocols evpn vni 10020 type l2
set protocols evpn vni 10020 bridge-domain lab
set protocols evpn vni 10020 source-interface ge-0/0/0
set protocols evpn vni 10020 source-address 192.0.2.1
set protocols evpn vni 10020 access-interface ge-0/0/1
""")
    tagged = os.environ.get("ARCA_EVPN_TRUNK") == "1"
    if tagged:
        with Path("router.conf").open("a") as config:
            config.write("set protocols evpn vni 10020 vlan-id 20\n")
    def cli(*args):
        return run("vppctl", "-s", root / "cli", *args)

    def start(binary=daemon):
        return sp.Popen([binary, "--vpp-api-socket", root / "api",
                         "--vpp-stats-socket", root / "stats", "--grpc-socket", root / "grpc",
                         "--hardware", root / "hardware.yaml", "--config", root / "router.conf",
                         "--datastore", root / "config.db", "--user-db", root / "users.db",
                         "--host-key", root / "hostkey"])

    if previous:
        ethernet_upgrade(root, previous, client, cli, start)
        return
    vpp = sp.Popen(["vpp", "-c", root / "startup.conf"], stderr=sp.DEVNULL)

    def installed():
        return ((not tagged or "loop78.20" in cli("show", "interface")) and
                cli("show", "vxlan", "tunnel").count("vni 10020 ") == 1 and
                cli("show", "l2fib", "bd_id", "10020").count("02:00:00:00:00:02") == 1)

    def links():
        return {i["ifname"]: i["ifindex"] for i in json.loads(run("ip", "-j", "link"))
                if i["ifname"] in ("arb10020", "arv10020", "ara10020")}

    wait(vpp, lambda: Path("api").exists())
    for i in range(2):
        name = cli("create", "loopback", "interface", "instance", str(77+i))
        cli("set", "interface", "tag", name, f"pci=0000:00:0{i+1}.0")
    proc = start()
    wait(proc, lambda: installed() and Path("grpc").is_socket())
    before = links()
    if len(before) != 3:
        raise RuntimeError(before)
    proc.kill()
    if proc.wait() != -signal.SIGKILL or not installed():
        raise RuntimeError("forwarding lost during daemon outage")
    Path("router.conf").unlink()
    def serving():
        with socket.socket(socket.AF_UNIX) as probe:
            try:
                probe.connect("grpc")
                return True
            except (ConnectionRefusedError, FileNotFoundError):
                return False

    # First restart with unchanged routes. The VPP tunnel and Linux links
    # must survive and the stale gRPC socket must accept clients again.
    started = time.monotonic()
    proc = start()
    wait(proc, serving)
    if not installed() or links() != before:
        raise RuntimeError("state lost on restart")
    print(f"API ready after restart: {time.monotonic()-started:.2f}s", flush=True)
    proc.kill()
    proc.wait()
    if not installed():
        raise RuntimeError("state lost on second SIGKILL")
    # A matching name alone must not authorize adoption or deletion.
    alias = json.loads(run("ip", "-j", "-d", "link", "show", "dev", "ara10020"))[0]["ifalias"]
    if tagged:
        cli("set", "interface", "tag", "loop78.20", "foreign")
        refused = start()
        if refused.wait(timeout=15) != 1 or not installed() or links() != before:
            raise RuntimeError("unsafe VLAN ownership conflict handling")
        cli("set", "interface", "tag", "loop78.20", alias)
        print("PASS: mismatched VLAN ownership rejected without deleting state", flush=True)
    run("ip", "link", "set", "ara10020", "alias", "foreign")
    refused = start()
    if refused.wait(timeout=15) != 1 or not installed() or links() != before:
        raise RuntimeError("unsafe ownership conflict handling")
    run("ip", "link", "set", "ara10020", "alias", alias)
    print("PASS: mismatched Linux ownership rejected without deleting state", flush=True)
    # Confirm adoption via a withdrawal and subsequent fresh installation.
    Path("empty").touch()
    started = time.monotonic()
    proc = start()
    wait(proc, lambda: serving() and "vni 10020 " not in cli("show", "vxlan", "tunnel") and
         "02:00:00:00:00:02" not in cli("show", "l2fib", "bd_id", "10020"))
    print(f"withdrawal after restart: {time.monotonic()-started:.2f}s", flush=True)
    Path("empty").unlink()
    wait(proc, installed)
    if links() != before:
        raise RuntimeError("Linux VNI replaced")
    proc.terminate()
    if proc.wait(timeout=10) or links() or "vni 10020 " in cli("show", "vxlan", "tunnel"):
        raise RuntimeError("failed graceful cleanup")
    if tagged and "loop78.20" in cli("show", "interface"):
        raise RuntimeError("VLAN subinterface leaked")
    print("PASS: SIGKILL, datastore restart, withdrawal, reinstall, cleanup")


def ethernet_upgrade(root, previous, client, cli, start):
    # Keep readline history and the test configuration in this mount namespace.
    run("mount", "-t", "tmpfs", "tmpfs", "/tmp")
    run("mount", "-t", "sysfs", "sysfs", "/sys")
    os.environ["HOME"] = str(root)
    Path("router.conf").write_text("""set system host-name upgrade-test
set interfaces ge-0/0/0 description member0
set interfaces ge-0/0/1 description member1
set interfaces ge-0/0/2 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/3 unit 0 family inet address 203.0.113.1/24
""")
    with Path("hardware.yaml").open("a") as f:
        f.write("  - { name: ge-0/0/2, pci: '0000:00:03.0', driver: af_packet }\n")
        f.write("  - { name: ge-0/0/3, pci: '0000:00:04.0', driver: af_packet }\n")
    run("ip", "link", "add", "bond0", "type", "bond", "mode", "802.3ad", "lacp_rate", "fast", "miimon", "100")
    run("ip", "link", "set", "bond0", "up")
    run("ip", "link", "add", "link", "bond0", "name", "blue", "type", "vlan", "id", "20")
    run("ip", "link", "set", "blue", "up")
    run("ip", "addr", "add", "192.0.2.2/24", "dev", "blue")
    run("ip", "addr", "add", "192.0.2.3/24", "dev", "blue")
    conf = Path("startup.conf")
    conf.write_text(conf.read_text().replace(f"{root}/api ", f"{root}/pending ").replace(
        "plugin default { disable }", "plugin default { disable } plugin af_packet_plugin.so { enable } plugin flowprobe_plugin.so { enable } plugin policer_plugin.so { enable }"))

    def dataplane(replacement=False):
        for path in ("pending", "api", "stats", "cli"):
            Path(path).unlink(missing_ok=True)
        vpp = sp.Popen(["vpp", "-c", conf], stderr=sp.DEVNULL)
        wait(vpp, lambda: Path("pending").is_socket() and Path("cli").is_socket())
        if replacement:
            cli("create", "loopback", "interface", "instance", "66")
        for i in range(4):
            host = f"lab{i}"
            name = cli("create", "tap", "host-if-name", host)
            cli("set", "interface", "tag", name, f"pci=0000:00:0{i+1}.0")
            if i < 2:
                run("ip", "link", "set", host, "down")
                run("ip", "link", "set", host, "master", "bond0")
            run("ip", "link", "set", host, "up")
            if i >= 2:
                run("ip", "addr", "add", ("198.51.100.2/24" if i == 2 else "203.0.113.2/24"), "dev", host)
        # Publish the new API only after all PCI tags are available.
        Path("pending").rename("api")
        return vpp

    args = [client, "--socket", root / "grpc"]

    def ready():
        try:
            return "upgrade-test" in run(*args, "show", "configuration")
        except (sp.CalledProcessError, sp.TimeoutExpired):
            return False

    def restored():
        return ("198.51.100.1/24" in cli("show", "interface", "address") and
                "192.0.2.1/24" in cli("show", "interface", "address") and
                run(*args, "show", "interfaces", "ae0").count("distributing") == 2 and
                "input/inet/EDGE/deny" in run(*args, "show", "interfaces", "ae0.7"))

    def hits():
        state = run(*args, "show", "interfaces", "ae0.7")
        return int(re.search(r"input/inet/EDGE/deny: (\d+) packets", state)[1])

    last_packets = 0

    def traffic_management(port=4739, wan=46, backup=18):
        nonlocal last_packets
        # Capture the actual reply TOS, not the configured action string.
        status = run(*args, "show", "class-of-service")
        if status.count("output-policing") < 5 or any(f"DSCP {value}," not in status for value in (wan, backup)):
            raise RuntimeError(f"unexpected policy status: {status}")
        dscp = 26 if port == 4739 else 34
        if f"DSCP {dscp}: 1600000 bit/s guaranteed" not in status:
            raise RuntimeError(f"missing scheduler: {status}")

        def shaped_packets():
            rows = json.loads(run("tc", "-j", "-s", "qdisc", "show", "dev", "sched0"))
            return next(row["packets"] for row in rows if row["handle"] == "a720:")

        before = shaped_packets()
        if before < last_packets:
            raise RuntimeError("recreated live scheduler during recovery")
        run("ping", "-I", "sched1", "-c", "4", "-i", "0.05", "-W", "1", "10.89.0.1")
        if shaped_packets() < before + 3:
            raise RuntimeError("replies bypassed HTB")
        last_packets = shaped_packets()
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as collector, \
                socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_ICMP) as replies:
            collector.bind(("198.51.100.2", port))
            collector.settimeout(3)
            replies.settimeout(2)
            for target, dscp, count in [("198.51.100.1", wan, 60), ("203.0.113.1", backup, 5)]:
                run("ping", "-i", "0.01", "-c", str(count), "-W", "1", target)
                for _ in range(count):
                    packet, peer = replies.recvfrom(2048)
                    if peer[0] != target or packet[1] >> 2 != dscp:
                        raise RuntimeError(f"{peer}: DSCP {packet[1] >> 2}, expected {dscp}")
            for _ in range(8):
                data, peer = collector.recvfrom(65535)
                if peer[0] != "198.51.100.1" or len(data) < 20:
                    continue
                version, size = struct.unpack_from("!HH", data)
                if (version == 10 and size == len(data) and struct.unpack_from("!H", data, 16)[0] >= 256
                        and socket.inet_aton("198.51.100.2") in data[20:]):
                    return
            raise RuntimeError("missing IPv4 IPFIX data set")

    def forwarding():
        before = hits() if proc.poll() is None else None
        run("ping", "-I", "192.0.2.2", "-c", "3", "-i", "0.2", "-W", "1", "192.0.2.1")
        deny = sp.run(["ping", "-I", "192.0.2.3", "-c", "1", "-W", "1", "192.0.2.1"],
                      capture_output=True, timeout=4, check=False)
        if deny.returncode != 1:
            raise RuntimeError("unexpected filtered ping result")
        if before is not None and hits() != before + 1:
            raise RuntimeError("discard counter did not advance by one")

    vpp = dataplane()
    proc = start(previous)
    wait(proc, lambda: Path("grpc").is_socket() and ready())
    before = run(*args, "show", "configuration")
    proc.kill()
    proc.wait()
    Path("router.conf").unlink()
    # Give the daemon a PCI lookup for a private veth. It must create
    # the real AF_PACKET socket itself, including after VPP replacement.
    run("mount", "-t", "tmpfs", "tmpfs", "/sys/bus/pci/devices")
    Path("/sys/bus/pci/devices/0000:00:05.0/net/sched0").mkdir(parents=True)
    run("ip", "link", "add", "sched0", "type", "veth", "peer", "name", "sched1")
    for dev in ("sched0", "sched1"):
        run("ip", "link", "set", dev, "up")
    run("ip", "addr", "add", "10.89.0.2/24", "dev", "sched1")
    with Path("hardware.yaml").open("a") as f:
        f.write("  - { name: ge-0/0/4, pci: '0000:00:05.0', driver: af_packet, qdisc: true }\n")
    proc = start()
    wait(proc, ready)
    if run(*args, "show", "configuration") != before or "198.51.100.1/24" not in cli("show", "interface", "address"):
        raise RuntimeError("previous configuration changed")
    print("PASS: SQLite upgrade without source configuration", flush=True)
    def commit(lines):
        commands = f"configure\n{lines}\ncommit and-quit\nexit\n"
        result = sp.run(args, input=commands, capture_output=True, text=True, timeout=20, check=True)
        if "commit complete" not in result.stdout or "Error:" in result.stderr:
            raise RuntimeError((result.stdout, result.stderr))

    commit("""
set interfaces ge-0/0/4 unit 0 family inet address 10.89.0.1/24
set class-of-service traffic-control-profiles SHAPED shaping-rate 4000000
set class-of-service traffic-control-profiles SHAPED scheduler-map linux-htb
set class-of-service traffic-control-profiles SHAPED priority-dscp 26
set class-of-service traffic-control-profiles SHAPED priority-rate 1600000
set class-of-service traffic-control-profiles SHAPED default-rate 1200000
set class-of-service interfaces ge-0/0/4 output-traffic-control-profile SHAPED
set forwarding-options ipfix source-address 198.51.100.1
set forwarding-options ipfix collector-address 198.51.100.2
set forwarding-options ipfix interface ge-0/0/2
set class-of-service traffic-control-profiles WAN policing-rate 10000000
set class-of-service traffic-control-profiles WAN burst-size 16000
set class-of-service traffic-control-profiles WAN mark-dscp 46
set class-of-service traffic-control-profiles BACKUP policing-rate 2000000
set class-of-service traffic-control-profiles BACKUP burst-size 8000
set class-of-service traffic-control-profiles BACKUP mark-dscp 18
set class-of-service interfaces ge-0/0/2 output-traffic-control-profile WAN
set class-of-service interfaces ge-0/0/3 output-traffic-control-profile BACKUP
set interfaces ge-0/0/0 gigether-options 802.3ad ae0
set interfaces ge-0/0/1 gigether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp passive
set interfaces ae0 unit 7 vlan-id 20
set routing-instances BLUE instance-type vrf
set routing-instances BLUE interface ae0.7
set interfaces ae0 unit 7 family inet address 192.0.2.1/24
set firewall family inet filter EDGE term deny from source-address 192.0.2.3/32
set firewall family inet filter EDGE term deny then discard
set firewall family inet filter EDGE term rest then accept
set interfaces ae0 unit 7 family inet filter input EDGE""")
    wait(proc, restored)
    forwarding()
    traffic_management()
    commit("""set interfaces ae0 unit 7 vlan-id 21
set class-of-service traffic-control-profiles SHAPED priority-dscp 34
set class-of-service traffic-control-profiles WAN mark-dscp 0
set class-of-service traffic-control-profiles BACKUP mark-dscp 32
set forwarding-options ipfix collector-port 4740
set interfaces ae0 aggregated-ether-options lacp active
delete interfaces ge-0/0/0 gigether-options""")
    if "BondEthernet0.21" not in cli("show", "interface", "address"):
        raise RuntimeError("missing replacement VLAN")
    last_packets = 0
    traffic_management(4740, 0, 32)
    print("PASS: live IPFIX port 4740 and DSCP 0/32 before rollback", flush=True)
    result = sp.run(args, input="configure\nrollback 1\ncommit\n",
                    capture_output=True, text=True, timeout=20, check=True)
    if "commit complete" not in result.stdout or "Error:" in result.stderr:
        raise RuntimeError((result.stdout, result.stderr))
    last_packets = 0
    wait(proc, restored)
    forwarding()
    traffic_management()
    print("PASS: CLI retag, mode and member change, rollback 1", flush=True)
    before_kill = hits()
    if before_kill != 2:
        raise RuntimeError(f"lost counter after rollback: {before_kill}")
    proc.kill()
    proc.wait()
    forwarding()
    proc = start()
    wait(proc, ready)
    wait(proc, restored)
    if hits() != before_kill + 1:
        raise RuntimeError("daemon restart lost or double-counted live ACL hits")
    traffic_management()
    forwarding()
    print("PASS: daemon SIGKILL, LACP/VLAN/ACL adoption", flush=True)
    saved = hits()
    def persisted():
        path = Path("config.db.acl-counters.json")
        if not path.exists():
            return False
        return json.loads(path.read_text())["ports"]["ae0.7"]["input/inet/EDGE/deny"]["total"] == saved
    wait(proc, persisted)
    vpp.terminate()
    vpp.wait(timeout=8)
    started = time.monotonic()
    vpp = dataplane(True)
    wait(proc, restored)
    if hits() != saved:
        raise RuntimeError("VPP restart lost checkpointed hits")
    traffic_management()
    forwarding()
    print(f"PASS: ACL counter continuity through daemon and VPP replacement: {hits()} hits", flush=True)
    print(f"PASS: replacement VPP, changed indices, LACP/VLAN/ACL replay and forwarding in {time.monotonic()-started:.2f}s", flush=True)
    saved = hits()
    proc.terminate()
    if proc.wait(timeout=10):
        raise RuntimeError("failed to stop daemon")
    vpp.terminate()
    vpp.wait(timeout=8)
    vpp = dataplane()
    proc = start()
    wait(proc, ready)
    wait(proc, restored)
    if hits() != saved:
        raise RuntimeError("cold start failed to restore the shutdown checkpoint")
    traffic_management()
    print("PASS: IPFIX data and independent DSCP 46/18 after rollback, adoption, replacement and cold start", flush=True)
    print(f"PASS: HTB retained across daemon and VPP restarts, default class {last_packets} packets", flush=True)
    forwarding()
    print(f"PASS: both processes restarted, counter advanced to {hits()}", flush=True)
    proc.terminate()
    if proc.wait(timeout=10):
        raise RuntimeError("failed to stop daemon after cold start")


if __name__ == "__main__":
    if len(sys.argv) not in (2, 4):
        sys.exit(__doc__)
    with tempfile.TemporaryDirectory(prefix="arca-crash-", dir="/run") as tmp:
        # No in-process bypass: only the child of unshare calls lab().
        sp.run(["unshare", "--mount", "--propagation", "private", "--net", "--pid",
                "--fork", "--kill-child", "--mount-proc", sys.executable, "-c",
                ("import runpy,sys; from pathlib import Path; "
                 "runpy.run_path(sys.argv[1])['lab'](Path(sys.argv[2]),*sys.argv[3:])"),
                str(Path(__file__).resolve()), tmp, *(str(Path(arg).resolve()) for arg in sys.argv[1:])], check=True)
