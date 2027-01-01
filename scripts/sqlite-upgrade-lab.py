"""Exercise the v1.5.2 upgrade to schema 3 in the readiness namespaces."""

import json
import runpy
import sqlite3
import subprocess as sp
import sys
import time
import xml.etree.ElementTree as ET
from contextlib import closing
from pathlib import Path


def main(old, new):
    scripts = Path(__file__).resolve().parent
    lab = runpy.run_path(str(scripts / "readiness-lab.py"))
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    lab["prepare"]()
    assert lock >= 0 and nodes and frr and vpp.poll() is None
    run, wait = lab["run"], lab["wait"]
    helper = scripts / "backup-sqlite.py"
    prefix = "198.18.0.1/32"
    route = f"routing-options static route {prefix} next-hop 10.42.2.2"

    def start(root):
        return lab["start_router"](root), root / "usr/bin/arca"

    def stop():
        daemon.terminate()
        assert daemon.wait(timeout=15) == 0
        for suffix in ("-wal", "-shm", "-journal"):
            assert not Path("router.db" + suffix).exists()

    def session(commands):
        result = sp.run([cli], input=f"configure\n{commands}\n", text=True,
                        capture_output=True, check=True, timeout=25)
        assert "Error:" not in result.stderr + result.stdout, "CLI command failed"

    def running():
        return run(cli, "show", "configuration")

    def status():
        return run(cli, "show", "system", "database")

    def routes(present):
        expected = {prefix} if present else set()
        rib = json.loads(run("vtysh", "-d", "zebra", "-c", "show ip route static json"))
        kernel = json.loads(run("ip", "-j", "-4", "route", "show", "table", "main"))
        fib = lab["cli"]("show ip fib")
        return ((route in running()) == present and (prefix in fib) == present
                and lab["kernel_routes_match"](kernel, expected)
                and lab["routes_match"](rib, fib, expected))

    def history(schema):
        with closing(sqlite3.connect("file:router.db?mode=ro", uri=True)) as db:
            assert db.execute("SELECT max(version) FROM schema_version").fetchone() == (schema,)
            assert not db.execute("PRAGMA foreign_key_check").fetchall()
            return db.execute(
                "SELECT id, commit_id, config_text FROM running_config ORDER BY id"
                if schema == 2 else
                "SELECT seq, commit_id, config_text FROM commit_history ORDER BY seq"
            ).fetchall()

    daemon, cli = start(old)
    session("set system host-name before\ncommit")
    session("set system host-name pending\ncommit confirmed 5")
    assert "Pending confirmation:" in run(cli, "show", "system", "commit")
    stop()
    original = history(2)
    assert len(original) >= 2
    daemon, cli = start(new)
    assert "Confirmation pending: true" in status()
    stop()
    backup, = Path(".").glob(".arca-rebuild-*/backup.db")
    assert history(3) == original
    offset = Path("router.log").stat().st_size
    try:
        unexpected = lab["start_router"](old)
    except RuntimeError:
        with Path("router.log").open("rb") as log:
            log.seek(offset)
            assert b"schema version 3 is newer than supported version 2" in log.read()
    else:
        unexpected.kill()
        raise AssertionError("v1.5.2 accepted schema 3")
    assert history(3) == original
    print("PASS direct downgrade refused")
    daemon, cli = start(new)
    assert "SQLite schema: 3" in status() and "Worker running: true" in status()
    assert "Confirmation pending: true" in status() and "host-name pending" in running()
    session("commit")
    assert "Confirmation pending: false" in status()
    print("PASS migrated history, pending confirmation and gRPC status")

    session("set system configuration-database max-configurations 3\ncommit")
    wait(lambda: "Revisions: 3   Limit including current: 3 " in status(), "GC", daemon)
    ssh, data = lab["netconf_request"](
        "<lock><target><candidate/></target></lock>",
        "<edit-config><target><candidate/></target><config>"
        "<system><host-name>netconf</host-name><configuration-database>"
        "<max-configurations>2</max-configurations></configuration-database>"
        "</system></config></edit-config>",
        "<commit/>", "<unlock><target><candidate/></target></unlock>", "<close-session/>"
    )
    response = sp.run(ssh, input=data, text=True, capture_output=True, timeout=20, check=True)
    replies = response.stdout.split("]]>]]>")[1:-1]
    assert len(replies) == 5
    for i, frame in enumerate(replies, 1):
        reply = ET.fromstring(frame)
        assert reply.get("message-id") == str(i)
        assert [c.tag for c in reply] == ["{urn:ietf:params:xml:ns:netconf:base:1.0}ok"], i
    assert "host-name netconf" in running()
    wait(lambda: "Revisions: 2   Limit including current: 2 " in status(), "NETCONF GC", daemon)
    assert "host-name netconf" in run(old / "usr/bin/arca", "show", "configuration")
    session(f"set {route}\nset system configuration-database max-configurations 3\ncommit")
    wait(lambda: routes(True), "route installation", daemon)
    wait(lambda: len(history(3)) == 3, "history retention", daemon)
    saved = history(3)
    receipt = run(sys.executable, helper, "router.db", "snapshot.db")
    Path("receipt.json").write_text(receipt)
    assert json.loads(receipt)["commit_id"] == saved[-1][1]
    session("rollback 1\ncommit")
    wait(lambda: routes(False), "route withdrawal", daemon)
    assert history(3)[-1][0] == saved[-1][0] + 1
    print("PASS retention, NETCONF, CLI rollback, FRR, kernel and VPP")
    stop()
    Path("router.db").rename("after-rollback.db")
    run(sys.executable, helper, "--restore", "receipt.json", "snapshot.db", "router.db")
    daemon, cli = start(new)
    wait(lambda: routes(True), "restored route", daemon)
    assert history(3) == saved and "host-name netconf" in running()
    print("PASS online backup and offline schema 3 recovery")
    started = time.monotonic()
    session(f"delete {route}\nset system configuration-database max-configurations 1\n"
            "commit confirmed 1")
    wait(lambda: routes(False), "pending withdrawal", daemon)
    pending = history(3)
    assert pending[:-1] == saved and "Confirmation pending: true" in status()
    stop()
    daemon, cli = start(new)
    assert "Limit including current: 1 " in status() and history(3) == pending
    while "Confirmation pending: true" in status():
        assert time.monotonic() - started < 80, "missed automatic rollback"
        time.sleep(0.5)
    elapsed = time.monotonic() - started
    assert 59 <= elapsed < 80
    wait(lambda: routes(True), "automatic route restoration", daemon)
    wait(lambda: len(history(3)) == 3, "resumed GC", daemon)
    current = history(3)[-1]
    assert current[0] == saved[-1][0] + 2 and current[2] == saved[-1][2]
    assert "Limit including current: 3 " in status()
    stop()
    print(f"PASS pending across restart, timeout at {elapsed:.2f}s, restored route and GC")

    Path("router.db").rename("restored.db")
    assert list(Path(".").glob(".arca-rebuild-*/backup.db")) == [backup]
    assert runpy.run_path(str(helper))["verify"](backup)["schema"] == 2
    run("cp", "--preserve=mode", backup, "router.db")
    assert history(2) == original
    daemon, cli = start(old)
    assert "host-name pending" in running()
    assert "Pending confirmation:" in run(cli, "show", "system", "commit")
    session("commit")
    wait(lambda: routes(False), "downgrade route withdrawal", daemon)
    session("set system host-name downgraded\ncommit")
    assert "host-name downgraded" in running()
    stop()
    print("PASS schema 2 backup recovery and new v1.5.2 commit")


if __name__ == "__main__":
    main(*(Path(arg).resolve() for arg in sys.argv[1:]))
