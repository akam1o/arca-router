"""Run extracted packages against a disposable VPP, FRR and SQLite datastore."""

import argparse
import fcntl
import grp
import json
import os
import re
import secrets
import shutil
import subprocess as sp
import sys
import time
import urllib.request
from contextlib import contextmanager
from pathlib import Path


def run(*args, **kw):
    return sp.check_output(args, text=True, timeout=12, **kw).strip()


def wait(check, what, proc=None):
    end = time.monotonic() + 20
    while not check():
        if proc and proc.poll() is not None:
            raise RuntimeError(f"{what} exited: {proc.returncode}")
        if time.monotonic() >= end:
            raise TimeoutError(what)
        time.sleep(0.1)


def isolate():
    if not __debug__ or os.getpid() != 1 or os.geteuid() != 0:
        sys.exit("requires root in private PID, mount and network namespaces")
    if (
        run("ip", "-o", "link", "show").count("\n")
        or not Path("/proc/1/ns/net").exists()
    ):
        sys.exit("expected empty network namespace")
    os.unshare(os.CLONE_NEWNS)
    run("mount", "--make-rprivate", "/")
    lock = os.open("/run/arca-core-lab.lock", os.O_CREAT | os.O_WRONLY, 0o600)
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    for path in (
        "/run",
        "/dev/shm",
        "/tmp",
        "/etc/frr",
        "/var/log/frr",
        "/var/lib/frr",
        "/var/tmp/frr",
    ):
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


def fabric():
    nodes = []
    for i in (1, 2):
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


def start_vpp():
    Path(
        "vpp.conf"
    ).write_text("""unix { nodaemon nosyslog runtime-dir /run/vpp cli-listen /run/vpp/cli pidfile /run/vpp/lab.pid }
api-segment { prefix readiness }
socksvr { socket-name /run/vpp/api.sock }
statseg { socket-name /run/vpp/stats.sock }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin dpdk_plugin.so { disable } plugin linux_cp_plugin.so { enable } }
""")
    proc = sp.Popen(["vpp", "-c", "/run/lab/vpp.conf"], stdout=sys.stderr)
    wait(Path("/run/vpp/cli").exists, "VPP", proc)
    for i in (1, 2):
        cli(f"create host-interface name link{i} hw-addr 02:00:00:00:01:0{i}")
        cli(f"set interface tag host-link{i} pci=0000:0{i}:00.0")
        cli(f"set interface mtu packet 1500 host-link{i}")
    return proc


def start_frr():
    procs = []
    for daemon in ("mgmtd", "zebra", "staticd", "bgpd"):
        executable = next(
            p
            for p in (Path("/usr/lib/frr", daemon), Path("/usr/libexec/frr", daemon))
            if p.exists()
        )
        args = [executable, "-P", "0"]
        if daemon in ("zebra", "bgpd"):
            args += ["-f", "/dev/null"]
        proc = sp.Popen(args, stdout=sys.stderr)
        wait(Path("/run/frr", daemon + ".vty").exists, daemon, proc)
        procs.append(proc)
    return procs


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
set security users user lab role admin
set security users user lab ssh-key "{key}"
set interfaces ge-0/0/0 unit 0 family inet address 10.42.1.1/24
set interfaces ge-0/0/1 unit 0 family inet address 10.42.2.1/24
""")
    return token


def start_router(root):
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
    ]
    with open("router.log", "a") as log:
        proc = sp.Popen(args, stdout=log, stderr=sp.STDOUT)
    wait(Path("/run/arca-router/routerd.sock").exists, "arca-routerd", proc)
    return proc


def netconf():
    base = "urn:ietf:params:xml:ns:netconf:base:1.0"
    data = f'<hello xmlns="{base}"><capabilities><capability>urn:ietf:params:netconf:base:1.0</capability></capabilities></hello>]]>]]>'
    for i, body in enumerate(
        ("<get-config><source><running/></source></get-config>", "<close-session/>"), 1
    ):
        data += f'<rpc xmlns="{base}" message-id="{i}">{body}</rpc>]]>]]>'
    result = sp.run(
        [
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
        ],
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
    assert response.count("]]>]]>") == 3 and "<ok" in response
    assert (
        "<host-name>readiness</host-name>" in response and "rpc-error" not in response
    )
    return result.returncode


def exercise(root, token):
    arca = root / "usr/bin/arca"
    assert "ge-0/0/1" in run(arca, "show", "interfaces")
    assert run(arca, "show", "telemetry", "path", "/interfaces", "count", "1")
    status = netconf()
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
                assert json.loads(payload)


def commit(token, description):
    text = Path("router.conf").read_text()
    text += f"set interfaces ge-0/0/0 description {description}\n"
    request = urllib.request.Request(
        "http://127.0.0.1:8080/api/config/commit",
        data=json.dumps({"config_text": text, "message": description}).encode(),
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + token,
        },
    )
    with urllib.request.urlopen(request, timeout=10) as reply:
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
    sent, received = map(
        int, re.search(r"(\d+) packets transmitted, (\d+) received", output).groups()
    )
    assert ping.returncode == 0 and sent == received == seconds * 50


def churn(root, token, daemon, node, seconds):
    cycles = 0
    version = 0
    with traffic(node, seconds + 2):
        start = time.monotonic()
        while time.monotonic() - start < seconds:
            before = time.monotonic()
            current = commit(token, f"cycle-{cycles}")
            assert current > version
            version = current
            exercise(root, token)
            cycles += 1
            print(
                json.dumps(
                    {
                        "cycle": cycles,
                        "version": version,
                        "elapsed": round(time.monotonic() - start, 3),
                        **resources(daemon),
                    }
                )
            )
            time.sleep(max(0, min(start + seconds, before + 5) - time.monotonic()))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("package", type=Path)
    parser.add_argument("--seconds", type=int, default=0)
    parser.add_argument("--upgrade", type=Path)
    args = parser.parse_args()
    root = args.package.resolve()
    other = args.upgrade.resolve() if args.upgrade else None
    lock = isolate()
    nodes = fabric()
    vpp = start_vpp()
    frr = start_frr()
    token = prepare()
    try:
        daemon = start_router(root)
        print(run(root / "usr/bin/arca", "version"))
        print(cli("show interface address"))
        for i in (1, 2):
            cli(f"set ip neighbor host-link{i} 10.42.{i}.2 02:00:00:00:00:0{i} static")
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
        if other:
            with traffic(nodes[0], 8):
                daemon = upgrade(root, other, daemon, token)
                daemon = upgrade(other, root, daemon, token, rollback=True)
                assert commit(token, "restored")
        if args.seconds:
            churn(root, token, daemon, nodes[0], args.seconds)
        print(
            "PASS management and forwarding", daemon.pid, vpp.pid, [p.pid for p in frr]
        )
    except Exception:
        if Path("router.log").exists():
            for line in Path("router.log").read_text().splitlines()[-15:]:
                if not any(
                    word in line.lower()
                    for word in ("token", "ssh-key", "password", "secret")
                ):
                    print(line)
        raise
    finally:
        os.close(lock)


if __name__ == "__main__":
    main()
