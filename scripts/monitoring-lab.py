#!/usr/bin/env python3
"""Measure one isolated, steady-state BGP trial with or without metrics."""

import argparse
import json
import os
import runpy
import socket
import statistics
import subprocess as sp
import sys
import time
import urllib.request
from contextlib import ExitStack
from itertools import pairwise
from pathlib import Path

speaker = Path(__file__).resolve().with_name("bgp-scale-lab.py")
bgp = runpy.run_path(str(speaker))
lab = bgp["lab"]


def prepare(root, evidence, enabled, count, *, buffer_mode="default"):
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    procs = bgp["setup"](nodes, root, evidence, metrics=enabled)
    ce = ["nsenter", "-t", str(nodes[1].pid), "-n"]
    peers = []
    for family in (4, 6):
        addr = bgp["destination"](family, 0)
        lab["run"](*ce, "ip", "addr", "add", f"{addr}/{addr.max_prefixlen}", "dev", "lo")
        lab["run"]("nsenter", "-t", str(nodes[0].pid), "-n", "ping", "-c", "3",
                   "-i", "0.2", "-W", "1", bgp["edge"](family, 2))
        peer = sp.Popen([*ce, sys.executable, "-u", speaker, "--speaker", str(family)],
                        stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        assert peer.stdout.readline().strip() == "ready"
        peers.append(peer)
    before = lab["netlink_sample"](procs["vpp"], buffer_mode)
    stage = bgp["stage"](count, peers, procs, evidence, paged=count >= 50000)
    after = lab["netlink_sample"](procs["vpp"])
    (evidence / "route-socket.json").write_text(json.dumps({"before": before, "after": after}))
    if buffer_mode != "default" and (before["inode"] != after["inode"] or after["drops"]):
        raise RuntimeError("route socket replaced or dropped messages during setup")
    if enabled:
        bgp["capture_bgp_metrics"](evidence, stage)
    else:
        with socket.socket() as sock:
            assert sock.connect_ex(("127.0.0.1", 9090)) != 0
    return lock, nodes, procs, peers


def sample(procs):
    result = {}
    for name, proc in procs.items():
        # utime, stime, cutime, cstime; include reaped vtysh children.
        fields = Path(f"/proc/{proc.pid}/stat").read_text().rsplit(")", 1)[1].split()
        result[name] = {"ticks": sum(map(int, fields[11:15])), "rss_kib": lab["resources"](proc)["rss_kib"]}
    return {"at": time.monotonic(), "processes": result}


def summarize(rows, hz):
    if hz <= 0 or len(rows) < 2 or any(not 0 < b["at"] - a["at"] < 3 for a, b in pairwise(rows)):
        raise ValueError("invalid CPU clock or sampling gap")
    elapsed = rows[-1]["at"] - rows[0]["at"]
    result = {}
    for name in rows[0]["processes"]:
        samples = [r["processes"][name] for r in rows]
        if any(s["rss_kib"] <= 0 for s in samples) or any(b["ticks"] < a["ticks"] for a, b in pairwise(samples)):
            raise ValueError(f"invalid RSS or CPU samples for {name}")
        ticks = samples[-1]["ticks"] - samples[0]["ticks"]
        result[name] = {"cpu_pct": round(100 * ticks / hz / elapsed, 3),
                        "median_rss_kib": statistics.median(s["rss_kib"] for s in samples)}
    return result


def trial(root, evidence, enabled, count, seconds):
    from ha_quorum import ping_trace

    lock, nodes, procs, peers = prepare(root, evidence, enabled, count)
    client = ["nsenter", "-t", str(nodes[0].pid), "-n"]
    traces, requests, rows = {}, [], []
    with ExitStack() as stack:
        for family in (4, 6):
            addr = str(bgp["destination"](family, 0))
            path = evidence / f"v{family}.ping"
            log = stack.enter_context(path.open("w"))
            traces[addr] = (path, sp.Popen([*client, "ping", "-n", "-D", "-i", "0.02", "-s", "1200",
                                            "-c", str((seconds + 4) * 50), addr], stdout=log,
                                           env={**os.environ, "LC_ALL": "C"}))
        time.sleep(2)
        started = time.monotonic()
        for i in range(seconds + 1):
            time.sleep(max(0, started + i - time.monotonic()))
            rows.append(sample(procs))
            if enabled and i < seconds and i % 15 == 0:
                before = time.monotonic()
                with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=3) as reply:
                    text = reply.read().decode()
                requests.append(round((time.monotonic() - before) * 1000, 3))
                bgp["check_bgp_metrics"](text, count, 0, time.time())
                (evidence / f"scrape-{i}.metrics").write_text(text)
        for _, ping in traces.values():
            assert ping.wait(timeout=15) == 0
    assert lock >= 0 and all(p.poll() is None for p in peers)
    hz = os.sysconf("SC_CLK_TCK")
    traffic = {path.stem: ping_trace(path, addr) for addr, (path, _) in traces.items()}
    assert all(t["received"] == (seconds + 4) * 50 for t in traffic.values())
    for family in (4, 6):
        bgp["verify"](bgp["tables"](family, count, complete=True, spool=evidence), family, count,
                      uninterrupted=True)
    result = {"metrics": enabled, "prefixes_per_family": count, "seconds": seconds,
              "processes": summarize(rows, hz), "traffic": traffic, "scrape_ms": requests}
    (evidence / "samples.json").write_text(json.dumps({"hz": hz, "rows": rows}))
    (evidence / "result.json").write_text(json.dumps(result, indent=2))
    print(json.dumps(result))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("evidence", type=Path)
    parser.add_argument("--metrics", action="store_true")
    parser.add_argument("--seconds", type=int, default=45)
    parser.add_argument("--prefixes", type=int, default=1000)
    args = parser.parse_args()
    if not 15 <= args.seconds <= 600 or not 2 <= args.prefixes <= 10000:
        parser.error("expected 15–600 seconds and 2–10000 prefixes")
    trial(args.package.resolve(), args.evidence.resolve(), args.metrics, args.prefixes, args.seconds)
