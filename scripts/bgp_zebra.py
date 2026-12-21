"""Observe the two disposable LCP links while VPP is replaced."""

import argparse
import json
import subprocess as sp
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from pathlib import Path


def diagnose(directory):
    """Summarize even an aborted test without calling it a successful replay."""
    with (directory / "links.jsonl").open() as log:
        rows = [json.loads(line) for line in log]
    if not rows:
        raise ValueError("empty link trace")
    last = rows[-1]
    with (directory / "zebra.log").open(errors="replace") as log:
        overrun = next((line.strip() for line in log if "recvmsg overrun:" in line), None)
    result = {"exit": last["exit"], "overrun": overrun, "samples": len(rows),
              "initial_indices": connected_indices(rows[0]), "last_matching_indices": connected_indices(last)}
    for channel in ("links", "routes"):
        seen = [r["sockets"][channel] for r in rows if channel in r["sockets"]]
        if seen:
            result[channel] = {"peak_sampled_bytes": max(s["bytes"] for s in seen),
                               "drop_delta": seen[-1]["drops"] - seen[0]["drops"]}
    return result


def removed(interfaces):
    # FRR keeps named pseudo-interfaces after the kernel link disappears.
    return (isinstance(interfaces, dict) and "error" not in interfaces and "lo" in interfaces
            and all(name not in interfaces or (interfaces[name].get("pseudoInterface") is True
                                               and not interfaces[name].get("index"))
                    for name in ("ge0-0-0", "ge0-0-1")))


def wait_removed(proc):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f"zebra exited during link removal: {proc.returncode}")
        interfaces = query("vtysh", "-d", "zebra", "-c", "show interface json")
        if removed(interfaces):
            return {"at": time.time(), "interfaces": interfaces}
        time.sleep(0.1)
    raise TimeoutError("old zebra interface indices")


def query(*args):
    try:
        p = sp.run(args, text=True, capture_output=True, timeout=3)
        if p.returncode:
            return {"error": p.stderr[:200], "code": p.returncode}
        return json.loads(p.stdout)
    except (sp.TimeoutExpired, ValueError) as exc:
        return {"error": str(exc)}


def snapshot(proc, inodes):
    rows = [line.split() for line in Path("/proc/net/netlink").read_text().splitlines()[1:]]
    sockets = {name: {"bytes": int(row[4]), "drops": int(row[8])}
               for name, inode in inodes.items() for row in rows if int(row[-1]) == inode}
    sample = {"start": time.time(), "sockets": sockets, "exit": proc.poll(),
              "linux": query("ip", "-j", "addr", "show")}
    if sample["exit"] is None:
        for key, command in (("interfaces", "show interface json"), ("v4", "show ip route connected json"),
                             ("v6", "show ipv6 route connected json")):
            sample[key] = query("vtysh", "-d", "zebra", "-c", command)
    sample["end"] = time.time()
    return sample


def connected_indices(row):
    """Return both ifindices only for complete dual-stack Linux/zebra agreement."""
    if not isinstance(row["linux"], list) or row["exit"] is not None:
        return None
    links = {link["ifname"]: link for link in row["linux"]}
    indices = []
    for i in (1, 2):
        name = f"ge0-0-{i - 1}"
        kernel = links.get(name, {})
        zebra = row["interfaces"].get(name, {})
        index = kernel.get("ifindex")
        if (not index or index != zebra.get("index") or "UP" not in kernel.get("flags", [])
                or zebra.get("operationalStatus") != "up"):
            return None
        indices.append(index)
        for af, addr, subnet in (("v4", f"10.42.{i}.1/24", f"10.42.{i}.0/24"),
                                 ("v6", f"2001:db8:{i}::1/64", f"2001:db8:{i}::/64")):
            if not any(f"{a['local']}/{a['prefixlen']}" == addr for a in kernel.get("addr_info", [])):
                return None
            if not any(a["address"] == addr for a in zebra.get("ipAddresses", [])):
                return None
            routes = row[af].get(subnet, [])
            if (len(routes) != 1 or routes[0]["protocol"] != "connected"
                    or not routes[0].get("selected") or not routes[0].get("installed")):
                return None
            if not any(h.get("interfaceName") == name and h.get("interfaceIndex") == index
                       and h.get("active") and h.get("fib") for h in routes[0].get("nexthops", [])):
                return None
    return indices if indices[0] != indices[1] else None


def report(rows, state, wait_links):
    fault = state["fault"]
    if (len(rows) < 3 or not rows[0]["end"] < fault < state["ready"] <= rows[-1]["start"]
            or rows[-1]["end"] > state["restored"]["at"]):
        raise ValueError("incomplete zebra observation window")
    old, new = connected_indices(rows[0]), connected_indices(rows[-1])
    if not old or not new or set(old) & set(new):
        raise ValueError("missing or inconsistent dual-stack connected routes")
    result = {"old_indices": old, "new_indices": new, "samples": len(rows)}
    if wait_links:
        gate = state["removed"]
        if not (fault < gate["at"] < state["ready"] and removed(gate["interfaces"])):
            raise ValueError("old LCP indices still present")
        result["removal_ms"] = round((gate["at"] - fault) * 1000, 3)
        if not any(a["start"] >= state["ready"] and b["end"] == state["links_ready"] < state["opens"][0]
                   and connected_indices(a) == connected_indices(b) == new for a, b in zip(rows, rows[1:])):
            raise ValueError("missing consecutive connected route checks")
        result["links_ready_ms"] = round((state["links_ready"] - fault) * 1000, 3)
    previous = rows[0]["start"]
    for row in rows:
        if row["exit"] is not None or not previous <= row["start"] <= row["end"]:
            raise ValueError("zebra exit or invalid observation timing")
        previous = row["end"]
        for channel in ("links", "routes"):
            if row["sockets"].get(channel, {}).get("drops") != state["zebra_before"][channel]["drops"]:
                raise ValueError("zebra lost notifications")
    capacity = state["zebra_before"]["routes"]["effective_bytes"]
    sizes = [r["sockets"]["routes"]["bytes"] for r in rows]
    if type(capacity) is not int or capacity <= 0 or any(type(s) is not int or s < 0 for s in sizes):
        raise ValueError("invalid zebra route socket measurement")
    result["peak_sampled_route_bytes"] = max(sizes)
    # Receive accounting can overshoot the limit by a datagram. A sampled
    # maximum below the limit is not proof of sufficient headroom.
    result["peak_sampled_route_pct"] = round(100 * max(sizes) / capacity, 2)
    result["max_sample_gap_ms"] = round(1000 * max(
        b["start"] - a["start"] for a, b in zip(rows, rows[1:])), 3)
    return result


@contextmanager
def observe(directory, proc, sockets):
    stop = threading.Event()
    condition = threading.Condition()
    rows = []
    inodes = {name: entry["inode"] for name, entry in sockets.items()}
    with (directory / "links.jsonl").open("x") as log:
        def record():
            row = snapshot(proc, inodes)
            print(json.dumps(row), file=log, flush=True)
            with condition:
                rows.append(row)
                condition.notify_all()
            return row["exit"]

        def watch():
            while not stop.wait(0.1):
                if record() is not None:
                    return
            record()

        def wait_ready(ready):
            deadline = time.monotonic() + 20
            with condition:
                while True:
                    if rows[-1]["exit"] is not None:
                        raise RuntimeError(f'zebra exited: {rows[-1]["exit"]}')
                    if len(rows) >= 2 and rows[-2]["start"] >= ready:
                        current = connected_indices(rows[-1])
                        if current and current == connected_indices(rows[-2]) and not set(current) & set(old):
                            return rows[-1]["end"]
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise TimeoutError("Linux and zebra connected routes")
                    condition.wait(remaining)

        record()
        old = connected_indices(rows[0])
        if not old:
            raise ValueError("inconsistent routes before restart")
        with ThreadPoolExecutor(max_workers=1) as pool:
            task = pool.submit(watch)
            try:
                yield wait_ready
            finally:
                stop.set()
                task.result()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Summarize a complete or failed zebra trace; does not verify routes.")
    parser.add_argument("directory", type=Path)
    print(json.dumps(diagnose(parser.parse_args().directory), indent=2))
