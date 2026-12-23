"""Optional input pacing and VPP queue/traffic evidence for the installed guest."""

import gzip
import json
import re
import runpy
import signal
import subprocess as sp
import time
from contextlib import ExitStack, contextmanager
from pathlib import Path

stall = runpy.run_path(str(Path(__file__).with_name("bgp_stall.py")))
profile_lab = runpy.run_path(str(Path(__file__).with_name("bgp_profile.py")))


def levels(count, maximum, pause):
    if pause not in (0, 500, 1000) or count not in (0, maximum) or (pause and maximum % 10000):
        raise ValueError("invalid burst profile")
    if not pause:
        return [count]
    return list(range(10000, maximum + 1, 10000) if count else range(maximum - 10000, -1, -10000))


def send(row, peers, maximum):
    pause = row.get("pace_ms", 0)
    batches = []
    for target in levels(row["per_family"], maximum, pause):
        if batches:
            time.sleep(pause / 1000)
        start = time.time()
        for peer in peers:
            print(target, file=peer.stdin, flush=True)
        for peer in peers:
            if peer.stdout.readline().strip() != str(target):
                raise RuntimeError("speaker failed")
        batches.append([target, start, time.time()])
    if "pace_ms" in row:
        row["batches"] = batches


def targets(bgp, count, dual):
    yield "connected", "10.42.2.2"
    if dual:
        yield "connected6", "2001:db8:2::2"
    if count:
        for af in (4, 6):
            yield f"first{af}", str(bgp["destination"](af, 0))
            yield f"last{af}", str(bgp["destination"](af, count - 1))


@contextmanager
def observe(path, row, bgp, proc):
    if "pace_ms" not in row:
        yield
        return
    with ExitStack() as stack, ExitStack() as signals:
        row["dual_connected"] = True
        probes = list(targets(bgp, row["per_family"], True))
        if "dump_delay" in row:
            probes.append(("control", "127.0.0.1"))
            enabled = row.get("profile_vpp", False)
            if enabled:
                stack.enter_context(profile_lab["record"](path, proc.pid))
            stack.enter_context(stall["sample"](path, proc.pid, enabled))
        for key, addr in probes:
            output = stack.enter_context((path / f"{key}.trace").open("x"))
            # Keep the loopback control out of CE1's IPv4 echo counters.
            ns = [] if key == "control" and "heap_mode" in row else ["ip", "netns", "exec", "ce1"]
            ping = stack.enter_context(sp.Popen(
                [*ns, "ping", "-n", "-D", "-i", "0.1", addr], stdout=output))
            signals.callback(ping.send_signal, signal.SIGINT)
        time.sleep(1)
        row["clock_offset"] = time.time() - time.monotonic()
        samples = []
        try:
            with bgp["lab"]["watch_netlink"](proc, row["before"]["vpp"], True) as samples:
                time.sleep(0.1)
                yield
        finally:
            row["trace_end"] = time.time()
            row["clock_drift"] = time.time() - time.monotonic() - row["clock_offset"]
            signals.close()
            with gzip.open(path / "queue.json.gz", "wt", compresslevel=1) as stream:
                json.dump(samples, stream)


def traffic(text, addr, start, end, connected, timeline=None):
    ttl = 64 if addr == "127.0.0.1" else 63
    matches = re.findall(
        rf"^\[(\d+\.\d+)\] 64 bytes from {re.escape(addr)}: icmp_seq=(\d+) ttl={ttl} time[=<]([\d.]+) ms", text, re.M)
    replies = [(float(t), int(n)) for t, n, _ in matches]
    totals = re.findall(r"^(\d+) packets transmitted, (\d+) received,", text, re.M)
    if (len(totals) != 1 or len(replies) < 3 or len(replies) != int(totals[0][1])
            or not end - 2 < replies[-1][0] <= end + 2
            or not 0 <= int(totals[0][0]) - replies[-1][1] <= 1
            # ping -D rounds to microseconds; queued replies can share a timestamp.
            or any(u < t or m <= n for (t, n), (u, m) in zip(replies, replies[1:]))):
        raise ValueError(f"incomplete traffic trace for {addr}")
    first, seq = replies[0]
    if (connected and first >= start) or (not connected and first < start) or replies[-1][0] < start:
        raise ValueError(f"unexpected first response for {addr}")
    gaps = [(u-t, t) for (t, _), (u, _) in zip(replies, replies[1:]) if u >= start]
    if timeline is not None:
        timeline.extend((t, t+gap) for gap, t in gaps if t >= start and gap > 0)
    gap, at = max(gaps)
    third = next((c for (_, i), (_, j), (c, k) in zip(replies, replies[1:], replies[2:])
                  if i + 1 == j == k - 1), None)
    if third is None:
        raise ValueError(f"no consecutive responses for {addr}")
    # A transient reply train can precede a later sequence gap. Keep
    # incomplete final trains visible in failed captures.
    last_loss = max((i for i in range(1, len(replies))
                     if replies[i][1] != replies[i-1][1] + 1), default=0)
    stable = next((i for i in range(last_loss, len(replies)-2) if replies[i][0] >= start), None)
    return {"first_ms": round((first-start)*1000, 3), "max_gap_ms": round(gap*1000, 3),
            "stable_third_ms": None if stable is None else round((replies[stable+2][0]-start)*1000, 3),
            "third_ms": round((third-start)*1000, 3), "max_rtt_ms": max(float(r) for _, _, r in matches),
            "gap_start_ms": round((at-start)*1000, 3),
            "missing": replies[-1][1] - len(replies) - (0 if connected else seq-1)}


def profile(row, samples, bgp, maximum):
    batches = row["batches"]
    pause = row["pace_ms"]
    if [b[0] for b in batches] != levels(row["per_family"], maximum, pause):
        raise ValueError("invalid batch sequence")
    start = batches[0][1]
    finish = batches[-1][2]
    end = row["trace_end"]
    if (not row["started"] < start <= finish <= row["received"] <= end <= row["end"]
            or any(a > b for _, a, b in batches)
            or any(b[1] - a[2] < pause / 1000 - 0.001 for a, b in zip(batches, batches[1:]))):
        raise ValueError("invalid batch timing")
    offset = row["clock_offset"]
    if (len(samples) < 2 or abs(row["clock_drift"]) > 0.05
            or not row["started"] <= samples[0][0]+offset <= start
            or not end-1 <= samples[-1][0]+offset <= end+1
            or any(b[0] <= a[0] for a, b in zip(samples, samples[1:]))
            or any(size < 0 or drops < 0 or inode <= 0 for _, size, drops, inode in samples)):
        raise ValueError("invalid VPP queue trace")
    before = row["before"]["vpp"]
    _, changes, drops = bgp["netlink_loss_counts"](
        {"before": before, "samples": samples, "after": row["after"]["vpp"]})

    def ms(t):
        return round((t + offset - start)*1000, 3)

    # Only bracket exchanges for which both endpoints were sampled.
    exchanges = [{"old_inode": a[3], "last_seen_ms": ms(a[0]), "last_bytes": a[1],
                  "last_drops": a[2], "new_inode": b[3], "first_seen_ms": ms(b[0])}
                 for a, b in zip(samples, samples[1:]) if a[3] != b[3]]
    peak = max(samples, key=lambda s: s[1])
    # Never divide a replacement socket's queue by the original capacity.
    capacity = before["effective_bytes"]
    if capacity <= 0:
        raise ValueError("invalid VPP receive capacity")
    original = max((size for _, size, _, inode in samples if inode == before["inode"]), default=None)
    return {"sender_ms": round((finish-start)*1000, 3), "received_ms": round((row["received"]-start)*1000, 3),
            "original_capacity_bytes": capacity, "original_peak_bytes": original,
            "original_peak_pct": None if original is None else round(100 * original / capacity, 3),
            "exchanges": exchanges,
            "peak_bytes": peak[1], "peak_ms": ms(peak[0]), "changes": changes, "minimum_drops": drops,
            "max_sample_gap_ms": round(max(b[0]-a[0] for a, b in zip(samples, samples[1:]))*1000, 3),
            "first_change_ms": next((ms(t) for t, _, _, i in samples if i != before["inode"]), None),
            "first_drop_ms": next((ms(t) for t, _, d, i in samples
                                   if d > (before["drops"] if i == before["inode"] else 0)), None)}


def report(path, row, bgp, maximum):
    with gzip.open(path / "queue.json.gz") as stream:
        result = profile(row, json.load(stream), bgp, maximum)
    timelines = {}
    probes = list(targets(bgp, row["per_family"], row.get("dual_connected", False)))
    if "dump_delay" in row:
        probes.append(("control", "127.0.0.1"))
    for key, addr in probes:
        result[key] = traffic((path / f"{key}.trace").read_text(), addr, row["batches"][0][1],
                              row["trace_end"], key.startswith("connected") or key == "control",
                              timelines.setdefault(key, []) if "dump_delay" in row else None)
    if timelines:
        result["scheduler"] = stall["report"](path, row, timelines)
    if row.get("profile_vpp"):
        result["profile"] = profile_lab["report"](path, row, result["scheduler"])
    return result
