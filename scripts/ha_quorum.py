"""Three etcd members on the isolated HA management bridge."""

import json
import os
import re
import signal
import subprocess as sp
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from itertools import pairwise


def run(*args):
    return sp.check_output(args, timeout=10, text=True).strip()


def members(etcd, urls, evidence):
    peers = [url.replace(":2379", ":2380") for url in urls]
    cluster = ",".join(f"m{i}={peer}" for i, peer in enumerate(peers))
    children = []
    for i, url in enumerate(urls):
        port = f"store{i}"
        proc = sp.Popen(["unshare", "-n", "cat"], stdin=sp.PIPE)
        children.append(proc)
        pid = str(proc.pid)
        deadline = time.monotonic() + 5
        while os.path.samefile(f"/proc/{pid}/ns/net", "/proc/self/ns/net"):
            if time.monotonic() >= deadline:
                raise TimeoutError("etcd network namespace")
            time.sleep(0.01)
        ns = ["nsenter", "-t", pid, "-n"]
        run(
            "ip",
            "link",
            "add",
            port,
            "type",
            "veth",
            "peer",
            "name",
            "eth0",
            "netns",
            pid,
        )
        run("ip", "link", "set", port, "master", "br0", "up")
        run(*ns, "ip", "link", "set", "lo", "up")
        run(*ns, "ip", "link", "set", "eth0", "up")
        run(*ns, "ip", "addr", "add", f"10.99.0.{11 + i}/24", "dev", "eth0")
        with (evidence / f"etcd-{i}.log").open("w") as log:
            children.append(
                sp.Popen(
                    [
                        *ns,
                        etcd,
                        "--name",
                        f"m{i}",
                        "--data-dir",
                        f"/run/lab/db{i}",
                        "--listen-client-urls",
                        url,
                        "--advertise-client-urls",
                        url,
                        "--listen-peer-urls",
                        peers[i],
                        "--initial-advertise-peer-urls",
                        peers[i],
                        "--initial-cluster",
                        cluster,
                    ],
                    stdout=log,
                    stderr=sp.STDOUT,
                )
            )
    return children


def health(url):
    try:
        with urllib.request.urlopen(url + "/health", timeout=2) as response:
            return str(json.load(response)["health"]).lower() == "true"
    except (urllib.error.HTTPError, TimeoutError):
        return False
    except urllib.error.URLError:
        # Connection refused during startup is not evidence of quorum loss.
        return None


def settle(urls, expected, children):
    end = time.monotonic() + 25
    since = None
    with ThreadPoolExecutor(max_workers=3) as pool:
        while True:
            assert all(proc.poll() is None for proc in children)
            observed = list(pool.map(health, urls))
            if observed == expected:
                # Exercise writes once the endpoint probe interval and its
                # deadline have elapsed, not during the election itself.
                since = since or time.monotonic()
                if all(expected) or time.monotonic() - since >= 3:
                    return observed
            else:
                since = None
            if time.monotonic() > end:
                raise RuntimeError(f"etcd health {observed}, expected {expected}")
            time.sleep(0.25)


def partition(port):
    # Keep client requests on 2379 reachable. Only peer replication is cut.
    run("tc", "qdisc", "add", "dev", port, "clsact")
    for field in ("src_port", "dst_port"):
        run(
            "tc",
            "filter",
            "add",
            "dev",
            port,
            "ingress",
            "protocol",
            "ip",
            "flower",
            "ip_proto",
            "tcp",
            field,
            "2380",
            "action",
            "drop",
        )


def ping_trace(path, target):
    text = path.read_text()
    replies = re.findall(
        rf"^\[(\d+\.\d+)\] \d+ bytes from {re.escape(target)}: icmp_seq=(\d+) ttl=63 ",
        text,
        re.MULTILINE,
    )
    summary = re.findall(
        r"^(\d+) packets transmitted, (\d+) received,", text, re.MULTILINE
    )
    if len(summary) != 1 or len(replies) < 10 or len(replies) != int(summary[0][1]):
        raise ValueError(f"incomplete traffic: {path.name}")
    seq = [int(n) for _, n in replies]
    stamps = [float(stamp) for stamp, _ in replies]
    if (
        seq != list(range(1, len(seq) + 1))
        or not 0 <= int(summary[0][0]) - len(seq) <= 1
    ):
        raise ValueError(f"missing or reordered traffic: {path.name}")
    gaps = [b - a for a, b in pairwise(stamps)]
    if min(gaps) <= 0 or max(gaps) > 1:
        raise ValueError(
            f"invalid reply timing: {path.name}, min={min(gaps)*1000:.3f} ms, "
            f"max={max(gaps)*1000:.3f} ms ending at seq={seq[gaps.index(max(gaps))+1]}"
        )
    return {
        "transmitted": int(summary[0][0]),
        "received": len(seq),
        "unanswered_at_stop": int(summary[0][0]) - len(seq),
        "max_gap_ms": round(max(gaps) * 1000, 3),
        "first": stamps[0],
        "last": stamps[-1],
    }


def verify_quorum(etcd, urls, root, evidence, launch, client, converge, exchange, *, impair=False):
    children = members(etcd, urls, evidence)
    healthy = [True] * 3
    settle(urls, healthy, children)
    nodes = {n: launch(root, n, evidence / f"node{n}", quorum=True) for n in (2, 3)}
    ce, ns = client()
    master = converge(nodes)
    run("ip", "route", "add", "10.42.1.0/24", "via", f"10.42.2.{master}", "dev", "br2")
    directions = {"out": (ns, "10.42.2.10"), "back": ([], "10.42.1.10")}
    events = []

    def mark(phase, expected, command=None):
        observed = settle(urls, expected, children)
        start = time.time()
        result = int(exchange(nodes[master], command)) if command else None
        if any(expected):
            assert converge(nodes, result or 1) == master
        states = [json.loads(exchange(node, "status")) for node in nodes.values()]
        event = {
            "phase": phase,
            "health": observed,
            "start": start,
            "end": time.time(),
            "result": result,
            "states": states,
        }
        events.append(event)
        (evidence / "quorum.json").write_text(json.dumps(events, indent=2) + "\n")
        print(phase, result, [s["version"] for s in states], flush=True)
        return event

    with ExitStack() as stack:
        pings = []
        for name, (prefix, target) in directions.items():
            run(*prefix, "ping", "-c", "3", "-i", "0.2", "-W", "1", target)
            log = stack.enter_context((evidence / f"{name}.ping").open("w"))
            pings.append(
                sp.Popen(
                    [*prefix, "ping", "-n", "-D", "-i", "0.1", target],
                    stdout=log,
                    env={**os.environ, "LC_ALL": "C"},
                )
            )
        try:
            time.sleep(1)
            mark("baseline", healthy)
            if impair:
                # Inside the outer network namespace only. Keep the two
                # majority members reachable while perturbing replication.
                for port in ("store1", "store2"):
                    run("tc", "qdisc", "add", "dev", port, "root", "netem",
                        "delay", "25ms", "loss", "2%")
            partition("store0")
            majority = mark("minority", [False, True, True], "replicated")
            if impair:
                stats = {}
                for port in ("store1", "store2"):
                    stats[port] = json.loads(run("tc", "-s", "-j", "qdisc", "show", "dev", port))
                    run("tc", "qdisc", "del", "dev", port, "root")
                (evidence / "netem.json").write_text(json.dumps(stats, indent=2))
            partition("store1")
            mark("no-quorum", [False] * 3, "isolated")
            for port in ("store0", "store1"):
                run("tc", "qdisc", "del", "dev", port, "clsact")
            assert converge(nodes, majority["result"]) == master
            mark("rejoin", healthy)
            mark("restored", healthy, "takeover")
            time.sleep(1)
            assert ce.poll() is None and all(p.poll() is None for p in pings)
        finally:
            for proc in pings:
                proc.send_signal(signal.SIGINT)
                proc.wait(timeout=3)
    print(json.dumps(replay(evidence)))
    print("PASS quorum and bidirectional forwarding")


def replay(evidence):
    events = json.loads((evidence / "quorum.json").read_text())
    phases = ["baseline", "minority", "no-quorum", "rejoin", "restored"]
    if [event["phase"] for event in events] != phases:
        raise ValueError("incomplete or reordered quorum phases")
    previous = revision = 0
    roles = None
    for event, version in zip(events, (1, 2, 2, 2, 3), strict=True):
        phase = event["phase"]
        if not previous < event["start"] <= event["end"]:
            raise ValueError(f"{phase}: invalid timing")
        previous = event["end"]
        health = {"minority": [False, True, True], "no-quorum": [False] * 3}
        if event["health"] != health.get(phase, [True] * 3):
            raise ValueError(f"{phase}: unexpected etcd health")
        expected = {"minority": (2,), "no-quorum": (500, 503, 504), "restored": (3,)}
        if event["result"] not in expected.get(phase, (None,)):
            raise ValueError(f"{phase}: unexpected write outcome")
        states = event["states"]
        if [s["id"] for s in states] != [2, 3]:
            raise ValueError(f"{phase}: invalid node identities")
        active = [s["role"] for s in states]
        if sorted(active) != ["backup", "master"] or active != (roles or active):
            raise ValueError(f"{phase}: VRRP role changed")
        roles = active
        if any(s["version"] != version for s in states):
            raise ValueError(f"{phase}: unexpected configuration version")
        if phase == "no-quorum":
            if any(
                s["sync"] is not False
                or s["ha"]["converged"] is not False
                or s["revision"] != revision
                or s["ha"].get("issues") != ["etcd config synchronizer is unhealthy"]
                for s in states
            ):
                raise ValueError(
                    "no-quorum: expected stalled sync at the last known revision"
                )
        else:
            if not all(s["sync"] and s["ha"]["converged"] for s in states):
                raise ValueError(f"{phase}: routers not synchronized")
            current = states[0]["revision"]
            if states[1]["revision"] != current or (
                current != revision if phase == "rejoin" else current <= revision
            ):
                raise ValueError(f"{phase}: unexpected running revision")
            revision = current
    traffic = {}
    for name, target in (("out", "10.42.2.10"), ("back", "10.42.1.10")):
        trace = ping_trace(evidence / f"{name}.ping", target)
        if not trace["first"] < events[0]["start"] < previous < trace["last"]:
            raise ValueError(f"{name}: traffic does not span the quorum test")
        traffic[name] = trace
    return {
        "traffic": traffic,
        "no_quorum_http": events[2]["result"],
        "final_revision": revision,
        "versions": [e["states"][0]["version"] for e in events],
    }
