"""Retain 500k routes across repeated isolated VPP crashes and private FRR restarts."""

import argparse
import gzip
import json
import math
import os
import runpy
import signal
import statistics
import threading
import subprocess as sp
import time
import urllib.request
from contextlib import ExitStack, contextmanager
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

recovery = runpy.run_path(str(Path(__file__).with_name("bgp-recovery-lab.py")))
bgp, lab, commit = (recovery[k] for k in ("bgp", "lab", "commit"))
COUNT = recovery["COUNT"]


def hold(directory, procs, seconds):
    pid = procs["routerd"].pid
    proc = Path(f"/proc/{pid}")
    start = time.monotonic()
    with (directory / "hold.jsonl").open("x") as log:
        while True:
            if any(p.poll() is not None for p in procs.values()):
                raise RuntimeError("unexpected process exit during hold")
            with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as reply:
                text = reply.read().decode()
            now = time.time()
            bgp["check_bgp_metrics"](text, COUNT, now - 8, now)
            metrics = {k: float(v) for line in text.splitlines()
                       if line.startswith(("arca_routerd_go_", "arca_router_frr_bgp_",
                                           "arca_router_vpp_netlink_", "arca_router_zebra_",
                                           "arca_router_vpp_process_", "arca_router_vpp_replay_"))
                       for k, v in [line.split()]}
            row = {"at": now, "pid": pid, "fd": len(list((proc / "fd").iterdir())),
                   "rss_kib": bgp["rss"](procs)["routerd"], "metrics": metrics}
            print(json.dumps(row), file=log, flush=True)
            remaining = seconds - (time.monotonic() - start)
            if remaining <= 0:
                return
            time.sleep(min(5, remaining))


def sockets(procs, mode="default"):
    return {"vpp": lab["netlink_sample"](procs["vpp"], mode),
            "zebra": lab["netlink_sample"](procs["zebra"], zebra_channel="routes")}


@contextmanager
def watch_retiring_socket(cycle, inode):
    """Follow the original socket only, without keeping a descriptor open."""
    stop = threading.Event()
    rows = cycle["retiring_zebra"] = []

    def sample():
        for line in Path("/proc/net/netlink").read_text().splitlines()[1:]:
            fields = line.split()
            if int(fields[-1]) == inode:
                rows.append([time.time(), inode, int(fields[4]), int(fields[8])])
                return True
        return False

    def watch():
        while not stop.wait(0.005) and sample():
            pass

    if not sample():
        raise RuntimeError("missing zebra route socket before fault")
    with ThreadPoolExecutor(max_workers=1) as pool:
        worker = pool.submit(watch)
        try:
            yield
        finally:
            stop.set()
            worker.result()


def capture(root, directory, rounds, seconds, mode, zebra_buffer="default"):
    lock = lab["isolate"]()
    requested = None if zebra_buffer == "default" else int(zebra_buffer[:-1]) << 20
    procs, cli, state, client, connect, peers, baseline = recovery["setup"](
        root, directory, trace_zebra=True, zebra_rcvbuf=requested)
    state.update(rounds=rounds, seconds=seconds, mode=mode, stages=[], zebra_buffer=zebra_buffer)
    for i in range(rounds + 2):
        path = directory / str(i)
        path.mkdir()
        cycle = {"index": i}
        state["stages"].append(cycle)
        count = 0 if i == rounds + 1 else COUNT
        with ExitStack() as stack:
            if i and count:
                for key, addr in recovery["targets"]():
                    log = stack.enter_context((path / f"{key}.ping").open("x"))
                    ping = stack.enter_context(sp.Popen([*client, "ping", "-n", "-D", "-i", "0.05", addr],
                                                        stdout=log, env={**os.environ, "LC_ALL": "C"}))
                    stack.callback(ping.send_signal, signal.SIGINT)
                time.sleep(2)
                inode = state["stages"][i-1]["after"]["zebra"]["inode"]
                with (path / "zebra.log").open("x") as log, watch_retiring_socket(cycle, inode):
                    recovery["restart"]("vpp", procs, root, cycle, True, stop_before_replay=True,
                                        vpp_buffer=mode, zebra_log=log, zebra_rcvbuf=requested)
                print("round", i, cycle["stopped"], flush=True)
                for peer in peers:
                    peer.terminate()
                    peer.wait(timeout=5)
                peers.clear()
                for af in (4, 6):
                    for attempt in range(11):
                        try:
                            peers.append(connect(af))
                            break
                        except RuntimeError:
                            recovery["record_rejection"](path, af, attempt)
                            if attempt == 10:
                                raise
                            time.sleep(0.5)
            cycle["pids"] = {name: p.pid for name, p in procs.items()}
            cycle["zebra_args"] = list(map(str, procs["zebra"].args))
            cycle["before"] = sockets(procs, mode if not i else "default")
            if requested and cycle["before"]["zebra"]["effective_bytes"] != requested * 2:
                raise RuntimeError("zebra startup capacity not granted")
            (directory / "soak.json").write_text(json.dumps(state, indent=2))
            print("stage", i, cycle["before"])
            with lab["watch_netlink"](procs["vpp"], cycle["before"]["vpp"], True) as samples:
                stage = bgp["stage"](count, peers, procs, path, paged=True, baseline=baseline)
            with gzip.open(path / "netlink.json.gz", "wt") as stream:
                json.dump(samples, stream)
            bgp["capture_bgp_metrics"](path, stage)
            cycle["audit"] = stage
        cycle["checkpoint"] = commit["checkpoint"](cli, "stable")
        if count:
            hold(path, procs, seconds)
        cycle["after"] = sockets(procs)
        cycle["end"] = time.time()
        (directory / "soak.json").write_text(json.dumps(state, indent=2))
    if any(p.poll() is not None for p in procs.values()):
        raise RuntimeError("unexpected process exit")


def hold_report(rows, cycle, seconds, counters=None):
    start = cycle["checkpoint"]["at"]
    previous = start
    gc = None
    fresh = []
    if counters is None:
        counters = {}
    if not rows or rows[-1]["at"] - rows[0]["at"] < seconds - 1:
        raise ValueError("short hold")
    for row in rows:
        now, metrics = row["at"], row["metrics"]
        if (row["pid"] != cycle["pids"]["routerd"] or not previous < now <= previous + 10
                or min(row["rss_kib"], row["fd"]) <= 0):
            raise ValueError("invalid routerd observation")
        previous = now
        if any(not math.isfinite(v) or v < 0 or v != int(v) for v in metrics.values()):
            raise ValueError("invalid hold metrics")
        for key, value in metrics.items():
            if key.endswith("_total"):
                if value < counters.get(key, 0):
                    raise ValueError(f"counter reset: {key}")
                counters[key] = value
        text = "\n".join(f"{key} {int(value)}" for key, value in metrics.items())
        bgp["check_bgp_metrics"](text, COUNT, now - 8, now)
        for key in ("vpp_process_exits_total", "vpp_replay_successes_total", "zebra_process_changes_total"):
            if metrics["arca_router_" + key] != cycle["index"]:
                raise ValueError("unexpected process counters")
        current = metrics["arca_routerd_go_gc_cycles_total"]
        if gc is not None and current > gc:
            fresh.append(metrics["arca_routerd_go_heap_live_bytes"] / 2**20)
        gc = current
    if not previous <= cycle["end"] <= previous + 10:
        raise ValueError("truncated hold")
    return {"samples": len(rows), "fresh_heap_samples": len(fresh),
            "heap_mib": round(statistics.median(fresh), 3) if fresh else None,
            "rss_mib": round(statistics.median(r["rss_kib"] for r in rows) / 1024, 3),
            "fd": [min(r["fd"] for r in rows), max(r["fd"] for r in rows)],
            "goroutines": statistics.median(r["metrics"]["arca_routerd_go_goroutines"] for r in rows),
            "replay_failures_total": int(metrics["arca_router_vpp_replay_failures_total"]),
            "vpp_reported_replacements_total": int(metrics["arca_router_vpp_netlink_replacements_total"]),
            "candidate_drops_total": int(metrics["arca_router_zebra_netlink_candidate_observed_drops_total"]),
            "vpp_reported_drops_total": int(metrics["arca_router_vpp_netlink_observed_drops_total"])}


def validate_cycle(previous, cycle, log):
    old, new = previous["pids"], cycle["pids"]
    if (not {"vpp", "routerd", "zebra", "bgpd", "staticd"} <= old.keys()
            or old.keys() != new.keys() or {k for k in old if old[k] == new[k]} != {"routerd"}
            or cycle["exit"] != -signal.SIGKILL or set(cycle["stopped"]) != set(old) - {"vpp", "routerd"}
            or not previous["end"] < cycle["fault"] < cycle["frr_stopped"] < cycle["vpp_restored"]
            < cycle["ready"] < cycle["audit"]["started"]):
        raise ValueError("invalid restart sequence")
    marker = f'VPP configuration restored plugin=vpp old_pid={old["vpp"]} pid={new["vpp"]} '
    if marker not in log:
        raise ValueError("missing configuration replay")
    if "early_zebra_exit" in cycle and cycle["early_zebra_exit"] != cycle["stopped"]["zebra"]:
        raise ValueError("inconsistent zebra exit")
    for name, status in cycle["stopped"].items():
        if status and (name != "zebra" or status != 255):
            raise ValueError(f"unexpected exit: {name} {status}")


def retiring_report(previous, cycle):
    socket = previous["after"]["zebra"]
    rows = cycle["retiring_zebra"]
    if not rows or not previous["end"] < rows[0][0] <= cycle["fault"] < rows[-1][0] <= cycle["ready"]:
        raise ValueError("incomplete retiring zebra observation")
    last, drops = previous["end"], socket["drops"]
    for at, inode, size, value in rows:
        if (not last < at or inode != socket["inode"] or type(size) is not int or size < 0
                or type(value) is not int or value < drops):
            raise ValueError("invalid retiring zebra sample")
        last, drops = at, value
    return {"peak_bytes": max(row[2] for row in rows), "drops": drops - socket["drops"],
            "samples": len(rows), "max_gap_ms": round(1000 * max(b[0] - a[0] for a, b in zip(rows, rows[1:])), 3)}


def check_zebra_capacity(cycle, mode):
    args = cycle["zebra_args"]
    if mode == "default":
        if "-s" in args:
            raise ValueError("unexpected zebra buffer override")
        return
    requested = int(mode[:-1]) << 20
    if (args[-2:] != ["-s", str(requested)] or
            any(cycle[p]["zebra"]["effective_bytes"] != 2 * requested for p in ("before", "after"))):
        raise ValueError("zebra startup capacity mismatch")


def replay(directory, rounds, seconds, mode, zebra_buffer="default"):
    state = json.loads((directory / "soak.json").read_text())
    stages, base = state["stages"], state["base"]
    if (state.get("zebra_buffer", "default") != zebra_buffer or len(stages) != rounds + 2 or (rounds, seconds, mode) !=
            (state["rounds"], state["seconds"], state["mode"])):
        raise ValueError("incomplete or different soak plan")
    log = (directory / "router.log").read_text()
    holds, events, issues = [], [], []
    counters = {}
    minimum = changes = 0
    for i, cycle in enumerate(stages):
        path = directory / str(i)
        count = COUNT if i <= rounds else 0
        stage, checkpoint = cycle["audit"], cycle["checkpoint"]
        if "zebra_buffer" in state:
            check_zebra_capacity(cycle, zebra_buffer)
        previous = stages[i-1]["end"] if i else base["at"]
        if (cycle["index"] != i or stage["per_family"] != count or not stage["received_ms"]
                or not previous < stage["started"] < stage["ended"] <= stage["metrics_observed"]
                < checkpoint["at"] < cycle["end"] or checkpoint["deadline"] is not None
                or checkpoint["running"] != base["running"] or checkpoint["history"] != base["history"]
                or len(checkpoint["history"]) != 2 or "Maintenance failures: 0\n" not in checkpoint["status"]):
            raise ValueError("invalid audit or configuration history")
        bgp["check_bgp_metrics"]((path / f"{count}.metrics").read_text(), count,
                                 stage["started"], stage["metrics_observed"])
        for af in (4, 6):
            with gzip.open(path / f"{count}-v{af}.json.gz") as stream:
                bgp["verify"](json.load(stream), af, count, uninterrupted=True)
        for point in ("before", "after"):
            vpp, zebra = (cycle[point][k] for k in ("vpp", "zebra"))
            expected = (stages[0]["before"]["vpp"]["initial_bytes"] if mode == "default"
                        else int(mode[:-1]) << 21)
            if (zebra["effective_bytes"] != zebra["initial_bytes"]
                    or zebra["effective_bytes"] != stages[0]["before"]["zebra"]["initial_bytes"]):
                raise ValueError("unexpected zebra socket size")
            if vpp["effective_bytes"] != expected:
                if point == "before" and count:
                    raise ValueError("unexpected initial VPP socket size")
                issues.append(f"stage {i}: {point} VPP socket capacity changed")
            if zebra["drops"] or zebra["inode"] != cycle["before"]["zebra"]["inode"]:
                issues.append(f"stage {i}: zebra socket loss or change")
            if vpp["drops"]:
                issues.append(f"stage {i}: {point} VPP drops")
        with gzip.open(path / "netlink.json.gz") as stream:
            samples = json.load(stream)
        if (len(samples) < 2 or samples[-1][0] - samples[0][0] < stage["verified_ms"] / 1000 - 2
                or any(t <= 0 or size < 0 or drops < 0 or inode <= 0 for t, size, drops, inode in samples)
                or any(b[0] <= a[0] for a, b in zip(samples, samples[1:]))):
            raise ValueError("short Netlink trace")
        _, replacements, drops = bgp["netlink_loss_counts"](
            {"before": cycle["before"]["vpp"], "after": cycle["after"]["vpp"], "samples": samples})
        minimum += drops
        changes += replacements
        if count:
            # This daemon remains in service until the next fault or final withdrawal.
            zebra_log = (path if i else directory) / "zebra.log"
            if b"recvmsg overrun:" in zebra_log.read_bytes():
                issues.append(f"stage {i}: zebra recvmsg overrun")
            with (path / "hold.jsonl").open() as stream:
                holds.append(hold_report([json.loads(line) for line in stream], cycle, seconds, counters))
        elif cycle["pids"] != stages[i-1]["pids"]:
            raise ValueError("process changed during withdrawal")
        elif any(cycle["before"][name]["inode"] != stages[i-1]["after"][name]["inode"]
                 for name in ("zebra", "vpp")):
            issues.append("socket changed before withdrawal")
        if i and count:
            validate_cycle(stages[i-1], cycle, log)
            if cycle["stopped"]["zebra"]:
                issues.append(f"round {i}: zebra exited 255")
            traffic = {key: recovery["trace"]((path / f"{key}.ping").read_text(), addr, cycle["fault"],
                                              stage["ended"], stage["started"] if key.startswith("last") else None)
                       for key, addr in recovery["targets"]()}
            events.append({"learned_ms": max(traffic[f"last{af}"]["stable_third_ms"] for af in (4, 6)),
                           "ce_gap_ms": max(traffic[f"ce{af}"]["max_gap_ms"] for af in (4, 6))})
            if "zebra_buffer" in state:
                trace = retiring_report(stages[i-1], cycle)
                events[-1]["retiring_zebra"] = trace
                if trace["drops"]:
                    issues.append(f"round {i}: retiring zebra socket dropped notifications")
    if minimum or changes or any(h["vpp_reported_drops_total"] for h in holds):
        issues.append("VPP socket loss or replacement during table updates")
    if any(h["candidate_drops_total"] for h in holds):
        issues.append("zebra candidate drops observed")
    return {"elapsed_s": round(stages[-1]["end"] - base["at"], 2), "holds": holds, "events": events,
            "minimum_vpp_drops": minimum, "vpp_socket_changes": changes, "issues": issues}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--rounds", type=int, choices=range(1, 21), default=3)
    parser.add_argument("--hold-seconds", type=int, default=180)
    parser.add_argument("--vpp-buffer", choices=("default", "8m", "16m"), default="default")
    parser.add_argument("--zebra-buffer", choices=lab["ZEBRA_ROUTE_BUFFERS"], default="default",
                        help="set zebra -s at every private FRR launch")
    parser.add_argument("--replay", action="store_true")
    args = parser.parse_args()
    if not 10 <= args.hold_seconds <= 3600:
        parser.error("hold must be 10–3600 seconds")
    directory = args.evidence_dir.resolve()
    if not args.replay:
        capture(args.package.resolve(), directory, args.rounds, args.hold_seconds, args.vpp_buffer, args.zebra_buffer)
    result = replay(directory, args.rounds, args.hold_seconds, args.vpp_buffer, args.zebra_buffer)
    print(json.dumps(result, indent=2))
    if result["issues"]:
        raise SystemExit("route audit complete; strict recovery checks failed")
