"""Audit installed services in the offline, disposable package upgrade guest."""

import argparse
import json
import os
import re
import runpy
import subprocess as sp
import sys
import time
from pathlib import Path

speaker = Path(__file__).with_name("bgp-scale-lab.py").resolve()
bgp = runpy.run_path(str(speaker))
links = runpy.run_path(str(speaker.with_name("bgp_zebra.py")))
burst = runpy.run_path(str(speaker.with_name("bgp_burst.py")))
heap = runpy.run_path(str(speaker.with_name("bgp_heap.py")))
live = runpy.run_path(str(speaker.with_name("bgp_liveness.py")))
run = bgp["run"]
COUNT = 250_000
FAMILIES = (4, 6)
# CE2's fixed address followed by the installed AF_PACKET gateway address.
MAC_PAIR = "02000000000202fe00000102"


def wait(label, check, seconds=60):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        try:
            if check():
                return
        except (sp.CalledProcessError, KeyError, json.JSONDecodeError):
            pass
        time.sleep(0.5)
    raise TimeoutError(label)


def pid(unit):
    return int(run("systemctl", "show", unit, "-p", "MainPID", "--value"))


def processes():
    return {"vpp": pid("vpp"), "routerd": pid("arca-routerd"),
            **{name: int(run("pidof", name)) for name in ("zebra", "bgpd")}}


class Service:
    """Process handle for the lab's read-only Netlink queries."""

    def __init__(self, name, pid):
        self.args, self.pid = [name], pid

    def poll(self):
        os.kill(self.pid, 0)
        return None


def sockets(pids):
    sample = bgp["lab"]["netlink_sample"]
    return {"vpp": sample(Service("vpp", pids["vpp"])),
            "zebra": sample(Service("zebra", pids["zebra"]), zebra_channel="routes")}


def probe_rules():
    # Block only the CE probes, in both directions. An LCP interface
    # index can change during recovery, so match the endpoint addresses.
    traced = Path("/mnt/packages/pace-ms").exists()
    for af in FAMILIES:
        for pref, src, dst in heap["rules"](af, bgp["destination"](af, 0), bgp["destination"](af, COUNT-1)):
            if pref < 102 and af == 4:  # Already installed by the package fixture.
                continue
            if traced or pref in (102, 103):
                run("ip", f"-{af}", "rule", "add", "pref", str(pref),
                    "from", src, "to", dst, "blackhole")


def configure():
    for i in (1, 2):
        ns = ["ip", "-n", f"ce{i}"]
        run(*ns, "link", "set", "lo", "up")
        run(*ns, "addr", "add", f"2001:db8:{i}::2/64", "dev", "edge", "nodad")
        run(*ns, "-6", "route", "add", "default", "via", f"2001:db8:{i}::1")
        for gateway in (f"10.42.{i}.1", f"2001:db8:{i}::1"):
            run(*ns, "neigh", "replace", gateway, "lladdr", f"02:fe:00:00:01:0{i}",
                "nud", "permanent", "dev", "edge")
    run("ip", "-n", "ce2", "addr", "add", "10.42.2.3/24", "dev", "edge")
    run("ip", "-n", "ce2", "addr", "add", "2001:db8:2::3/64", "dev", "edge", "nodad")
    for af in FAMILIES:
        addr = bgp["destination"](af, COUNT - 1)
        run("ip", "-n", "ce2", "addr", "add", f"{addr}/{addr.max_prefixlen}", "dev", "lo")
        if Path("/mnt/packages/pace-ms").exists():
            first = bgp["destination"](af, 0)
            run("ip", "-n", "ce2", "addr", "add", f"{first}/{first.max_prefixlen}", "dev", "lo")
    probe_rules()
    result = run("arca", input="""configure
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set routing-options router-id 10.42.1.1
set routing-options autonomous-system 65001
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 10.42.2.2 peer-as 65002
set protocols bgp group FEED neighbor 2001:db8:2::2 peer-as 65002
commit and-quit
exit
""")
    if "commit complete" not in result:
        raise RuntimeError(result)


def neighbors():
    # Match the scale lab's CLI path and static next hops in this guest only.
    path = Path("/run/vpp/cli")
    if not path.exists() and not path.is_symlink():
        path.symlink_to("cli.sock")
    for i in (1, 2):
        for n in (2,) if i == 1 else (2, 3):
            for addr in (f"10.42.{i}.{n}", f"2001:db8:{i}::{n}"):
                mac = f"02:00:00:00:00:0{i}"
                run("vppctl", f"set ip neighbor host-link{i} {addr} {mac} static")
                run("ip", "neigh", "replace", addr, "lladdr", mac, "nud", "permanent", "dev", f"ge0-0-{i-1}")


def connect(af, mode=None):
    for attempt in range(10):
        proc = sp.Popen(["ip", "netns", "exec", "ce2", sys.executable, "-u", speaker, "--speaker", str(af),
                         *([mode] if mode else [])],
                        stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        if proc.stdout.readline().strip() == "ready":
            return proc
        proc.wait(timeout=5)
        if attempt in (0, 9):
            for daemon, query in (("bgpd", f"show bgp neighbors {bgp['edge'](af, 2)} json"),
                                  ("zebra", "show ip route connected json"),
                                  ("zebra", "show ipv6 route connected json")):
                output = sp.run(["vtysh", "-d", daemon, "-c", query], capture_output=True, timeout=10)
                Path(f"reject-{af}-{attempt}-{query.split()[1]}.json").write_bytes(output.stdout)
        time.sleep(1)
    raise RuntimeError(f"BGP OPEN failed for IPv{af}")


def ping(af):
    return run("ip", "netns", "exec", "ce1", "ping", "-n", "-c3", "-i0.2", "-W1",
               str(bgp["destination"](af, COUNT - 1)))


def capture_timeout(path):
    # Preserve the failed forwarding state before the guest is torn down.
    queries = {"interfaces": ["vppctl", "show interface address"],
               "neighbors": ["vppctl", "show ip neighbors"],
               "errors": ["vppctl", "show errors"],
               "ce1": ["ip", "-n", "ce1", "neigh", "show"],
               "ce2": ["ip", "-n", "ce2", "neigh", "show"]}
    for af, prefix in ((4, "ip"), (6, "ip6")):
        target = str(bgp["destination"](af, COUNT - 1))
        queries[f"fib{af}"] = ["vppctl", f"show {prefix} fib {target}"]
        queries[f"route{af}"] = ["ip", f"-{af}", "route", "get", target]
    for name, command in queries.items():
        try:
            result = sp.run(command, stdout=sp.PIPE, stderr=sp.STDOUT, timeout=3)
            (path / f"timeout-{name}.log").write_bytes(result.stdout)
        except (OSError, sp.TimeoutExpired) as exc:
            print("timeout diagnostic", name, exc)


def audit(name, peers, count, baseline, reconnected):
    path = Path(name)
    path.mkdir()
    state = {"started": time.time(), "per_family": count, "pids": processes()}
    state["before"] = sockets(state["pids"])
    print(name, state)
    pace = Path("/mnt/packages/pace-ms")
    if pace.exists():
        state["pace_ms"] = int(pace.read_text())
    delay = Path("/mnt/packages/dump-delay")
    if delay.exists():
        state["dump_delay"] = int(delay.read_text())
        thp = Path("/sys/kernel/mm/transparent_hugepage/enabled")
        state["thp"] = re.search(r"\[(\w+)\]", thp.read_text())[1] if thp.exists() else "unsupported"
        if Path("/mnt/packages/thp-mode").exists() and state["thp"] != "never":
            raise RuntimeError("guest THP override not applied")
    if name == "before" and Path("/mnt/packages/profile-vpp").exists():
        state["profile_vpp"] = True
    with heap["observe"](path, state, run), burst["observe"](path, state, bgp, Service("vpp", state["pids"]["vpp"])):
        try:
            transfer(path, state, peers, count)
        except TimeoutError:
            capture_timeout(path)
            raise
        if "dump_delay" in state:
            if state["dump_delay"]:
                time.sleep(state["dump_delay"])
            state["dump_start"] = time.time()
        verify_tables(path, count, baseline, reconnected)
    bgp["capture_bgp_metrics"](path, state)
    if state["pids"] != processes():
        raise RuntimeError("process changed during table audit")
    state["after"] = sockets(state["pids"])
    state["end"] = time.time()
    print(name, state)
    return state


def transfer(path, state, peers, count):
    burst["send"](state, peers, COUNT)
    wait("receipt", lambda: bgp["received_both"](run("vtysh", "-d", "bgpd", "-c", "show bgp summary json"), count))
    state["received"] = time.time()
    if count:
        for af in FAMILIES:
            def replies(af=af):
                text = ping(af)
                (path / f"v{af}.ping").write_text(text)
                return "3 received, 0% packet loss" in text
            wait(f"IPv{af} learned traffic", replies)
        state["replies"] = time.time()


def verify_tables(path, count, baseline, reconnected):
    for af in FAMILIES:
        deadline = time.monotonic() + 90
        while True:
            data = bgp["tables"](af, count, paged=True, baseline=baseline)
            try:
                bgp["verify"](data, af, count, mac_pair=MAC_PAIR, reconnected=reconnected,
                              uninterrupted=not reconnected)
                break
            except (KeyError, ValueError) as exc:
                print(str(exc)[:200])
                if time.monotonic() >= deadline:
                    raise
                del data
                time.sleep(1)
        bgp["save_tables"](path / f"v{af}.json.gz", data, multiline=True)
        del data


def require_guest():
    if (Path("/sys/class/dmi/id/product_serial").read_text().strip() != "arca-disposable-upgrade"
            or Path.cwd() != Path("/root/bgp") or not __debug__):
        raise RuntimeError("requires the disposable package guest")


def wait_removed():
    require_guest()
    proc = Service("zebra", int(run("pidof", "zebra")))
    result = links["wait_removed"](proc)
    Path("removed.json").write_text(json.dumps(result))


def capture():
    require_guest()
    configure()
    original = run("arca", "show", "configuration")
    fixture = Path("/run/systemd/system/vpp.service.d/lab-links.conf")
    gated = Path("/mnt/packages/wait-links").exists()
    pre = ("ExecStartPre=/bin/sh -ec 'cd /root/bgp && /usr/bin/python3 "
           "/mnt/packages/recovery/package-bgp-recovery.py --wait-removed'\n") if gated else ""
    fixture.write_text("[Service]\n" + pre + "ExecStartPost=/bin/bash /run/lab-links.sh\n")
    run("systemctl", "daemon-reload")
    neighbors()
    option = Path("/mnt/packages/liveness")
    mode = option.read_text().strip() if option.exists() else None
    live["link_snapshot"]("initial")
    peers = [connect(af, mode) for af in FAMILIES]
    if mode:
        live["preflight"]("initial", peers, mode, capture_timeout)
    baseline = {af: run("vppctl", f"show {ip} fib summary") for af, ip in ((4, "ip"), (6, "ip6"))}
    before = audit("before", peers, COUNT, baseline, False)
    requested = 167772160 if Path("/mnt/packages/zebra-request").exists() else 90000000
    state = {"before": before, "zebra_request": requested, "wait_links": gated, "cpus": os.cpu_count(),
             "rmem_max": int(Path("/proc/sys/net/core/rmem_max").read_text())}
    if mode:
        state["liveness"] = mode
    if Path("/mnt/packages/rmem-max").exists() and state["rmem_max"] != 16777216:
        raise RuntimeError("unexpected guest receive ceiling")
    if gated:
        state["original_links"] = links["snapshot"](Service("zebra", before["pids"]["zebra"]), {})
        if not links["connected_indices"](state["original_links"]):
            raise RuntimeError("missing original connected routes")
    if before["after"]["zebra"]["effective_bytes"] != 2 * requested:
        raise RuntimeError("unexpected guest zebra capacity")
    state["fault"] = time.time()
    Path("result.json").write_text(json.dumps(state))
    run("systemctl", "kill", "--kill-who=main", "--signal=SIGKILL", "vpp")
    wait("VPP replacement", lambda: pid("vpp") not in (0, before["pids"]["vpp"]))
    state["replacement"] = time.time()
    wait("configuration replay", lambda: run("arca", "show", "configuration") == original
         and "10.42.2.1/24" in run("vppctl", "show", "interface", "address"))
    try:
        if mode:
            live["disconnect"](peers, state["fault"])
        else:
            wait("peer disconnect", lambda: all(p.poll() is not None for p in peers))
    except TimeoutError:
        print("peer exit codes", {af: p.poll() for af, p in zip(FAMILIES, peers)})
        for af in FAMILIES:
            target = bgp["edge"](af, 2)
            Path(f"disconnect-{af}.json").write_text(
                run("vtysh", "-d", "bgpd", "-c", f"show bgp neighbors {target} json"))
        raise
    print("after VPP loss", processes(), sockets(processes()))
    if gated:
        state["removed"] = json.loads(Path("removed.json").read_text())
        proc = Service("zebra", int(run("pidof", "zebra")))
        rows = []
        def ready():
            rows.append(links["snapshot"](proc, {}))
            return len(rows) >= 2 and links["connected_indices"](rows[-1]) and (
                links["connected_indices"](rows[-1]) == links["connected_indices"](rows[-2]))
        try:
            wait("dual-stack connected routes", ready, 20)
        finally:
            Path("links.json").write_text(json.dumps(rows))
        state["connected"] = rows[-2:]
    neighbors()
    live["link_snapshot"]("replacement")
    peers = [connect(af, mode) for af in FAMILIES]
    if mode:
        live["preflight"]("replacement", peers, mode, capture_timeout)
    reconnected = processes()["bgpd"] == before["pids"]["bgpd"]
    state["after"] = audit("after", peers, COUNT, baseline, reconnected)
    Path("result.json").write_text(json.dumps(state))
    state["withdraw"] = audit("withdraw", peers, 0, baseline, reconnected)
    if original != run("arca", "show", "configuration"):
        raise RuntimeError("configuration changed")
    Path("result.json").write_text(json.dumps(state))
    fixture.unlink()
    run("systemctl", "daemon-reload")
    for p in peers:
        p.terminate()
        p.wait(timeout=5)


def validate_sequence(state):
    before, after = state["before"], state["after"]
    if (before["pids"]["vpp"] == after["pids"]["vpp"] or after["pids"] != state["withdraw"]["pids"]
            or not before["end"] < state["fault"] < state["replacement"] < after["started"]
            < after["end"] < state["withdraw"]["started"]):
        raise ValueError("invalid systemd recovery sequence")
    issues = []
    if state["cpus"] not in (2, 4) or state["rmem_max"] not in (8388608, 16777216):
        raise ValueError("unexpected guest profile")
    if state["wait_links"] != ("removed" in state) or state["wait_links"] != ("connected" in state):
        raise ValueError("inconsistent systemd link wait evidence")
    if state["wait_links"]:
        old = links["connected_indices"](state["original_links"])
        removed = state["removed"]
        a, b = state["connected"]
        indices = links["connected_indices"](a)
        if (not state["fault"] < removed["at"] < state["replacement"] <= a["start"]
                <= a["end"] <= b["start"] <= b["end"] < after["started"]
                or not links["removed"](removed["interfaces"]) or not indices
                or indices != links["connected_indices"](b) or not old or set(indices) & set(old)):
            raise ValueError("invalid systemd link wait")
    requested = state["zebra_request"]
    if requested not in (90000000, 167772160):
        raise ValueError("unexpected guest zebra request")
    if before["pids"]["zebra"] != after["pids"]["zebra"]:
        issues.append("zebra replaced")
    if before["pids"]["bgpd"] != after["pids"]["bgpd"]:
        issues.append("bgpd replaced")
    for name, count in (("before", COUNT), ("after", COUNT), ("withdraw", 0)):
        row = state[name]
        if (row["per_family"] != count or not row["started"] < row["metrics_observed"] <= row["end"]
                or (count and not row["started"] < row["replies"] < row["metrics_observed"])
                or set(row["pids"]) != {"vpp", "routerd", "zebra", "bgpd"} or min(row["pids"].values()) <= 1):
            raise ValueError("invalid service audit")
        for key in ("vpp", "zebra"):
            a, b = row["before"][key], row["after"][key]
            if a["drops"] or b["drops"] or a["inode"] != b["inode"]:
                issues.append(f"{name}: {key} socket loss or replacement")
            if key == "vpp" and min(a["effective_bytes"], b["effective_bytes"]) < 2 * state["rmem_max"]:
                issues.append(f"{name}: low VPP capacity")
            if key == "zebra" and not a["effective_bytes"] == b["effective_bytes"] == 2 * requested:
                raise ValueError("unexpected guest zebra capacity")
    if before["after"]["zebra"]["inode"] != after["before"]["zebra"]["inode"]:
        issues.append("zebra socket changed across fault")
    if after["after"] != state["withdraw"]["before"]:
        issues.append("socket changed before withdrawal")
    return {"changed": [k for k, v in before["pids"].items() if v != after["pids"][k]],
            "both_replies_s": round(after["replies"] - state["fault"], 3), "issues": issues}


def check_replies(text, af):
    address = re.escape(str(bgp["destination"](af, COUNT - 1)))
    replies = re.findall(rf"^64 bytes from {address}: icmp_seq=(\d+) ttl=63 ", text, re.M)
    if replies != ["1", "2", "3"] or "3 packets transmitted, 3 received, 0% packet loss" not in text:
        raise ValueError("missing learned traffic")


def replay(directory):
    state = json.loads((directory / "result.json").read_text())
    report = validate_sequence(state)
    if "liveness" in state:
        report["liveness"] = live["report"](directory, state)
    if "pace_ms" in state["before"]:
        report["bursts"] = {}
    if "heap_mode" in state["before"]:
        report["heap"] = {}
    if "thp" in state["before"]:
        report["thp"] = state["before"]["thp"]
        if report["thp"] not in ("always", "madvise", "never", "unsupported"):
            raise ValueError("invalid THP mode")
    for name in ("before", "after", "withdraw"):
        path, row = directory / name, state[name]
        count = row["per_family"]
        if row.get("heap_mode") != state["before"].get("heap_mode"):
            raise ValueError("mixed VPP heap modes")
        if "heap_mode" in row:
            evidence = heap["report"](path, row, bgp["destination"], COUNT)
            report["heap"][name] = evidence
            if evidence["duplicates"] or evidence["forwarded"]:
                report["issues"].append(f"{name}: excess echoes or kernel forwarding")
        if "profile_vpp" in row and (row["profile_vpp"] is not True or name != "before"
                                    or "dump_delay" not in row):
            raise ValueError("invalid VPP profiling stage")
        if ("dump_delay" in row and "pace_ms" not in row) or any(
                row.get(k) != state["before"].get(k) for k in ("pace_ms", "dual_connected", "dump_delay", "thp")):
            raise ValueError("mixed pacing modes")
        if "pace_ms" in row:
            profile = burst["report"](path, row, bgp, COUNT)
            report["bursts"][name] = profile
            if count:
                tail = [profile[f"last{af}"]["stable_third_ms"] for af in FAMILIES]
                if None in tail:
                    report["issues"].append(f"{name}: incomplete final tail replies")
                else:
                    profile["stable_tail_ms"] = max(tail)
                    if name == "after":
                        delay = (row["batches"][0][1] - state["fault"]) * 1000
                        report["fault_to_readvertise_ms"] = round(delay, 3)
                        report["fault_to_stable_tail_ms"] = round(delay + max(tail), 3)
            if (profile["minimum_drops"] or profile["changes"]) and (
                    f"{name}: vpp socket loss or replacement" not in report["issues"]):
                report["issues"].append(f"{name}: VPP trace shows loss or replacement")
            for target, stats in profile.items():
                if isinstance(stats, dict) and stats.get("missing"):
                    report["issues"].append(f"{name}: missing replies on {target}")
        bgp["check_bgp_metrics"]((path / f"{count}.metrics").read_text(), count, row["started"], row["metrics_observed"])
        reconnected = name != "before" and "bgpd" not in report["changed"]
        for af in FAMILIES:
            if count:
                check_replies((path / f"v{af}.ping").read_text(), af)
            bgp["verify"](bgp["load_tables"](path / f"v{af}.json.gz"), af, count, mac_pair=MAC_PAIR,
                          reconnected=reconnected, uninterrupted=not reconnected)
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--replay", type=Path)
    parser.add_argument("--wait-removed", action="store_true")
    args = parser.parse_args()
    if args.wait_removed:
        wait_removed()
        sys.exit()
    if not args.replay:
        capture()
    result = replay(args.replay or Path.cwd())
    if result["issues"]:
        raise SystemExit("systemd BGP audit complete; strict recovery failed: " + json.dumps(result))
    print("PASS systemd BGP recovery 250000 per family", json.dumps(result))
