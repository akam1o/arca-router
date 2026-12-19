#!/usr/bin/env python3
"""Run packaged alerts and dashboard inside the isolated monitoring lab."""

import argparse
import json
import os
import pwd
import queue
import runpy
import signal
import subprocess as sp
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

monitor = runpy.run_path(str(Path(__file__).with_name("monitoring-lab.py")))
events = queue.Queue()


class Receiver(BaseHTTPRequestHandler):
    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        for alert in payload["alerts"]:
            labels = alert["labels"]
            if labels["alertname"] == "ArcaRouterScrapeFailed" and labels["instance"] == "127.0.0.1:9090":
                events.put((time.monotonic(), alert))
        self.send_response(200)
        self.end_headers()


def start_stack(tools, share, directory, port, user):
    # Debian's Alertmanager loads /usr/share/prometheus/alertmanager/*.tmpl.
    # Expose the extracted package in this private mount namespace only.
    sp.run(["mount", "-t", "overlay", "overlay", "-o",
            f"ro,lowerdir={tools}/usr/share:/usr/share", "/usr/share"], check=True)
    def start(name, *args, env=None, **kwargs):
        with (directory / f"{name}.log").open("w") as log:
            return sp.Popen(args, env=env, stdout=log, stderr=sp.STDOUT, **kwargs)

    receiver = HTTPServer(("127.0.0.1", 9094), Receiver)
    threading.Thread(target=receiver.serve_forever, daemon=True).start()
    Path("alertmanager.yml").write_text("""route:
  receiver: local
  group_by: [alertname, instance]
  group_wait: 1s
  group_interval: 5s
  repeat_interval: 1h
receivers:
  - name: local
    webhook_configs:
      - url: http://127.0.0.1:9094/
        send_resolved: true
""")
    am = start("alertmanager", tools / "usr/bin/prometheus-alertmanager", "--config.file=alertmanager.yml",
               "--cluster.listen-address=", "--web.listen-address=127.0.0.1:9093", "--storage.path=alerts")
    Path("prometheus.yml").write_text(f"""global:
  scrape_interval: 15s
  evaluation_interval: 15s
  scrape_timeout: 3s
rule_files:
  - {share}/prometheus/arca-routerd.rules.yml
alerting:
  alertmanagers:
    - static_configs:
        - targets: ['127.0.0.1:9093']
scrape_configs:
  - job_name: arca-routerd
    static_configs:
      - targets: ['127.0.0.1:9090']
""")
    prom = start("prometheus", tools / "usr/bin/prometheus", "--config.file=prometheus.yml",
                 "--web.listen-address=127.0.0.1:9091", "--storage.tsdb.path=tsdb")
    home = tools / "usr/share/grafana"
    data = directory / "grafana"
    data.mkdir(mode=0o700)
    os.chown(data, user.pw_uid, user.pw_gid)
    provisioning = directory / "provisioning"
    for name in ("datasources", "dashboards", "plugins", "alerting", "notifiers"):
        (provisioning / name).mkdir(parents=True)
    (provisioning / "datasources/local.yml").write_text("""apiVersion: 1
datasources:
  - name: Prometheus
    uid: lab
    type: prometheus
    access: proxy
    url: http://127.0.0.1:9091
    isDefault: true
""")
    (provisioning / "dashboards/local.yml").write_text(f"""apiVersion: 1
providers:
  - name: local
    type: file
    options:
      path: {share}/grafana
""")
    env = {
        "PATH": "/usr/bin:/bin", "HOME": str(data), "GF_PATHS_DATA": str(data),
        "GF_PATHS_LOGS": str(data), "GF_PATHS_PLUGINS": str(data / "plugins"),
        "GF_PATHS_PROVISIONING": str(provisioning), "GF_SERVER_PROTOCOL": "socket",
        "GF_SERVER_SOCKET": str(data / "grafana.sock"), "GF_SERVER_SOCKET_MODE": "0600",
        "GF_SERVER_ROOT_URL": f"http://127.0.0.1:{port}/", "GF_AUTH_ANONYMOUS_ENABLED": "true",
        "GF_AUTH_ANONYMOUS_ORG_ROLE": "Viewer", "GF_SECURITY_DISABLE_INITIAL_ADMIN_CREATION": "true",
        "GF_ANALYTICS_REPORTING_ENABLED": "false", "GF_ANALYTICS_CHECK_FOR_UPDATES": "false",
        "GF_PLUGINS_PREINSTALL_DISABLED": "true",
    }
    grafana = start("grafana", home / "bin/grafana", "server", "--homepath", home,
                    env=env, cwd=home, user=user.pw_uid, group=user.pw_gid, extra_groups=[])
    return am, prom, grafana


def query_value(query):
    with urllib.request.urlopen(f"http://127.0.0.1:9091/api/v1/query?query={query}", timeout=3) as response:
        values = json.load(response)["data"]["result"]
    return float(values[0]["value"][1]) if len(values) == 1 else None


def up():
    return query_value("up") == 1


def main(args):
    root, tools, directory = args.package.resolve(), args.tools.resolve(), args.evidence.resolve()
    user = pwd.getpwuid(directory.parent.stat().st_uid)
    if user.pw_uid == 0:
        raise ValueError("use a private working directory owned by the lab user")
    lock, nodes, procs, peers = monitor["prepare"](root, directory, True, 1000, buffer_mode="8m")
    os.chown(directory, user.pw_uid, user.pw_gid)
    stack = start_stack(tools, root / "usr/share/arca-router", directory, args.port, user)
    deadline = time.monotonic() + 100
    while True:
        assert all(p.poll() is None for p in stack), "stack startup failed; inspect logs"
        assert time.monotonic() < deadline, "stack readiness timeout"
        try:
            # A single scrape may be newer than Grafana's aligned query end.
            if ((directory / "grafana/grafana.sock").exists() and up()
                    and (query_value("sum_over_time(up[2m])") or 0) >= 5):
                break
        except OSError:
            pass
        time.sleep(1)
    print("READY", flush=True)
    assert input() == "test-alert"
    assert lock >= 0 and nodes and all(p.poll() is None for p in peers) and up()
    daemon = procs["routerd"]
    results = {}
    try:
        start = time.monotonic()
        daemon.send_signal(signal.SIGSTOP)
        received, firing = events.get(timeout=135)
        assert firing["status"] == "firing" and firing["labels"]["severity"] == "critical"
        results["firing_seconds"] = received - start
        print("FIRING", results["firing_seconds"], flush=True)
    finally:
        resumed = time.monotonic()
        daemon.send_signal(signal.SIGCONT)
    received, resolved = events.get(timeout=80)
    assert resolved["status"] == "resolved" and resolved["fingerprint"] == firing["fingerprint"]
    assert up() and all(p.poll() is None for p in stack)
    results.update(resolved_seconds=received - resumed, firing=firing, resolved=resolved)
    (directory / "notifications.json").write_text(json.dumps(results, indent=2))
    print("RESOLVED", results["resolved_seconds"], flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("tools", type=Path)
    parser.add_argument("evidence", type=Path)
    parser.add_argument("--port", type=int, required=True, help="local Grafana tunnel port")
    main(parser.parse_args())
