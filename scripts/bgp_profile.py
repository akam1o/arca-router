"""Optional per-thread perf and guest memory evidence for the initial route load."""

import gzip
import json
import math
import re
import signal
import subprocess as sp
import tempfile
from collections import Counter
from contextlib import contextmanager
from pathlib import Path


class MissingStack(ValueError):
    """A perf sample header had no following frames."""


def parse(text, pid, *, flat=None):
    samples = []
    current = None
    for line in text.splitlines():
        if not line.strip() or line.startswith("#"):
            continue
        header = re.match(r"\s*(\d+)\s+(\d+\.\d+):\s*", line)
        if header:
            if int(header[1]) != pid:
                raise ValueError("unexpected perf thread")
            current = [float(header[2]), []]
            samples.append(current)
            line = line[header.end():]
            if not line:
                continue
        frame = re.fullmatch(r"\s*[0-9a-f]+\s+(.+?)\s+\((.+)\)\s*", line)
        if current is None or not frame:
            raise ValueError("unexpected perf frame")
        current[1].append((Path(frame[2]).name, frame[1].strip()))
    if not samples:
        raise ValueError("empty perf sample")
    if flat is not None and [s[0] for s in flat] != [s[0] for s in samples]:
        raise ValueError("inconsistent perf sample timestamps")
    for i, sample in enumerate(samples):
        if not sample[1]:
            if flat is None:
                raise MissingStack("missing perf call chain")
            sample[1] = flat[i][1]
    return samples


@contextmanager
def record(path, pid):
    # Only persist resolved names and timestamps, not perf.data or mappings.
    with tempfile.TemporaryDirectory() as tmp, (path / "perf.log").open("x") as log:
        raw = Path(tmp) / "perf.data"
        with sp.Popen(["perf", "record", "-e", "cpu-clock", "-F", "99", "--clockid", "mono",
                       "--no-inherit", "--call-graph", "fp,24", "-t", str(pid), "-m", "256",
                       "-o", raw], stderr=log) as child:
            complete = False
            try:
                yield
                complete = True
            finally:
                child.send_signal(signal.SIGINT)
                try:
                    child.wait(timeout=20)
                except sp.TimeoutExpired:
                    child.kill()
                    raise
                try:
                    if child.returncode not in (0, -signal.SIGINT, 128 + signal.SIGINT):
                        raise ValueError("perf record failed; see perf.log")
                    command = ["perf", "script", "-i", raw, "-F", "tid,time,ip,sym,dso"]
                    text = sp.check_output(command, stderr=log, text=True)
                    try:
                        samples = parse(text, pid)
                    except MissingStack:
                        # Use the actual sampled instruction for empty stacks only.
                        # Both exports must agree on thread and every timestamp.
                        flat = sp.check_output([*command, "--no-call-graph"], stderr=log, text=True)
                        samples = parse(text, pid, flat=parse(flat, pid))
                        print("Recovered missing stacks as leaf-only samples", file=log)
                    with gzip.open(path / "cpu.json.gz", "xt") as stream:
                        json.dump({"pid": pid, "samples": samples}, stream)
                except (ValueError, OSError, sp.CalledProcessError):
                    if complete:
                        raise
                    print("perf export failed during incomplete audit", file=log)


def describe(samples, memory, times, start, end):
    stacks = [frames for t, frames in samples if start <= t < end]
    counts = Counter(tuple(frames[0]) for frames in stacks)
    inclusive = Counter()
    for frames in stacks:
        inclusive.update(sorted(set(map(tuple, frames))))
    left = max((i for i, t in enumerate(times) if t <= start), default=None)
    right = next((i for i, t in enumerate(times) if t >= end), None)
    result = {"count": len(stacks), "top": counts.most_common(8), "inclusive": inclusive.most_common(16)}
    if any(len(frames) > 1 for frames in stacks):
        names = [{sym for _, sym in frames} for frames in stacks]
        result["fault_paths"] = {name: sum(name in trace for trace in names)
                                 for name in ("clear_page_rep", "do_huge_pmd_anonymous_page",
                                              "shmem_fault", "handle_mm_fault", "clib_mem_heap_realloc_aligned",
                                              "do_anonymous_page")}
        result["clear_during_realloc"] = sum(
            {"clear_page_rep", "handle_mm_fault", "clib_mem_heap_realloc_aligned"} <= trace
            for trace in names)
    if left is not None and right is not None:
        result["vm"] = {key: memory[right][i] - memory[left][i] for i, key in enumerate(
            ("direct_scan", "kswapd_scan", "compaction_stalls", "major_faults"))}
        result["vm"]["min_free_pages"] = min(r[-1] for r in memory[left:right+1])
    return result


def report(path, row, scheduler):
    with gzip.open(path / "cpu.json.gz") as stream:
        cpu = json.load(stream)
    with gzip.open(path / "sched.json.gz") as stream:
        data = json.load(stream)
    samples, memory = cpu["samples"], data["memory"]
    # Early flat captures have only the sampled function.
    if samples and len(samples[0]) == 3:
        samples = [(t, [(dso, sym)]) for t, dso, sym in samples]
    times = [r[0]-row["clock_offset"] for r in data["samples"]]
    start = row["batches"][0][1]-row["clock_offset"]
    end = row["trace_end"]-row["clock_offset"]
    if (not cpu["pid"] == data["pid"] == row["pids"]["vpp"] or not samples
            or not row["started"]-row["clock_offset"] <= samples[0][0] <= start
            or not end-1 <= samples[-1][0] <= row["end"]-row["clock_offset"]
            or any(not math.isfinite(t) or not frames or any(
                len(f) != 2 or not all(isinstance(s, str) and s for s in f) for f in frames)
                   for t, frames in samples)
            or any(b[0] < a[0] for a, b in zip(samples, samples[1:]))
            or len(memory) != len(times)
            or any(len(r) != 5 or any(type(x) is not int or x < 0 for x in r) for r in memory)):
        raise ValueError("invalid CPU or memory profile")
    output = {"total": len(samples),
              "max_gap_ms": round(max(b[0]-a[0] for a, b in zip(samples, samples[1:]))*1000, 3),
              "pre_audit": describe(samples, memory, times, start, row["dump_start"]-row["clock_offset"])}
    for name in ("load", "hold", "audit", "boundary"):
        if name in scheduler:
            gap = scheduler[name]
            t = start + gap["start_ms"]/1000
            output[name] = describe(samples, memory, times, t, t + gap["gap_ms"]/1000)
    return output
