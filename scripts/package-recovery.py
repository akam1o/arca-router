"""Run only inside the disposable package guest after upgrade and rollback."""

import json
import subprocess as sp
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def run(*args, data=None):
    return sp.run(args, input=data, capture_output=True, text=True, timeout=25,
                  check=True).stdout.strip()


def wait(label, predicate, limit=35):
    start = time.monotonic()
    last = None
    while time.monotonic() - start < limit:
        try:
            if predicate():
                return time.monotonic() - start
        except sp.CalledProcessError as exc:
            last = exc.stderr
        time.sleep(0.5)
    raise RuntimeError(f"{label} timed out: {last}")


def pid(unit):
    return int(run("systemctl", "show", unit, "-p", "MainPID", "--value"))


TARGETS = (("10.42.2.2", "10.42.2.0/24"), ("2001:db8:2::2", "2001:db8:2::/64"))


def routes_ready(*, log=False):
    output = run("arca", "show", "lcp")
    if log:
        print("Recovery LCP observation:", output)
    lines = output.splitlines()
    for dst, prefix in TARGETS:
        if f"Route watch {dst}: ok (zebra={prefix} linux={prefix} vpp={prefix})" not in lines:
            return False
    return ["State", "consistent"] in [line.split() for line in lines]


def direct_routes():
    # This guest has only the default VRF and a small connected FIB.
    for dst, prefix in TARGETS:
        family, flag, fib = ("ipv6", "-6", "ip6") if ":" in dst else ("ip", "-4", "ip")
        zebra = json.loads(run("vtysh", "-d", "zebra", "-c", f"show {family} route {dst} json"))
        if not any(route.get("selected") for route in zebra.get(prefix, [])):
            print(f"Waiting for zebra {prefix}: {zebra}")
            return False
        kernel = json.loads(run("ip", "-j", flag, "route", "get", "fibmatch", dst))
        if len(kernel) != 1 or kernel[0].get("dst") != prefix:
            print(f"Waiting for Linux {prefix}: {kernel}")
            return False
        table = run("vppctl", "show", fib, "fib", "table", "0")
        if prefix not in table.split():
            print(f"Waiting for VPP {prefix}: {table[:500]}")
            return False
    return True


def observe_recovery(started, deadline):
    def observe(label, check):
        wait(label, check, deadline - time.monotonic())
        return time.monotonic() - started

    # Probe forwarding without waiting for the daemon's five-second sample.
    with ThreadPoolExecutor(max_workers=2) as pool:
        direct = pool.submit(observe, "direct route checks", direct_routes)
        replies = pool.submit(observe, "independent CE ping", forwarding)
        routes = observe("route watch", lambda: routes_ready(log=True))
        return routes, direct.result(), replies.result()


def forwarding():
    return "3 received, 0% packet loss" in run(
        "ip", "netns", "exec", "ce1", "ping", "-c3", "-i0.2", "-W1", "10.42.2.2")


def healthy():
    return routes_ready() and forwarding()


def verify_neighbors():
    for i in (1, 2):
        host = Path(f"/sys/class/net/link{i}/address").read_text().strip()
        expected = "02:fe:" + host.split(":", 2)[2]
        neighbor = run("ip", "-n", f"ce{i}", "neigh", "show", f"10.42.{i}.1", "dev", "edge")
        hardware = run("vppctl", "show", "hardware-interfaces", f"host-link{i}")
        if expected not in hardware.split() or expected not in neighbor.split():
            raise RuntimeError(f"expected {expected} on link{i}: {neighbor}, {hardware}")
        print(f"CE{i} gateway: {neighbor}")


def history():
    return run("arca", "show", "system", "commit")


def main():
    if Path("/sys/class/dmi/id/product_serial").read_text().strip() != "arca-disposable-upgrade":
        raise RuntimeError("requires disposable package guest")
    wait("baseline", healthy)
    original = run("arca", "show", "configuration")
    # Previous upgrade/rollback starts share the unit's five-start budget.
    run("systemctl", "reset-failed", "arca-routerd")
    # Prepare the fake PCI devices before systemd releases After=vpp.service.
    dropin = Path("/run/systemd/system/vpp.service.d")
    dropin.mkdir(exist_ok=True)
    fixture = dropin / "lab-links.conf"
    fixture.write_text("""[Service]
ExecStartPost=/bin/bash /run/lab-links.sh
""")
    run("systemctl", "daemon-reload")
    daemon, vpp = pid("arca-routerd"), pid("vpp")
    verify_neighbors()
    started = time.monotonic()
    run("systemctl", "kill", "--kill-who=main", "--signal=SIGKILL", "vpp")
    wait("VPP exit", lambda: pid("vpp") != vpp)
    wait("VPP replacement", lambda: pid("vpp") not in (0, vpp))
    replacement = time.monotonic() - started
    # Share the original replay budget across these sequential observations.
    deadline = time.monotonic() + 35
    wait("router configuration", lambda: run("arca", "show", "configuration") == original,
         deadline - time.monotonic())
    config = time.monotonic() - started
    routes, direct, replies = observe_recovery(started, deadline)
    wait("VPP replay", healthy, deadline - time.monotonic())
    traffic = time.monotonic() - started
    verify_neighbors()
    print(f"VPP phases replacement={replacement:.3f} config={config:.3f} routes={routes:.3f} forwarding={traffic:.3f}")
    print(f"VPP independent direct={direct:.3f} replies={replies:.3f}")
    if pid("arca-routerd") == daemon:
        with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as response:
            metrics = response.read().decode().splitlines()
        if "arca_router_vpp_replay_successes_total 1" not in metrics:
            raise RuntimeError("expected one live VPP replay")
        print("VPP restored by live replay")
    else:
        print("VPP restored by daemon restart")
    if original != run("arca", "show", "configuration"):
        raise RuntimeError("configuration changed during VPP recovery")
    print(f"PASS VPP replay and forwarding {time.monotonic()-started:.2f}s")
    fixture.unlink()
    run("systemctl", "daemon-reload")
    zebra = run("pidof", "zebra")
    started = time.monotonic()
    run("systemctl", "restart", "frr")
    wait("FRR convergence", lambda: run("pidof", "zebra") != zebra and healthy())
    if original != run("arca", "show", "configuration"):
        raise RuntimeError("configuration changed across restarts")
    print(f"PASS FRR restart and forwarding {time.monotonic()-started:.2f}s")
    started = time.monotonic()
    run("arca", data="configure\nset system host-name temporary\ncommit confirmed 1\n")
    pending = history().splitlines()[0]
    if not pending.startswith("Pending confirmation:"):
        raise RuntimeError(pending)
    daemon = pid("arca-routerd")
    run("systemctl", "kill", "--kill-who=main", "--signal=SIGKILL", "arca-routerd")
    wait("router restart", lambda: pid("arca-routerd") not in (0, daemon) and history().splitlines()[0] == pending)
    if "host-name temporary" not in run("arca", "show", "configuration"):
        raise RuntimeError("pending configuration lost")
    wait("rollback", lambda: "No pending confirmation" in history(), 80)
    elapsed = time.monotonic() - started
    if not 59 <= elapsed < 80 or "(rollback)" not in history() or original != run("arca", "show", "configuration"):
        raise RuntimeError(f"incorrect rollback at {elapsed:.2f}s")
    wait("post-rollback forwarding", healthy)
    if "local ip6-punt order: ok" not in run("arca", "check", "upgrade"):
        raise RuntimeError("IPv6 ACL order lost after recovery")
    print(f"PASS packaged recovery sequence rollback={elapsed:.2f}s")


if __name__ == "__main__":
    main()
