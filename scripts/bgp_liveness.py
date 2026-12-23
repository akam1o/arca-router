"""Bounded pre-advertisement and stale peer diagnostics for the disposable guest."""

import json
import re
import subprocess as sp
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def command(*args):
    try:
        result = sp.run(args, capture_output=True, text=True, timeout=5)
        return result.stdout if result.returncode == 0 else result.stdout + result.stderr
    except (OSError, sp.TimeoutExpired) as error:
        return str(error)


def edge(family, side, number):
    return f"10.42.{side}.{number}" if family == 4 else f"2001:db8:{side}::{number}"


def check_links(links):
    for i in (1, 2):
        row = links[str(i)]
        expected = f"02:fe:00:00:01:0{i}"
        if (row["link"] != f"02:00:00:00:01:0{i}" or row["edge"] != f"02:00:00:00:00:0{i}"
                or row["vpp"] != expected or row["gateways"] != [expected, expected]):
            raise ValueError(f"unexpected link{i} MAC addresses: {row}")


def link_snapshot(stage):
    links = {}
    for i in (1, 2):
        ce = ["ip", "-n", f"ce{i}", "-j"]
        interface, = json.loads(command(*ce, "link", "show", "dev", "edge"))
        hardware = command("vppctl", "show hardware-interfaces", f"host-link{i}")
        mac = re.search(r"Ethernet address ([0-9a-f:]+)", hardware)
        neighbors = json.loads(command(*ce, "neigh", "show", "dev", "edge"))
        addresses = {n["dst"]: n.get("lladdr") for n in neighbors}
        links[str(i)] = {"link": Path(f"/sys/class/net/link{i}/address").read_text().strip(),
                         "edge": interface["address"], "vpp": mac[1] if mac else None,
                         "gateways": [addresses.get(edge(af, i, 1)) for af in (4, 6)]}
    Path(f"{stage}-mac.json").write_text(json.dumps(links))
    check_links(links)


def ping(family, side, target):
    return command("ip", "netns", "exec", f"ce{side}", "ping", f"-{family}", "-n", "-c3", "-i0.2", "-W1", target)


def check_preflight(data, mode):
    if (mode not in ("observe", "keepalive") or data["mode"] != mode
            or set(data["peers"]) != {"4", "6"} or set(data["pings"]) != {"4", "6"}):
        raise ValueError("invalid liveness mode")
    for family in (4, 6):
        peer = data["peers"][str(family)]
        if (peer["family"] != family or not 0 < peer["port"] <= 65535 or not 0 < peer["at"] <= data["start"]
                or peer["timers"] != ([10, 3, 4] if mode == "keepalive" else [])):
            raise ValueError("unexpected CE TCP settings")
        output = data["pings"][str(family)]
        target = re.escape(edge(family, 2, 2))
        replies = re.findall(rf"^64 bytes from {target}: icmp_seq=(\d+) ttl=63 ", output, re.M)
        if replies != ["1", "2", "3"] or "3 packets transmitted, 3 received, 0% packet loss" not in output:
            raise ValueError(f"IPv{family} connected preflight failed")


def preflight(stage, peers, mode, capture_timeout):
    path = Path(stage)
    path.mkdir()
    # Read the extra line before submitting any level to the speakers.
    data = {"mode": mode, "peers": {str(af): json.loads(p.stdout.readline())
                                    for af, p in zip((4, 6), peers)}}
    data["start"] = time.time()
    with ThreadPoolExecutor(max_workers=2) as pool:
        probes = {str(af): pool.submit(ping, af, 1, edge(af, 2, 2)) for af in (4, 6)}
        data["pings"] = {key: probe.result() for key, probe in probes.items()}
    data["end"] = time.time()
    (path / "preflight.json").write_text(json.dumps(data))
    try:
        check_preflight(data, mode)
    except ValueError:
        capture_timeout(path)
        for af in (4, 6):
            for side in (1, 2):
                (path / f"gateway-{side}-{af}.log").write_text(ping(af, side, edge(af, side, 1)))
            (path / f"reverse-{af}.log").write_text(ping(af, 2, edge(af, 1, 2)))
        for query in ("show interface", "show hardware-interfaces", "show lcp", "show ip6 neighbors"):
            (path / (query.replace(" ", "-") + ".log")).write_text(command("vppctl", query))
        raise


def tcp_state(text, af, port, *, router=False):
    def endpoint(side, number):
        addr = edge(af, 2, side)
        return f"[{addr}]:{number}" if af == 6 else f"{addr}:{number}"

    pair = [endpoint(2, port), endpoint(1, 179)]
    for line in text.splitlines():
        fields = line.split()
        if len(fields) >= 5 and fields[3:5] == (pair[::-1] if router else pair):
            return fields[0]
    return None


def pending(rows, af, port):
    # The TCP and FRR observations are sequential, not an atomic snapshot.
    observations = []
    addr = edge(af, 2, 2)
    for row in rows:
        if tcp_state(row.get("ce", ""), af, port) != "ESTAB":
            continue
        router = tcp_state(row["router"], af, port, router=True)
        try:
            peer = json.loads(row["bgp"])[f"ipv{af}Unicast"]["peers"][addr]
        except (json.JSONDecodeError, KeyError):
            continue
        if peer.get("state") in ("Idle", "Connect", "Active"):
            observations.append((row["at"], router))
    return {"stale_samples": len(observations),
            "fin_wait_samples": sum(state == "FIN-WAIT-1" for _, state in observations),
            "observed_span_ms": round((observations[-1][0] - observations[0][0])*1000, 3)
            if observations else 0}


def disconnect(peers, fault):
    # Preserve the existing 60-second deadline after configuration replay.
    deadline = time.monotonic() + 60
    closed = {}
    with Path("disconnect.jsonl").open("x") as out:
        while True:
            row = {"fault": fault, "closed": closed}
            for af, peer in zip(("4", "6"), peers):
                if af not in closed and peer.poll() is not None:
                    line = peer.stdout.readline()
                    if not line:
                        raise RuntimeError(f"IPv{af} speaker exited without a disconnect event")
                    event = json.loads(line)
                    closed[af] = dict(event, code=peer.returncode)
            row["at"] = time.time()
            if len(closed) < 2:
                row["ce"] = command("ip", "netns", "exec", "ce2", "ss", "-Hnto", "dport", "=", ":179")
                row["router"] = command("ss", "-Hnto", "sport", "=", ":179")
                row["bgp"] = command("vtysh", "-d", "bgpd", "-c", "show bgp summary json")
                row["neighbors"] = command("ip", "neigh", "show", "dev", "ge0-0-1")
                row["end"] = time.time()
            print(json.dumps(row), file=out, flush=True)
            if time.monotonic() >= deadline:
                raise TimeoutError("peer disconnect")
            if len(closed) == 2:
                return
            time.sleep(0.5)


def report(directory, state):
    mode = state["liveness"]
    result = {"mode": mode}
    for stage, low, high in (("initial", 0, state["before"]["started"]),
                             ("replacement", state["replacement"], state["after"]["started"])):
        check_links(json.loads((directory / f"{stage}-mac.json").read_text()))
        data = json.loads((directory / stage / "preflight.json").read_text())
        check_preflight(data, mode)
        if not low < min(p["at"] for p in data["peers"].values()) <= data["start"] < data["end"] <= high:
            raise ValueError("invalid preflight ordering")
        if stage == "initial":
            initial = data["peers"]
        else:
            reconnected = min(p["at"] for p in data["peers"].values())
        result[stage + "_ms"] = round((data["end"]-data["start"])*1000, 3)
    rows = [json.loads(line) for line in (directory / "disconnect.jsonl").read_text().splitlines()]
    if (not rows or not state["replacement"] <= rows[0]["at"] <= rows[-1]["at"] <= reconnected
            or rows[-1]["at"] - rows[0]["at"] >= 60
            or any(r["fault"] != state["fault"] for r in rows)
            or any(not a["at"] <= a["end"] < b["at"] or not a["closed"].items() <= b["closed"].items()
                   for a, b in zip(rows, rows[1:]))
            or any(event["at"] > r["at"] for r in rows for event in r["closed"].values())
            or set(rows[-1]["closed"]) != {"4", "6"}):
        raise ValueError("invalid disconnect timeline")
    for af, event in rows[-1]["closed"].items():
        if (event["code"] != 1 or not state["fault"] < event["at"] <= rows[-1]["at"]
                or event["error"] not in ("ConnectionError", "ConnectionResetError")):
            raise ValueError("invalid peer termination")
        result[af] = {"closed_ms": round((event["at"]-state["fault"])*1000, 3), "error": event["error"],
                      **pending(rows, int(af), initial[af]["port"])}
    return result
