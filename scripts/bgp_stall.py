"""Correlate guest forwarding gaps with VPP main-thread scheduler counters."""

import gzip
import json
import os
import select
import subprocess
import sys
import time
from contextlib import contextmanager
from pathlib import Path


def collect(pid, output, profile):
    # Independent process: Python table parsing in the auditor can hold its GIL.
    sched = Path(f"/proc/{pid}/task/{pid}/schedstat")
    stat = sched.with_name("stat")
    rows = []
    memory = []
    while True:
        if profile:
            counters = dict(line.split() for line in Path("/proc/vmstat").read_text().splitlines())
            memory.append([int(counters[k]) for k in ("pgscan_direct", "pgscan_kswapd",
                                                      "compact_stall", "pgmajfault", "nr_free_pages")])
        fields = stat.read_text().rsplit(")", 1)[1].split()
        runtime, waiting, slices = map(int, sched.read_text().split())
        # stat fields 14/15 (user/system ticks), 10/12 (minor/major faults).
        rows.append((time.time(), runtime, waiting, slices,
                     *(int(fields[n-3]) for n in (14, 15, 10, 12))))
        if select.select([sys.stdin], [], [], 0.02)[0]:
            break
    with gzip.open(output, "xt", compresslevel=1) as stream:
        data = {"pid": pid, "samples": rows, "hz": os.sysconf("SC_CLK_TCK")}
        if profile:
            data["memory"] = memory
        json.dump(data, stream)


@contextmanager
def sample(path, pid, profile=False):
    with subprocess.Popen([sys.executable, __file__, str(pid), path / "sched.json.gz", str(int(profile))],
                          stdin=subprocess.PIPE) as child:
        try:
            yield
        finally:
            child.stdin.close()
            if child.wait(timeout=10):
                raise RuntimeError("VPP scheduler sampler failed")


def window(rows, start, end, hz):
    # Bracket the reply interval with the closest outside samples.
    left = max((i for i, r in enumerate(rows) if r[0] <= start), default=None)
    right = next((i for i, r in enumerate(rows) if r[0] >= end), None)
    if left is None or right is None:
        return None
    a, b = rows[left], rows[right]
    result = {"span_ms": round((b[0]-a[0])*1000, 3),
              "run_ms": round((b[1]-a[1])/1e6, 3), "wait_ms": round((b[2]-a[2])/1e6, 3),
              "slices": b[3]-a[3],
              "sample_gap_ms": round(max(rows[i+1][0]-rows[i][0] for i in range(left, right))*1000, 3)}
    if hz:
        result.update(user_ms=(b[4]-a[4])*1000/hz, system_ms=(b[5]-a[5])*1000/hz,
                      minor_faults=b[6]-a[6], major_faults=b[7]-a[7])
    return result


def summarize(data, row, timelines):
    start = row["batches"][0][1]
    ready = row.get("replies", row["received"])
    dump = row["dump_start"]
    if (row["pace_ms"] != 0 or row["dump_delay"] not in (0, 15) or not row["dual_connected"]
            or bool(row["per_family"]) != ("replies" in row)
            or not row["received"] <= ready <= dump < row["trace_end"]
            or dump-ready < row["dump_delay"] - 0.001):
        raise ValueError("invalid dump timing")
    rows = data["samples"]
    hz = data.get("hz")
    if (data["pid"] != row["pids"]["vpp"] or len(rows) < 2
            or (hz is not None and (not isinstance(hz, int) or hz <= 0))
            or not row["started"] <= rows[0][0] <= start
            or not row["trace_end"]-1 <= rows[-1][0] <= row["end"]
            or any(len(r) != (8 if hz else 4) or any(type(x) is not int or x < 0 for x in r[1:])
                   for r in rows)
            or any(b[0] <= a[0] or any(y < x for x, y in zip(a[1:], b[1:]))
                   for a, b in zip(rows, rows[1:]))):
        raise ValueError("invalid scheduler trace")
    output = {"dump_ms": round((dump-start)*1000, 3), "wait_accounted": rows[-1][2] > rows[0][2]}
    for name, check in (("load", lambda t, u: u <= ready),
                        ("hold", lambda t, u: ready <= t and u <= dump),
                        ("audit", lambda t, u: t >= dump),
                        ("boundary", lambda t, u: t < ready < u or t < dump < u)):
        gaps = [(u-t, t, u, key) for key in ("connected", "connected6")
                for t, u in timelines[key] if check(t, u)]
        if not gaps:
            continue
        duration, t, u, key = max(gaps)
        control = [b-a for a, b in timelines["control"] if a < u and b > t]
        output[name] = {"target": key, "start_ms": round((t-start)*1000, 3),
                        "gap_ms": round(duration*1000, 3),
                        "control_ms": round(max(control)*1000, 3) if control else None,
                        "main": window(rows, t, u, hz)}
    return output


def report(path, row, timelines):
    with gzip.open(path / "sched.json.gz") as stream:
        return summarize(json.load(stream), row, timelines)


if __name__ == "__main__":
    collect(int(sys.argv[1]), sys.argv[2], bool(int(sys.argv[3])))
