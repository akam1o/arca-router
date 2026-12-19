"""Parse all Grafana panel expressions as temporary Prometheus recording rules."""

import json
import subprocess
import tempfile
from pathlib import Path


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


if __name__ == "__main__":
    main()
