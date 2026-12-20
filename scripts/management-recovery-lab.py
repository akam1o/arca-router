#!/usr/bin/env python3
"""Exercise management route loss in the private readiness-lab namespaces."""

import argparse
import json
import runpy
import sqlite3
import subprocess as sp
import time
from contextlib import closing
from pathlib import Path


def measure_route(lab, prefix, start):
    """First positive observations, relative to the start of FRR launch."""
    run = lab["run"]
    observed = {}
    end = start + 25

    def mark(name, condition):
        if condition and name not in observed:
            observed[name] = round((time.monotonic() - start) * 1000, 1)

    while time.monotonic() < end:
        mark("static_config", prefix in run("vtysh", "-c", "show running-config"))
        clients = run("vtysh", "-d", "zebra", "-c", "show zebra client")
        mark("static_zapi", "Client: static" in clients)
        routes = json.loads(run("vtysh", "-d", "zebra", "-c", "show ip route json"))
        mark("connected", "10.42.2.0/24" in routes)
        mark("zebra", prefix in routes)
        mark("installed", any(r.get("installed") for r in routes.get(prefix, [])))
        mark("kernel", "via 10.42.2.2" in run("ip", "-4", "route", "show", prefix))
        fib = lab["cli"]("show ip fib")
        mark("vpp", prefix in fib)
        mark("adjacency", lab["routes_match"](
            {prefix: routes[prefix]} if prefix in routes else {}, fib, {prefix}
        ))
        if len(observed) == 8:
            return observed
        time.sleep(0.05)
    raise TimeoutError(f"incomplete route recovery: {observed}")


def main(root, cycles):
    lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
    lock = lab["isolate"]()
    run, wait = lab["run"], lab["wait"]
    nodes = lab["fabric"]()
    ns = ["nsenter", "-t", str(nodes[1].pid), "-n"]
    source = "198.18.0.1"
    prefix = source + "/32"
    run(*ns, "ip", "addr", "add", prefix, "dev", "edge")
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    lab["prepare"]()
    daemon = lab["start_router"](root, "--netconf-listen", "0.0.0.0:1830")
    cli = root / "usr/bin/arca"
    route = f"routing-options static route {prefix} next-hop 10.42.2.2"

    def session(commands):
        result = sp.run([cli], input=f"configure\n{commands}\n", capture_output=True,
                        text=True, timeout=25, check=True)
        if "Error:" in result.stderr + result.stdout:
            raise RuntimeError(result.stderr or "CLI operation failed")
        return result.stdout

    def pending():
        return "Pending confirmation:" in run(cli, "show", "system", "commit")

    def management():
        ssh, data = lab["netconf_request"](
            "<get-config><source><running/></source></get-config>", "<close-session/>"
        )
        ssh[-2] = "lab@10.42.2.1"
        result = sp.run([*ns, ssh[0], "-b", source, "-o", "ConnectTimeout=2", *ssh[1:]],
                        input=data, capture_output=True, text=True, timeout=8, check=False)
        if result.returncode:
            if "timed out" in result.stderr.lower() or "unreachable" in result.stderr.lower():
                return False
            raise RuntimeError(result.stderr[:200])
        lab["check_netconf"](result.stdout, None)
        return True

    def consistent(present):
        expected = {prefix} if present else set()
        running = run(cli, "show", "configuration")
        with closing(sqlite3.connect("file:router.db?mode=ro", uri=True)) as db:
            schema = db.execute("SELECT max(version) FROM schema_version").fetchone()[0]
            assert schema in (1, 2, 3)
            rows = db.execute(
                "SELECT h.config_text, h.seq=(SELECT max(seq) FROM commit_history) "
                "FROM running_config r JOIN commit_history h USING(commit_id) "
                "WHERE r.id=1" if schema == 3 else
                "SELECT r.config_text, r.config_text=h.config_text FROM running_config r "
                "JOIN commit_history h USING(commit_id) WHERE r.is_current=1"
            ).fetchall()
        assert len(rows) == 1 and rows[0][1]
        assert (route in running) == (route in rows[0][0]) == present
        rib = json.loads(run("vtysh", "-d", "zebra", "-c", "show ip route static json"))
        kernel = json.loads(run("ip", "-j", "-4", "route", "show", "table", "main"))
        fib = lab["cli"]("show ip fib")
        return lab["kernel_routes_match"](kernel, expected) and lab["routes_match"](rib, fib, expected)

    with Path("edit.log").open("w") as log, sp.Popen(
        [cli], stdin=sp.PIPE, stdout=log, text=True
    ) as client:
        try:
            client.stdin.write("configure\nset system host-name abandoned\n")
            client.stdin.flush()
            wait(lambda: "[edit]" in Path("edit.log").read_text(), "candidate edit", client)

            def locked():
                result = sp.run([cli], input="configure\n", capture_output=True, text=True,
                                check=True, timeout=5)
                return "candidate is unavailable" in result.stderr

            assert locked()
        finally:
            client.kill()
    wait(lambda: not locked(), "release after client death", daemon)
    assert "abandoned" not in session("show configuration | match host-name")
    print("PASS abrupt CLI disconnect releases the candidate lock")
    session(f"set {route}\ncommit")
    assert management()
    wait(lambda: consistent(True), "baseline route", daemon)
    output = session("rollback load 1\nshow | compare\nrollback 0\nshow | compare")
    assert prefix in output and "No changes" in output and consistent(True)
    print("PASS candidate-only rollback and discard; NETCONF reachable via static route")
    if cycles:
        for cycle in range(cycles):
            session(f"delete {route}\ncommit")
            wait(lambda: consistent(False), "withdrawal", daemon)
            for proc in reversed(frr):
                proc.terminate()
                proc.wait(timeout=6)
            stale = sorted(p.name for p in Path("/run/frr").glob("*.vty"))
            start = time.monotonic()
            frr = lab["start_frr"]()
            phases = {"cycle": cycle, "leftover_vty": stale,
                      "frr_started": round((time.monotonic()-start)*1000, 1)}
            session(f"set {route}\ncommit")
            phases["committed"] = round((time.monotonic()-start)*1000, 1)
            phases.update(measure_route(lab, prefix, start))
            wait(management, "management", daemon)
            phases["netconf"] = round((time.monotonic()-start)*1000, 1)
            assert consistent(True)
            print(json.dumps(phases), flush=True)
        return
    check = session(f"delete {route}\ncommit check\ncommit confirmed 1")
    assert "management access may be interrupted" in check and pending()
    assert "'commit check' leaves" in session("commit check") and pending()
    wait(lambda: consistent(False), "management route withdrawal", daemon)
    assert not management()
    print("PASS management SSH path lost; running, SQLite, zebra, Linux and VPP agree")
    lab["stop_lab_vpp"](vpp, True)
    Path("/run/vpp/cli").unlink(missing_ok=True)
    vpp = lab["start_vpp"]()
    wait(lambda: consistent(False), "VPP replay", daemon)
    assert pending() and not management()
    print("PASS VPP crash and replay during confirmation window")
    for proc in reversed(frr):
        proc.terminate()
        proc.wait(timeout=6)
    end = time.monotonic() + 80
    while "confirmed commit recovery failed; retrying" not in Path("router.log").read_text():
        assert pending() and time.monotonic() < end, "rollback retry missing"
        time.sleep(0.25)
    assert pending()
    print("PASS FRR unavailable at expiry; rollback still pending")
    started = time.monotonic()
    frr = lab["start_frr"]()
    wait(lambda: not pending(), "rollback retry", daemon)
    print(f"Rollback recorded {time.monotonic()-started:.2f}s after FRR restart began")
    try:
        wait(management, "NETCONF after rollback", daemon)
        wait(lambda: consistent(True), "restored management route", daemon)
    except (AssertionError, TimeoutError):
        print(run("vtysh", "-d", "zebra", "-c", "show ip route"))
        print(run("ip", "-4", "route"))
        print(run("ip", "neigh"))
        print(lab["cli"]("show ip fib " + prefix))
        print(lab["cli"]("show ip neighbors"))
        print("FRR file route present:", prefix in Path("/etc/frr/frr.conf").read_text())
        print("FRR active route present:", prefix in run("vtysh", "-c", "show running-config"))
        raise
    print(f"Management and route verified {time.monotonic()-started:.2f}s after FRR restart began")
    assert "(rollback)" in run(cli, "show", "system", "commit", "1")
    assert lock >= 0 and vpp.poll() is None and all(p.poll() is None for p in frr)
    print("PASS NETCONF recovered; running, SQLite, zebra, Linux and VPP agree")

    # Exercise an actual VPP configuration change with VPP absent at expiry.
    address = "10.43.1.1/24"
    session(f"set interfaces ge-0/0/0 unit 0 family inet address {address}\ncommit confirmed 1")
    assert pending() and address in lab["cli"]("show interface address")
    marker = "confirmed commit recovery failed; retrying"
    failures = Path("router.log").read_text().count(marker)
    started = time.monotonic()
    lab["stop_lab_vpp"](vpp, True)
    Path("/run/vpp/cli").unlink(missing_ok=True)
    while Path("router.log").read_text().count(marker) == failures:
        assert pending() and time.monotonic() - started < 95, "VPP rollback retry missing"
        time.sleep(0.5)
    assert pending()
    print("PASS VPP unavailable at expiry; rollback still pending")
    vpp = lab["start_vpp"]()
    wait(lambda: not pending(), "VPP rollback retry", daemon)
    wait(management, "NETCONF after VPP recovery", daemon)
    wait(lambda: consistent(True), "restored route after VPP recovery", daemon)
    assert address not in run(cli, "show", "configuration")
    assert address not in lab["cli"]("show interface address")
    assert address not in run("ip", "-4", "address")
    assert vpp.poll() is None
    print("PASS VPP rollback and management recovery")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("root", type=Path)
    parser.add_argument("--route-cycles", type=int, default=0,
                        help="profile regular route commits after FRR restart instead of expiry tests")
    args = parser.parse_args()
    if args.route_cycles < 0:
        parser.error("negative cycle count")
    main(args.root.resolve(), args.route_cycles)
