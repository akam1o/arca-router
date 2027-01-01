"""Run extracted packages against a disposable VPP, FRR and SQLite datastore."""

import argparse
import ctypes
import fcntl
import grp
import gzip
import hashlib
import ipaddress
import json
import math
import os
import platform
import re
import secrets
import select
import shutil
import signal
import socket
import sqlite3
import statistics
import subprocess as sp
import sys
import threading
import time
import urllib.request
import xml.etree.ElementTree as ET
from collections import deque
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing, contextmanager, nullcontext
from itertools import pairwise
from pathlib import Path


def run(*args, **kw):
    return sp.check_output(args, text=True, timeout=12, **kw).strip()


def wait(check, what, proc=None, *, interval=0.1):
    end = time.monotonic() + 20
    while not check():
        if proc and proc.poll() is not None:
            raise RuntimeError(f"{what} exited: {proc.returncode}")
        if time.monotonic() >= end:
            raise TimeoutError(what)
        time.sleep(interval)


def isolate(lock_name="arca-core-lab.lock"):
    if not __debug__ or os.getpid() != 1 or os.geteuid() != 0:
        sys.exit("requires root in private PID, mount and network namespaces")
    if (
        run("ip", "-o", "link", "show").count("\n")
        or not Path("/proc/1/ns/net").exists()
    ):
        sys.exit("expected empty network namespace")
    if hasattr(os, "unshare"):
        os.unshare(os.CLONE_NEWNS)
    else:
        # Debian 12 ships Python 3.11, before os.unshare.
        if ctypes.CDLL(None, use_errno=True).unshare(0x00020000):
            raise OSError(ctypes.get_errno(), "unshare(CLONE_NEWNS)")
    run("mount", "--make-rprivate", "/")
    lock = os.open(Path("/run", lock_name), os.O_CREAT | os.O_WRONLY, 0o600)
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    for path in (
        "/run",
        "/dev/shm",
        "/tmp",
        "/var/lib/arca-router",
        "/etc/frr",
        "/var/log/frr",
        "/var/lib/frr",
        "/var/tmp/frr",
    ):
        if path == "/var/lib/arca-router" and not Path(path).is_dir():
            sys.exit("create /var/lib/arca-router as a mount point before running")
        if not Path(path).is_dir():
            continue
        run("mount", "-t", "tmpfs", "tmpfs", path)
        if path.endswith("/frr"):
            os.chown(path, 0, grp.getgrnam("frr").gr_gid)
            os.chmod(path, 0o770)
    run("mount", "-t", "sysfs", "sysfs", "/sys")
    for name in ("frr", "vpp", "arca-router", "lab"):
        Path("/run", name).mkdir()
    os.chown("/run/frr", 0, grp.getgrnam("frr").gr_gid)
    os.chmod("/run/frr", 0o770)
    os.chdir("/run/lab")
    os.chmod(".", 0o700)
    Path("/etc/frr/vtysh.conf").touch()
    Path("/etc/frr/frr.conf").touch()
    run("ip", "link", "set", "lo", "up")
    run("sysctl", "-qw", "net.ipv6.conf.default.disable_ipv6=1")
    return lock


def cli(cmd):
    return run("vppctl", "-s", "/run/vpp/cli", cmd)


def fabric(count=2):
    nodes = []
    for i in range(1, count + 1):
        node = sp.Popen(["unshare", "-n", "cat"], stdin=sp.PIPE)
        nodes.append(node)
        wait(
            lambda node=node: (
                os.readlink(f"/proc/{node.pid}/ns/net")
                != os.readlink("/proc/self/ns/net")
            ),
            "CE namespace",
            node,
        )
        ns = ["nsenter", "-t", str(node.pid), "-n"]
        name = f"link{i}"
        run("ip", "link", "add", name, "type", "veth", "peer", "name", "edge")
        run("ip", "link", "set", "edge", "netns", str(node.pid))
        run("ip", "link", "set", name, "up")
        run(*ns, "sysctl", "-qw", "net.ipv6.conf.edge.disable_ipv6=1")
        run(*ns, "ip", "link", "set", "edge", "address", f"02:00:00:00:00:0{i}", "up")
        run(*ns, "ethtool", "-K", "edge", "tx", "off")
        run(*ns, "ip", "addr", "add", f"10.42.{i}.2/24", "dev", "edge")
        run(*ns, "ip", "route", "add", "default", "via", f"10.42.{i}.1")
        run(
            *ns,
            "ip",
            "neigh",
            "replace",
            f"10.42.{i}.1",
            "lladdr",
            f"02:00:00:00:01:0{i}",
            "dev",
            "edge",
        )
    return nodes


def map_lab_ports(nodes):
    # isolate() mounted private /run and /sys. Expose only the two veth
    # names to PCI discovery, never write into the real sysfs tree.
    directory = Path("/run/lab/pci")
    for i, node in enumerate(nodes, 1):
        (directory / f"0000:0{i}:00.0/net/link{i}").mkdir(parents=True)
        run("ip", "link", "set", f"link{i}", "address", f"02:00:00:00:01:0{i}")
        # Match the stable MAC that the AF_PACKET driver derives from linkN.
        run(
            "nsenter", "-t", str(node.pid), "-n", "ip", "neigh", "replace",
            f"10.42.{i}.1", "lladdr", f"02:fe:00:00:01:0{i}", "dev", "edge",
        )
    run("mount", "--bind", directory, "/sys/bus/pci/devices")


RESTART_PLUGINS = (
    "af_packet", "tap", "linux_cp", "linux_nl", "ping", "acl",
    "policer", "flowprobe", "lacp", "vxlan",
)


def start_vpp(
    node_id=1, *, nl_rx_bytes=None, nl_batch_size=None, nl_delay_ms=None,
    phases=None, batch_links=False, router_links=False, lean_plugins=False,
):
    plugins = "plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } plugin linux_nl_plugin.so { enable } plugin vrrp_plugin.so { disable }"
    if lean_plugins:
        plugins = "plugin default { disable } " + " ".join(
            f"plugin {name}_plugin.so {{ enable }}" for name in RESTART_PLUGINS
        )
    Path("vpp.conf").write_text(f"""unix {{ nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }}
api-segment {{ prefix readiness }}
socksvr {{ socket-name /run/vpp/api.sock }}
statseg {{ socket-name /run/vpp/stats.sock }}
buffers {{ buffers-per-numa 4096 page-size 4K }}
plugins {{ {plugins} }}
linux-cp {{ lcp-sync }}
""")
    if any(v is not None for v in (nl_rx_bytes, nl_batch_size, nl_delay_ms)):
        with Path("vpp.conf").open("a") as conf:
            conf.write(netlink_config(nl_rx_bytes, nl_batch_size, nl_delay_ms) + "\n")
    proc = sp.Popen(["vpp", "-c", "/run/lab/vpp.conf"], stdout=sys.stderr)
    wait(Path("/run/vpp/cli").exists, "VPP", proc, interval=0.01 if batch_links or router_links else 0.1)
    if phases is not None:
        phases["cli_seen"] = time.monotonic_ns()
    if router_links:
        return proc
    commands = []
    for i in (1, 2):
        commands.extend([
            f"create host-interface name link{i} hw-addr 02:00:00:00:{node_id:02x}:0{i}",
            f"set interface tag host-link{i} pci=0000:0{i}:00.0",
            f"set interface mtu packet 1500 host-link{i}",
        ])
    if batch_links:
        # Same AF_PACKET topology, one vppctl connection instead of six.
        Path("links.cli").write_text("\n".join(commands) + "\n")
        output = cli("exec /run/lab/links.cli")
        # VPP exec may send command output to the server log instead.
        # Verify the two PCI-mapped links by their replayed addresses below.
        if output and output.split() != ["host-link1", "host-link2"]:
            raise RuntimeError(f"unexpected VPP link setup response: {output!r}")
    else:
        for command in commands:
            cli(command)
    if phases is not None:
        phases["links_ready"] = time.monotonic_ns()
    return proc


def vty_ready(path):
    # A terminated FRR process can leave its socket on disk. Only an active
    # listener is evidence that a fresh process is taking connections.
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(0.1)
        return client.connect_ex(str(path)) == 0


def zebra_ready():
    # zebra opens its VTY before starting ZAPI. A command round-trip
    # requires zebra's event loop, which starts after zserv_start().
    return sp.run(
        ["vtysh", "-d", "zebra", "-c", "show zebra client"],
        stdout=sp.DEVNULL, stderr=sp.DEVNULL, timeout=3, check=False,
    ).returncode == 0


def start_frr(*extra, zebra_log=None, zebra_rcvbuf=None):
    procs = []
    directory = next(
        path
        for path in (Path("/usr/lib/frr"), Path("/usr/libexec/frr"))
        if (path / "zebra").exists()
    )
    for daemon in ("mgmtd", "zebra", "staticd", "bgpd", *extra):
        executable = directory / daemon
        if daemon == "mgmtd" and not executable.exists():
            continue
        args = [executable, "-P", "0"]
        if daemon in ("zebra", "bgpd"):
            args += ["-f", "/dev/null"]
        if daemon == "zebra" and zebra_log is not None:
            args += ["--log", "stdout", "--log-level", "err"]
        if daemon == "zebra" and zebra_rcvbuf is not None:
            args += ["-s", str(zebra_rcvbuf)]
        proc = sp.Popen(args, stdout=zebra_log if daemon == "zebra" and zebra_log is not None else sys.stderr)
        path = Path("/run/frr", daemon + ".vty")
        wait(lambda path=path: vty_ready(path), daemon, proc, interval=0.01)
        if daemon == "zebra":
            wait(zebra_ready, "zebra event loop", proc, interval=0.01)
        procs.append(proc)
    return procs


def record_environment(directory, packages):
    directory.mkdir(mode=0o700)
    print("evidence", directory, file=sys.stderr)
    metadata = {
        "started_unix": time.time(),
        "os": platform.freedesktop_os_release()["PRETTY_NAME"],
        "kernel": platform.release(),
        "vpp": cli("show version"),
        "frr": run("vtysh", "-c", "show version").splitlines()[0],
        "arguments": sys.argv[1:],
        "binaries": {},
    }
    for root in packages:
        for path in ("usr/bin/arca", "usr/sbin/arca-routerd"):
            binary = root / path
            with binary.open("rb") as stream:
                metadata["binaries"][str(binary)] = {
                    "version": run(binary, "--version"),
                    "sha256": hashlib.file_digest(stream, "sha256").hexdigest(),
                }
    (directory / "environment.json").write_text(json.dumps(metadata, indent=2) + "\n")
    Path("router.log").symlink_to(directory / "router.log")
    Path("metrics.jsonl.gz").symlink_to(directory / "metrics.jsonl.gz")


def prepare():
    run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", "client")
    key = Path("client.pub").read_text().strip()
    token = secrets.token_hex(32)
    Path("tokens").write_text(f"lab:admin:{token}\n")
    Path("tokens").chmod(0o600)
    Path("hardware.yaml").write_text(
        "interfaces:\n"
        + "".join(
            f"  - name: ge-0/0/{i - 1}\n    pci: '0000:0{i}:00.0'\n    driver: af_packet\n"
            for i in (1, 2)
        )
    )
    Path("router.conf").write_text(f"""set system host-name readiness
set system login user lab class super-user
set system login user lab authentication ssh-ed25519 "{key}"
set interfaces ge-0/0/0 unit 0 family inet address 10.42.1.1/24
set interfaces ge-0/0/1 unit 0 family inet address 10.42.2.1/24
""")
    return token


def start_router(root, *extra, ready=None):
    Path("/run/arca-router/routerd.sock").unlink(missing_ok=True)
    args = [
        root / "usr/sbin/arca-routerd",
        "--hardware",
        "/run/lab/hardware.yaml",
        "--config",
        "/run/lab/router.conf",
        "--datastore",
        "/run/lab/router.db",
        "--netconf-listen",
        "127.0.0.1:1830",
        "--host-key",
        "/run/lab/host",
        "--user-db",
        "/run/lab/users.db",
        "--metrics-listen",
        "127.0.0.1:9090",
        "--web-listen",
        "127.0.0.1:8080",
        "--web-api-token-file",
        "/run/lab/tokens",
        *extra,
    ]
    with open("router.log", "a") as log:
        proc = sp.Popen(args, stdout=log, stderr=sp.STDOUT)
    wait(ready or Path("/run/arca-router/routerd.sock").exists, "arca-routerd", proc)
    return proc


def netconf_request(*operations):
    base = "urn:ietf:params:xml:ns:netconf:base:1.0"
    data = f'<hello xmlns="{base}"><capabilities><capability>urn:ietf:params:netconf:base:1.0</capability></capabilities></hello>]]>]]>'
    for i, body in enumerate(operations, 1):
        data += f'<rpc xmlns="{base}" message-id="{i}">{body}</rpc>]]>]]>'
    return [
        "ssh",
        "-F",
        "/dev/null",
        "-i",
        "client",
        "-p",
        "1830",
        "-o",
        "IdentitiesOnly=yes",
        "-o",
        "BatchMode=yes",
        "-o",
        "StrictHostKeyChecking=accept-new",
        "-o",
        "UserKnownHostsFile=/run/lab/known_hosts",
        "-s",
        "lab@127.0.0.1",
        "netconf",
    ], data


def check_netconf(response, marker):
    base = "{urn:ietf:params:xml:ns:netconf:base:1.0}"
    config = "{urn:arca:router:config:1.0}"
    interfaces = "{urn:ietf:params:xml:ns:yang:ietf-interfaces}"
    frames = response.split("]]>]]>")
    if len(frames) != 4 or frames[-1].strip():
        raise ValueError("expected exactly three NETCONF frames")
    hello, running, close = (ET.fromstring(frame) for frame in frames[:3])
    if (
        hello.tag != base + "hello"
        or running.tag != base + "rpc-reply"
        or running.get("message-id") != "1"
        or [child.tag for child in running] != [base + "data"]
        or close.tag != base + "rpc-reply"
        or close.get("message-id") != "2"
        or [child.tag for child in close] != [base + "ok"]
    ):
        raise ValueError("unexpected NETCONF hello, get-config or close-session reply")
    data = running[0]
    if data.findtext(f"{config}system/{config}host-name") != "readiness":
        raise ValueError("unexpected NETCONF running hostname")
    if marker is None:
        return None
    ports = [
        port
        for port in data.findall(f"{interfaces}interfaces/{interfaces}interface")
        if port.findtext(interfaces + "name") == "ge-0/0/0"
    ]
    if len(ports) != 1 or len(ports[0].findall(interfaces + "description")) != 1:
        raise ValueError("expected one NETCONF description on ge-0/0/0")
    observed = ports[0].findtext(interfaces + "description")
    if observed != marker:
        raise ValueError(f"NETCONF running description does not match {marker}")
    return observed


def netconf(marker):
    command, data = netconf_request(
        "<get-config><source><running/></source></get-config>", "<close-session/>"
    )
    result = sp.run(
        command,
        check=False,
        input=data,
        text=True,
        capture_output=True,
        timeout=10,
    )
    response = result.stdout
    if result.returncode:
        print(
            "NETCONF exit",
            result.returncode,
            "frames",
            response.count("]]>]]>"),
            "bytes",
            len(response),
            result.stderr[:180],
        )
    return result.returncode, check_netconf(response, marker)


def check_recovery_metrics(evidence, stage, successes, *, rollback=False):
    """Compare two scrapes with daemon events after the injected fault settles."""
    log = Path("router.log").read_text()
    durations = re.findall(r"pid_to_restore_ms=([0-9.eE+-]+)", log)
    assert len(durations) == successes
    previous = None
    for i in range(2):
        with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as reply:
            text = reply.read().decode()
        (evidence / f"{stage}-{i}.metrics").write_text(text)
        prefix = "arca_router_vpp_"
        values = {key.removeprefix(prefix): float(value) for key, value in
                  (line.split() for line in text.splitlines() if line.startswith(prefix))}
        assert values["process_exits_total"] == log.count("VPP process exit detected") == successes
        assert values["api_timeouts_total"] == log.count("VPP API response timeout")
        assert values["replay_successes_total"] == successes
        if rollback:
            assert values["replay_failures_total"] >= 1
        else:
            assert values["replay_failures_total"] == 0
        if successes:
            assert values["last_restore_timestamp_seconds"] > 0
            assert math.isclose(values["last_pid_to_restore_seconds"] * 1000, float(durations[-1]))
        else:
            assert values["last_restore_timestamp_seconds"] == 0
            assert "last_pid_to_restore_seconds" not in values
        current = {k: v for k, v in values.items() if k.startswith(
            ("process_exits_", "api_timeouts_", "replay_", "last_restore_", "last_pid_to_restore_"))}
        assert previous is None or current == previous
        previous = current


def record_metrics(root, payload, **extra):
    if not Path("metrics.jsonl.gz").is_symlink():
        return
    # Finish each gzip member before the next disruption.
    record = {
        "unix": time.time(),
        "package": str(root),
        "metrics": payload.decode(),
        **extra,
    }
    with gzip.open("metrics.jsonl.gz", "at", encoding="utf-8") as log:
        log.write(json.dumps(record) + "\n")


def snapshot(arca, path):
    event = json.loads(run(arca, "show", "telemetry", "path", path, "count", "1"))
    assert (
        event["path"] == path
        and event["event_type"] == "snapshot"
        and event["encoding"] == "json"
        and event["schema_version"] == "arca.telemetry.v1"
        and event["payload_schema"] == f"arca.telemetry.{path[1:].replace('/', '.')}.v1"
    ), f"invalid telemetry snapshot for {path}"
    return event["payload"]


def exercise(root, token, expected_version=None, marker=None):
    arca = root / "usr/bin/arca"
    runtime = {}
    assert "ge-0/0/1" in run(arca, "show", "interfaces")
    assert snapshot(arca, "/system")["hostname"] == "readiness"
    interfaces = snapshot(arca, "/interfaces")["interfaces"]
    assert {"ge-0/0/0", "ge-0/0/1"} <= {item["Name"] for item in interfaces}
    running = snapshot(arca, "/config/running")
    versions = {"telemetry": running["version"]}
    assert running["version"] > 0 and "readiness" in running["config_text"]
    if expected_version is not None:
        versions["commit"] = expected_version
    status, observed = netconf(marker)
    if status:
        assert status == 255 and re.match(r"arca 0\.(19|20)\.", run(arca, "version"))
    for port, path in (
        (8080, "/api/status"),
        (8080, "/api/nms/v1/status"),
        (9090, "/metrics"),
    ):
        request = urllib.request.Request(f"http://127.0.0.1:{port}{path}")
        if port == 8080:
            request.add_header("Authorization", "Bearer " + token)
        with urllib.request.urlopen(request, timeout=5) as reply:
            payload = reply.read()
            assert payload
            if port == 8080:
                data = json.loads(payload)
                if path == "/api/nms/v1/status":
                    assert data["schema_version"] == "arca.nms.operational.v1"
                    assert data["resource"] == path
                    data = data["data"]
                assert data["running_hostname"] == "readiness"
                versions[path] = data["config_version"]
            else:
                for line in payload.decode().splitlines():
                    if line.startswith("arca_router_config_version "):
                        assert "prometheus" not in versions
                        versions["prometheus"] = int(line.split()[1])
                    if line.startswith("arca_routerd_go_"):
                        name, value = line.split()
                        runtime[name.removeprefix("arca_routerd_go_")] = int(value)
                record_metrics(
                    root, payload, versions=versions, netconf_marker=observed
                )
                assert "prometheus" in versions and len(set(versions.values())) == 1, (
                    f"inconsistent configuration versions: {versions}"
                )
    return runtime


def commit(token, description, extra=""):
    text = Path("router.conf").read_text()
    text += f"set interfaces ge-0/0/0 description {description}\n"
    text += extra
    request = urllib.request.Request(
        "http://127.0.0.1:8080/api/config/commit",
        data=json.dumps({"config_text": text, "message": description}).encode(),
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + token,
        },
    )
    # Leave time for the daemon's 90-second commit response budget.
    with urllib.request.urlopen(request, timeout=105) as reply:
        result = json.load(reply)
        assert result["commit_id"]
        return result["version"]


def resources(proc):
    assert proc.poll() is None
    path = Path("/proc", str(proc.pid))
    status = (path / "status").read_text()
    fds = list((path / "fd").iterdir())
    sockets = 0
    for fd in fds:
        try:
            sockets += os.readlink(fd).startswith("socket:")
        except FileNotFoundError:
            continue
    return {
        "rss_kib": int(re.search(r"VmRSS:\s+(\d+)", status)[1]),
        "fds": len(fds),
        "sockets": sockets,
    }


def upgrade(root, other, daemon, token, rollback=False):
    marker = "pre-upgrade" if not rollback else "post-upgrade"
    commit(token, marker)
    report = run(root / "usr/bin/arca", "check", "upgrade")
    assert (
        "running validation: ok" in report
        and "rollback archive validation: ok" in report
    )
    start = time.monotonic()
    daemon.terminate()
    assert daemon.wait(timeout=15) == 0
    assert not Path("router.db-wal").exists()
    if rollback:
        shutil.copyfile("backup.db", "router.db")
    else:
        shutil.copyfile("router.db", "backup.db")
    daemon = start_router(other)
    arca = other / "usr/bin/arca"
    text = run(arca, "show", "configuration")
    assert "pre-upgrade" in text and "post-upgrade" not in text
    print(
        run(arca, "version"),
        "rollback",
        rollback,
        "ready_ms",
        round(1000 * (time.monotonic() - start)),
    )
    exercise(other, token)
    return daemon


@contextmanager
def traffic(node, seconds):
    ping = sp.Popen(
        [
            "nsenter",
            "-t",
            str(node.pid),
            "-n",
            "ping",
            "-q",
            "-c",
            str(seconds * 50),
            "-i",
            "0.02",
            "-s",
            "1200",
            "10.42.2.2",
        ],
        text=True,
        stdout=sp.PIPE,
        env={**os.environ, "LC_ALL": "C"},
    )
    try:
        time.sleep(0.2)
        yield
        assert ping.poll() is None, "traffic stopped before the test finished"
        output, _ = ping.communicate(timeout=max(12, seconds * 0.25))
    finally:
        if ping.poll() is None:
            ping.kill()
            ping.wait()
    print(output)
    summary = re.search(
        r"(\d+) packets transmitted, (\d+) received, 0% packet loss,", output
    )
    assert summary, "missing ping summary, packet loss, duplicates or errors"
    sent, received = map(int, summary.groups())
    assert ping.returncode == 0 and sent == received == seconds * 50


def sqlite_size():
    # The WAL and shared-memory file can disappear during a checkpoint.
    total = Path("router.db").stat().st_size
    for name in ("router.db-wal", "router.db-shm"):
        try:
            total += Path(name).stat().st_size
        except FileNotFoundError:
            pass
    return total


def latency_summary(values):
    ordered = sorted(values)
    return {
        f"p{percentile}": ordered[math.ceil(len(ordered) * percentile / 100) - 1]
        for percentile in (50, 95, 99, 100)
    }


def churn(root, token, daemon, node, seconds):
    cycles = 0
    version = None
    samples = []
    with traffic(node, seconds + 2):
        start = time.monotonic()
        while time.monotonic() - start < seconds:
            before = time.monotonic()
            marker = f"cycle-{cycles}"
            current = commit(token, marker)
            committed = time.monotonic()
            if (
                type(current) is not int
                or current < 1
                or (version is not None and current != version + 1)
            ):
                raise ValueError(
                    f"unexpected configuration version at {marker}: {version} -> {current}"
                )
            version = current
            runtime = exercise(root, token, current, marker)
            checked = time.monotonic()
            cycles += 1
            sample = resources(daemon) | runtime
            sample["sqlite_bytes"] = sqlite_size()
            sample["commit_ms"] = round(1000 * (committed - before), 3)
            sample["management_ms"] = round(1000 * (checked - committed), 3)
            samples.append(sample)
            print(
                json.dumps(
                    {
                        "cycle": cycles,
                        "version": version,
                        "elapsed": round(time.monotonic() - start, 3),
                        **sample,
                    }
                )
            )
            time.sleep(max(0, min(start + seconds, before + 5) - time.monotonic()))
        duration = time.monotonic() - start
    # Compare equal windows after the first quarter of the run. A transient
    # connection at a sampling boundary should not dominate the comparison.
    if cycles >= 12:
        window = cycles // 4
        report = {
            "cycles": cycles,
            "churn_seconds": round(duration, 3),
            "window": window,
        }
        for key in samples[0]:
            values = [sample[key] for sample in samples]
            if key in ("commit_ms", "management_ms"):
                report[key] = latency_summary(values)
                continue
            report[key] = {
                "peak": max(values),
                "second_quarter_median": statistics.median(values[window : 2 * window]),
                "last_quarter_median": statistics.median(values[-window:]),
            }
        print(json.dumps({"resources": report}))


def ping_replies(output):
    return re.findall(
        r"^\[(\d+)\.(\d{6})\] \d+ bytes from 10\.42\.2\.2: icmp_seq=(\d+) ",
        output,
        re.MULTILINE,
    )


def interruption_summary(name, output, timing, *, require_vpp_500ms=False):
    replies = ping_replies(output)
    counts = re.findall(
        r"^(\d+) packets transmitted, (\d+) received,", output, re.MULTILINE
    )
    if (
        len(counts) != 1
        or int(counts[0][1]) != len(replies)
        or output.count("bytes from") != len(replies)
    ):
        raise ValueError(f"{name}: incomplete or inconsistent ping trace")
    before, after = timing["before"], timing["at_ready"]
    if not 10 <= before <= after <= len(replies) - 20:
        raise ValueError(f"{name}: incomplete baseline or recovery window")
    times = [int(s) * 1000000 + int(us) for s, us, _ in replies]
    seq = [int(n) for _, _, n in replies]
    if (
        seq[0] < 1
        or any(b <= a for a, b in pairwise(seq))
        or seq[-1] > int(counts[0][0])
    ):
        raise ValueError(f"{name}: duplicate, reversed or invalid sequence")
    if any(b < a for a, b in pairwise(times)):
        raise ValueError(f"{name}: ping clock moved backwards")
    # SIGINT can leave an outstanding request. Only count holes between replies.
    loss = seq[-1] - seq[0] + 1 - len(seq)
    gap = max(b - a for a, b in pairwise(times))
    ready = timing["ready_ns"] - timing["start_ns"]
    if name == "route-traffic":
        if ready <= 0 or seq[0] != 1 or after <= before:
            raise ValueError("invalid route traffic window")
        # Compare durations only: ping -D timestamps use the wall clock.
        if (times[-1] - times[0]) * 1000 < ready:
            raise ValueError("ping trace shorter than route traffic window")
        return {
            "route_traffic": {
                "elapsed_ms": round(ready / 1_000_000),
                "max_reply_gap_ms": round(gap / 1000, 2),
                "lost_between_replies": loss,
                "received": len(seq),
            }
        }
    if not 0 < ready <= 5_000_000_000:
        raise ValueError(f"{name}: invalid or late readiness")
    extra = {}
    if name == "vpp":
        if timing.get("batch_links"):
            extra["batch_links"] = True
        if "vpp_exit_code" in timing:
            if timing["vpp_exit_code"] != -signal.SIGKILL:
                raise ValueError("VPP crash simulation did not exit by SIGKILL")
            extra["vpp_exit_code"] = timing["vpp_exit_code"]
        if gap > 5_000_000:
            raise ValueError("VPP reply gap exceeded five seconds")
        if require_vpp_500ms and gap > 500_000:
            raise ValueError(f"VPP reply gap exceeded 500 ms: {gap} us")
        if "vpp_phases_ns" in timing:
            if "exit_wait" in timing:
                if timing["exit_wait"] != "pidfd":
                    raise ValueError("unknown VPP exit wait method")
                extra["exit_wait"] = timing["exit_wait"]
            phases = timing["vpp_phases_ns"]
            labels = ("exited", "cli_seen", "links_ready")
            durations = ("stop", "start_to_cli", "lab_links", "observe_address")
            if timing.get("router_links"):
                if "lean_plugins" in timing:
                    if timing["lean_plugins"] != list(RESTART_PLUGINS):
                        raise ValueError("unexpected VPP restart plugin profile")
                    extra["lean_plugins"] = timing["lean_plugins"]
                if timing.get("batch_links"):
                    raise ValueError("conflicting VPP link setup modes")
                extra["router_links"] = True
                labels = ("exited", "cli_seen")
                durations = ("stop", "start_to_cli", "observe_router_links_and_addresses")
            if set(phases) != set(labels):
                raise ValueError("incomplete VPP restart phases")
            stamps = [timing["start_ns"], *(phases[k] for k in labels), timing["ready_ns"]]
            if any(type(t) is not int for t in stamps) or any(b < a for a, b in pairwise(stamps)):
                raise ValueError("invalid VPP restart phase order")
            extra["phase_ms"] = {
                label: round((end - start) / 1_000_000, 2)
                for label, (start, end) in zip(
                    durations,
                    pairwise(stamps),
                    strict=True,
                )
            }
    elif loss:
        raise ValueError(f"{name}: missing replies")
    return {
        "restart": name,
        "ready_ms": round(ready / 1_000_000),
        "max_reply_gap_ms": round(gap / 1000, 2),
        "lost_between_replies": loss,
        "received": len(seq),
        **extra,
    }


@contextmanager
def interruption(node, name, evidence, *, vpp_phases=None, batch_links=False, router_links=False):
    path = (evidence or Path(".")) / f"{name}.ping"
    with path.open("w") as log:
        ping = sp.Popen(
            [
                "nsenter",
                "-t",
                str(node.pid),
                "-n",
                "ping",
                "-D",
                "-i",
                "0.02",
                "10.42.2.2",
            ],
            env={**os.environ, "LC_ALL": "C"},
            stdout=log,
        )
        try:
            wait(lambda: path.read_text().count("bytes from") >= 10, "baseline", ping)
            timing = {"before": path.read_text().count("bytes from")}

            def mark(action, phase):
                timing.setdefault("route_marks", []).append(
                    [action, phase, path.read_text().count("bytes from")]
                )

            timing["start_ns"] = time.monotonic_ns()
            yield mark
            timing["ready_ns"] = time.monotonic_ns()
            if vpp_phases is not None:
                vpp_phases = vpp_phases.copy()
                if "lean_plugins" in vpp_phases:
                    timing["lean_plugins"] = vpp_phases.pop("lean_plugins")
                if "exit_code" in vpp_phases:
                    timing["vpp_exit_code"] = vpp_phases.pop("exit_code")
                timing["vpp_phases_ns"] = vpp_phases
                timing["exit_wait"] = "pidfd"
                timing["batch_links"] = batch_links
                timing["router_links"] = router_links
            previous = path.read_text().count("bytes from")
            timing["at_ready"] = previous
            wait(
                lambda: path.read_text().count("bytes from") >= previous + 20,
                "forwarding recovery",
                ping,
            )
        finally:
            ping.send_signal(signal.SIGINT)
            ping.wait(timeout=3)
    if evidence:
        (evidence / f"{name}.timing.json").write_text(json.dumps(timing) + "\n")
    print(json.dumps(interruption_summary(name, path.read_text(), timing)))


def durable_state(db):
    schema = db.execute("SELECT max(version) FROM schema_version").fetchone()[0]
    assert schema in (1, 2, 3)
    running = db.execute(
        "SELECT r.commit_id, h.config_text FROM running_config r "
        "JOIN commit_history h USING(commit_id) WHERE r.id=1 "
        "AND h.seq=(SELECT max(seq) FROM commit_history)" if schema == 3 else
        "SELECT commit_id, config_text FROM running_config WHERE is_current=1"
    ).fetchall()
    history = db.execute("SELECT * FROM commit_history ORDER BY commit_id").fetchall()
    assert len(running) == 1 and "survive-restart" in running[0][1] and history
    return running, history


def cleanup_snapshot(db, state):
    running, history = state
    # SQLite rows contain only scalar values. Hash their tuple representation
    # so even BLOB columns are covered without exporting configuration text.
    return {
        "running_sha256": hashlib.sha256(repr(running).encode()).hexdigest(),
        "history_sha256": hashlib.sha256(repr(history).encode()).hexdigest(),
        "history_rows": len(history),
        "locks": db.execute("SELECT COUNT(*) FROM config_locks").fetchone()[0],
        "candidates": db.execute("SELECT COUNT(*) FROM candidate_configs").fetchone()[
            0
        ],
        "matched": db.execute(
            "SELECT COUNT(*) FROM config_locks JOIN candidate_configs USING(session_id) "
            "WHERE target='candidate' AND config_text LIKE '%uncommitted%'"
        ).fetchone()[0],
    }


def verify_cleanup(data):
    before, after = data["before"], data["after"]
    for key in ("running_sha256", "history_sha256"):
        if not re.fullmatch("[0-9a-f]{64}", before[key]) or before[key] != after[key]:
            raise ValueError(f"invalid or changed {key}")
    if not 0 < before["history_rows"] == after["history_rows"]:
        raise ValueError("empty or changed commit history")
    for key in ("locks", "candidates", "matched"):
        if before[key] != 1 or after[key] != 0:
            raise ValueError(f"unexpected candidate cleanup: {key}")
    rows = data["startup_cleanup"]
    if (
        len(rows) != 1
        or not 0 <= data["previous_audit_id"] < rows[0]["id"]
        or rows[0]["result"] != "success"
        or rows[0]["details"] != "removed 1 lock(s), 1 candidate config(s)"
    ):
        raise ValueError("missing, stale or invalid startup cleanup audit")


@contextmanager
def pending_candidate(evidence=None):
    command, data = netconf_request(
        "<lock><target><candidate/></target></lock>",
        "<edit-config><target><candidate/></target><config>"
        "<system><host-name>uncommitted</host-name></system></config></edit-config>",
    )
    # Keep stdin open until SIGKILL so normal session cleanup cannot run.
    with sp.Popen(command, stdin=sp.PIPE, stdout=sp.PIPE, text=True) as client:
        try:
            client.stdin.write(data)
            client.stdin.flush()
            with closing(sqlite3.connect("file:router.db?mode=ro", uri=True)) as db:
                wait(
                    lambda: db.execute(
                        "SELECT 1 FROM config_locks JOIN candidate_configs USING(session_id) "
                        "WHERE target='candidate' AND config_text LIKE '%uncommitted%'"
                    ).fetchone(),
                    "locked NETCONF candidate",
                    client,
                )
                before = durable_state(db)
                snapshot = cleanup_snapshot(db, before)
                audit_id = db.execute(
                    "SELECT COALESCE(MAX(id), 0) FROM audit_log"
                ).fetchone()[0]
            yield
            client.wait(timeout=5)
        finally:
            if client.poll() is None:
                client.kill()
    with closing(sqlite3.connect("file:router.db?mode=ro", uri=True)) as db:
        after = durable_state(db)
        assert after == before
        cleanup = db.execute(
            "SELECT id, result, details FROM audit_log WHERE id > ? AND action='startup_cleanup'",
            (audit_id,),
        ).fetchall()
        data = {
            "before": snapshot,
            "after": cleanup_snapshot(db, after),
            "previous_audit_id": audit_id,
            "startup_cleanup": [
                {"id": key, "result": result, "details": details}
                for key, result, details in cleanup
            ],
        }
    verify_cleanup(data)
    if evidence:
        raw = (json.dumps(data) + "\n").encode()
        (evidence / "cleanup.json").write_bytes(raw)
        print("cleanup_sha256", hashlib.sha256(raw).hexdigest())
    print(
        "PASS NETCONF candidate cleanup and unchanged running configuration and history"
    )


def stop_lab_vpp(proc, crash):
    # Timed Popen.wait() on Python 3.11 can sleep for up to 50 ms after
    # exit. Wait on the child pidfd so the replacement can start promptly.
    fd = os.pidfd_open(proc.pid)
    try:
        poller = select.poll()
        poller.register(fd, select.POLLIN)
        proc.send_signal(signal.SIGKILL if crash else signal.SIGTERM)
        if not poller.poll(8000):
            raise sp.TimeoutExpired(proc.args, 8)
        return proc.wait()
    finally:
        os.close(fd)


def restarts(
    root, token, node, daemon, frr, vpp, evidence, *,
    batch_links=False, crash_vpp=False, router_links=False, lean_plugins=False,
):
    commit(token, "survive-restart")
    with pending_candidate(evidence), interruption(node, "routerd", evidence):
        daemon.kill()
        daemon.wait(timeout=5)
        daemon = start_router(root)
        assert "survive-restart" in run(root / "usr/bin/arca", "show", "configuration")
    exercise(root, token)
    assert "rollback archive validation: ok" in run(
        root / "usr/bin/arca", "check", "upgrade"
    )
    with interruption(node, "frr", evidence):
        for proc in reversed(frr):
            proc.terminate()
            proc.wait(timeout=5)
        frr = start_frr()
        print(run("ip", "-br", "address"))
        wait(
            lambda: (
                "10.42.2.0/24"
                in sp.run(
                    ["vtysh", "-d", "zebra", "-c", "show ip route"],
                    capture_output=True,
                    text=True,
                    timeout=3,
                    check=False,
                ).stdout
            ),
            "FRR connected route",
        )
    exercise(root, token)
    phases = {}
    with interruption(
        node, "vpp", evidence, vpp_phases=phases,
        batch_links=batch_links, router_links=router_links,
    ):
        exit_code = stop_lab_vpp(vpp, crash_vpp)
        if crash_vpp:
            phases["exit_code"] = exit_code
        phases["exited"] = time.monotonic_ns()
        Path("/run/vpp/cli").unlink(missing_ok=True)
        vpp = start_vpp(
            phases=phases, batch_links=batch_links, router_links=router_links,
            lean_plugins=lean_plugins,
        )
        if lean_plugins:
            phases["lean_plugins"] = list(RESTART_PLUGINS)

        def addresses_restored():
            addresses = cli("show interface address")
            return all(f"10.42.{i}.1/24" in addresses for i in (1, 2))

        wait(
            addresses_restored,
            "address replay",
            daemon,
            interval=0.01 if batch_links or router_links else 0.1,
        )
    if lean_plugins:
        shutil.copyfile("vpp.conf", evidence / "restart-after.conf")
    exercise(root, token)
    assert all(proc.poll() is None for proc in [daemon, vpp, *frr])
    assert commit(token, "after-restarts")
    return daemon, frr, vpp


def throughput(nodes, prefix):
    env = os.environ.copy()
    if prefix:
        env["LD_LIBRARY_PATH"] = os.pathsep.join(
            str(prefix / lib) for lib in ("usr/lib/x86_64-linux-gnu", "usr/lib64")
        )
    binary = prefix / "usr/bin/iperf3" if prefix else "iperf3"
    client, server = (["nsenter", "-t", str(node.pid), "-n", binary] for node in nodes)
    for reverse in (False, True):
        with sp.Popen([*server, "-s", "-1"], env=env, stdout=sp.DEVNULL) as listener:
            try:
                wait(
                    lambda: "5201" in run(*server[:-1], "ss", "-ltn"),
                    "iperf3",
                    listener,
                )
                args = [*client, "-c", "10.42.2.2", "-t", "10", "-J"]
                if reverse:
                    args.append("-R")
                result = json.loads(
                    sp.check_output(args, env=env, timeout=20, text=True)
                )["end"]
                assert listener.wait(timeout=3) == 0
            finally:
                if listener.poll() is None:
                    listener.kill()
        bps = result["sum_received"]["bits_per_second"]
        assert bps > 0
        print(
            json.dumps(
                {
                    "reverse": reverse,
                    "tcp_mbps": round(bps / 1e6, 2),
                    "retransmits": result["sum_sent"]["retransmits"],
                }
            )
        )


def route_batch(count):
    if not 3 <= count <= 10000:
        raise ValueError("route count must be 3..10000")
    first = ipaddress.IPv4Address("198.18.0.1")
    prefixes = {f"{first + i}/32" for i in range(count)}
    probes = [str(first + i) for i in (0, count // 2, count - 1)]
    return prefixes, probes


ROUTE_STEPS = (1, 2, 5, 10)


def route_stages(count, steps):
    if steps not in ROUTE_STEPS or count % steps or count // steps < 3:
        raise ValueError(
            "route steps must divide the route count into groups of at least three"
        )
    size = count // steps
    for direction, levels in (
        ("add", range(1, steps + 1)),
        ("withdraw", range(steps - 1, -1, -1)),
    ):
        for i, level in enumerate(levels, 1):
            action = direction if steps == 1 else f"{direction}-{i}"
            yield action, level * size


def kernel_routes_match(routes, expected):
    # This namespace has exactly two connected routes plus the test batch.
    connected = {"10.42.1.0/24": "ge0-0-0", "10.42.2.0/24": "ge0-0-1"}
    if not isinstance(routes, list) or len(routes) != len(expected) + len(connected):
        return False
    seen = set()
    for route in routes:
        if not isinstance(route, dict) or not isinstance(route.get("dst"), str):
            return False
        if route.get("flags") or route.get("type", "unicast") != "unicast":
            return False
        dst = route["dst"]
        if dst in connected:
            if (
                route.get("protocol") != "kernel"
                or route.get("scope") != "link"
                or route.get("dev") != connected.pop(dst)
                or "gateway" in route
            ):
                return False
            continue
        prefix = dst if "/" in dst else dst + "/32"
        if (
            prefix not in expected
            or prefix in seen
            # FRR RTPROT_ZSTATIC is printed numerically without rt_protos aliases.
            or route.get("protocol") not in ("static", "zstatic", "196", 196)
            or route.get("gateway") != "10.42.2.2"
            or route.get("dev") != "ge0-0-1"
            or "nexthops" in route
        ):
            return False
        seen.add(prefix)
    return not connected and seen == expected


def routes_match(rib, fib, expected):
    # This isolated zebra instance has no other static routes. A prefix key
    # alone does not mean the route won selection or reached the kernel.
    if rib.keys() != expected or not re.search(
        r"^10\.42\.2\.0/24\b", fib, re.MULTILINE
    ):
        return False
    for prefix, entries in rib.items():
        if len(entries) != 1:
            return False
        route = entries[0]
        hops = route.get("nexthops", [])
        if not (
            route.get("prefix") == prefix
            and route.get("prefixLen") == 32
            and route.get("vrfId") == 0
            and route.get("table") == 254
            and route.get("protocol") == "static"
            and route.get("selected")
            and route.get("installed")
            and len(hops) == 1
            and hops[0].get("ip") == "10.42.2.2"
            and hops[0].get("interfaceName") == "ge0-0-1"
            and hops[0].get("active")
            and hops[0].get("fib")
        ):
            return False

    # Read each VPP entry separately: a drop or unresolved adjacency must
    # not borrow a matching next hop from the following prefix.
    seen = set()
    for match in re.finditer(
        r"^(198\.1[89]\.\d+\.\d+/\d+)[^\n]*((?:\n[ \t]+[^\n]*)*)", fib, re.MULTILINE
    ):
        prefix, body = match.groups()
        if prefix not in expected or prefix in seen:
            return False
        # The lab owns both MACs. Require CE2 destination, link2 source
        # and IPv4 EtherType on the adjacency line itself.
        if "buckets:1 " not in body or not re.search(
            r"ipv4 via 10\.42\.2\.2 host-link2: [^\n]* 0200000000020200000001020800[ \t]*$",
            body,
            re.MULTILINE,
        ):
            return False
        seen.add(prefix)
    return seen == expected


def check_route_probe(output, addr, added):
    expected = "3 received, 0% packet loss" if added else "0 received,"
    summaries = [line for line in output.splitlines() if "packets transmitted" in line]
    if (
        not output.startswith(f"PING {addr} ")
        or len(summaries) != 1
        or not summaries[0].startswith(f"3 packets transmitted, {expected}")
    ):
        raise ValueError(f"unexpected route probe result: {output}")


def neighbor_tables():
    return run("ip", "neigh", "show") + "\n" + cli("show ip neighbors") + "\n"


def dynamic_neighbors(text):
    return all(
        re.search(
            rf"^\s*[\d.]+\s+10\.42\.{i}\.2\s+D\s+02:00:00:00:00:0{i}\s+host-link{i}\s*$",
            text,
            re.MULTILINE,
        )
        for i in (1, 2)
    )


def pinned_neighbors(text):
    # Each CE must have the same permanent mapping in Linux and VPP.
    rows = [line.split() for line in text.splitlines()]
    for i in (1, 2):
        ip = f"10.42.{i}.2"
        mac = f"02:00:00:00:00:0{i}"
        linux = [row for row in rows if row and row[0] == ip]
        vpp = [row[1:] for row in rows if len(row) > 1 and row[1] == ip]
        if linux != [[ip, "dev", f"ge0-0-{i - 1}", "lladdr", mac, "PERMANENT"]]:
            return False
        if vpp != [[ip, "S", mac, f"host-link{i}"]]:
            return False
    return True


def pin_lcp_neighbors():
    # Linux Netlink can rebuild VPP state from the kernel during a burst.
    # Mirror the lab's static CE neighbors on the LCP interfaces as well.
    for i in (1, 2):
        run(
            "ip",
            "neigh",
            "replace",
            f"10.42.{i}.2",
            "lladdr",
            f"02:00:00:00:00:0{i}",
            "nud",
            "permanent",
            "dev",
            f"ge0-0-{i - 1}",
        )


NETLINK_BUFFER_BYTES = {
    "default": None,
    "512k": 512 << 10,
    "1m": 1 << 20,
    "2m": 2 << 20,
    "4m": 4 << 20,
    "8m": 8 << 20,
    "16m": 16 << 20,
    "32m": 32 << 20,
    "64m": 64 << 20,
}

# Requests via VPP startup.conf use ordinary SO_RCVBUF and can be capped.
NETLINK_STARTUP_BYTES = {
    "vpp-64k": 65536,
    "vpp-2m": 2 << 20,
    "vpp-4m": 4 << 20,
    "vpp-8m": 8 << 20,
}
NETLINK_MODES = (*NETLINK_BUFFER_BYTES, *NETLINK_STARTUP_BYTES)
NETLINK_BATCH_SIZES = (256, 2048)
NETLINK_BATCH_DELAYS_MS = (1, 50)


def netlink_config(rx_bytes, batch_size, delay_ms=None):
    settings = []
    if rx_bytes is not None:
        settings.append(f"nl-rx-buffer-size {rx_bytes}")
    if batch_size is not None:
        settings.append(f"nl-batch-size {batch_size}")
    if delay_ms is not None:
        settings.append(f"nl-batch-delay-ms {delay_ms}")
    return "linux-nl { " + " ".join(settings) + " }"


def netlink_routes(vpp, rows):
    """Return subscribed route sockets owned by the disposable VPP child."""
    if vpp.poll() is not None:
        raise RuntimeError(f"lab {Path(vpp.args[0]).name} exited: {vpp.returncode}")
    sockets = {}
    for fd in Path(f"/proc/{vpp.pid}/fd").iterdir():
        try:
            sockets[os.readlink(fd)] = int(fd.name)
        except FileNotFoundError:
            continue
    return [
        (row, sockets[f"socket:[{row[-1]}]"])
        for row in rows
        if row[1] == "0" and int(row[3], 16) and f"socket:[{row[-1]}]" in sockets
    ]


def zebra_subscription(groups, channel):
    # FRR 8.4 subscribes both sockets to link notifications. Only the
    # routing socket subscribes to RTMGRP_IPV4_ROUTE (0x40).
    if channel == "routes":
        return bool(groups & 0x40)
    if channel == "links":
        return groups & 0x51 == 0x11
    raise ValueError("unknown zebra channel")


ZEBRA_ROUTE_BUFFERS = ("default", "16m", "64m", "128m", "160m", "192m", "224m", "256m")


def netlink_sample(vpp, mode="default", *, zebra_channel=None):
    rows = [
        line.split() for line in Path("/proc/net/netlink").read_text().splitlines()[1:]
    ]
    matches = netlink_routes(vpp, rows)
    if zebra_channel:
        matches = [(row, fd) for row, fd in matches if zebra_subscription(int(row[3], 16), zebra_channel)]
    if len(matches) != 1:
        raise RuntimeError(f"expected one subscribed NETLINK_ROUTE socket, found {len(matches)}")
    row, fd = matches[0]
    inode = int(row[-1])
    libc = ctypes.CDLL(None, use_errno=True)
    if not hasattr(libc, "pidfd_getfd"):
        raise RuntimeError("Netlink measurement requires libc pidfd_getfd")
    pidfd = os.pidfd_open(vpp.pid)
    try:
        duplicate = libc.pidfd_getfd(pidfd, fd, 0)
        if duplicate < 0:
            raise OSError(ctypes.get_errno(), "pidfd_getfd on lab VPP")
    finally:
        os.close(pidfd)
    with socket.socket(fileno=duplicate) as sock:
        if (sock.family, sock.proto, os.fstat(duplicate).st_ino) != (
            socket.AF_NETLINK,
            socket.NETLINK_ROUTE,
            inode,
        ):
            raise RuntimeError("VPP Netlink socket changed during measurement")
        before = sock.getsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF)
        if zebra_channel == "routes" and mode in ZEBRA_ROUTE_BUFFERS and mode != "default":
            requested = int(mode[:-1]) << 20
        else:
            requested = None if mode in NETLINK_STARTUP_BYTES else NETLINK_BUFFER_BYTES[mode]
        if requested is not None:
            # Linux doubles the requested bytes. No global sysctl changes.
            sock.setsockopt(
                socket.SOL_SOCKET, getattr(socket, "SO_RCVBUFFORCE", 33), requested
            )
        actual = sock.getsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF)
        if requested is not None and actual != 2 * requested:
            raise RuntimeError("unexpected effective Netlink buffer size")
    return {
        "inode": inode,
        "initial_bytes": before,
        "effective_bytes": actual,
        "drops": int(row[8]),
    }


@contextmanager
def watch_netlink(vpp, before, enabled):
    # Do not hold a duplicate descriptor: that would keep a replaced socket
    # subscribed and count notifications after VPP had stopped reading it.
    if not enabled:
        yield None
        return
    stop = threading.Event()
    samples = []

    def observe():
        inode = str(before["inode"])
        while not stop.is_set():
            rows = Path("/proc/net/netlink").read_text().splitlines()[1:]
            for line in rows:
                row = line.split()
                if row[-1] == inode:
                    break
            else:
                # During resync the new socket may not yet be subscribed.
                matches = netlink_routes(vpp, [line.split() for line in rows])
                if len(matches) != 1:
                    stop.wait(0.001)
                    continue
                row, _ = matches[0]
                inode = row[-1]
            samples.append((time.monotonic(), int(row[4]), int(row[8]), int(inode)))
            stop.wait(0.001)

    with ThreadPoolExecutor(max_workers=1) as pool:
        watcher = pool.submit(observe)
        try:
            yield samples
        finally:
            stop.set()
        watcher.result()


def route_scale(
    nodes,
    token,
    daemon,
    count,
    evidence,
    dynamic=False,
    *,
    vpp=None,
    buffer=None,
    sample=False,
    steps=1,
    mark=None,
):
    _, probes = route_batch(count)
    if not dynamic:
        pin_lcp_neighbors()
    for addr in probes:
        run(
            "nsenter",
            "-t",
            str(nodes[1].pid),
            "-n",
            "ip",
            "addr",
            "add",
            addr + "/32",
            "dev",
            "edge",
        )

    snapshot = {}

    def converged(expected):
        if dynamic:
            # Generate demand for both CE adjacencies, including after a
            # Netlink resync. Keep these probes separate from scored pings.
            probe = sp.run(
                [
                    "nsenter",
                    "-t",
                    str(nodes[0].pid),
                    "-n",
                    "ping",
                    "-c",
                    "1",
                    "-W",
                    "0.2",
                    "10.42.2.2",
                ],
                capture_output=True,
                text=True,
                env={**os.environ, "LC_ALL": "C"},
                timeout=3,
                check=False,
            )
            if evidence:
                with (evidence / f"routes-{action}-arp.ping").open("a") as stream:
                    stream.write(probe.stdout)
            if probe.returncode == 1:
                return False
            probe.check_returncode()
            if not dynamic_neighbors(neighbor_tables()):
                return False
        rib = json.loads(run("vtysh", "-d", "zebra", "-c", "show ip route static json"))
        kernel = json.loads(run("ip", "-j", "-4", "route", "show", "table", "main"))
        fib = cli("show ip fib")
        snapshot.update(rib=rib, kernel_routes=kernel, fib=fib)
        return kernel_routes_match(kernel, expected) and routes_match(
            rib, fib, expected
        )

    for action, target in route_stages(count, steps):
        expected = route_batch(target)[0] if target else set()
        extra = "".join(
            f"set routing-options static route {prefix} next-hop 10.42.2.2\n"
            for prefix in sorted(expected)
        )
        baseline = neighbor_tables()
        if evidence:
            (evidence / f"routes-{action}-before.txt").write_text(baseline)
        check_neighbors = dynamic_neighbors if dynamic else pinned_neighbors
        if not check_neighbors(baseline):
            raise ValueError(f"{action}: invalid baseline CE neighbors")
        netlink_before = netlink_sample(vpp, buffer) if buffer else None
        if mark:
            mark(action, "start")
        start = time.monotonic()
        snapshot.clear()
        committed = None
        try:
            with watch_netlink(vpp, netlink_before, sample) as observations:
                commit(token, "routes-" + action, extra)
                committed = time.monotonic()
                if mark:
                    mark(action, "committed")
                try:
                    if dynamic and evidence:
                        (evidence / f"routes-{action}-committed.txt").write_text(
                            neighbor_tables()
                        )
                    wait(
                        lambda expected=expected: converged(expected),
                        action + " FRR/Linux/VPP routes",
                        daemon,
                    )
                finally:
                    finished = time.monotonic()
                    if mark:
                        mark(action, "converged")
        finally:
            if committed is not None:
                final = neighbor_tables()
            if evidence and committed is not None:
                if buffer:
                    snapshot["netlink"] = {
                        "before": netlink_before,
                        "after": netlink_sample(vpp),
                    }
                    if sample:
                        snapshot["netlink_samples"] = [
                            s for s in observations if s[0] <= committed
                        ]
                        snapshot["netlink_followup"] = [
                            s for s in observations if committed < s[0] <= finished
                        ]
                snapshot.update(start=start, committed=committed, finished=finished)
                with gzip.open(evidence / f"routes-{action}.json.gz", "wt") as stream:
                    json.dump(snapshot, stream)
                (evidence / f"routes-{action}-neighbors.txt").write_text(final)
        if not check_neighbors(final):
            raise ValueError(f"{action}: invalid final CE neighbors")
        print(
            json.dumps(
                {
                    "routes": count,
                    "action": action,
                    "target_routes": target,
                    "commit_ms": round(1000 * (committed - start)),
                    "converged_ms": round(1000 * (finished - start)),
                    **resources(daemon),
                }
            )
        )
        for addr in probes:
            result = sp.run(
                [
                    "nsenter",
                    "-t",
                    str(nodes[0].pid),
                    "-n",
                    "ping",
                    "-c",
                    "3",
                    "-i",
                    "0.1",
                    "-W",
                    "1",
                    addr,
                ],
                capture_output=True,
                env={**os.environ, "LC_ALL": "C"},
                text=True,
                timeout=5,
                check=False,
            )
            if evidence:
                (evidence / f"routes-{action}-{addr}.ping").write_text(result.stdout)
            installed = addr + "/32" in expected
            assert result.returncode == (0 if installed else 1), result.stdout
            check_route_probe(result.stdout, addr, installed)


def route_monitor(root, evidence, stage):
    """Compare cached CLI and Prometheus status after a stable sampling interval."""
    prefix = "arca_router_vpp_netlink_"
    with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as reply:
        metrics = reply.read().decode()
    values = {}
    for line in metrics.splitlines():
        if line.startswith(prefix):
            name, value = line.split()
            values[name.removeprefix(prefix)] = float(value)
    output = run(root / "usr/bin/arca", "show", "lcp")
    (evidence / f"{stage}.lcp").write_text(output + "\n")
    (evidence / f"{stage}.metrics").write_text(metrics)
    if values.get("available") != 1 or not (
        0 <= time.time() - values["last_sample_timestamp_seconds"] < 4
    ):
        raise ValueError(f"{stage}: no fresh Netlink socket observation")
    drops = values["observed_drops_total"]
    changes = values["replacements_total"]
    if (
        f" {drops:g} observed drops, {changes:g} socket changes\n" not in output + "\n"
        or f" {values['socket_drops']:g} drops on current socket\n" not in output + "\n"
    ):
        raise ValueError(f"{stage}: CLI and Prometheus disagree")
    print(json.dumps({"route_monitor": stage, **values}))
    return values


def check_netlink_loss(root, evidence, vpp, node):
    # Only the isolated child is paused. Use a separate table so no lab
    # destination changes its selected path in the default table.
    pin_lcp_neighbors()
    time.sleep(2)
    before = route_monitor(root, evidence, "loss-before")
    original = netlink_sample(vpp)
    if original["drops"] or original["effective_bytes"] > 131072:
        raise ValueError(f"expected a clean small receive buffer: {original}")
    start = int(time.time())
    vpp.send_signal(signal.SIGSTOP)
    try:
        run(
            "ip",
            "-batch",
            "-",
            input="".join(
                f"route add blackhole 198.18.{i // 256}.{i % 256}/32 table 4242\n"
                for i in range(2000)
            ),
        )
        stalled = netlink_sample(vpp)
        assert stalled["inode"] == original["inode"] and stalled["drops"] > 0
        time.sleep(2)
    finally:
        vpp.send_signal(signal.SIGCONT)

    def replacement_sampled():
        return "Socket changed" in run(root / "usr/bin/arca", "show", "lcp")

    wait(replacement_sampled, "VPP route socket replacement", vpp)
    after = route_monitor(root, evidence, "loss-after")
    current = netlink_sample(vpp)
    assert current["inode"] != original["inode"] and current["drops"] == 0
    assert (
        after["observed_drops_total"] - before["observed_drops_total"]
        == stalled["drops"]
    )
    assert after["replacements_total"] - before["replacements_total"] == 1
    drop = after["last_drop_timestamp_seconds"]
    changed = after["last_replacement_timestamp_seconds"]
    assert start <= drop <= changed <= time.time()
    text = (evidence / "loss-after.lcp").read_text()
    for field, stamp in (("Drop observed", drop), ("Socket changed", changed)):
        assert (
            f"{field:18} " + time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(stamp))
            in text
        )
    replies = run(
        "nsenter",
        "-t",
        str(node.pid),
        "-n",
        "ping",
        "-c",
        "3",
        "-W",
        "1",
        "-i",
        "0.2",
        "10.42.2.2",
        env={**os.environ, "LC_ALL": "C"},
    )
    (evidence / "loss-after.ping").write_text(replies + "\n")
    assert "3 packets transmitted, 3 received," in replies
    print(
        json.dumps(
            {"before": original, "stalled": stalled, "after": current, "start": start}
        )
    )


def check_route_watch(root, evidence):
    target = "10.42.2.99"
    # Check the real neighbor as well as the deliberately divergent route.
    # The former can have a VPP-only adjacency host entry after ARP.
    (evidence / "watch-neighbor.fib").write_text(
        cli("show ip fib 10.42.2.2 detail") + "\n"
    )
    label = f'destination="{target}"'
    prefix = "arca_router_route_watch_"

    def observe(stage, state, vpp):
        deadline = time.monotonic() + 22
        while True:
            text = run(root / "usr/bin/arca", "show", "lcp")
            if (
                f"Route watch {target}: {state} (zebra=10.42.2.0/24 linux=10.42.2.0/24 vpp={vpp})"
                in text
                and "Route watch 10.42.2.2: ok (zebra=10.42.2.0/24 linux=10.42.2.0/24 vpp=10.42.2.0/24)"
                in text
            ):
                break
            if time.monotonic() > deadline:
                raise ValueError(f"{stage}: unexpected CLI status: {text}")
            time.sleep(0.25)
        with urllib.request.urlopen(
            "http://127.0.0.1:9090/metrics", timeout=5
        ) as reply:
            metrics = reply.read().decode()
        (evidence / f"watch-{stage}.lcp").write_text(text + "\n")
        (evidence / f"watch-{stage}.metrics").write_text(metrics)
        values = dict(
            line.split() for line in metrics.splitlines() if line.startswith(prefix)
        )
        assert values[f'{prefix}state{{{label},state="{state}"}}'] == "1"
        assert values[f'{prefix}state{{destination="10.42.2.2",state="ok"}}'] == "1"
        return [
            int(values[f"{prefix}{event}_timestamp_seconds{{{label}}}"])
            for event in ("last_mismatch", "last_recovery")
        ]

    assert observe("before", "ok", "10.42.2.0/24") == [0, 0]
    start = int(time.time())
    route = f"{target}/32 via 10.42.2.2 host-link2"
    cli(f"ip route add {route}")
    try:
        detected, recovery = observe("fault", "mismatch", f"{target}/32")
        assert start <= detected <= time.time() and not recovery
    finally:
        removed = int(time.time())
        cli(f"ip route del {route}")
    previous, recovered = observe("after", "ok", "10.42.2.0/24")
    assert previous == detected and removed <= recovered <= time.time()
    print(
        json.dumps(
            {
                "watch_start": start,
                "mismatch": detected,
                "removed": removed,
                "recovered": recovered,
            }
        )
    )


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("package", type=Path)
    parser.add_argument("--seconds", type=int, default=0)
    parser.add_argument("--upgrade", type=Path)
    parser.add_argument("--restarts", action="store_true")
    parser.add_argument(
        "--router-links", action="store_true",
        help="let routerd create both AF_PACKET links using an isolated PCI name fixture",
    )
    parser.add_argument(
        "--lean-plugins", action="store_true",
        help="compare an explicit VPP plugin allowlist for router-managed restart tests",
    )
    parser.add_argument(
        "--crash-vpp", action="store_true",
        help="simulate abrupt loss of the lab VPP child instead of a graceful restart",
    )
    parser.add_argument(
        "--batch-restart-links", action="store_true",
        help="compare single-exec AF_PACKET setup and 10 ms polling on VPP restart",
    )
    parser.add_argument("--throughput", action="store_true")
    parser.add_argument("--routes", type=int, default=0)
    parser.add_argument(
        "--route-traffic",
        action="store_true",
        help="measure continuous CE ping across all route changes and probes",
    )
    parser.add_argument(
        "--route-steps",
        type=int,
        choices=ROUTE_STEPS,
        default=1,
        help="split addition and withdrawal into this many separate commits each",
    )
    parser.add_argument("--dynamic-arp", action="store_true")
    parser.add_argument("--check-route-monitor", action="store_true")
    parser.add_argument("--check-route-watch", action="store_true")
    parser.add_argument("--check-netlink-loss", action="store_true")
    parser.add_argument(
        "--sample-netlink",
        action="store_true",
        help="sample route socket queues and drops through convergence",
    )
    parser.add_argument(
        "--netlink-buffer",
        choices=NETLINK_MODES,
        help="measure the route socket; vpp-* uses startup.conf, other sizes use SO_RCVBUFFORCE",
    )
    parser.add_argument(
        "--netlink-batch-size",
        type=int,
        choices=NETLINK_BATCH_SIZES,
        help="set linux-nl notification batch size in the disposable VPP",
    )
    parser.add_argument("--iperf-root", type=Path)
    parser.add_argument(
        "--netlink-batch-delay-ms",
        type=int,
        choices=NETLINK_BATCH_DELAYS_MS,
        help="set linux-nl notification batch delay in the disposable VPP",
    )
    parser.add_argument(
        "--evidence-dir", type=Path, help="new private directory outside lab mounts"
    )
    args = parser.parse_args()
    if args.routes and not 3 <= args.routes <= 10000:
        parser.error("--routes must be 3..10000")
    if args.route_traffic and not (args.routes and args.evidence_dir):
        parser.error("--route-traffic requires --routes and --evidence-dir")
    if args.route_steps > 1 and (
        args.routes % args.route_steps or args.routes // args.route_steps < 3
    ):
        parser.error("--route-steps requires equal groups of at least three routes")
    if args.dynamic_arp and not args.routes:
        parser.error("--dynamic-arp requires --routes")
    if args.netlink_buffer and not (args.routes and args.evidence_dir):
        parser.error("--netlink-buffer requires --routes and --evidence-dir")
    if args.sample_netlink and not args.netlink_buffer:
        parser.error("--sample-netlink requires --netlink-buffer")
    if args.check_route_monitor and not args.sample_netlink:
        parser.error("--check-route-monitor requires --sample-netlink")
    if args.check_route_watch and not args.evidence_dir:
        parser.error("--check-route-watch requires --evidence-dir")
    if args.batch_restart_links and not args.restarts:
        parser.error("--batch-restart-links requires --restarts")
    if args.crash_vpp and not (args.restarts and args.evidence_dir):
        parser.error("--crash-vpp requires --restarts and --evidence-dir")
    if args.lean_plugins and not args.router_links:
        parser.error("--lean-plugins requires --router-links")
    if args.router_links and (
        not args.restarts or not args.evidence_dir or args.batch_restart_links or args.routes
    ):
        parser.error("--router-links requires a restart capture without batch links or route scale")
    if args.check_route_watch and args.seconds and (args.restarts or args.upgrade):
        parser.error("a watch soak requires the same daemon throughout")
    if args.check_netlink_loss and (
        not args.evidence_dir
        or args.routes
        or args.seconds
        or args.restarts
        or args.upgrade
        or args.throughput
    ):
        parser.error("--check-netlink-loss requires a separate run with --evidence-dir")
    if args.netlink_batch_size and not args.netlink_buffer:
        parser.error("--netlink-batch-size requires --netlink-buffer")
    if args.netlink_batch_delay_ms and not args.netlink_buffer:
        parser.error("--netlink-batch-delay-ms requires --netlink-buffer")
    root = args.package.resolve()
    prefix = args.iperf_root.resolve() if args.iperf_root else None
    other = args.upgrade.resolve() if args.upgrade else None
    evidence = args.evidence_dir.absolute() if args.evidence_dir else None
    lock = isolate()
    nodes = fabric()
    if args.router_links:
        map_lab_ports(nodes)
    nl_rx_bytes = NETLINK_STARTUP_BYTES.get(args.netlink_buffer)
    if args.check_netlink_loss:
        nl_rx_bytes = NETLINK_STARTUP_BYTES["vpp-64k"]
    vpp = start_vpp(
        nl_rx_bytes=nl_rx_bytes,
        nl_batch_size=args.netlink_batch_size,
        nl_delay_ms=args.netlink_batch_delay_ms,
        router_links=args.router_links,
        lean_plugins=args.lean_plugins,
    )
    frr = start_frr()
    if evidence:
        record_environment(evidence, [root, other] if other else [root])
        if args.lean_plugins:
            shutil.copyfile("vpp.conf", evidence / "restart-before.conf")
        if (
            nl_rx_bytes is not None
            or args.netlink_batch_size
            or args.netlink_batch_delay_ms
        ):
            shutil.copyfile("vpp.conf", evidence / "route-startup.conf")
    token = prepare()
    try:
        extra = ["--route-watch=10.42.2.99,10.42.2.2"] if args.check_route_watch else []
        daemon = start_router(root, *extra)
        print(run(root / "usr/bin/arca", "version"))
        print(cli("show interface address"))
        if not args.dynamic_arp:
            for i in (1, 2):
                cli(
                    f"set ip neighbor host-link{i} 10.42.{i}.2 02:00:00:00:00:0{i} static"
                )
        print(
            run(
                "nsenter",
                "-t",
                str(nodes[0].pid),
                "-n",
                "ping",
                "-c",
                "3",
                "-i",
                "0.2",
                "-W",
                "1",
                "10.42.2.2",
            )
        )
        exercise(root, token)
        if args.check_route_watch:
            check_route_watch(root, evidence)
        if args.check_netlink_loss:
            check_netlink_loss(root, evidence, vpp, nodes[0])
            exercise(root, token)
        if args.throughput:
            throughput(nodes, prefix)
        if args.routes:
            if args.check_route_monitor:
                initial = route_monitor(root, evidence, "before")
                initial_inode = netlink_sample(vpp)["inode"]
            monitor = (
                interruption(nodes[0], "route-traffic", evidence)
                if args.route_traffic
                else nullcontext()
            )
            with monitor as mark:
                route_scale(
                    nodes,
                    token,
                    daemon,
                    args.routes,
                    evidence,
                    args.dynamic_arp,
                    vpp=vpp,
                    buffer=args.netlink_buffer,
                    sample=args.sample_netlink,
                    steps=args.route_steps,
                    mark=mark,
                )
            if args.check_route_monitor:
                final = route_monitor(root, evidence, "after")
                current = netlink_sample(vpp)
                if current["drops"] != final["socket_drops"]:
                    raise ValueError("monitor disagrees with current drop counter")
                replaced = current["inode"] != initial_inode
                changes = final["replacements_total"] - initial["replacements_total"]
                if replaced != (changes > 0):
                    raise ValueError(
                        "monitor disagrees with VPP socket identity change"
                    )
        if other:
            with traffic(nodes[0], 8):
                daemon = upgrade(root, other, daemon, token)
                daemon = upgrade(other, root, daemon, token, rollback=True)
                assert commit(token, "restored")
        if args.restarts:
            daemon, frr, vpp = restarts(
                root, token, nodes[0], daemon, frr, vpp, evidence,
                batch_links=args.batch_restart_links,
                crash_vpp=args.crash_vpp,
                router_links=args.router_links,
                lean_plugins=args.lean_plugins,
            )
        if args.seconds:
            churn(root, token, daemon, nodes[0], args.seconds)
        print(
            "PASS management and forwarding", daemon.pid, vpp.pid, [p.pid for p in frr]
        )
    except Exception:
        if Path("router.log").exists():
            with Path("router.log").open(errors="replace") as stream:
                tail = deque(stream, maxlen=15)
            for line in tail:
                if not any(
                    word in line.lower()
                    for word in ("token", "ssh-key", "password", "secret")
                ):
                    print(line.rstrip())
        raise
    finally:
        os.close(lock)


if __name__ == "__main__":
    main()
