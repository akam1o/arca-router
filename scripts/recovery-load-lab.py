"""Inject API stalls and VPP exits during continuous routed UDP traffic."""

import argparse
import itertools
import json
import math
import os
import runpy
import signal
import subprocess as sp
import sys
import threading
import time
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run, wait = lab["run"], lab["wait"]

sender = """
import socket,struct,time
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)
seq=0
while True:
    start=time.monotonic()
    for i in range(50):
        s.sendto(struct.pack('!Q',seq)+bytes(1192),('10.42.2.2',49001))
        seq+=1
    time.sleep(max(0,0.005-(time.monotonic()-start)))
"""

receiver = """
import json,socket,struct,sys,time
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)
if int(sys.argv[1]):
    # Linux SO_RCVBUFFORCE applies only to this disposable receiver.
    s.setsockopt(socket.SOL_SOCKET,33,int(sys.argv[1]))
buffer_bytes=s.getsockopt(socket.SOL_SOCKET,socket.SO_RCVBUF)
s.bind(('10.42.2.2',49001))
def socket_drops():
    # This receiver runs in a private CE network namespace. Report the
    # kernel's cumulative per-socket drops separately from sequence gaps.
    with open('/proc/net/udp') as table:
        rows=[line.split() for line in table if line.split()[1].endswith(':%04X' % 49001)]
    assert len(rows)==1
    return int(rows[0][-1])
last=previous=None
count=missing=0
gap=0
start=time.monotonic()
while True:
    data,src=s.recvfrom(1500)
    now=time.monotonic()
    assert src[0]=='10.42.1.2' and len(data)==1200
    seq=struct.unpack_from('!Q',data)[0]
    if previous is not None:
        assert seq>previous
        missing+=seq-previous-1
        gap=max(gap,now-last)
    count+=1
    last,previous=now,seq
    if now-start>=1:
        print(json.dumps(dict(start=start,end=now,count=count,missing=missing,
                              max_gap_ms=gap*1000,sequence=seq,rx_drops=socket_drops(),
                              buffer_bytes=buffer_bytes)),flush=True)
        start=now
        count=missing=0
        gap=0
"""


def report(evidence, *, require_targets=False):
    events = json.loads((evidence / "events.json").read_text())
    rows = list(map(json.loads, (evidence / "traffic.jsonl").read_text().splitlines()))
    if not rows or not events:
        raise ValueError("missing load evidence")
    previous = None
    for row in rows:
        if (not all(math.isfinite(row[k]) for k in ("start", "end", "max_gap_ms"))
                or row["end"] <= row["start"] or row["max_gap_ms"] < 0
                or row["count"] <= 0 or row["missing"] < 0):
            raise ValueError("invalid traffic sample")
        if previous and (row["start"] != previous["end"]
                         or row["sequence"] - previous["sequence"] != row["count"] + row["missing"]):
            raise ValueError("traffic sequence or time discontinuity")
        previous = row
    log = (evidence / "router.log").read_text()
    previous = None
    for i, event in enumerate(events):
        if (event["cycle"] != i or event["pid"] == event["replacement"]
                or not rows[0]["start"] < event["stop"] < event["timeout"] < event["responsive"]
                < event["kill"] < event["restored"] < rows[-1]["start"]
                or (previous and (previous["replacement"] != event["pid"]
                                  or previous["restored"] >= event["stop"]
                                  or previous["version"] + 1 != event["version"]))):
            raise ValueError("invalid recovery event sequence")
        if (f"VPP API responsive again plugin=vpp pid={event['pid']}\n" not in log
                or f"VPP configuration restored plugin=vpp old_pid={event['pid']} pid={event['replacement']} " not in log):
            raise ValueError("missing same-PID recovery or replacement log")
        previous = event
    normal = [r for r in rows if not any(
        r["end"] >= e["stop"] and r["start"] < e["restored"] + 1 for e in events)]
    duration = rows[-1]["end"] - rows[0]["start"]
    received = sum(r["count"] for r in rows)
    summary = {"cycles": len(events), "seconds": duration, "received": received,
               "missing": sum(r["missing"] for r in rows),
               "normal_windows": len(normal), "normal_missing": sum(r["missing"] for r in normal),
               "payload_mbps": received * 9600 / duration / 1e6,
               "max_gap_ms": max(r["max_gap_ms"] for r in rows),
               "stall_ms": [(e["timeout"] - e["stop"]) * 1000 for e in events]}
    if "rx_drops" in rows[-1]:
        summary["receiver_socket_drops"] = rows[-1]["rx_drops"]
    if any("exit_detected" in e for e in events):
        for e in events:
            if not e["kill"] < e.get("exit_detected", 0) <= e["restored"]:
                raise ValueError("invalid exit detection timeline")
            if f"VPP process exit detected plugin=vpp pid={e['pid']}\n" not in log:
                raise ValueError("missing exit detection log")
        summary["exit_detection_upper_ms"] = [(e["exit_detected"] - e["kill"]) * 1000 for e in events]
    if any("before_socket" in e for e in events):
        for e in events:
            if not e["kill"] < e["exited"] <= e["before_socket"] < e["socket_seen"] < e["restored"]:
                raise ValueError("invalid socket replacement timeline")
        summary["restore_upper_ms"] = [(e["restored"] - e["before_socket"]) * 1000 for e in events]
    if "buffer_bytes" in rows[0]:
        summary["receiver_buffer_bytes"] = rows[0]["buffer_bytes"]
        drops = [0] + [r["rx_drops"] for r in rows]
        if any(a > b for a, b in itertools.pairwise(drops)):
            raise ValueError("receiver drop counter decreased")
        summary["normal_socket_drops"] = sum(
            drops[i+1] - drops[i] for i, r in enumerate(rows) if r in normal)
    if require_targets and (not normal or summary["normal_missing"] or summary["max_gap_ms"] > 1000
                            or max(summary["stall_ms"]) > 100
                            or max(summary.get("exit_detection_upper_ms", [0])) > 100
                            or max(summary.get("restore_upper_ms", [0])) > 500):
        raise ValueError(f"recovery targets missed: {summary}")
    return summary


def observe_exit(log, offset, event, stop):
    marker = f"VPP process exit detected plugin=vpp pid={event['pid']}\n".encode()
    with log.open("rb") as stream:
        stream.seek(offset)
        data = b""
        while not stop.is_set():
            data += stream.read()
            if marker in data:
                event["exit_detected"] = time.monotonic()
                return
            data = data[-len(marker):]
            stop.wait(0.002)


def observe_socket(path, inode, event, done):
    while not done.is_set():
        before = time.monotonic()
        try:
            if path.stat().st_ino != inode:
                event["socket_seen"] = time.monotonic()
                return
        except FileNotFoundError:
            pass
        event["before_socket"] = before
        done.wait(0.001)


def main(root, evidence, cycles, period, receive_buffer, downtime, check_metrics=False):
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    lab["map_lab_ports"](nodes)
    vpp = lab["start_vpp"](router_links=True)
    frr = lab["start_frr"]()
    lab["record_environment"](evidence, [root])
    token = lab["prepare"]()
    daemon = lab["start_router"](root)
    log = Path("router.log")
    trace = evidence / "traffic.jsonl"
    events = []

    def spawn(node, code, output, *args):
        return sp.Popen(["nsenter", "-t", str(node.pid), "-n", sys.executable, "-c", code, *args],
                        stdout=output)

    def await_message(marker, offset):
        wait(lambda: marker in log.read_bytes()[offset:], marker, daemon, interval=0.002)
        return time.monotonic()

    def traffic():
        return [json.loads(line) for line in trace.read_text().splitlines()]

    with trace.open("w") as output:
        rx = spawn(nodes[1], receiver, output, str(receive_buffer))
        wait(lambda: "49001" in run("nsenter", "-t", str(nodes[1].pid), "-n", "ss", "-lun"),
             "receiver", rx)
        tx = spawn(nodes[0], sender, sp.DEVNULL)
        wait(lambda: trace.stat().st_size, "routed traffic", tx)
        start = time.monotonic()
        version = None
        for i in range(cycles):
            marker = f"load-{i}"
            current = lab["commit"](token, marker)
            assert version is None or current == version + 1
            version = current
            offset = log.stat().st_size
            event = {"cycle": i, "version": current, "pid": vpp.pid, "stop": time.monotonic()}
            vpp.send_signal(signal.SIGSTOP)
            try:
                event["timeout"] = await_message(b"VPP API response timeout", offset)
                time.sleep(0.2)
            finally:
                vpp.send_signal(signal.SIGCONT)
            event["responsive"] = await_message(b"VPP API responsive again", offset)
            assert vpp.poll() is None
            assert b"VPP configuration restored" not in log.read_bytes()[offset:]
            if check_metrics:
                lab["check_recovery_metrics"](evidence, f"resumed-{i}", i)
            time.sleep(1)
            offset = log.stat().st_size
            api = Path("/run/vpp/api.sock")
            fd = os.open(api, os.O_PATH)
            # Observe the log concurrently: waiting for the next VPP launch
            # before reading it would include startup in the detection time.
            stop = threading.Event()

            watcher = threading.Thread(target=observe_exit, args=(log, offset, event, stop))
            done = threading.Event()
            observer = threading.Thread(target=observe_socket, args=(api, os.fstat(fd).st_ino, event, done))
            watcher.start()
            try:
                event["kill"] = time.monotonic()
                lab["stop_lab_vpp"](vpp, True)
                event["exited"] = time.monotonic()
                if downtime:
                    time.sleep(downtime)
                    assert daemon.poll() is None
                    assert b"VPP configuration restored" not in log.read_bytes()[offset:]
                Path("/run/vpp/cli").unlink(missing_ok=True)
                observer.start()
                event["launch"] = time.monotonic()
                vpp = lab["start_vpp"](router_links=True)
                event["cli"] = time.monotonic()
                event["replacement"] = vpp.pid
                event["restored"] = await_message(b"VPP configuration restored", offset)
            finally:
                stop.set()
                watcher.join()
                done.set()
                if observer.ident is not None:
                    observer.join()
                os.close(fd)
            assert event["before_socket"] < event["socket_seen"] < event["restored"]
            assert "exit_detected" in event
            assert b"VPP process exit detected" in log.read_bytes()[offset:]
            assert f"VPP replacement verified plugin=vpp pid={vpp.pid} ".encode() in log.read_bytes()[offset:]
            assert all(f"ge0-0-{n}" in lab["cli"]("show lcp") for n in (0, 1))
            lab["exercise"](root, token, current, marker)
            if check_metrics:
                lab["check_recovery_metrics"](evidence, f"restored-{i}", i + 1)
            until = start + (i + 1) * period
            while time.monotonic() < until:
                assert all(p.poll() is None for p in [rx, tx, daemon, vpp, *frr])
                time.sleep(0.2)
            rows = traffic()
            assert rows[-1]["end"] > time.monotonic() - 2
            assert rows[-1]["start"] > event["restored"] and rows[-1]["count"] > 1000
            event["rss_kb"] = int(Path(f"/proc/{daemon.pid}/status").read_text().split("VmRSS:")[1].split()[0])
            events.append(event)
            (evidence / "events.json").write_text(json.dumps(events, indent=2))
            print(json.dumps(event), flush=True)
        tx.terminate()
        tx.wait(timeout=3)
        rx.terminate()
        rx.wait(timeout=3)
    rows = traffic()
    summary = report(evidence)
    (evidence / "summary.json").write_text(json.dumps(summary, indent=2))
    print(json.dumps(summary))
    os.close(lock)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path, nargs="?")
    parser.add_argument("--replay", action="store_true")
    parser.add_argument("--require-targets", action="store_true")
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--cycles", type=int, default=10)
    parser.add_argument("--period", type=int, default=60)
    parser.add_argument("--receive-buffer", type=int, default=0, help="receiver buffer request in bytes (0: OS default)")
    parser.add_argument("--downtime", type=int, default=0, help="extra seconds without VPP after each exit")
    parser.add_argument("--check-recovery-metrics", action="store_true")
    args = parser.parse_args()
    if args.replay:
        if args.root or args.check_recovery_metrics:
            parser.error("--replay reads evidence without a package root")
        print(json.dumps(report(args.evidence_dir, require_targets=args.require_targets), indent=2))
        sys.exit(0)
    if not args.root or args.require_targets:
        parser.error("specify a package root or use --replay with optional --require-targets")
    if args.period < 8 + args.downtime or args.cycles < 1 or args.downtime < 0 or args.receive_buffer < 0:
        parser.error("require nonnegative buffer and downtime, at least one cycle and downtime + 8 seconds per cycle")
    main(args.root.resolve(), args.evidence_dir.resolve(), args.cycles, args.period,
         args.receive_buffer, args.downtime, args.check_recovery_metrics)
