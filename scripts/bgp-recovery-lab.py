"""Restart one isolated component with 250k learned routes per family."""

import argparse
import gzip
import json
import os
import re
import runpy
import signal
import subprocess as sp
import sys
import time
from contextlib import ExitStack
from pathlib import Path

speaker = Path(__file__).resolve().with_name("bgp-scale-lab.py")
bgp = runpy.run_path(str(speaker))
lab = bgp["lab"]
commit = runpy.run_path(str(speaker.with_name("bgp_commit.py")))
run = lab["run"]
COUNT = 250000
FAMILIES = (4, 6)


def targets():
    for af in FAMILIES:
        yield f"ce{af}", bgp["edge"](af, 2)
        yield f"last{af}", str(bgp["destination"](af, COUNT - 1))


def restart(kind, procs, root, state):
    state["fault"] = time.time()
    if kind == "routerd":
        procs[kind].kill()
        state["exit"] = procs[kind].wait(timeout=8)
        procs[kind] = lab["start_router"](root, "--route-watch=10.42.2.2,2001:db8:2::2")
    elif kind == "vpp":
        state["exit"] = lab["stop_lab_vpp"](procs[kind], True)
        Path("/run/vpp/cli").unlink(missing_ok=True)
        procs[kind] = lab["start_vpp"]()
        lab["wait"](lambda: "10.42.2.1/24" in lab["cli"]("show interface address"), "VPP replay")
        lab["netlink_sample"](procs[kind], "16m")
        # Restore only the synthetic CE neighbours installed by bgp.setup.
        for i in (1, 2):
            for n in ((2,) if i == 1 else (2, 3)):
                for addr in (f"10.42.{i}.{n}", f"2001:db8:{i}::{n}"):
                    mac = f"02:00:00:00:00:0{i}"
                    lab["cli"](f"set ip neighbor host-link{i} {addr} {mac} static")
                    run("ip", "neigh", "replace", addr, "lladdr", mac, "nud", "permanent",
                        "dev", f"ge0-0-{i - 1}")
    else:
        for name in reversed(list(procs)):
            if name not in ("routerd", "vpp"):
                proc = procs[name]
                proc.terminate()
                proc.wait(timeout=30)
        for proc in lab["start_frr"]():
            procs[Path(proc.args[0]).name] = proc
        run("vtysh", "-f", "/etc/frr/frr.conf")
    state["ready"] = time.time()


def capture(root, directory, kind):
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    procs = bgp["setup"](nodes, root, directory)
    cli = root / "usr/bin/arca"
    state = commit["begin"](cli)
    state["kind"] = kind
    client, ce = [["nsenter", "-t", str(node.pid), "-n"] for node in nodes]

    def connect(af):
        proc = sp.Popen([*ce, sys.executable, "-u", speaker, "--speaker", str(af)],
                        stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        if proc.stdout.readline().strip() != "ready":
            raise RuntimeError(f"speaker {af} failed")
        return proc

    peers = []
    for af in FAMILIES:
        for n in (0, 1, COUNT - 1):
            addr = bgp["destination"](af, n)
            run(*ce, "ip", "addr", "add", f"{addr}/{addr.max_prefixlen}", "dev", "lo")
        run(*client, "ping", "-c", "3", "-i", "0.2", "-W", "1", bgp["edge"](af, 2))
        peers.append(connect(af))
    baseline = {4: lab["cli"]("show ip fib summary"), 6: lab["cli"]("show ip6 fib summary")}
    state["initial"] = lab["netlink_sample"](procs["vpp"], "16m")

    def audit(name, count):
        path = directory / name
        path.mkdir()
        result = bgp["stage"](count, peers, procs, path, paged=True, baseline=baseline,
                              reconnected=state.get("reconnected", False))
        bgp["capture_bgp_metrics"](path, result)
        result["socket"] = lab["netlink_sample"](procs["vpp"])
        state[name] = result

    audit("before", COUNT)
    with ExitStack() as stack:
        for key, addr in targets():
            log = stack.enter_context((directory / f"{key}.ping").open("w"))
            ping = stack.enter_context(sp.Popen([*client, "ping", "-n", "-D", "-i", "0.05", addr],
                                               stdout=log, env={**os.environ, "LC_ALL": "C"}))
            stack.callback(ping.send_signal, signal.SIGINT)
        time.sleep(2)
        if kind == "routerd":
            commit["session"](cli, "set system host-name temporary\ncommit confirmed 1")
            state["pending"] = commit["checkpoint"](cli, "temporary", True)
        state["old"] = {k: p.pid for k, p in procs.items()}
        restart(kind, procs, root, state)
        state["new"] = {k: p.pid for k, p in procs.items()}
        if kind == "routerd":
            state["resumed"] = commit["checkpoint"](cli, "temporary", True)
            while "No pending confirmation" not in run(cli, "show", "system", "commit"):
                if time.time() > state["pending"]["deadline"] + 20:
                    raise TimeoutError("automatic rollback")
                time.sleep(0.25)
            state["expired"] = time.time()
        else:
            def configured():
                data = json.loads(run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"))
                return all(bgp["edge"](af, 2) in data.get(f"ipv{af}Unicast", {}).get("peers", {})
                           for af in FAMILIES)
            lab["wait"](configured, "BGP configuration replay")
            time.sleep(2)
            if kind == "frr" or any(p.poll() is not None for p in peers):
                for p in peers:
                    p.terminate()
                    p.wait(timeout=5)
                if kind == "vpp":
                    def cleared():
                        data = json.loads(run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"))
                        (directory / "cleared.json").write_text(json.dumps(data))
                        return bgp["ready_to_reconnect"](data)
                    lab["wait"](cleared, "both BGP peers to clear")
                # FRR can still reject an OPEN with FSM error 5/0 after
                # reporting Active. Include all retries in the outage.
                peers.clear()
                state["retries"] = []
                for af in FAMILIES:
                    for attempt in range(11):
                        try:
                            peers.append(connect(af))
                            break
                        except RuntimeError:
                            if attempt == 10 or time.time() - state["ready"] > 30:
                                raise
                            state["retries"].append([af, time.time()])
                            time.sleep(0.5)
                state["reconnected"] = kind == "vpp"
        state["restored"] = commit["checkpoint"](cli, "stable")
        (directory / "restart.json").write_text(json.dumps(state, indent=2))
        audit("after", COUNT)
    audit("withdraw", 0)
    state["final"] = commit["checkpoint"](cli, "stable")
    if any(p.poll() is not None for p in procs.values()):
        raise RuntimeError("unexpected process exit")
    (directory / "restart.json").write_text(json.dumps(state, indent=2))


def trace(text, addr, fault, end):
    rows = [(float(t), int(n)) for t, n in re.findall(
        rf"^\[(\d+\.\d+)\] \d+ bytes from {re.escape(addr)}: icmp_seq=(\d+) ttl=63 ", text, re.M)]
    summary = re.findall(r"^(\d+) packets transmitted, (\d+) received,", text, re.M)
    if len(summary) != 1 or len(rows) < 10 or int(summary[0][1]) != len(rows):
        raise ValueError("incomplete ping trace")
    sent = int(summary[0][0])
    if not (rows[0][1] == 1 and rows[0][0] < fault - 1 and end - 1 < rows[-1][0]
            and 0 <= sent - rows[-1][1] <= 1):
        raise ValueError("traffic did not span restart")
    gaps = []
    for (t, n), (u, m) in zip(rows, rows[1:]):
        if u <= t or m <= n:
            raise ValueError("reordered replies")
        gaps.append(u - t)
    return {"received": len(rows), "missing": rows[-1][1] - len(rows),
            "outstanding": sent - rows[-1][1], "max_gap_ms": round(max(gaps) * 1000, 3)}


def validate_restart(state, kind):
    old, new = state["old"], state["new"]
    required = {"routerd", "vpp", "zebra", "bgpd", "staticd"}
    expected = set(old) - {"routerd", "vpp"} if kind == "frr" else {kind}
    if (state["kind"] != kind or not required <= old.keys() or old.keys() != new.keys()
            or {k for k in old if old[k] != new[k]} != expected
            or (kind != "frr" and state["exit"] != -signal.SIGKILL)
            or (kind != "vpp" and state.get("reconnected"))):
        raise ValueError("unexpected process restart")
    before, after, withdraw = (state[k] for k in ("before", "after", "withdraw"))
    base, restored, final = (state[k] for k in ("base", "restored", "final"))
    if not (base["at"] < before["started"] < before["ended"] <= before["metrics_observed"]
            < state["fault"] < state["ready"] <= restored["at"] < after["started"]
            < after["ended"] <= after["metrics_observed"] < withdraw["started"]
            < withdraw["ended"] <= withdraw["metrics_observed"] < final["at"]):
        raise ValueError("unexpected restart timeline")
    sockets = [state["initial"], before["socket"], after["socket"], withdraw["socket"]]
    if (any(s["drops"] or s["effective_bytes"] != 32 * 1024**2 for s in sockets)
            or [a["inode"] != b["inode"] for a, b in zip(sockets, sockets[1:])] != [False, kind == "vpp", False]):
        raise ValueError("unexpected Netlink drop or socket replacement")
    for point in (base, restored, final):
        if (point["host"] != "stable" or point["running"] != base["running"]
                or point["deadline"] is not None or len(point["history"]) != 2
                or point["history"][-1][2] != base["history"][-1][2]
                or "Maintenance failures: 0\n" not in point["status"]):
            raise ValueError("running configuration mismatch")
    if final["history"] != restored["history"] or (kind != "routerd" and base["history"] != restored["history"]):
        raise ValueError("unexpected history change")
    if kind == "routerd":
        pending, resumed = state["pending"], state["resumed"]
        if (not before["metrics_observed"] < pending["at"] < state["fault"] < state["ready"]
                <= resumed["at"] < pending["deadline"] <= state["expired"] <= restored["at"]
                or not 55 < pending["deadline"] - pending["at"] <= 61
                or state["expired"] - pending["deadline"] > 20
                or any(pending[k] != resumed[k] for k in ("deadline", "history", "running", "host"))
                or pending["host"] != "temporary" or pending["running"] == base["running"]
                or pending["history"][:-1] != base["history"]
                or pending["history"][-1] != restored["history"][0]
                or restored["history"][1][0] != restored["history"][0][0] + 1
                or "GC deleted: 2 " not in restored["status"]):
            raise ValueError("confirmation or rollback mismatch")


def replay(directory, kind):
    state = json.loads((directory / "restart.json").read_text())
    validate_restart(state, kind)
    result = {"kind": kind, "audit_complete_s": round(state["after"]["ended"] - state["fault"], 3)}
    if kind == "routerd":
        result["expiry_detection_s"] = round(state["expired"] - state["pending"]["deadline"], 3)
    if kind == "vpp":
        marker = f'VPP configuration restored plugin=vpp old_pid={state["old"]["vpp"]} pid={state["new"]["vpp"]} '
        if marker not in (directory / "router.log").read_text():
            raise ValueError("missing VPP configuration replay")
        if state.get("reconnected") and not bgp["ready_to_reconnect"](
                json.loads((directory / "cleared.json").read_text())):
            raise ValueError("missing BGP disconnect")
    for name, count in (("before", COUNT), ("after", COUNT), ("withdraw", 0)):
        path = directory / name
        stage = state[name]
        if stage["per_family"] != count or not stage["received_ms"]:
            raise ValueError("missing BGP receipt")
        bgp["check_bgp_metrics"]((path / f"{count}.metrics").read_text(), count,
                                 stage["started"], stage["metrics_observed"])
        for af in FAMILIES:
            with gzip.open(path / f"{count}-v{af}.json.gz") as stream:
                reconnect = name != "before" and state.get("reconnected", False)
                bgp["verify"](json.load(stream), af, count, uninterrupted=not reconnect, reconnected=reconnect)
    result["traffic"] = {key: trace((directory / f"{key}.ping").read_text(), addr, state["fault"],
                                    state["after"]["ended"]) for key, addr in targets()}
    for key, traffic in result["traffic"].items():
        if kind == "routerd" or (kind == "frr" and key.startswith("ce")):
            if traffic["missing"] or traffic["max_gap_ms"] > 1000:
                raise ValueError(f"unexpected traffic interruption: {key}")
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("kind", choices=("routerd", "vpp", "frr"))
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--replay", action="store_true")
    args = parser.parse_args()
    evidence = args.evidence_dir.resolve()
    if not args.replay:
        capture(args.package.resolve(), evidence, args.kind)
    print(json.dumps(replay(evidence, args.kind), indent=2))
