"""Compare zebra RSS with and without full JSON reads after BGP installation."""

import argparse
import json
import os
import runpy
import subprocess as sp
import sys
import time
from pathlib import Path

speaker = Path(__file__).resolve().with_name("bgp-scale-lab.py")
bgp = runpy.run_path(str(speaker))
lab = bgp["lab"]
run = lab["run"]


def memory(proc):
    if proc.poll() is not None:
        raise RuntimeError("zebra exited")
    lines = Path(f"/proc/{proc.pid}/status").read_text().splitlines()
    values = {k: int(v.split()[0]) for k, v in (line.split(":", 1) for line in lines)
              if k in ("VmRSS", "VmHWM")}
    return {"rss_kib": values["VmRSS"], "hwm_kib": values["VmHWM"]}


def session(count):
    text = run("vtysh", "-d", "bgpd", "-c", "show bgp summary json")
    if not bgp["received_both"](text, count):
        return False
    summary = json.loads(text)
    for family in (4, 6):
        peer = summary[f"ipv{family}Unicast"]["peers"][bgp["edge"](family, 2)]
        if peer["connectionsDropped"] != 0 or peer["connectionsEstablished"] != 1:
            raise ValueError("session reset")
    return True


def forwarding(family, count):
    expected = bgp["expected_paths"](family, count)
    deadline = time.monotonic() + 60
    while True:
        linux = run("ip", "-j", f"-{family}", "route", "show", "proto", "186")
        try:
            if len(json.loads(linux)) != count:
                raise ValueError("kernel paths pending")
            fib = lab["cli"]("show ip fib" if family == 4 else "show ip6 fib")
            data = {"linux": linux, "vpp": fib}
            bgp["verify_forwarding"](data, family, expected)
            return data
        except ValueError:
            if time.monotonic() >= deadline:
                raise
            time.sleep(0.5)


def observe(procs, count, read_json, *, paged=False):
    lab["wait"](lambda: session(count), "BGP counts", procs["bgpd"])
    paths = {family: forwarding(family, count) for family in (4, 6)}
    zebra = procs["zebra"]
    result = {"per_family": count, "installed": memory(zebra)}
    if count:
        start = time.monotonic()
        for family, af in ((4, "ip"), (6, "ipv6")):
            if paged:
                paths[family].update(bgp["zebra_pages"](family))
                result[f"after_v{family}"] = memory(zebra)
                bgp["verify"](paths[family], family, count)
            elif read_json:
                paths[family]["zebra"] = sp.check_output(
                    ["vtysh", "-d", "zebra", "-c", f"show {af} route bgp json"],
                    text=True, timeout=45)
                result[f"after_v{family}"] = memory(zebra)
                bgp["verify"](paths[family], family, count)
        # Give both profiles equal time with the routes present.
        remaining = 15 - (time.monotonic() - start)
        if remaining < 0:
            raise TimeoutError("JSON reads exceeded the comparison window")
        time.sleep(remaining)
    else:
        time.sleep(10)
    result["settled"] = memory(zebra)
    if not session(count):
        raise ValueError("BGP counts changed during observation")
    return result


def main(args):
    root, evidence = args.package.resolve(), args.evidence_dir.resolve()
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    procs = bgp["setup"](nodes, root, evidence)
    peers = []
    for family in (4, 6):
        peer = sp.Popen(["nsenter", "-t", str(nodes[1].pid), "-n", sys.executable,
                         "-u", speaker, "--speaker", str(family)],
                        stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        assert peer.stdout.readline().strip() == "ready"
        peers.append(peer)
    before = lab["netlink_sample"](procs["vpp"], "8m")
    with (evidence / "rss.jsonl").open("w") as out, lab["watch_netlink"](procs["vpp"], before, True) as samples:
        for count in bgp["full_plan"]([args.count], args.cycles):
            for peer in peers:
                print(count, file=peer.stdin, flush=True)
            for peer in peers:
                assert peer.stdout.readline().strip() == str(count)
            row = observe(procs, count, args.profile == "json", paged=args.profile == "paged")
            print(json.dumps(row), file=out, flush=True)
            print(json.dumps(row), flush=True)
    after = lab["netlink_sample"](procs["vpp"])
    if (not samples or before["drops"] or after["drops"] or before["inode"] != after["inode"]
            or any(s[2] or s[3] != before["inode"] for s in samples)):
        raise ValueError("Netlink loss or replacement")
    os.close(lock)
    print("PASS", args.profile)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("--evidence-dir", type=Path, required=True)
    parser.add_argument("--profile", choices=("control", "json", "paged"), required=True)
    parser.add_argument("--count", type=int, default=100000)
    parser.add_argument("--cycles", type=int, default=3)
    args = parser.parse_args()
    if args.count > 100000:
        parser.error("limit the memory comparison to 100000 routes per family")
    bgp["full_plan"]([args.count], args.cycles)
    main(args)
