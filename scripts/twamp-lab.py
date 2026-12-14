"""TWAMP Light test: two delayed veth paths and deterministic packet loss."""

import os
import socket
import struct
import subprocess as sp
import sys
import time


def stamp():
    return ((time.time_ns() << 32) // 10**9 + (2208988800 << 32)) % (1 << 64)


def run(*args):
    return sp.check_output(args, timeout=12, text=True)


def reflect():
    run("ip", "link", "set", "lo", "up")
    print("ready", flush=True)
    sys.stdin.readline()
    import selectors

    mux = selectors.DefaultSelector()
    for i in (1, 2):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.setsockopt(socket.IPPROTO_IP, 12, 1)  # Linux IP_RECVTTL
        sock.bind((f"192.0.{i}.2", 862))
        mux.register(sock, selectors.EVENT_READ, i)
    print("bound", flush=True)
    seq = [0, 0, 0]
    for _ in range(120):
        events = mux.select(3)
        assert events
        key, _ = events[0]
        sock, i = key.fileobj, key.data
        data, anc, _, peer = sock.recvmsg(2048, 128)
        received = stamp()
        assert len(data) == 41 and peer[0] == f"192.0.{i}.1"
        assert any(
            level == socket.IPPROTO_IP
            and kind == socket.IP_TTL
            and struct.unpack("i", value)[0] == 255
            for level, kind, value in anc
        )
        index = struct.unpack_from("!I", data)[0]
        if i == 1 and index % 5 == 4:
            continue
        reply = struct.pack(
            "!IQH2xQ14s2xB", seq[i], stamp(), 0x1601, received, data[:14], 255
        )
        sock.sendto(reply, peer)
        seq[i] += 1
    assert seq == [0, 48, 60]


if not __debug__:
    sys.exit("assertions required")
if sys.argv[1:] == ["reflect"] and os.getppid() == 1 and os.getpid() != 1:
    reflect()
    sys.exit()
if os.getpid() != 1 or len(sys.argv) != 2:
    sys.exit(
        "use sudo unshare -npf --kill-child --mount-proc python3 twamp-lab.py /path/to/arca"
    )
node = sp.Popen(
    ["unshare", "-n", sys.executable, __file__, "reflect"],
    stdin=sp.PIPE,
    stdout=sp.PIPE,
    text=True,
)
assert node.stdout.readline().strip() == "ready"
args = [sys.argv[1], "monitor", "twamp"]
for i in (1, 2):
    a, b = f"a{i}", f"b{i}"
    run("ip", "link", "add", a, "type", "veth", "peer", "name", b)
    run("ip", "link", "set", b, "netns", str(node.pid))
    run("ip", "addr", "add", f"192.0.{i}.1/30", "dev", a)
    run("ip", "link", "set", a, "up")
    ns = ["nsenter", "-t", str(node.pid), "-n"]
    run(*ns, "ip", "addr", "add", f"192.0.{i}.2/30", "dev", b)
    run(*ns, "ip", "link", "set", b, "up")
    run(
        "tc",
        "qdisc",
        "add",
        "dev",
        a,
        "root",
        "netem",
        "delay",
        "20ms" if i == 1 else "3ms",
        "1ms",
    )
    if i == 2:
        args.append("alternate")
    args.extend(
        [f"192.0.{i}.2:862", "source" if i == 1 else "alternate-source", f"192.0.{i}.1"]
    )
node.stdin.write("go\n")
node.stdin.flush()
assert node.stdout.readline().strip() == "bound"
output = run(*args, "count", "20", "interval", "30ms", "timeout", "200ms")
print(output)
assert node.wait(timeout=5) == 0
assert output.count("received 16/20 loss 20.00%") == 3
assert output.count("received 20/20 loss 0.00%") == 3
assert output.count("Recommendation: primary") == 2
assert output.count("Recommendation: alternate (sustained improvement)") == 1
