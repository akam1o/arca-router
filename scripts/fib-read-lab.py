"""Compare VPP FIB read strategies on an unchanged dual-stack BGP table."""

import argparse
import json
import os
import runpy
import signal
import subprocess as sp
import tempfile
import time
from contextlib import ExitStack
from pathlib import Path

from ha_quorum import ping_trace

monitor = runpy.run_path(str(Path(__file__).with_name("monitoring-lab.py")))
bgp = monitor["bgp"]


def trial(node, directory, profile, count):
    directory.mkdir()
    ns = ["nsenter", "-t", str(node.pid), "-n"]
    with ExitStack() as stack:
        def temporary():
            return stack.enter_context(tempfile.TemporaryFile(mode="w+t", dir=directory))

        raw = temporary()
        pings = []
        for family in (4, 6):
            log = stack.enter_context((directory / f"v{family}.ping").open("w"))
            pings.append(sp.Popen([*ns, "ping", "-D", "-n", "-i", "0.05", str(bgp["destination"](family, 0))],
                                  stdout=log, env={**os.environ, "LC_ALL": "C"}))
        try:
            time.sleep(1)
            start = time.time()
            if profile == "control":
                time.sleep(5)
            elif profile == "bounded":
                fib = bgp["bounded_fib"](6, count)
            else:
                cmd = "show ip6 fib" if profile == "sorted" else "show fib entry"
                sp.run(["vppctl", "-s", "/run/vpp/cli", cmd], stdout=raw, timeout=60, check=True)
            end = time.time()
            time.sleep(1)
        finally:
            for ping in pings:
                ping.send_signal(signal.SIGINT)
                ping.wait(timeout=5)
        result = {"profile": profile, "start": start, "end": end}
        for family in (4, 6):
            try:
                row = ping_trace(directory / f"v{family}.ping", str(bgp["destination"](family, 0)))
                if not row["first"] < start < end < row["last"]:
                    raise ValueError("traffic does not cover read")
                result[f"v{family}"] = row
            except ValueError as exc:
                result[f"v{family}"] = {"error": str(exc)}
        raw.seek(0)
        if profile == "bounded":
            bgp["verify_fib"](fib, 6, bgp["expected_paths"](6, count))
        elif profile == "sorted":
            bgp["verify_fib"](raw.read(), 6, bgp["expected_paths"](6, count))
        elif profile == "pool":
            outputs = {4: temporary(), 6: temporary()}
            bgp["split_fib"](raw, outputs)
            for family, stream in outputs.items():
                stream.seek(0)
                bgp["verify_fib"](stream.read(), family, bgp["expected_paths"](family, count))
        print(json.dumps(result), flush=True)
        (directory / "result.json").write_text(json.dumps(result))
        return all("error" not in result[k] for k in ("v4", "v6"))


def main(root, evidence, count, profile):
    lock, nodes, procs, peers = monitor["prepare"](root, evidence, True, count, buffer_mode="16m")
    passed = True
    before = json.loads((evidence / "route-socket.json").read_text())["before"]
    for i, mode in enumerate(("control", "sorted", profile, profile, "sorted", "control")):
        passed &= trial(nodes[0], evidence / f"{i}-{mode}", mode, count)
        assert all(p.poll() is None for p in [*procs.values(), *peers])
        after = monitor["lab"]["netlink_sample"](procs["vpp"])
        if after["inode"] != before["inode"] or after["drops"]:
            raise RuntimeError("Netlink loss or socket replacement")
    for family in (4, 6):
        bgp["verify"](bgp["tables"](family, count, paged=True, complete=True), family, count,
                      uninterrupted=True)
    os.close(lock)
    if not passed:
        raise RuntimeError("traffic checks failed; see profile results")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--count", type=int, default=250000)
    parser.add_argument("--profile", choices=("bounded", "pool"), default="bounded")
    args = parser.parse_args()
    bgp["stage_plan"]([args.count], 0)
    main(args.package.resolve(), args.evidence_dir.resolve(), args.count, args.profile)
