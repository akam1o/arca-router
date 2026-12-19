#!/usr/bin/env python3
"""Verify CLI confirmation and real timeout across a routerd restart in isolation."""

import runpy
import subprocess
import sys
import time
from pathlib import Path


def main(root):
    lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    lab["prepare"]()
    assert lock >= 0 and nodes and frr and vpp.poll() is None
    cli = root / "usr/bin/arca"
    daemon = lab["start_router"](root)

    def session(commands):
        result = subprocess.run([cli], input="configure\n"+commands+"\n", text=True,
                                capture_output=True, check=True, timeout=25)
        if "Error:" in result.stderr + result.stdout:
            raise RuntimeError(result.stderr or "interactive command failed")
        return result.stdout

    def history():
        return lab["run"](cli, "show", "system", "commit")

    def running():
        return lab["run"](cli, "show", "configuration")

    def restart():
        daemon.terminate()
        assert daemon.wait(timeout=15) == 0
        return lab["start_router"](root)

    output = session("set system host-name accepted\nrun show configuration | match host-name\n"
                     "show configuration | display set | except interfaces | match host-name\ncommit confirmed")
    assert "host-name readiness" in output and "host-name accepted" in output and "10 minute(s)" in output
    assert "Pending confirmation:" in history()
    assert "confirmed" in session("commit")
    assert "No pending confirmation" in history()
    assert "host-name accepted" in running()
    print("PASS filters, default 10 minutes, reconnect and confirm")
    checks = session("set system host-name candidate\nrun show interfaces\nrun show route\n"
                     "run ping 127.0.0.1\nrun traceroute 127.0.0.1\nshow | compare\n"
                     "show configuration | match host-name\ndiscard-changes")
    assert "host-name candidate" in checks and checks.count("Source: CLI host") == 2
    assert "host-name accepted" in running()
    print("PASS operational commands and candidate preservation")
    started = time.monotonic()
    with subprocess.Popen([cli], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, text=True) as client:
        try:
            client.stdin.write("configure\nset system host-name temporary\ncommit confirmed 1\n")
            client.stdin.flush()
            lab["wait"](lambda: "Pending confirmation:" in history(), "confirmed commit", client)
        finally:
            client.kill()
    pending = history().splitlines()[0]
    assert "Pending confirmation:" in pending and "temporary" in running()
    daemon = restart()
    assert history().splitlines()[0] == pending and "temporary" in running()
    while "Pending confirmation:" in history():
        assert time.monotonic()-started < 80, "automatic rollback overdue"
        time.sleep(0.5)
    elapsed = time.monotonic()-started
    assert 59 <= elapsed < 80 and "host-name accepted" in running()
    assert "(rollback)" in history()
    print(f"PASS original deadline after restart and rollback after {elapsed:.2f}s")
    daemon = restart()
    assert "host-name accepted" in running() and "No pending confirmation" in history()
    print("PASS durable rollback")


if __name__ == "__main__":
    main(Path(sys.argv[1]).resolve())
