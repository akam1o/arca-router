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
import tempfile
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


def restart(kind, procs, root, state, restart_frr=False, wait_links=False, *, stop_before_replay=False,
            vpp_buffer="16m", zebra_log=None, zebra_rcvbuf=None):
    def stop_frr():
        children = [(name, procs[name]) for name in reversed(procs) if name not in ("routerd", "vpp")]
        for name, proc in children:
            if proc.poll() is not None:
                if stop_before_replay and name == "zebra" and proc.returncode == 255:
                    state["early_zebra_exit"] = proc.returncode
                    continue
                raise RuntimeError(f"{name} exited before coordinated restart: {proc.returncode}")
            proc.terminate()
            if not stop_before_replay:
                proc.wait(timeout=30)
        if stop_before_replay:
            state["stopped"] = {name: proc.wait(timeout=30) for name, proc in children}
            state["frr_stopped"] = time.time()

    if stop_before_replay and (kind != "vpp" or not restart_frr or wait_links):
        raise ValueError("invalid FRR stop order")
    state["fault"] = time.time()
    if kind == "routerd":
        procs[kind].kill()
        state["exit"] = procs[kind].wait(timeout=8)
        procs[kind] = lab["start_router"](root, "--route-watch=10.42.2.2,2001:db8:2::2")
    elif kind == "vpp":
        state["exit"] = lab["stop_lab_vpp"](procs[kind], True)
        Path("/run/vpp/cli").unlink(missing_ok=True)
        if stop_before_replay:
            stop_frr()
        if wait_links:
            import bgp_zebra
            state["removed"] = bgp_zebra.wait_removed(procs["zebra"])
        procs[kind] = lab["start_vpp"]()
        lab["wait"](lambda: "10.42.2.1/24" in lab["cli"]("show interface address"), "VPP replay")
        lab["netlink_sample"](procs[kind], vpp_buffer)
        # Restore only the synthetic CE neighbours installed by bgp.setup.
        for i in (1, 2):
            for n in ((2,) if i == 1 else (2, 3)):
                for addr in (f"10.42.{i}.{n}", f"2001:db8:{i}::{n}"):
                    mac = f"02:00:00:00:00:0{i}"
                    lab["cli"](f"set ip neighbor host-link{i} {addr} {mac} static")
                    run("ip", "neigh", "replace", addr, "lladdr", mac, "nud", "permanent",
                        "dev", f"ge0-0-{i - 1}")
        if restart_frr:
            state["vpp_restored"] = time.time()
    if kind == "frr" or restart_frr:
        if not stop_before_replay:
            stop_frr()
        for proc in lab["start_frr"](zebra_log=zebra_log, zebra_rcvbuf=zebra_rcvbuf):
            procs[Path(proc.args[0]).name] = proc
        run("vtysh", "-f", "/etc/frr/frr.conf")
    state["ready"] = time.time()


def record_rejection(directory, af, attempt):
    """Keep failed lookups too: zebra may have lost its connected route."""
    address = bgp["edge"](af, 2)
    family = "ip" if af == 4 else "ipv6"
    commands = {"reject": ["vtysh", "-d", "bgpd", "-c", f"show bgp neighbors {address} json"]}
    if attempt in (0, 10):
        commands.update({
            "linux": ["ip", "-j", f"-{af}", "route", "get", address],
            "zebra": ["vtysh", "-d", "zebra", "-c", f"show {family} route {address} json"],
            "connected": ["vtysh", "-d", "zebra", "-c", f"show {family} route connected json"],
            "interfaces": ["ip", "-j", "addr", "show", "dev", "ge0-0-1"],
        })
    diagnostic = {}
    for name, args in commands.items():
        try:
            p = sp.run(args, text=True, capture_output=True, timeout=5)
            diagnostic[name] = {"status": p.returncode, "stdout": p.stdout, "stderr": p.stderr}
        except sp.TimeoutExpired:
            diagnostic[name] = {"timeout": True}
    (directory / f"reject-{af}-{attempt}.json").write_text(json.dumps(diagnostic))


def setup(root, directory, trace_zebra=False, test_route=False, zebra_rcvbuf=None):
    nodes = lab["fabric"]()
    if trace_zebra:
        with tempfile.TemporaryDirectory(dir=directory.parent) as tmp:
            with (Path(tmp) / "zebra.log").open("x") as log:
                procs = bgp["setup"](nodes, root, directory, zebra_log=log, watch_test_route=test_route,
                                     zebra_rcvbuf=zebra_rcvbuf)
                Path(log.name).rename(directory / "zebra.log")
    else:
        procs = bgp["setup"](nodes, root, directory, watch_test_route=test_route)
    cli = root / "usr/bin/arca"
    state = commit["begin"](cli)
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
    return procs, cli, state, client, connect, peers, baseline


def capture(root, directory, kind, delay_ms=None, zebra_buffer=None, restart_frr=False, trace_zebra=False,
            wait_links=False, detection=None, test_route=False, scrape_ms=500, zebra_startup=False):
    lock = lab["isolate"]()
    requested = int(zebra_buffer[:-1]) << 20 if zebra_startup else None
    procs, cli, state, client, connect, peers, baseline = setup(root, directory, trace_zebra, test_route, requested)
    if zebra_startup:
        state["zebra_args"] = list(map(str, procs["zebra"].args))
    state["kind"] = kind
    state["initial"] = lab["netlink_sample"](procs["vpp"], "16m")

    def audit(name, count):
        path = directory / name
        path.mkdir()
        probe = name == "after" and delay_ms is not None
        socket = lab["netlink_sample"](procs["vpp"]) if probe else None
        with lab["watch_netlink"](procs["vpp"], socket, probe) as samples:
            result = bgp["stage"](count, peers, procs, path, paged=True, baseline=baseline,
                                  path_index=COUNT - 1 if probe else None, confirm_vpp=probe,
                                  reconnected=state.get("reconnected", False))
        if probe:
            with gzip.open(path / "netlink.json.gz", "wt") as stream:
                json.dump(samples, stream)
        bgp["capture_bgp_metrics"](path, result)
        result["socket"] = lab["netlink_sample"](procs["vpp"])
        state[name] = result

    audit("before", COUNT)
    if test_route:
        import bgp_detection
        state["test_route"] = bgp_detection.inject(directory, procs["routerd"].pid, lab["cli"])
    with ExitStack() as stack:
        if detection:
            import bgp_detection
            state["detection"] = detection
            state["scrape_ms"] = scrape_ms
            stack.enter_context(bgp_detection.observe(directory, procs["routerd"].pid, scrape_ms))
            time.sleep(15)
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
        if zebra_buffer:
            state["zebra_buffer"] = zebra_buffer
            route_mode = "default" if zebra_startup else zebra_buffer
            state["zebra_before"] = {
                channel: lab["netlink_sample"](procs["zebra"], route_mode if channel == "routes" else "default",
                                              zebra_channel=channel) for channel in ("links", "routes")}
            print("zebra before", state["zebra_before"])
        if trace_zebra:
            import bgp_zebra
            watcher = stack.enter_context(ExitStack())
            wait_ready = watcher.enter_context(bgp_zebra.observe(directory, procs["zebra"], state["zebra_before"]))
        try:
            restart(kind, procs, root, state, restart_frr, wait_links)
        finally:
            if detection:
                (directory / "fault.json").write_text(json.dumps(state))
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
            if delay_ms is None:
                time.sleep(2)
            else:
                state["configured"] = time.time()
                state["delay_ms"] = delay_ms
                if delay_ms:
                    time.sleep(delay_ms / 1000)
                if kind == "vpp" and not restart_frr:
                    # Do not manufacture a session reset on a surviving peer.
                    lab["wait"](lambda: all(p.poll() is not None for p in peers), "speaker disconnect")
                state["disconnected"] = time.time()
            if kind == "frr" or restart_frr or any(p.poll() is not None for p in peers):
                for p in peers:
                    p.terminate()
                    p.wait(timeout=5)
                if kind == "vpp" and not restart_frr:
                    def cleared():
                        data = json.loads(run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"))
                        (directory / "cleared.json").write_text(json.dumps(data))
                        return bgp["ready_to_reconnect"](data)
                    lab["wait"](cleared, "both BGP peers to clear")
                    if wait_links:
                        state["links_ready"] = wait_ready(state["ready"])
                    if zebra_buffer:
                        state["zebra_after"] = {channel: lab["netlink_sample"](procs["zebra"], zebra_channel=channel)
                                                for channel in ("links", "routes")}
                        print("zebra after", state["zebra_after"])
                        (directory / "restart.json").write_text(json.dumps(state, indent=2))
                # FRR can still reject an OPEN with FSM error 5/0 after
                # reporting Active. Include all retries in the outage.
                peers.clear()
                state["retries"] = []
                state["opens"] = []
                for af in FAMILIES:
                    for attempt in range(11):
                        try:
                            peers.append(connect(af))
                            state["opens"].append(time.time())
                            break
                        except RuntimeError:
                            if delay_ms is not None:
                                record_rejection(directory, af, attempt)
                            if attempt == 10 or time.time() - state["ready"] > 30:
                                raise
                            state["retries"].append([af, time.time()])
                            time.sleep(0.5)
                state["reconnected"] = kind == "vpp" and not restart_frr
        if trace_zebra:
            watcher.close()
        state["restored"] = commit["checkpoint"](cli, "stable")
        (directory / "restart.json").write_text(json.dumps(state, indent=2))
        audit("after", COUNT)
    audit("withdraw", 0)
    state["final"] = commit["checkpoint"](cli, "stable")
    if any(p.poll() is not None for p in procs.values()):
        raise RuntimeError("unexpected process exit")
    (directory / "restart.json").write_text(json.dumps(state, indent=2))


def trace(text, addr, fault, end, advertisement=None):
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
    result = {"received": len(rows), "missing": rows[-1][1] - len(rows),
              "outstanding": sent - rows[-1][1], "max_gap_ms": round(max(gaps) * 1000, 3)}
    if advertisement is not None:
        last_loss = max((i for i in range(1, len(rows)) if rows[i][1] != rows[i-1][1] + 1), default=0)
        for key, start in (("third_ms", 0), ("stable_third_ms", last_loss)):
            for (first, n), (third, m) in zip(rows[start:], rows[start+2:]):
                if first >= advertisement and m == n + 2:
                    result[key] = round((third - fault) * 1000, 3)
                    break
            else:
                raise ValueError("missing consecutive replies after re-advertisement")
    return result


def validate_restart(state, kind):
    old, new = state["old"], state["new"]
    required = {"routerd", "vpp", "zebra", "bgpd", "staticd"}
    expected = set(old) - {"routerd", "vpp"} if kind == "frr" else {kind}
    if "vpp_restored" in state:
        if kind != "vpp" or not state["fault"] < state["vpp_restored"] < state["ready"]:
            raise ValueError("invalid combined restart")
        expected = set(old) - {"routerd"}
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


def resume_report(directory, state):
    stage = state["after"]
    fault = state["fault"]
    v4, v6 = state["opens"]
    if not (state["kind"] in ("vpp", "frr") and state["delay_ms"] in (0, 2000)
            and state["reconnected"] is (state["kind"] == "vpp" and "vpp_restored" not in state)
            and state["ready"] <= state["configured"]
            <= state["disconnected"] <= v4 <= v6 <= state["restored"]["at"]
            and state["disconnected"] - state["configured"] >= state["delay_ms"] / 1000
            and 0 < stage["received_ms"] <= stage["verified_ms"]):
        raise ValueError("invalid reconnection timeline")
    with gzip.open(directory / "after/paths.json.gz") as stream:
        paths = json.load(stream)
    with gzip.open(directory / "after/netlink.json.gz") as stream:
        samples = json.load(stream)
    if any(drops or inode != stage["socket"]["inode"] for _, _, drops, inode in samples):
        raise ValueError("Netlink loss during recovery")
    report = bgp["path_report"](paths, stage, samples, COUNT - 1)
    for af in FAMILIES:
        key = f"v{af}_vpp_confirm"
        rows = paths["queries"][key]
        previous = paths["queries"][f"v{af}_linux"][-1][1]
        if not rows:
            raise ValueError("missing VPP confirmation")
        for i, (begin, finish, text) in enumerate(rows):
            if not previous <= begin <= finish <= paths["end"] or (
                    bgp["path_match"]("vpp", text, af, COUNT - 1) != (i == len(rows) - 1)):
                raise ValueError("invalid VPP confirmation")
            previous = finish
        report[key] = {"match_ms": (previous - paths["start"]) * 1000}
    if "scrape_ms" in state:
        report["profile"] = {
            "cpu_percent": report["cpu_percent"], "window_ms": report["window_ms"],
            "peak_netlink_bytes": report["peak_netlink_bytes"],
            "max_sample_gap_ms": report["max_sample_gap_ms"],
            **{f"v{af}_linux_to_vpp_ms": round(report[f"v{af}_vpp_confirm"]["match_ms"]
                                               - report[f"v{af}_linux"]["match_ms"], 3)
               for af in FAMILIES}}
    offset = (stage["started"] - fault) * 1000
    return {"delay_ms": state["delay_ms"], "retries": len(state["retries"]),
            **({"profile": report["profile"]} if "profile" in report else {}),
            "ready_ms": round((state["ready"] - fault) * 1000, 3),
            "sessions_ms": round((v6 - fault) * 1000, 3), "advertise_ms": round(offset, 3),
            "received_ms": round(offset + stage["received_ms"], 3),
            **{key + "_ms": round(offset + row["match_ms"], 3)
               for key, row in report.items() if key.startswith(("v4_", "v6_"))}}


def check_zebra_startup(state, mode, startup):
    if startup != ("zebra_args" in state):
        raise ValueError("specify the recorded --zebra-startup mode")
    if startup:
        requested = int(mode[:-1]) << 20
        if state["zebra_args"][-2:] != ["-s", str(requested)]:
            raise ValueError("unexpected zebra startup arguments")
        for point in ("zebra_before", "zebra_after"):
            for channel in ("routes", "links"):
                if state[point][channel]["initial_bytes"] != 2 * requested:
                    raise ValueError("unexpected zebra startup capacity")


def replay(directory, kind, delay_ms=None, zebra_buffer=None, restart_frr=False, trace_zebra=False,
           wait_links=False, detection=None, test_route=False, scrape_ms=500, zebra_startup=False):
    state = json.loads((directory / "restart.json").read_text())
    validate_restart(state, kind)
    result = {"kind": kind, "audit_complete_s": round(state["after"]["ended"] - state["fault"], 3)}
    if detection != state.get("detection") or bool(detection) != (directory / "detection.jsonl").exists():
        raise ValueError("specify the recorded --observe-recovery mode")
    if detection:
        import bgp_detection
        if state.get("scrape_ms", 500) != scrape_ms:
            raise ValueError("specify the recorded --scrape-ms")
        result["detection"] = bgp_detection.report(directory, state)
    if test_route != ("test_route" in state):
        raise ValueError("specify the recorded --test-watch-route")
    if test_route:
        result["test_route"] = bgp_detection.verify_injection(directory, state)
    if trace_zebra != (directory / "links.jsonl").exists() or wait_links != ("removed" in state):
        raise ValueError("specify the recorded zebra trace and link wait options")
    if trace_zebra:
        import bgp_zebra
        if not (directory / "zebra.log").is_file():
            raise ValueError("missing zebra log")
        with (directory / "links.jsonl").open() as log:
            result["zebra"] = bgp_zebra.report([json.loads(line) for line in log], state, wait_links)
    if restart_frr != ("vpp_restored" in state):
        raise ValueError("specify the recorded --restart-frr-after-vpp")
    if restart_frr:
        result["vpp_restored_ms"] = round((state["vpp_restored"] - state["fault"]) * 1000, 3)
    if zebra_buffer != state.get("zebra_buffer"):
        raise ValueError("specify the recorded --zebra-buffer")
    check_zebra_startup(state, zebra_buffer, zebra_startup)
    if zebra_buffer:
        if state["zebra_before"]["links"]["inode"] == state["zebra_before"]["routes"]["inode"]:
            raise ValueError("expected distinct zebra sockets")
        for channel in ("links", "routes"):
            a, b = state["zebra_before"][channel], state["zebra_after"][channel]
            expected = a["initial_bytes"]
            if channel == "routes" and zebra_buffer != "default":
                expected = int(zebra_buffer[:-1]) * 2**21
            if (a["inode"] != b["inode"] or a["drops"] != b["drops"]
                    or not a["effective_bytes"] == b["effective_bytes"] == expected):
                raise ValueError("zebra Netlink socket change or loss")
            result[channel + "_bytes"] = a["effective_bytes"]
    if state.get("delay_ms") != delay_ms or (directory / "after/paths.json.gz").exists() != (delay_ms is not None):
        raise ValueError("specify the recorded --resume-delay-ms")
    if delay_ms is not None:
        result["resume"] = resume_report(directory, state)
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
    advertisement = state["after"]["started"] if delay_ms is not None else None
    result["traffic"] = {key: trace((directory / f"{key}.ping").read_text(), addr, state["fault"],
                                    state["after"]["ended"], advertisement if key.startswith("last") else None)
                         for key, addr in targets()}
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
    parser.add_argument("--observe-recovery", choices=("baseline", "pairs", "current"),
                        help="sample route-watch, zebra and routerd resources during a timed restart")
    parser.add_argument("--scrape-ms", type=int, choices=(500, 2500),
                        help="pause between recovery scrapes in milliseconds (default 500)")
    parser.add_argument("--test-watch-route", action="store_true",
                        help="test a disposable VPP-only /32 before the restart")
    parser.add_argument("--resume-delay-ms", type=int, choices=(0, 2000),
                        help="time path recovery with an immediate or delayed reconnect")
    parser.add_argument("--zebra-buffer", choices=lab["ZEBRA_ROUTE_BUFFERS"],
                         help="measure or enlarge only the isolated zebra route socket before VPP loss")
    parser.add_argument("--zebra-startup", action="store_true",
                        help="pass the buffer request to isolated zebra via -s instead of setting one socket")
    parser.add_argument("--trace-zebra", action="store_true", help="record connected routes across VPP replacement")
    parser.add_argument("--wait-links", action="store_true",
                        help="wait for zebra to drop old LCP indices, then verify both links before peer OPEN")
    parser.add_argument("--restart-frr-after-vpp", action="store_true",
                        help="compare restarting the isolated FRR daemons after VPP replay")
    args = parser.parse_args()
    if args.zebra_startup and (not args.trace_zebra or args.zebra_buffer in (None, "default")):
        parser.error("--zebra-startup requires --trace-zebra and an explicit --zebra-buffer size")
    if args.scrape_ms and not args.observe_recovery:
        parser.error("--scrape-ms requires --observe-recovery")
    if args.test_watch_route and args.observe_recovery != "current":
        parser.error("--test-watch-route requires --observe-recovery current")
    if args.observe_recovery and (args.resume_delay_ms is None or args.restart_frr_after_vpp):
        parser.error("--observe-recovery requires a timed single restart")
    if args.trace_zebra and not args.zebra_buffer:
        parser.error("--trace-zebra requires --zebra-buffer")
    if args.wait_links and not args.trace_zebra:
        parser.error("--wait-links requires --trace-zebra")
    if args.restart_frr_after_vpp and (args.kind != "vpp" or args.resume_delay_ms is None or args.zebra_buffer):
        parser.error("combined restart requires timed vpp without --zebra-buffer")
    if args.zebra_buffer and (args.kind != "vpp" or args.resume_delay_ms is None):
        parser.error("--zebra-buffer requires vpp and --resume-delay-ms")
    if args.resume_delay_ms is not None and args.kind == "routerd":
        parser.error("resume timing requires VPP or FRR restart")
    evidence = args.evidence_dir.resolve()
    if not args.replay:
        capture(args.package.resolve(), evidence, args.kind, args.resume_delay_ms, args.zebra_buffer,
                args.restart_frr_after_vpp, args.trace_zebra, args.wait_links, args.observe_recovery,
                args.test_watch_route, args.scrape_ms or 500, args.zebra_startup)
    print(json.dumps(replay(evidence, args.kind, args.resume_delay_ms, args.zebra_buffer,
                            args.restart_frr_after_vpp, args.trace_zebra, args.wait_links,
                            args.observe_recovery, args.test_watch_route, args.scrape_ms or 500, args.zebra_startup), indent=2))
