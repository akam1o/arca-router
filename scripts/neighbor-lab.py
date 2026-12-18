"""Verify unsolicited recovery of dynamic ARP/NDP entries without CE traffic."""

import argparse
import json
import os
import runpy
import threading
import time
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, wait, cli = (lab[k] for k in ("run", "wait", "cli"))


def main(root, evidence, rollback, check_metrics=False):
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    lab["map_lab_ports"](nodes)
    ns = ["nsenter", "-t", str(nodes[1].pid), "-n"]
    run(*ns, "sysctl", "-qw", "net.ipv6.conf.edge.disable_ipv6=0")
    run(*ns, "ip", "-6", "addr", "add", "2001:db8:2::2/64", "dev", "edge", "nodad")
    vpp = lab["start_vpp"](router_links=True)
    frr = lab["start_frr"]()
    lab["record_environment"](evidence, [root])
    lab["prepare"]()
    with Path("router.conf").open("a") as cfg:
        cfg.write("set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64\n")
    daemon = lab["start_router"](root, "--recovery-neighbors=10.42.1.2,2001:db8:2::2")
    wait(lambda: "2001:db8:2::1/64" in cli("show interface address"), "IPv6", daemon)
    # Pin the old inode across process exit. The last observation without
    # the new socket precedes API readiness, giving a conservative bound.
    api = Path("/run/vpp/api.sock")
    fd = os.open(api, os.O_PATH)
    old = os.fstat(fd).st_ino
    samples = {}

    def observe():
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            now = time.monotonic_ns()
            try:
                if api.stat().st_ino != old:
                    samples["new_socket_seen"] = time.monotonic_ns()
                    break
            except FileNotFoundError:
                pass
            samples["before_socket"] = now
            time.sleep(0.001)
        while time.monotonic() < deadline:
            if "VPP configuration restored" in Path("router.log").read_text():
                samples["restore_seen"] = time.monotonic_ns()
                return
            time.sleep(0.002)

    log = Path("router.log")
    def detect():
        wait(lambda: "VPP process exit detected" in log.read_text(), "exit detection", daemon,
             interval=0.001)
        samples["detected"] = time.monotonic_ns()

    detector = threading.Thread(target=detect, daemon=True)
    detector.start()
    samples["signal"] = time.monotonic_ns()
    lab["stop_lab_vpp"](vpp, True)
    samples["exit"] = time.monotonic_ns()
    detector.join()
    print("signal to kernel exit (ms)", (samples["exit"] - samples["signal"]) / 1e6)
    print("signal to detection (ms)", (samples["detected"] - samples["signal"]) / 1e6)
    if rollback:
        run("ip", "link", "add", "ge0-0-1", "type", "dummy")
        dummy = json.loads(run("ip", "-j", "link", "show", "ge0-0-1"))[0]
    Path("/run/vpp/cli").unlink(missing_ok=True)
    observer = threading.Thread(target=observe, daemon=True)
    observer.start()
    vpp = lab["start_vpp"](router_links=True)
    start = time.monotonic()
    if rollback:
        wait(lambda: "restore LCP pair ge-0/0/1" in log.read_text(), "failed second pair", daemon,
             interval=0.005)
        assert "VPP configuration restored" not in log.read_text()
        assert "Rollback operation failed" not in log.read_text()
        wait(lambda: "ge0-0-0" not in run("ip", "-o", "link", "show"), "first pair removed",
             daemon, interval=0.005)
        current = json.loads(run("ip", "-j", "link", "show", "ge0-0-1"))[0]
        assert current["ifindex"] == dummy["ifindex"] and current["address"] == dummy["address"]
        (evidence / "rollback.txt").write_text(cli("show lcp") + "\n" + run("ip", "-o", "link"))
        run("ip", "link", "del", "ge0-0-1")

    def learned():
        table = cli("show ip neighbors")
        (evidence / "neighbors.txt").write_text(table + "\n")
        return all(
            any(addr in row.split() and "D" in row.split() and mac in row and port in row
                for row in table.splitlines())
            for addr, mac, port in (
                ("10.42.1.2", "02:00:00:00:00:01", "host-link1"),
                ("2001:db8:2::2", "02:00:00:00:00:02", "host-link2"),
            )
        )

    wait(learned, "dynamic ARP/NDP", daemon, interval=0.02)
    elapsed = (time.monotonic() - start) * 1000
    observer.join()
    os.close(fd)
    assert samples["before_socket"] < samples["new_socket_seen"] < samples["restore_seen"]
    (evidence / "api-bound.json").write_text(json.dumps(samples))
    bound = (samples["restore_seen"] - samples["before_socket"]) / 1e6
    if rollback:
        assert "Rollback operation failed" not in log.read_text()
        assert all(f"ge0-0-{i}" in cli("show lcp") for i in (0, 1))
        print("PASS rollback and retry (ms)", bound)
    else:
        print("API restore upper bound (ms)", bound, "PASS" if bound <= 500 else "inconclusive")
    assert all(p.poll() is None for p in [vpp, daemon, *frr])
    if check_metrics:
        lab["check_recovery_metrics"](evidence, "restored", 1, rollback=rollback)
    print("PASS ARP/NDP from CLI observation (ms)", elapsed)
    os.close(lock)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    parser.add_argument("--rollback", action="store_true", help="occupy the second LCP name during replay")
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--check-recovery-metrics", action="store_true")
    args = parser.parse_args()
    main(args.root.absolute(), args.evidence_dir.absolute(), args.rollback, args.check_recovery_metrics)
