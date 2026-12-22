"""Verify disposable VPP heap backing and count echoes at both CE endpoints."""

import json
import time
from contextlib import contextmanager
from pathlib import Path


def fields(text, keys):
    values = {parts[0].rstrip(":"): int(parts[1]) for line in text.splitlines()
              if (parts := line.split()) and parts[0].rstrip(":") in keys}
    return {key: values[key] for key in keys}


def rules(af, first, last):
    source, connected = (("10.42.1.2", "10.42.2.2") if af == 4 else ("2001:db8:1::2", "2001:db8:2::2"))
    for pref, target in ((100, connected), (102, last), (104, first)):
        yield pref, source, str(target)
        yield pref + 1, str(target), source


def ipv4(text, section, keys):
    header, values = [s.split()[1:] for s in text.splitlines() if s.startswith(section + ":")]
    data = dict(zip(header, values, strict=True))
    return {key: int(data[key]) for key in keys}


def snapshot(run, pid):
    row = {"at": time.time(), "pid": pid}
    row["memory"] = fields(Path("/proc/meminfo").read_text(),
                           ("HugePages_Total", "HugePages_Free", "HugePages_Rsvd", "Hugepagesize", "MemAvailable"))
    row["vpp"] = fields(Path(f"/proc/{pid}/status").read_text(), ("HugetlbPages", "VmRSS"))
    for ce, keys in (("ce1", ("Icmp6OutEchos", "Icmp6InEchoReplies")),
                     ("ce2", ("Icmp6InEchos", "Icmp6OutEchoReplies"))):
        row.update(fields(run("ip", "netns", "exec", ce, "cat", "/proc/net/snmp6"), keys))
        keys4 = ("OutEchos", "InEchoReps") if ce == "ce1" else ("InEchos", "OutEchoReps")
        row.update(ipv4(run("ip", "netns", "exec", ce, "cat", "/proc/net/snmp"), "Icmp", keys4))
    row.update(ipv4(Path("/proc/net/snmp").read_text(), "Ip", ("ForwDatagrams",)))
    row.update(fields(Path("/proc/net/snmp6").read_text(), ("Ip6OutForwDatagrams",)))
    row["rules"] = run("ip", "-6", "rule", "show")
    row["rules4"] = run("ip", "-4", "rule", "show")
    return row


@contextmanager
def observe(path, row, run):
    mode = Path("/mnt/packages/heap-mode")
    if not mode.exists():
        yield
        return
    row["heap_mode"] = mode.read_text().strip()
    pid = row["pids"]["vpp"]
    before = snapshot(run, pid)
    (path / "heap-start.json").write_text(json.dumps(before))
    try:
        yield
    finally:
        (path / "heap-end.json").write_text(json.dumps(snapshot(run, pid)))


def compare(before, after, row):
    mode = row["heap_mode"]
    if (mode not in ("default", "hugetlb") or "dump_delay" not in row
            or not row["started"] <= before["at"] < row["batches"][0][1]
            < row["trace_end"] <= after["at"] <= row["end"]):
        raise ValueError("invalid heap comparison")
    for point in (before, after):
        mem = point["memory"]
        total = 512 if mode == "hugetlb" else 0
        if (point["pid"] != row["pids"]["vpp"] or mem["Hugepagesize"] != 2048
                or mem["HugePages_Total"] != total or mem["HugePages_Free"] != 0
                or mem["HugePages_Rsvd"] != 0 or point["vpp"]["HugetlbPages"] != total*2048):
            raise ValueError("unexpected VPP HugeTLB backing")
    result = {"mode": mode, "before_kib": before["vpp"]["HugetlbPages"],
              "after_kib": after["vpp"]["HugetlbPages"], "duplicates": False, "forwarded": False}
    for family, keys in (
            ("ipv4", ("OutEchos", "InEchos", "OutEchoReps", "InEchoReps", "ForwDatagrams")),
            ("ipv6", ("Icmp6OutEchos", "Icmp6InEchos", "Icmp6OutEchoReplies", "Icmp6InEchoReplies",
                      "Ip6OutForwDatagrams"))):
        delta = {k: after[k]-before[k] for k in keys}
        sent, received, answered, returned, forwarded = (delta[k] for k in keys)
        if min(delta.values()) < 0 or min(sent, received, answered, returned) < 3:
            raise ValueError(f"invalid {family} probe counters")
        result[family] = delta
        result["duplicates"] |= received > sent or answered > received or returned > answered
        result["forwarded"] |= forwarded > 0
    return result


def report(path, row, destination, count):
    before, after = (json.loads((path / f"heap-{when}.json").read_text()) for when in ("start", "end"))
    for point in (before, after):
        for af, key in ((4, "rules4"), (6, "rules")):
            actual = {" ".join(line.split()) for line in point[key].splitlines()}
            for pref, src, dst in rules(af, destination(af, 0), destination(af, count-1)):
                if f"{pref}: from {src} to {dst} blackhole" not in actual:
                    raise ValueError(f"missing IPv{af} probe guard {pref}")
    return compare(before, after, row)
