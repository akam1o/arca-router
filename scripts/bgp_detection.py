"""Read-only Prometheus and routerd resource samples for isolated recovery trials."""

import argparse
import http.client
import json
import math
import os
import threading
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from pathlib import Path


def sample(pid):
    row = {"start": time.time()}
    try:
        with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=2) as reply:
            lines = reply.read().decode().splitlines()
        row["metrics"] = {k.removeprefix("arca_router_"): float(v)
                          for line in lines if line.startswith(("arca_router_route_watch_", "arca_router_zebra_",
                                                                "arca_router_vpp_process_", "arca_router_vpp_replay_"))
                          for k, v in [line.split()]}
        row["runtime"] = {k.removeprefix("arca_routerd_go_"): float(v)
                          for line in lines if line.startswith("arca_routerd_go_")
                          for k, v in [line.split()]}
    except (OSError, ValueError, http.client.HTTPException) as exc:
        row["error"] = str(exc)
    stat = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    row["cpu"] = (int(stat[11]) + int(stat[12])) / os.sysconf("SC_CLK_TCK")
    row["rss"] = int(stat[21]) * os.sysconf("SC_PAGE_SIZE")
    row["rss_kib"] = {k.rstrip(":"): int(value) for line in Path(f"/proc/{pid}/status").read_text().splitlines()
                      if line.startswith(("RssAnon:", "RssFile:", "RssShmem:"))
                      for k, value, unit in [line.split()] if unit == "kB"}
    row["end"] = time.time()
    return row


@contextmanager
def observe(directory, pid, scrape_ms):
    stop = threading.Event()
    with (directory / "detection.jsonl").open("x") as out:
        def collect():
            while True:
                print(json.dumps(sample(pid)), file=out, flush=True)
                if stop.wait(scrape_ms / 1000):
                    return

        with ThreadPoolExecutor(max_workers=1) as pool:
            task = pool.submit(collect)
            try:
                yield
            finally:
                stop.set()
                task.result()


DESTINATIONS = ("10.42.2.2", "2001:db8:2::2")
SOURCES = ("zebra", "linux", "vpp")
TEST_IP = "10.42.2.99"


def inject(directory, pid, cli):
    times = {}
    with (directory / "injection.jsonl").open("x") as log:
        def until(expected):
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                row = sample(pid)
                print(json.dumps(row), file=log, flush=True)
                if "metrics" in row and route(row["metrics"], TEST_IP, True)[1] == expected:
                    return
                time.sleep(0.5)
            raise TimeoutError(f"test route: {expected}")

        until("ok")
        path = f"{TEST_IP}/32 via 10.42.2.2 host-link2"
        times["add"] = time.time()
        cli(f"ip route add {path}")
        try:
            until("mismatch")
        finally:
            times["remove"] = time.time()
            cli(f"ip route del {path}")
        until("ok")
    return times


def verify_injection(directory, state):
    times = state["test_route"]
    add, remove = times["add"], times["remove"]
    previous = state["before"]["metrics_observed"]
    if not previous < add < remove < state["fault"]:
        raise ValueError("invalid test route timing")
    events = {}
    with (directory / "injection.jsonl").open() as log:
        for line in log:
            row = json.loads(line)
            if not previous <= row["start"] <= row["end"] < state["fault"]:
                raise ValueError("invalid test route sample order")
            previous = row["end"]
            metrics = row["metrics"]
            if any(route(metrics, dst, True)[1] != "ok" for dst in DESTINATIONS):
                raise ValueError("control route changed")
            checked, status, _, pairs = route(metrics, TEST_IP, True)
            if not 0 <= previous - checked <= 10:
                raise ValueError("stale test route")
            if status == "unavailable":
                raise ValueError("test route unavailable")
            if status in ("pending", "mismatch"):
                if pairs != ["zebra_vpp", "linux_vpp"] or row["start"] < add:
                    raise ValueError("wrong test route attribution")
                if previous <= remove and checked >= int(add):
                    events.setdefault(status, elapsed(row, add))
            elif status == "ok":
                if previous < add:
                    events["before"] = True
                elif row["start"] >= remove and checked >= int(remove):
                    events.setdefault("recovered", elapsed(row, remove))
    if set(events) != {"before", "pending", "mismatch", "recovered"} or events["pending"] >= events["mismatch"]:
        raise ValueError("missing test route transition")
    return events


def route(metrics, dst, current):
    label = f'destination="{dst}"'
    states = ("ok", "pending", "mismatch", "unavailable")
    flags = [metrics[f'route_watch_state{{{label},state="{s}"}}'] for s in states]
    if flags.count(1) != 1 or flags.count(0) != 3:
        raise ValueError("invalid route state")
    state = states[flags.index(1)]
    checked = metrics[f"route_watch_checked_timestamp_seconds{{{label}}}"]
    missing = []
    differing = []
    if current:
        for i, source in enumerate(SOURCES):
            available = metrics[f'route_watch_prefix_available{{{label},source="{source}"}}']
            if available not in (0, 1):
                raise ValueError("invalid source availability")
            if not available:
                missing.append(source)
            for left in SOURCES[:i]:
                pair = f"{left}_{source}"
                key = f'route_watch_prefix_equal{{{label},pair="{pair}"}}'
                if source in missing or left in missing:
                    if key in metrics:
                        raise ValueError("compared unavailable prefix")
                elif metrics[key] == 0:
                    differing.append(pair)
                elif metrics[key] != 1:
                    raise ValueError("invalid pair comparison")
        if bool(missing) != (state == "unavailable") or (not missing and bool(differing) == (state == "ok")):
            raise ValueError("inconsistent route state")
    return checked, state, missing, differing


def summarize(rows, state):
    fault = state["fault"]
    if state["detection"] not in ("current", "baseline", "pairs"):
        raise ValueError("invalid detection mode")
    current = state["detection"] == "current"
    previous = 0
    last_cpu = 0
    for row in rows:
        if (not previous <= row["start"] < row["end"] or not math.isfinite(row["cpu"])
                or row["cpu"] < last_cpu or row["rss"] <= 0):
            raise ValueError("invalid detection sample")
        previous = row["end"]
        last_cpu = row["cpu"]
    valid = [r for r in rows if "metrics" in r]
    before = [r for r in valid if r["end"] < fault]
    after = [r for r in valid if r["start"] >= fault]
    if len(before) < 2 or before[-1]["end"] - before[0]["end"] < 10 or not after:
        raise ValueError("insufficient detection window")
    base = before[-1]["metrics"]
    has_pairs = any(k.startswith("route_watch_prefix_available{") for k in base)
    if current != ("zebra_process_observed" in base) or has_pairs != (state["detection"] != "baseline"):
        raise ValueError("wrong detection mode for daemon")
    result = {"scrapes": len(rows), "errors": len(rows) - len(valid),
              "idle_cpu_pct": cpu(before), "peak_rss_mib": round(max(r["rss"] for r in rows) / 2**20, 2),
              "last_sample_ms": elapsed(after[-1], fault), "signals_ms": {}}
    active = [r for r in after if r["end"] <= fault + 20]
    if len(active) >= 2:
        result["fault_cpu_pct"] = cpu(active)
        result["fault_window_s"] = round(active[-1]["end"] - active[0]["end"], 3)
    signals = result["signals_ms"]
    counters = ["vpp_process_exits_total", "vpp_replay_successes_total"]
    if current:
        counters.extend(["zebra_process_changes_total", "zebra_netlink_candidate_observed_drops_total"])
    for key in counters:
        values = [r["metrics"][key] for r in valid]
        if any(not math.isfinite(v) or v < 0 for v in values) or values != sorted(values):
            raise ValueError("invalid detection counter")
        result[key] = values[-1] - base[key]
        if values[0] != base[key]:
            result.setdefault("idle_increases", []).append(key)
        for row in after:
            if row["metrics"][key] > base[key]:
                signals[key] = elapsed(row, fault)
                break
    if current:
        result["max_zebra_age_s"] = round(max(
            r["end"] - r["metrics"]["zebra_checked_timestamp_seconds"] for r in valid), 3)
        for key in ("zebra_process_observed", "zebra_netlink_candidate_available"):
            if any(r["metrics"][key] not in (0, 1) for r in valid):
                raise ValueError("invalid zebra visibility")
            result["idle_" + key + "_missing"] = sum(r["metrics"][key] == 0 for r in before)
            for row in after:
                if row["metrics"][key] == 0:
                    signals[key + "_missing"] = elapsed(row, fault)
                    break
    result["routes"] = {}
    for dst in DESTINATIONS:
        # Scrapes can repeat a five-second route sample. Count each check once.
        checks = {}
        for row in valid:
            checked, status, missing, differing = route(row["metrics"], dst, state["detection"] != "baseline")
            if not 0 <= row["end"] - checked <= 15:
                raise ValueError("stale route observation")
            checks.setdefault(checked, (row, status, missing, differing))
        idle = [s for r, s, _, _ in checks.values() if r["end"] < fault]
        info = {"idle_checks": len(idle), "idle_non_ok": sum(s != "ok" for s in idle), "events_ms": {}}
        for checked, (row, status, missing, differing) in checks.items():
            if row["start"] < fault or checked < int(fault):
                continue
            for event in [status, *("missing_" + k for k in missing), *("different_" + k for k in differing)]:
                info["events_ms"].setdefault(event, elapsed(row, fault))
        result["routes"][dst] = info
    return result


def elapsed(row, fault):
    return round((row["end"] - fault) * 1000, 3)


def cpu(rows):
    a, b = rows[0], rows[-1]
    return round(100 * (b["cpu"] - a["cpu"]) / (b["end"] - a["end"]), 3)


def resources(rows, pause):
    """Describe resident memory separately from Go's last completed GC."""
    if pause not in (500, 2500) or any(b["start"] - a["end"] < pause / 1000 - 0.01
                                       for a, b in zip(rows, rows[1:])):
        raise ValueError("inconsistent scrape interval")
    valid = [r for r in rows if "metrics" in r]
    first, last = valid[0], valid[-1]
    for r in rows:
        rss = r["rss_kib"]
        if any(type(rss.get(k)) is not int or rss[k] < 0 for k in ("RssAnon", "RssFile", "RssShmem")):
            raise ValueError("invalid resident memory")
    for key in ("heap_live_bytes", "gc_cycles_total"):
        values = [r["runtime"][key] for r in valid]
        if (any(v < 0 or not math.isfinite(v) for v in values)
                or (key == "gc_cycles_total" and values != sorted(values))):
            raise ValueError("invalid runtime sample")
    return {"scrape_pause_ms": pause,
            "anon_growth_mib": round((last["rss_kib"]["RssAnon"] - first["rss_kib"]["RssAnon"]) / 1024, 3),
            "peak_file_mib": round(max(r["rss_kib"]["RssFile"] for r in rows) / 1024, 3),
            "last_gc_live_mib": round(last["runtime"]["heap_live_bytes"] / 2**20, 3),
            "gc_cycles": last["runtime"]["gc_cycles_total"] - first["runtime"]["gc_cycles_total"]}


def report(directory, state):
    with (directory / "detection.jsonl").open() as log:
        rows = [json.loads(line) for line in log]
    result = summarize(rows, state)
    if "scrape_ms" in state:
        result["resources"] = resources(rows, state["scrape_ms"])
    if "zebra_before" in state and (directory / "links.jsonl").exists():
        with (directory / "links.jsonl").open() as log:
            trace = [json.loads(line) for line in log]
        # The privileged lab identifies the socket by inode. This is a lower
        # bound if the socket disappears before the final sample.
        start = state["zebra_before"]["routes"]["drops"]
        counts = [r["sockets"]["routes"]["drops"] for r in trace if "routes" in r["sockets"]]
        result["lab_route_drops"] = max(counts) - start
        result["lab_zebra_exit"] = trace[-1]["exit"]
    if "after" in state:
        if (rows[0]["start"] < state["before"]["metrics_observed"]
                or rows[-1]["end"] < state["after"]["ended"] - 3 - state.get("scrape_ms", 500) / 1000
                or rows[-1]["end"] >= state["withdraw"]["started"]):
            raise ValueError("invalid detection window")
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Summarize observations, including failed trials; no recovery verdict.")
    parser.add_argument("directory", type=Path)
    directory = parser.parse_args().directory
    print(json.dumps(report(directory, json.loads((directory / "fault.json").read_text())), indent=2))
