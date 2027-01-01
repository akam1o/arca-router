"""Commit and rollback probes for the private BGP scale lab."""

import hashlib
import json
import os
import re
import runpy
import signal
import sqlite3
import subprocess as sp
import time
from contextlib import ExitStack, closing
from pathlib import Path


def session(cli, commands):
    start = time.time()
    result = sp.run([cli], input=f"configure\n{commands}\n", text=True,
                    capture_output=True, check=True, timeout=25)
    if "Error:" in result.stdout + result.stderr:
        raise RuntimeError(f"configuration command failed: {result.stderr[:200]}")
    return [start, time.time()]


def checkpoint(cli, host, pending=False):
    verify = runpy.run_path(str(Path(__file__).with_name("backup-sqlite.py")))["verify_v3"]

    def show(*args):
        return sp.check_output([cli, "show", *args], text=True, timeout=10)

    deadline = time.monotonic() + 20
    revisions = 3 if pending else 2
    while True:
        status = show("system", "database")
        if f"Revisions: {revisions}   Limit including current: 2 " in status:
            break
        if time.monotonic() >= deadline:
            raise TimeoutError(status)
        time.sleep(0.2)
    config = show("configuration")
    if not re.search(rf"\bhost-name {host}(?:;|\s|$)", config):
        raise ValueError(f"expected running hostname {host}")
    with closing(sqlite3.connect("file:router.db?mode=ro", uri=True)) as db:
        db.execute("BEGIN")
        [(current, latest)] = verify(db)
        history = db.execute("SELECT seq, commit_id, config_text FROM commit_history ORDER BY seq").fetchall()
        confirmation = db.execute("SELECT deadline_ns FROM pending_confirmation").fetchall()
        if not latest or history[-1][1] != current or len(history) != revisions or bool(confirmation) != pending:
            raise ValueError("unexpected SQLite history or confirmation state")
    return {"at": time.time(), "status": status, "host": host,
            "running": hashlib.sha256(config.encode()).hexdigest(),
            "history": [[n, key, hashlib.sha256(text.encode()).hexdigest()] for n, key, text in history],
            "deadline": confirmation[0][0] / 1e9 if pending else None}


def begin(cli):
    if os.getpid() != 1 or Path.cwd() != Path("/run/lab"):
        raise RuntimeError("requires isolated BGP lab")
    session(cli, "set system configuration-database max-configurations 2\nset system host-name stable\ncommit")
    return {"base": checkpoint(cli, "stable")}


def during_updates(cli, count, state):
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        data = json.loads(sp.check_output(["vtysh", "-d", "bgpd", "-c", "show bgp summary json"],
                                          text=True, timeout=5))
        counts = []
        for family, address in ((4, "10.42.2.2"), (6, "2001:db8:2::2")):
            peer = data[f"ipv{family}Unicast"]["peers"][address]
            counts.append(peer.get("pfxRcd", 0))
        if all(0 < n < count for n in counts):
            state["partial"] = counts
            state["confirmed"] = session(cli, "set system host-name temporary\ncommit confirmed 1")
            state["pending"] = checkpoint(cli, "temporary", True)
            return
        time.sleep(0.05)
    raise TimeoutError("missed partial BGP receipt in both families")


def finish(cli, client, targets, evidence, state):
    # Start continuous traffic only after both learned paths answer.
    for addr in targets:
        while sp.run([*client, "ping", "-c", "1", "-W", "1", addr], stdout=sp.DEVNULL,
                     timeout=3).returncode:
            if time.time() > state["confirmed"][0] + 40:
                raise TimeoutError(f"learned route unavailable: {addr}")
    with ExitStack() as stack:
        for family, addr in zip((4, 6), targets):
            log = stack.enter_context((evidence / f"commit-v{family}.ping").open("w"))
            proc = stack.enter_context(sp.Popen([*client, "ping", "-D", "-n", "-i", "0.05", addr],
                                               stdout=log, env={**os.environ, "LC_ALL": "C"}))
            stack.callback(proc.send_signal, signal.SIGINT)
        while True:
            history = sp.check_output([cli, "show", "system", "commit"], text=True, timeout=10)
            if "No pending confirmation" in history and "(rollback)" in history:
                state["expired"] = time.time()
                break
            if time.time() - state["confirmed"][0] > 80:
                raise TimeoutError("automatic rollback overdue")
            time.sleep(0.5)
        state["restored"] = checkpoint(cli, "stable")
        state["commit"] = session(cli, "set system host-name changed\ncommit")
        state["changed"] = checkpoint(cli, "changed")
        state["rollback"] = session(cli, "rollback 1\ncommit")
        state["final"] = checkpoint(cli, "stable")
        time.sleep(1)
    (evidence / "commits.json").write_text(json.dumps(state, indent=2))


def replay(evidence, stage, targets):
    from ha_quorum import ping_trace

    state = json.loads((evidence / "commits.json").read_text())
    result = validate(state, stage)
    for family, addr in zip((4, 6), targets):
        traffic = ping_trace(evidence / f"commit-v{family}.ping", addr)
        if not state["pending"]["at"] < traffic["first"] < state["pending"]["deadline"] < (
                state["final"]["at"]) < traffic["last"] < stage["ended"]:
            raise ValueError("learned traffic did not span rollback and commit")
        result[f"v{family}"] = traffic
    return result


def validate(state, stage):
    base, pending, restored, changed, final = points = [
        state[key] for key in ("base", "pending", "restored", "changed", "final")]
    if len(state["partial"]) != 2 or not all(
            type(n) is int and 0 < n < stage["per_family"] for n in state["partial"]):
        raise ValueError("missing partial BGP receipt")
    start, end = state["confirmed"]
    if not stage["received_ms"] or pending["deadline"] is None:
        raise ValueError("missing receipt or confirmation deadline")
    received = stage["started"] + stage["received_ms"] / 1000
    if not (base["at"] < stage["started"] <= start < end <= pending["at"] <= received
            < pending["deadline"] <= state["expired"] <= restored["at"]
            <= state["commit"][0] < state["commit"][1] <= changed["at"]
            <= state["rollback"][0] < state["rollback"][1] <= final["at"] < stage["ended"]
            and start + 59 <= pending["deadline"] <= end + 61 and state["expired"] - start < 80):
        raise ValueError("invalid commit timeline")
    deletions = []
    for i, point in enumerate(points):
        status = point["status"]
        revisions = 3 if i == 1 else 2
        if (point["host"] != ("stable", "temporary", "stable", "changed", "stable")[i]
                or (point["deadline"] is not None) != (i == 1)
                or "SQLite schema: 3 " not in status or "Maintenance failures: 0\n" not in status
                or f"Revisions: {revisions}   Limit including current: 2   Confirmation pending: {str(i == 1).lower()}\n" not in status):
            raise ValueError("invalid database checkpoint")
        worker = re.search(r"Worker running: true   GC deleted: (\d+)", status)
        if not worker:
            raise ValueError("missing history worker")
        deletions.append(int(worker[1]))
        if len(point["history"]) != revisions or (i == 1 and point["history"][:-1] != base["history"]):
            raise ValueError("unexpected retained revisions")
        old, current = point["history"][-2:]
        if (current[0] != old[0] + 1 or (i and old != points[i - 1]["history"][-1])
                or f"Running version: {current[0]}\n" not in status):
            raise ValueError("retention lost previous revision")
        if (point["running"] == base["running"]) != (i % 2 == 0) or (
                current[2] == base["history"][-1][2]) != (i % 2 == 0):
            raise ValueError("rollback configuration mismatch")
    if len({row[1] for row in [base["history"][0], *(p["history"][-1] for p in points)]}) != 6:
        raise ValueError("reused commit ID")
    if deletions != [deletions[0] + n for n in (0, 0, 2, 3, 4)]:
        raise ValueError("unexpected history GC count")
    return {"partial": state["partial"], "gc_deleted": deletions[-1] - deletions[0],
            "auto_seconds": round(state["expired"] - start, 3),
            **{key + "_ms": round((state[key][1] - state[key][0]) * 1000, 3)
               for key in ("confirmed", "commit", "rollback")}}
