#!/usr/bin/env python3
"""Exercise local diagnostic exports in the isolated readiness lab."""

import json
import runpy
import stat
import subprocess
import sys
from pathlib import Path


def main(root):
    lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    token = lab["prepare"]()
    daemon = lab["start_router"](root, "--route-watch=10.42.2.2")
    cli = root / "usr/bin/arca"
    assert lock >= 0 and nodes and frr and vpp.poll() is None

    def collect(name, port=None, *, socket=None, failures=None):
        path = Path(name + ".json")
        command = [cli]
        if socket:
            command.extend(["-socket", socket])
        command.extend(["collect", "diagnostics", path])
        if port:
            command.extend(["metrics-port", str(port)])
        result = subprocess.run(command, check=False, capture_output=True, text=True, timeout=20)
        assert result.returncode == int(bool(failures)), result.stderr
        assert stat.S_IMODE(path.stat().st_mode) == 0o600
        text = path.read_text()
        for secret in (token, Path("client.pub").read_text().strip(), "10.42.", "set system", "readiness"):
            assert secret not in text + result.stdout + result.stderr
        data = json.loads(text)
        assert data["schema"] == "arca.diagnostics.v1"
        assert data["failed_sections"] == (failures or [])
        assert set(data["installed_packages"]) == {"arca-router", "vpp", "frr"}
        if not socket:
            assert "ha" in data and "bfd" in data and data["lcp"]["pairs"] == 2
            assert sum(data["lcp"]["route_watches"].values()) == 1
        if port == 9090 and "metrics" not in data["failed_sections"]:
            assert data["metrics"]["arca_routerd_up"] == 1
            assert "arca_router_vpp_replay_successes_total" in data["metrics"]
            assert "arca_router_frr_vrrp_master_transitions_total" in data["metrics"]
            assert 'arca_router_frr_bgp_configured_peers{family="ipv6"}' in data["metrics"]
        else:
            assert "metrics" not in data
        print("PASS", name, data["failed_sections"])

    lab["wait"](lambda: "10.42.2.1" in lab["cli"]("show interface address"), "router links", daemon)
    lab["wait"](lambda: "Route watch 10.42.2.2:" in lab["run"](cli, "show", "lcp"), "first route sample", daemon)
    collect("local")
    collect("full", 9090)
    collect("metrics-down", 9091, failures=["metrics"])
    collect("grpc-down", 9090, socket="/run/lab/missing.sock", failures=["grpc"])
    daemon.terminate()
    assert daemon.wait(timeout=15) == 0
    daemon = lab["start_router"](root, "--metrics-listen=", "--route-watch=10.42.2.2")
    lab["wait"](lambda: "Route watch 10.42.2.2:" in lab["run"](cli, "show", "lcp"), "first route sample", daemon)
    collect("disabled")
    collect("disabled-explicit", 9090, failures=["metrics"])
    assert daemon.poll() is None


if __name__ == "__main__":
    main(Path(sys.argv[1]).resolve())
