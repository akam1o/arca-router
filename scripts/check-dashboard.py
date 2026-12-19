"""Parse all Grafana panel expressions as temporary Prometheus recording rules."""

import json
import subprocess
import tempfile
from pathlib import Path


def status_tests(dashboard):
    """Exercise the actual dashboard expressions, including unconfigured routers."""
    panels = {panel["title"]: panel for panel in dashboard["panels"]}
    inputs, checks = [], []
    for title, flag, state in [
        ("Config Sync", "config_sync_etcd_enabled", "config_sync_etcd_healthy"),
        ("HA Convergence", "ha_configured", "ha_converged"),
        ("CoS Enforcement", "class_of_service_configured", "class_of_service_intent_only"),
    ]:
        inputs.extend([
            {"series": f'arca_router_{flag}{{instance="a"}}', "values": "0 1 1 0"},
            {"series": f'arca_router_{state}{{instance="a"}}', "values": "0 0 1 1"},
        ])
        for minute, expected in enumerate([-1, 0, 1, -1]):
            name = "" if expected == -1 else "arca_router_" + state
            checks.append({
                "expr": panels[title]["targets"][0]["expr"],
                "eval_time": f"{minute}m",
                "exp_samples": [{"labels": name + '{instance="a"}', "value": expected}],
            })
    return {"tests": [{"interval": "1m", "input_series": inputs, "promql_expr_test": checks}]}


def main():
    root = Path(__file__).resolve().parents[1]
    dashboard = json.loads((root / "observability/grafana/arca-routerd-dashboard.json").read_text())
    rules = [
        {"record": f"dashboard_panel_{panel['id']}_{target['refId']}", "expr": target["expr"]}
        for panel in dashboard["panels"]
        for target in panel["targets"]
    ]
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "dashboard.yml"
        path.write_text(json.dumps({"groups": [{"name": "dashboard", "rules": rules}]}))
        subprocess.run(["promtool", "check", "rules", path], check=True)
        test = Path(directory) / "dashboard.test.yml"
        test.write_text(json.dumps(status_tests(dashboard)))
        subprocess.run(["promtool", "test", "rules", test], check=True)


if __name__ == "__main__":
    main()
