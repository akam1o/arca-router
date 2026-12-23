"""Check that dual-stack replay rejects wrong hops and incomplete withdrawals."""

import gzip
import hashlib
import io
import json
import runpy
import socket
import struct
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

lab = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/bgp-scale-lab.py")
)
zebra_lab = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/zebra-memory-lab.py"))
recovery = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp-recovery-lab.py"))
links = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp_zebra.py"))
detection = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp_detection.py"))
soak = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp-soak-lab.py"))
guest = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/package-bgp-recovery.py"))


def snapshot(family):
    rib, kernel = {}, []
    bits = 32 if family == 4 else 128
    rewrite = "020000000002020000000102" + ("0800" if family == 4 else "86dd")
    fib = "10.42.2.0/24\n" if family == 4 else "2001:db8:2::/64\n"
    for i in range(2):
        dst = str(lab["destination"](family, i))
        hop = lab["edge"](family, 2 + i)
        key = f"{dst}/{bits}"
        rib[key] = [
            {
                "selected": True,
                "installed": True,
                "protocol": "bgp",
                "nexthops": [
                    {"ip": hop, "interfaceName": "ge0-0-1", "active": True, "fib": True}
                ],
            }
        ]
        kernel.append({"dst": dst, "gateway": hop, "dev": "ge0-0-1"})
        fib += f"{key}\n  buckets:1 uRPF:1\n  ipv{family} via {hop} host-link2: mtu:1500 {rewrite}\n"
    return {"zebra": json.dumps(rib), "linux": json.dumps(kernel), "vpp": fib}


class GuestBurst(unittest.TestCase):
    def test_pacing(self):
        levels = guest["burst"]["levels"]
        self.assertEqual(levels(250000, 250000, 0), [250000])
        self.assertEqual(levels(0, 250000, 0), [0])
        self.assertEqual(levels(30000, 30000, 500), [10000, 20000, 30000])
        self.assertEqual(levels(0, 30000, 1000), [20000, 10000, 0])
        for args in [(0, 250000, 10), (1, 250000, 500), (0, 250001, 500)]:
            with self.assertRaises(ValueError):
                levels(*args)

    def test_send(self):
        peers = [Mock(stdin=io.StringIO(), stdout=io.StringIO("10000\n20000\n")) for _ in range(2)]
        row = dict(pace_ms=500, per_family=20000)
        with patch("time.sleep") as sleep:
            guest["burst"]["send"](row, peers, 20000)
            sleep.assert_called_once_with(0.5)
        for peer in peers:
            self.assertEqual(peer.stdin.getvalue(), "10000\n20000\n")
        with self.assertRaises(RuntimeError):
            guest["burst"]["send"](row, peers, 20000)

    def test_socket_timeline(self):
        profile = guest["burst"]["profile"]
        row = dict(pace_ms=500, per_family=20000, started=99, received=102, end=104,
                   batches=[[10000, 100, 100.5], [20000, 101, 101.5]],
                   clock_offset=90, clock_drift=0, trace_end=103,
                   before={"vpp": dict(inode=23, drops=1, effective_bytes=250)}, after={"vpp": dict(inode=24, drops=2)})
        samples = [[9.5, 0, 1, 23], [11, 200, 6, 23], [12, 100, 0, 24], [13, 0, 2, 24]]
        result = profile(row, samples, lab, 20000)
        self.assertEqual(result["minimum_drops"], 7)
        self.assertEqual(result["changes"], 1)
        self.assertEqual(result["first_change_ms"], 2000)
        self.assertEqual(result["first_drop_ms"], 1000)
        self.assertEqual(result["exchanges"], [dict(old_inode=23, last_seen_ms=1000,
                                                    last_bytes=200, last_drops=6,
                                                    new_inode=24, first_seen_ms=2000)])
        self.assertEqual(result["max_sample_gap_ms"], 1500)
        self.assertEqual(result["original_peak_pct"], 80)
        samples[2][1] = 400
        result = profile(row, samples, lab, 20000)
        self.assertEqual((result["original_peak_bytes"], result["peak_bytes"]), (200, 400))
        replaced = [[t, size, d, 24] for t, size, d, _ in samples]
        self.assertIsNone(profile(row, replaced, lab, 20000)["original_peak_pct"])
        for bad in [dict(row, clock_drift=1), dict(row, batches=row["batches"][:1]),
                    dict(row, batches=[[10000, 100, 100.9], [20000, 101, 101.5]])]:
            with self.assertRaises(ValueError):
                profile(bad, samples, lab, 20000)
        for bad in [samples[1:], samples[:-2], samples[::-1]]:
            with self.assertRaises(ValueError):
                profile(row, bad, lab, 20000)

    def test_probe_timeline(self):
        traffic = guest["burst"]["traffic"]
        addr = "2001:db8:2::2"
        text = "".join(f"[{t}] 64 bytes from {addr}: icmp_seq={i} ttl=63 time=1.5 ms\n"
                       for t, i in [(10.1, 4), (10.2, 5), (10.3, 6), (12.4, 8)])
        text += "8 packets transmitted, 4 received, 50% packet loss"
        result = traffic(text, addr, 10, 12.5, False)
        self.assertEqual(result["third_ms"], 300)
        self.assertIsNone(result["stable_third_ms"])
        resumed = text.replace("8 packets transmitted, 4 received,",
                               f"[12.5] 64 bytes from {addr}: icmp_seq=9 ttl=63 time=1 ms\n"
                               f"[12.6] 64 bytes from {addr}: icmp_seq=10 ttl=63 time=1 ms\n"
                               "10 packets transmitted, 6 received,")
        self.assertEqual(traffic(resumed, addr, 10, 13, False)["stable_third_ms"], 2600)
        self.assertEqual(result["missing"], 1)
        self.assertEqual(result["max_gap_ms"], 2100)
        self.assertEqual(traffic(text, addr, 10.2, 12.5, True)["missing"], 4)
        for bad in [text.replace("ttl=63", "ttl=64"), text.replace("seq=6", "seq=5"),
                    text.replace("4 received", "3 received"), text.replace("seq=6", "seq=7")]:
            with self.assertRaises(ValueError):
                traffic(bad, addr, 10, 12.5, False)


    def test_loopback_timestamps(self):
        traffic = guest["burst"]["traffic"]
        text = "".join(f"[{t}] 64 bytes from 127.0.0.1: icmp_seq={i} ttl=64 time=0.1 ms\n"
                       for i, t in enumerate(["1.0", "2.1", "2.1", "2.3"], 1))
        text += "4 packets transmitted, 4 received, 0% packet loss"
        timeline = []
        stats = traffic(text, "127.0.0.1", 2, 2.4, True, timeline)
        self.assertEqual(stats["missing"], 0)
        self.assertEqual(timeline, [(2.1, 2.3)])
        for bad in (text.replace("ttl=64", "ttl=63"), text.replace("2.3", "2.0"),
                    text.replace("seq=3", "seq=2")):
            with self.assertRaises(ValueError):
                traffic(bad, "127.0.0.1", 2, 2.4, True)


class GuestLiveness(unittest.TestCase):
    live = guest["live"]

    def setUp(self):
        self.links = {}
        self.data = dict(mode="observe", peers={}, pings={}, start=2, end=3)
        for i in (1, 2):
            mac = f"02:fe:00:00:01:0{i}"
            self.links[str(i)] = dict(link=f"02:00:00:00:01:0{i}", edge=f"02:00:00:00:00:0{i}",
                                      vpp=mac, gateways=[mac, mac])
        for af, addr in ((4, "10.42.2.2"), (6, "2001:db8:2::2")):
            self.data["peers"][str(af)] = dict(at=1, family=af, port=33000, timers=[])
            self.data["pings"][str(af)] = "".join(
                f"64 bytes from {addr}: icmp_seq={i} ttl=63 time=1 ms\n" for i in (1, 2, 3)
            ) + "3 packets transmitted, 3 received, 0% packet loss"

    def test_gateway_mismatch(self):
        self.live["check_links"](self.links)
        for key in ("link", "edge", "vpp", "gateways"):
            bad = dict(self.links)
            bad["1"] = dict(bad["1"], **{key: "02:fe:d1:35:48:70"})
            with self.assertRaises(ValueError):
                self.live["check_links"](bad)

    def test_preflight(self):
        check = self.live["check_preflight"]
        check(self.data, "observe")
        self.data["mode"] = "keepalive"
        with self.assertRaises(ValueError):
            check(self.data, "keepalive")
        for peer in self.data["peers"].values():
            peer["timers"] = [10, 3, 4]
        check(self.data, "keepalive")
        self.data["pings"]["6"] = self.data["pings"]["6"].replace("seq=3", "seq=2")
        with self.assertRaises(ValueError):
            check(self.data, "keepalive")

    def test_original_tcp_tuple(self):
        row = dict(at=5, ce="ESTAB 0 0 [2001:db8:2::2]:33000 [2001:db8:2::1]:179",
                   router="FIN-WAIT-1 0 1 [2001:db8:2::1]:179 [2001:db8:2::2]:33000",
                   bgp=json.dumps({"ipv6Unicast": {"peers": {"2001:db8:2::2": {"state": "Idle"}}}}))
        rows = [row, dict(row, at=5.5), dict(row, at=6, bgp=row["bgp"].replace("Idle", "Established"))]
        self.assertEqual(self.live["pending"](rows, 6, 33000),
                         dict(stale_samples=2, fin_wait_samples=2, observed_span_ms=500))
        self.assertEqual(self.live["pending"](rows, 6, 33001)["stale_samples"], 0)

    def test_disconnect_order(self):
        state = dict(liveness="observe", before=dict(started=4), fault=5, replacement=6, after=dict(started=12))
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            for stage, offset in (("initial", 0), ("replacement", 8)):
                (path / f"{stage}-mac.json").write_text(json.dumps(self.links))
                (path / stage).mkdir()
                for peer in self.data["peers"].values():
                    peer["at"] += offset
                (path / stage / "preflight.json").write_text(json.dumps(dict(self.data, start=2+offset, end=3+offset)))
            event = dict(at=7, code=1, error="ConnectionError")
            for change in ({}, {"at": 5}, {"at": 9}, {"code": 0}, {"error": "TimeoutError"}):
                row = dict(at=8, fault=5, closed={"4": event, "6": dict(event, **change)})
                (path / "disconnect.jsonl").write_text(json.dumps(row))
                if change:
                    with self.assertRaises(ValueError):
                        self.live["report"](path, state)
                else:
                    self.assertEqual(self.live["report"](path, state)["6"]["closed_ms"], 2000)


class GuestHeap(unittest.TestCase):
    heap = guest["heap"]

    def test_streaming_kernel_array(self):
        rows = lab["linux_rows"]
        self.assertEqual(list(rows(" \n[ ]\n")), [])
        self.assertEqual(list(rows('[{"n": 1},\n  {"s": "a,b"} ]')), [{"n": 1}, {"s": "a,b"}])
        for bad in ("{}", "[{},]", "[{} {}]", "[{}] 1", "[", "[1]", "[{}"):
            with self.assertRaises(ValueError):
                list(rows(bad))

    def test_incremental_dump_roundtrip(self):
        data = {'zebra:"net"': "π\n" * 65000, "vpp": "a\tb", "linux": "[]"}
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "dump.gz"
            for multiline in (False, True):
                lab["save_tables"](path, data, multiline=multiline)
                self.assertEqual(lab["load_tables"](path), data)
                with gzip.open(path) as f:
                    self.assertEqual(json.load(f), data)
            for text in ('{\n"x":"1"\n,"x":"2"\n}', '{\n"x":"1"\n', '{\n"x":"1"\n"y":"2"\n}'):
                with gzip.open(path, "wt") as f:
                    f.write(text)
                with self.assertRaises(ValueError):
                    lab["load_tables"](path)

    def test_echo_sources(self):
        text = "Ip: Forwarding ForwDatagrams\nIp: 1 20\nIcmp: InEchos InEchoReps\nIcmp: 3 4\n"
        self.assertEqual(self.heap["ipv4"](text, "Icmp", ("InEchoReps",)), {"InEchoReps": 4})
        self.assertEqual(self.heap["fields"]("VmRSS: 20 kB\nHugetlbPages: 1024 kB", ["VmRSS"]), {"VmRSS": 20})
        with self.assertRaises(KeyError):
            self.heap["ipv4"](text, "Icmp", ("OutEchos",))

    def test_reservation_and_duplicate_detection(self):
        compare = self.heap["compare"]
        mem = dict(Hugepagesize=2048, HugePages_Total=512, HugePages_Free=0, HugePages_Rsvd=0)
        before = dict(at=2, pid=22, memory=mem, vpp=dict(HugetlbPages=1048576),
                      InEchos=0, OutEchos=0, OutEchoReps=0, InEchoReps=0, ForwDatagrams=0,
                      Icmp6OutEchos=0, Icmp6InEchos=0, Icmp6OutEchoReplies=0,
                      Icmp6InEchoReplies=0, Ip6OutForwDatagrams=0)
        after = dict(before, at=8, InEchos=10, OutEchos=12, OutEchoReps=10, InEchoReps=10,
                     Icmp6OutEchos=12, Icmp6InEchos=10, Icmp6OutEchoReplies=10, Icmp6InEchoReplies=10)
        row = dict(heap_mode="hugetlb", started=1, batches=[[250000, 3, 4]], trace_end=7, end=9,
                   dump_delay=0, pids={"vpp": 22})
        self.assertFalse(compare(before, after, row)["duplicates"])
        dup = compare(before, dict(after, Icmp6InEchoReplies=20, Ip6OutForwDatagrams=10), row)
        self.assertTrue(dup["duplicates"])
        self.assertTrue(dup["forwarded"])
        for bad in (dict(before, pid=23), dict(before, at=4), dict(before, InEchos=12),
                    dict(before, vpp=dict(HugetlbPages=0)), dict(before, memory=dict(mem, HugePages_Free=1))):
            with self.assertRaises(ValueError):
                compare(bad, after, row)

    def test_probe_rules(self):
        for family in (4, 6):
            targets = [lab["destination"](family, i) for i in (0, 249999)]
            rules = list(self.heap["rules"](family, *targets))
            self.assertEqual([pref for pref, _, _ in rules], list(range(100, 106)))
            for forward, reverse in zip(rules[::2], rules[1::2]):
                self.assertEqual(forward[1:], reverse[:0:-1])


class GuestCPUProfile(unittest.TestCase):
    profile = guest["burst"]["profile_lab"]

    def test_perf_frames(self):
        text = (" 42 100.021:\n\tabcdef clear_page_rep ([kernel.kallsyms])\n"
                "\t1234 clib_mem_heap_realloc_aligned (/lib/libvppinfra.so)\n\n"
                " 42 100.031: 1234 [unknown] ([unknown])\n")
        samples = self.profile["parse"](text, 42)
        self.assertEqual(samples[0], [100.021, [("[kernel.kallsyms]", "clear_page_rep"),
                                                ("libvppinfra.so", "clib_mem_heap_realloc_aligned")]])
        self.assertEqual(samples[1], [100.031, [("[unknown]", "[unknown]")]])
        no_stack = "42 100.021:\n42 100.031: 1234 f (lib.so)\n"
        flat = self.profile["parse"]("42 100.021: abc f (lib.so)\n42 100.031: abc f (lib.so)", 42)
        self.assertEqual(self.profile["parse"](no_stack, 42, flat=flat), flat)
        with self.assertRaises(ValueError):
            self.profile["parse"](no_stack, 42, flat=flat[::-1])
        for bad in ("", text.replace("42", "43"), text+"42 101.0:\n", text.replace("abcdef", "?")):
            with self.assertRaises(ValueError):
                self.profile["parse"](bad, 42)

    def test_window_counts_and_replay(self):
        row = dict(started=100, batches=[[250000, 101, 102]], trace_end=106, end=107,
                   clock_offset=90, dump_start=105, pids={"vpp": 42})
        scheduler = {"load": dict(start_ms=1000, gap_ms=2000)}
        frames = [["kernel", "clear_page_rep"], ["kernel", "handle_mm_fault"],
                  ["vpp", "clib_mem_heap_realloc_aligned"], ["kernel", "handle_mm_fault"]]
        cpu = dict(pid=42, samples=[[10.5, frames], [12, frames], [14, frames], [16, frames]])
        data = dict(pid=42, samples=[[101], [102], [104], [106]],
                    memory=[[0, 0, 0, 0, 8], [1, 2, 3, 4, 7], [4, 5, 6, 7, 6], [5, 6, 7, 8, 5]])
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)

            def replay():
                for key, payload in (("cpu", cpu), ("sched", data)):
                    with gzip.open(path / f"{key}.json.gz", "wt") as stream:
                        json.dump(payload, stream)
                return self.profile["report"](path, row, scheduler)

            report = replay()
            self.assertEqual(report["pre_audit"]["count"], 2)
            load = report["load"]
            self.assertEqual(load["count"], 1)
            self.assertEqual(load["clear_during_realloc"], 1)
            self.assertEqual(load["fault_paths"]["handle_mm_fault"], 1)
            self.assertEqual(load["vm"]["direct_scan"], 3)
            self.assertEqual(load["vm"]["min_free_pages"], 6)
            for bad in (dict(pid=123), dict(samples=cpu["samples"][1:]),
                        dict(samples=cpu["samples"][:-1]), dict(samples=cpu["samples"][::-1])):
                with patch.dict(cpu, bad), self.assertRaises(ValueError):
                    replay()
            with patch.dict(data, memory=[]), self.assertRaises(ValueError):
                replay()


class GuestScheduler(unittest.TestCase):
    def setUp(self):
        self.row = dict(batches=[[250000, 1, 2]], started=0, received=2, replies=3, per_family=250000,
                        pace_ms=0, dual_connected=True, dump_delay=15, dump_start=18, trace_end=20,
                        end=21, pids={"vpp": 22})
        self.times = {"connected": [(1, 2), (2, 4), (4, 5), (17, 19), (19, 19.5)],
                      "connected6": [(1.2, 2.8)], "control": [(1.3, 1.4), (4, 4.2)]}
        self.data = dict(pid=22, hz=100, samples=[
            [i, i*900000000, i*50000000, i*2, i*50, i*40, i*3, 0] for i in range(21)])

    def summarize(self):
        return guest["burst"]["stall"]["summarize"](self.data, self.row, self.times)

    def test_bracket_and_separate_windows(self):
        result = self.summarize()
        self.assertEqual(result["load"]["target"], "connected6")
        self.assertEqual(result["load"]["gap_ms"], 1600)
        self.assertEqual(result["load"]["control_ms"], 100)
        self.assertEqual(result["load"]["main"], dict(span_ms=2000, run_ms=1800, wait_ms=100,
                         slices=4, sample_gap_ms=1000, user_ms=1000, system_ms=800,
                         minor_faults=6, major_faults=0))
        self.assertEqual(result["hold"]["gap_ms"], 1000)
        self.assertEqual(result["boundary"]["gap_ms"], 2000)
        self.assertEqual(result["audit"]["gap_ms"], 500)
        self.assertIsNone(result["audit"]["control_ms"])

    def test_withdrawal_and_early_format(self):
        del self.row["replies"], self.data["hz"]
        self.row.update(per_family=0, dump_delay=0, dump_start=2)
        self.data["samples"] = [r[:4] for r in self.data["samples"]]
        result = self.summarize()
        self.assertNotIn("hold", result)
        self.assertNotIn("system_ms", result["load"]["main"])

    def test_reject_inconsistent_evidence(self):
        for key, val in (("dump_start", 17), ("dump_delay", 5), ("pace_ms", 500), ("replies", 1)):
            with patch.dict(self.row, {key: val}), self.assertRaises(ValueError):
                self.summarize()
        rows = self.data["samples"]
        for change in (dict(pid=23), dict(hz=0), dict(samples=rows[2:]), dict(samples=rows[:-2]),
                       dict(samples=rows[:5]+rows[4:])):
            with patch.dict(self.data, change), self.assertRaises(ValueError):
                self.summarize()
        rows[8][2] = 0
        with self.assertRaises(ValueError):
            self.summarize()


class PackagedRecovery(unittest.TestCase):
    def test_guest_learned_replies(self):
        addr = lab["destination"](4, 249999)
        text = "".join(f"64 bytes from {addr}: icmp_seq={i} ttl=63 time=1 ms\n" for i in range(1, 4))
        text += "3 packets transmitted, 3 received, 0% packet loss"
        guest["check_replies"](text, 4)
        for bad in (text.replace("ttl=63", "ttl=64"), text.replace("seq=2", "seq=1"),
                    text.replace(str(addr), "10.42.2.2")):
            with self.assertRaises(ValueError):
                guest["check_replies"](bad, 4)

    def test_guest_rewrite_is_distinct(self):
        for af in (4, 6):
            data = snapshot(af)
            with self.assertRaisesRegex(ValueError, "VPP path"):
                lab["verify"](data, af, 2, mac_pair=guest["MAC_PAIR"])
            data["vpp"] = data["vpp"].replace(lab["LAB_MAC_PAIR"], guest["MAC_PAIR"])
            lab["verify"](data, af, 2, mac_pair=guest["MAC_PAIR"])
            with self.assertRaisesRegex(ValueError, "VPP path"):
                lab["verify"](data, af, 2)
            with self.assertRaisesRegex(ValueError, "Ethernet"):
                lab["verify"](data, af, 2, mac_pair=".*")

    def test_systemd_recovery_sequence(self):
        def stage(start, vpp, count):
            def sockets():
                return {k: dict(drops=0, inode=i, effective_bytes=16 << 20 if k == "vpp" else 180000000)
                        for k, i in (("zebra", 30), ("vpp", vpp + 50))}
            return dict(started=start, replies=start+1, metrics_observed=start+2, end=start+3,
                        pids=dict(vpp=vpp, routerd=20, zebra=21, bgpd=22), per_family=count,
                        before=sockets(), after=sockets())
        state = dict(before=stage(1, 10, 250000), fault=5, replacement=6, zebra_request=90000000, wait_links=False,
                     cpus=2, rmem_max=8388608,
                     after=stage(7, 11, 250000), withdraw=stage(11, 11, 0))
        check = guest["validate_sequence"]
        self.assertEqual(check(state), dict(changed=["vpp"], both_replies_s=3, issues=[]))
        for bad in (dict(state, replacement=8), dict(state, zebra_request=167772160), dict(state, wait_links=True),
                    dict(state, after=stage(7, 10, 250000)),
                    dict(state, withdraw=stage(11, 11, 250000))):
            with self.assertRaises(ValueError):
                check(bad)
        state["before"]["pids"]["zebra"] = 25
        state["after"]["after"]["vpp"]["drops"] = 1
        self.assertEqual(check(state)["issues"], ["zebra replaced", "after: vpp socket loss or replacement",
                                                  "socket changed before withdrawal"])


class RecoverySoak(unittest.TestCase):
    def test_retiring_socket(self):
        previous = dict(end=1, after={"zebra": dict(inode=23, drops=2)})
        rows = [[2, 23, 100, 2], [4, 23, 900, 8], [5, 23, 10, 8]]
        cycle = dict(fault=3, ready=6, retiring_zebra=rows)
        report = soak["retiring_report"](previous, cycle)
        self.assertEqual((report["drops"], report["peak_bytes"]), (6, 900))
        for bad in ([], rows[1:], rows[:1], rows[:2] + [[5, 24, 10, 8]], rows[:2] + [[5, 23, 10, 7]]):
            with self.assertRaises(ValueError):
                soak["retiring_report"](previous, dict(cycle, retiring_zebra=bad))

    def test_zebra_capacity_each_launch(self):
        sock = {"zebra": {"effective_bytes": 320 << 20}}
        cycle = dict(zebra_args=["zebra", "-s", str(160 << 20)], before=sock, after=sock)
        check = soak["check_zebra_capacity"]
        check(cycle, "160m")
        for mode in ("default", "128m"):
            with self.assertRaises(ValueError):
                check(cycle, mode)
        with self.assertRaises(ValueError):
            check(dict(cycle, after={"zebra": {"effective_bytes": 8 << 20}}), "160m")

    def test_restart_requires_routerd_continuity_and_order(self):
        old = {"vpp": 1, "routerd": 2, "bgpd": 3, "zebra": 4, "staticd": 5}
        new = dict(old, vpp=6, bgpd=7, zebra=8, staticd=9)
        cycle = dict(pids=new, exit=-9, stopped={"bgpd": 0, "staticd": 0, "zebra": 0},
                     fault=2, frr_stopped=3, vpp_restored=4, ready=5, audit={"started": 6})
        log = "VPP configuration restored plugin=vpp old_pid=1 pid=6 vnis=0"
        previous = dict(pids=old, end=1)
        soak["validate_cycle"](previous, cycle, log)
        for bad in (dict(cycle, pids=dict(new, routerd=10)), dict(cycle, frr_stopped=4),
                    dict(cycle, pids=dict(new, zebra=4)), dict(cycle, exit=0),
                    dict(cycle, stopped=dict(cycle["stopped"], bgpd=255))):
            with self.assertRaises(ValueError):
                soak["validate_cycle"](previous, bad, log)
        with self.assertRaisesRegex(ValueError, "replay"):
            soak["validate_cycle"](previous, cycle, "")

    @staticmethod
    def sample(t, gc):
        metrics = {"arca_routerd_go_gc_cycles_total": gc, "arca_routerd_go_goroutines": 49,
                   "arca_routerd_go_heap_live_bytes": (66 if gc == 1 else 3) << 20,
                   "arca_router_vpp_process_exits_total": 1, "arca_router_vpp_replay_successes_total": 1,
                   "arca_router_vpp_replay_failures_total": 2, "arca_router_vpp_netlink_replacements_total": 3,
                   "arca_router_zebra_process_changes_total": 1,
                   "arca_router_zebra_netlink_candidate_observed_drops_total": 77,
                   "arca_router_vpp_netlink_observed_drops_total": 0}
        for af in (4, 6):
            for name, value in (("configured_peers", 1), ("available", 1), ("established_peers", 1),
                                ("received_prefixes", 250000), ("last_success_timestamp_seconds", t)):
                metrics[f'arca_router_frr_bgp_{name}{{family="ipv{af}"}}'] = value
        return dict(at=t, pid=42, fd=22, rss_kib=40960, metrics=metrics)

    def test_soak_fresh_samples(self):
        cycle = dict(pids={"routerd": 42}, checkpoint={"at": 10}, end=22, index=1)
        rows = [self.sample(11, 1), self.sample(16, 1), self.sample(21, 3)]
        report = soak["hold_report"](rows, cycle, 10)
        self.assertEqual(report["heap_mib"], 3)
        self.assertEqual(report["fresh_heap_samples"], 1)
        self.assertEqual(report["candidate_drops_total"], 77)
        with self.assertRaisesRegex(ValueError, "counter reset"):
            soak["hold_report"](rows, cycle, 10, {"arca_routerd_go_gc_cycles_total": 2})
        self.assertIsNone(soak["hold_report"](rows[:2] + [self.sample(21, 1)], cycle, 10)["heap_mib"])
        for bad in (rows[:-1], rows[:2] + [self.sample(21, 0)], [rows[0], dict(rows[1], pid=43), rows[2]]):
            with self.assertRaises(ValueError):
                soak["hold_report"](bad, cycle, 10)
        rows[1]["metrics"]['arca_router_frr_bgp_received_prefixes{family="ipv6"}'] = 249999
        with self.assertRaisesRegex(ValueError, "received_prefixes"):
            soak["hold_report"](rows, cycle, 10)

    def test_short_lived_socket_drop_lower_bound(self):
        trace = {"before": {"inode": 10, "drops": 5}, "after": {"inode": 12, "drops": 0},
                 "samples": [(1, 0, 9, 10), (2, 0, 8, 11), (3, 0, 10, 11), (4, 0, 0, 12)]}
        self.assertEqual(lab["netlink_loss_counts"](trace), (10, 2, 14))


class RecoveryDetection(unittest.TestCase):
    @staticmethod
    def sample(t, state="ok"):
        metrics = dict(vpp_process_exits_total=0, vpp_replay_successes_total=0,
                       zebra_process_changes_total=int(t >= 21), zebra_netlink_candidate_observed_drops_total=0,
                       zebra_process_observed=1, zebra_netlink_candidate_available=1,
                       zebra_checked_timestamp_seconds=t)
        for dst in (*detection["DESTINATIONS"], detection["TEST_IP"]):
            label = f'destination="{dst}"'
            status = state if dst == detection["TEST_IP"] else "ok"
            metrics[f"route_watch_checked_timestamp_seconds{{{label}}}"] = t - t % 5
            for name in ("ok", "pending", "mismatch", "unavailable"):
                metrics[f'route_watch_state{{{label},state="{name}"}}'] = int(name == status)
            for name in detection["SOURCES"]:
                metrics[f'route_watch_prefix_available{{{label},source="{name}"}}'] = 1
            for pair in ("zebra_linux", "zebra_vpp", "linux_vpp"):
                metrics[f'route_watch_prefix_equal{{{label},pair="{pair}"}}'] = int(
                    status == "ok" or pair == "zebra_linux")
        return dict(start=t, end=t+0.1, cpu=t/10, rss=2**20, metrics=metrics)

    def test_detection_timing(self):
        rows = [self.sample(t) for t in range(5, 26)]
        state = dict(fault=19.9, detection="current")
        result = detection["summarize"](rows, state)
        self.assertEqual(result["idle_cpu_pct"], 10)
        self.assertEqual(result["signals_ms"]["zebra_process_changes_total"], 1200)
        self.assertEqual(result["routes"]["10.42.2.2"]["idle_checks"], 3)
        pairs = [dict(row, metrics={k: v for k, v in row["metrics"].items() if not k.startswith("zebra_")})
                 for row in rows]
        self.assertEqual(detection["summarize"](pairs, dict(state, detection="pairs"))["signals_ms"], {})
        with self.assertRaisesRegex(ValueError, "mode"):
            detection["summarize"](pairs, dict(state, detection="baseline"))
        for bad in (rows[10:], rows[::-1], rows[:10]):
            with self.assertRaises(ValueError):
                detection["summarize"](bad, state)
        rows[-1]["metrics"]["zebra_process_changes_total"] = 0
        with self.assertRaisesRegex(ValueError, "counter"):
            detection["summarize"](rows, state)

    def test_scrape_resources(self):
        rows = [dict(self.sample(t), rss_kib=dict(RssAnon=t*1024, RssFile=1024, RssShmem=0),
                     runtime=dict(heap_live_bytes=2**20, gc_cycles_total=3)) for t in (5, 8)]
        check = detection["resources"]
        self.assertEqual(check(rows, 2500)["anon_growth_mib"], 3)
        self.assertEqual(check(rows, 2500)["gc_cycles"], 0)
        with self.assertRaisesRegex(ValueError, "interval"):
            check([rows[0], dict(rows[1], start=6)], 2500)
        rows[-1]["runtime"]["gc_cycles_total"] = 0
        with self.assertRaisesRegex(ValueError, "runtime"):
            check(rows, 2500)
        del rows[0]["rss_kib"]["RssAnon"]
        with self.assertRaisesRegex(ValueError, "resident"):
            check(rows, 2500)

    def test_missing_source_not_a_mismatch(self):
        metrics = self.sample(10, "unavailable")["metrics"]
        dst = detection["TEST_IP"]
        metrics[f'route_watch_prefix_available{{destination="{dst}",source="vpp"}}'] = 0
        with self.assertRaisesRegex(ValueError, "unavailable"):
            detection["route"](metrics, dst, True)
        for pair in ("zebra_vpp", "linux_vpp"):
            del metrics[f'route_watch_prefix_equal{{destination="{dst}",pair="{pair}"}}']
        self.assertEqual(detection["route"](metrics, dst, True)[2:], (["vpp"], []))

    def test_vpp_only_transition(self):
        state = dict(before={"metrics_observed": 4}, test_route=dict(add=6, remove=16), fault=30)
        rows = [self.sample(5), self.sample(10, "pending"), self.sample(15, "mismatch"), self.sample(20)]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            def verify(samples):
                (path / "injection.jsonl").write_text("".join(json.dumps(r) + "\n" for r in samples))
                return detection["verify_injection"](path, state)
            self.assertEqual(verify(rows)["mismatch"], 9100)
            for i in range(len(rows)):
                with self.assertRaises(ValueError):
                    verify(rows[:i] + rows[i+1:])


class ZebraRecovery(unittest.TestCase):
    def test_startup_capacity_requires_both_sockets(self):
        check = recovery["check_zebra_startup"]
        check({}, "128m", False)
        for size in (160, 192, 224):
            mode = f"{size}m"
            self.assertIn(mode, recovery["lab"]["ZEBRA_ROUTE_BUFFERS"])
            state = {point: {k: dict(initial_bytes=size << 21) for k in ("links", "routes")}
                     for point in ("zebra_before", "zebra_after")}
            state["zebra_args"] = ["zebra", "-s", str(size << 20)]
            check(state, mode, True)
            with self.assertRaisesRegex(ValueError, "mode"):
                check(state, mode, False)
            with self.assertRaisesRegex(ValueError, "arguments"):
                check(state, "256m", True)
            state["zebra_after"]["links"]["initial_bytes"] = 8 << 20
            with self.assertRaisesRegex(ValueError, "capacity"):
                check(state, mode, True)

    @staticmethod
    def sample(t, base):
        row = {"start": t, "end": t + 0.5, "exit": None, "linux": [], "interfaces": {},
               "v4": {}, "v6": {}, "sockets": {k: {"bytes": t, "drops": 0} for k in ("links", "routes")}}
        for i in (1, 2):
            name = f"ge0-0-{i-1}"
            addresses = [f"10.42.{i}.1", f"2001:db8:{i}::1"]
            row["linux"].append(dict(ifname=name, ifindex=base+i, flags=["UP"],
                                     addr_info=[dict(local=a, prefixlen=n) for a, n in zip(addresses, (24, 64))]))
            row["interfaces"][name] = dict(index=base+i, operationalStatus="up",
                                           ipAddresses=[dict(address=f"{a}/{n}") for a, n in zip(addresses, (24, 64))])
            hop = dict(interfaceName=name, interfaceIndex=base+i, active=True, fib=True)
            for af, prefix in (("v4", f"10.42.{i}.0/24"), ("v6", f"2001:db8:{i}::/64")):
                row[af][prefix] = [dict(protocol="connected", selected=True, installed=True, nexthops=[hop])]
        return row

    def test_zebra_link_replacement(self):
        rows = [self.sample(1, 5), self.sample(5, 9), self.sample(6, 9), self.sample(8, 9)]
        gate = {"lo": {}, "ge0-0-0": {"pseudoInterface": True}}
        state = dict(fault=2, ready=4, removed=dict(at=3, interfaces=gate), opens=[7, 7.5],
                     restored={"at": 9}, links_ready=6.5,
                     zebra_before={k: dict(drops=0, effective_bytes=10) for k in ("links", "routes")})
        check = links["report"]
        self.assertEqual(check(rows, state, True)["new_indices"], [10, 11])
        self.assertEqual(check(rows, state, True)["removal_ms"], 1000)
        self.assertEqual(check(rows, state, True)["peak_sampled_route_pct"], 80)
        self.assertEqual(check(rows, state, True)["max_sample_gap_ms"], 4000)
        rows[1]["sockets"]["routes"]["bytes"] = -1
        with self.assertRaisesRegex(ValueError, "measurement"):
            check(rows, state, True)
        rows[1]["sockets"]["routes"]["bytes"] = 11
        self.assertEqual(check(rows, state, True)["peak_sampled_route_pct"], 110)
        for bad in ({}, {"error": "timeout"}, gate | {"ge0-0-1": {"index": 7}}):
            self.assertFalse(links["removed"](bad))
        for bad in (rows[:-2], [*rows[:-1], self.sample(8, 5)],
                    [rows[0], rows[2], rows[-1]], [rows[0], dict(rows[1], exit=255), *rows[2:]]):
            with self.assertRaises(ValueError):
                check(bad, state, True)
        rows[1]["sockets"]["routes"]["drops"] = 1
        with self.assertRaisesRegex(ValueError, "notifications"):
            check(rows, state, True)

    def test_connected_agreement_needs_both_families(self):
        for mutate in (
            lambda r: r["linux"][1]["addr_info"].pop(),
            lambda r: r["interfaces"]["ge0-0-1"].update(index=7),
            lambda r: r["interfaces"]["ge0-0-0"].update(ipAddresses=[]),
            lambda r: r["v4"].clear(),
            lambda r: r["v6"]["2001:db8:1::/64"][0].update(selected=False),
            lambda r: r["v4"]["10.42.2.0/24"][0]["nexthops"][0].update(interfaceIndex=7),
        ):
            row = self.sample(3, 9)
            mutate(row)
            self.assertIsNone(links["connected_indices"](row))

    def test_zebra_exit_diagnostics_without_final_report(self):
        rows = [self.sample(1, 5), self.sample(2, 5), dict(self.sample(3, 5), exit=255, sockets={})]
        rows[1]["sockets"]["routes"]["drops"] = 200
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            (path / "links.jsonl").write_text("".join(json.dumps(row) + "\n" for row in rows))
            (path / "zebra.log").write_text("netlink-listen recvmsg overrun: No buffer space available\n")
            result = links["diagnose"](path)
            self.assertEqual(result["exit"], 255)
            self.assertEqual(result["routes"]["drop_delta"], 200)
            self.assertIn("recvmsg overrun", result["overrun"])
            self.assertIsNone(result["last_matching_indices"])


class BGPScale(unittest.TestCase):
    def test_resume_excludes_transient_replies(self):
        addr = "10.42.2.2"
        text = "".join(f"[{n}.0] 64 bytes from {addr}: icmp_seq={n} ttl=63 time=1 ms\n"
                       for n in [*range(1, 10), 15, 16, 17])
        trace = recovery["trace"]
        result = trace(text + "17 packets transmitted, 12 received,\n", addr, 3, 17, 5)
        self.assertEqual((result["third_ms"], result["stable_third_ms"]), (4000, 14000))
        self.assertEqual(result["missing"], 5)
        with self.assertRaisesRegex(ValueError, "consecutive"):
            trace(text + "17 packets transmitted, 12 received,\n", addr, 3, 17, 16)

    def test_zebra_channels_on_both_frr_versions(self):
        match = lab["lab"]["zebra_subscription"]
        for groups in (0x800405F5, 0x800404EC):
            self.assertTrue(match(groups, "routes"))
            self.assertFalse(match(groups, "links"))
        self.assertTrue(match(0x11800111, "links"))
        self.assertFalse(match(0x11800111, "routes"))
        with self.assertRaises(ValueError):
            match(1, "other")

    def test_recovery_trace_separates_loss_and_shutdown(self):
        addr = "2001:db8:2::2"
        lines = [f"[{i}.00] 64 bytes from {addr}: icmp_seq={i} ttl=63 time=1 ms\n"
                 for i in range(1, 15) if i not in (5, 6)]
        lines.append("15 packets transmitted, 12 received, 20% packet loss\n")
        trace = recovery["trace"]
        self.assertEqual(trace("".join(lines), addr, 4.5, 14.1),
                         dict(received=12, missing=2, outstanding=1, max_gap_ms=3000))
        for bad in (lines[:-1], lines[1:], [lines[1], lines[0], *lines[2:]],
                    [*lines[:-1], lines[-1].replace("15 packets", "16 packets")]):
            with self.assertRaises(ValueError):
                trace("".join(bad), addr, 4.5, 14.1)
        with self.assertRaises(ValueError):
            trace("".join(lines), addr, 4.5, 16)

    def test_recovery_detects_lost_pending_state(self):
        check = recovery["validate_restart"]
        pids = dict(vpp=1, routerd=2, zebra=3, staticd=4, bgpd=5)
        sock = dict(drops=0, effective_bytes=33554432, inode=123)
        history = [[1, "a", "initial"], [2, "b", "stable"], [3, "c", "temp"], [4, "d", "stable"]]
        base = dict(at=1, running="A", host="stable", history=history[:2], deadline=None,
                    status="Maintenance failures: 0\n")
        pending = dict(at=6, running="B", host="temporary", history=history[:3], deadline=66)
        restored = dict(base, at=67, history=history[2:], status="GC deleted: 2   Maintenance failures: 0\n")
        state = dict(kind="routerd", old=pids, new=dict(pids, routerd=6), exit=-9, initial=sock,
                     base=base, pending=pending, fault=7, ready=8, resumed=dict(pending, at=9),
                     expired=66.5, restored=restored, final=dict(restored, at=90))
        for name, t in (("before", 2), ("after", 68), ("withdraw", 80)):
            state[name] = dict(started=t, ended=t+1, metrics_observed=t+2, socket=sock)
        check(state, "routerd")
        for bad in (dict(new=pids), dict(new=dict(pids, routerd=6, bgpd=7)), dict(exit=0),
                    dict(initial=dict(sock, drops=1)), dict(initial=dict(sock, inode=100)),
                    dict(resumed=dict(pending, at=9, deadline=69)), dict(expired=65),
                    dict(restored=dict(restored, running="B")), dict(final=dict(base, at=90))):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                check(state | bad, "routerd")

    def test_commit_history_and_deadline(self):
        validate = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp_commit.py"))["validate"]
        stage = dict(started=10, received_ms=3000, per_family=250000, ended=90)
        state = dict(partial=[100, 200], confirmed=[11, 12], expired=72.5,
                     commit=[74, 75], rollback=[77, 78])
        history = [[1, "initial", "initial"]]
        for i, (name, host, at, deleted) in enumerate([
                ("base", "stable", 9, 0), ("pending", "temporary", 12.5, 0),
                ("restored", "stable", 73, 2), ("changed", "changed", 76, 3),
                ("final", "stable", 79, 4)]):
            history.append([i + 2, name, host])
            n = 3 if i == 1 else 2
            status = (f"SQLite schema: 3   Running version: {i + 2}\n"
                      f"Revisions: {n}   Limit including current: 2   Confirmation pending: {str(i == 1).lower()}\n"
                      f"Worker running: true   GC deleted: {deleted}   Maintenance failures: 0\n")
            state[name] = dict(at=at, host=host, running=host, status=status,
                               deadline=72 if i == 1 else None, history=history[-n:])
        self.assertEqual(validate(state, stage)["gc_deleted"], 4)
        for change in (dict(partial=[0, 1]), dict(partial=[1, 250000]), dict(expired=71),
                       dict(pending=state["pending"] | {"deadline": 68}),
                       dict(pending=state["pending"] | {"history": history[1:3]}),
                       dict(restored=state["restored"] | {"running": "temporary"}),
                       dict(final=state["final"] | {"history": [history[-2], [6, "final", "changed"]]}),
                       dict(final=state["final"] | {"status": status.replace("deleted: 4", "deleted: 3")}),
                       dict(final=state["final"] | {"status": status.replace("failures: 0", "failures: 1")})):
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate(state | change, stage)

    def test_commit_probe_requires_isolation(self):
        begin = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/bgp_commit.py"))["begin"]
        with patch("os.getpid", return_value=42), self.assertRaisesRegex(RuntimeError, "isolated"):
            begin("arca")

    def test_management_replay(self):
        report = lab["management_report"]
        stages = [dict(started=10, received_ms=1000, ended=12, per_family=100),
                  dict(started=13, received_ms=1000, ended=15, per_family=0, metrics_observed=16, idle_at=26)]
        rows = {name: [[10 + i / 2, 0.01, [100, 0] if name == "metrics" else "readiness"]
                       for i in range(32)] for name in lab["MANAGEMENT"]}
        rows["cli"][1][1] = 0.125
        result = report(rows, stages)
        self.assertEqual(result["cli"]["add"], dict(count=2, p50=10, p95=125, p99=125, p100=125))
        self.assertEqual(result["netconf"]["audit"]["count"], 4)
        self.assertEqual(result["metrics"]["idle"]["count"], 20)
        for key, bad in (("cli", []), ("cli", rows["cli"][:-6]), ("netconf", rows["netconf"][2:]),
                         ("metrics", rows["metrics"][:6] + rows["metrics"][8:]),
                         ("cli", [[10, 0.1, "bad"], *rows["cli"][1:]]),
                         ("netconf", [[10, 6, "readiness"], *rows["netconf"][1:]]),
                         ("metrics", [[10, 0.05, [101, 0]], *rows["metrics"][1:]]),
                         ("metrics", [[10, 0.05, [0]], *rows["metrics"][1:]])):
            with self.subTest(key=key), self.assertRaises(ValueError):
                report(rows | {key: bad}, stages)
        with self.assertRaisesRegex(ValueError, "bgpd"):
            report(rows, [dict(stages[0], received_ms=None), stages[1]])

    def test_management_clients_reject_invalid_responses(self):
        read = lab["management_read"]
        with patch("subprocess.check_output", return_value="set system host-name readiness-other"):
            with self.assertRaisesRegex(ValueError, "hostname"):
                read(Path("."), "cli")
        with patch("subprocess.run", return_value=Mock(stdout="not a NETCONF reply")):
            with self.assertRaisesRegex(ValueError, "NETCONF"):
                read(Path("."), "netconf")
        with self.assertRaisesRegex(ValueError, "invalid BGP metric"):
            lab["bgp_samples"]("arca_router_frr_bgp_available 1\n" * 2)

    def test_path_profiles(self):
        check = lab["check_profile"]
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp)
            conf = evidence / "path-startup.conf"
            self.assertIsNone(check(evidence, [], [{}]))
            with self.assertRaises(ValueError):
                check(evidence, [], [{}], "shared")
            for profile, (size, delay, pinned) in lab["PATH_PROFILES"].items():
                reader = [0, 1, 2] if pinned else [0, 1, 2, 3]
                core = int(profile[-1]) if profile.startswith("cpu") else 3
                affinity = {"vpp": [core], "reader": reader, "zebra": reader}
                stages = [{"cpu_affinity": affinity}] * 2
                args = ["--probe-paths", "--path-profile", profile]
                text = "linux-cp { lcp-sync }\n"
                if size:
                    text += f"linux-nl {{ nl-batch-size {size} nl-batch-delay-ms {delay} }}\n"
                conf.write_text(text)
                self.assertEqual(check(evidence, args, stages, profile), profile)
                self.assertEqual(check(evidence, ["--probe-paths", f"--path-profile={profile}"], stages), profile)
                for invalid in (args[:-1], args[1:], args + args, [], args[:-1] + ["unknown"]):
                    with self.subTest(args=invalid), self.assertRaises(ValueError):
                        check(evidence, invalid, stages)
                with self.assertRaises(ValueError):
                    check(evidence, args, stages, "shared" if pinned else "pinned")
                for change in ({"reader": [0]}, {"zebra": [1]}, {"vpp": [(core + 1) % 4]}):
                    with self.assertRaisesRegex(ValueError, "affinity"):
                        check(evidence, args, [stages[0], {"cpu_affinity": affinity | change}])
                for wrong in (text + "linux-nl { nl-batch-size 256 }\n", "", text.replace("ms ", "ms 5")):
                    if wrong != text:
                        conf.write_text(wrong)
                        with self.assertRaisesRegex(ValueError, "startup"):
                            check(evidence, args, stages)
                conf.unlink()
                with self.assertRaises(ValueError):
                    check(evidence, args, stages)

    def test_scheduler_observations(self):
        report = lab["scheduler_report"]
        start = {f"cpu{i}": [10] * 8 for i in range(4)}
        end = {f"cpu{i}": [60, 10, 20, 35, 15, 12, 13, 15] for i in range(4)}
        a = {"cores": start, "affinity": [2], "schedstat": [10, 20, 30]}
        b = {"cores": end, "affinity": [2], "schedstat": [800000010, 150000020, 50]}
        trace = {"start": 10, "end": 11, "scheduler": [a, b]}
        result = report(trace, [start, end], [2])
        self.assertEqual(result["during"]["cpu2"], {"busy_pct": 65, "steal_pct": 5})
        self.assertEqual(result["run_ms"], 800)
        self.assertEqual(result["wait_ms"], 150)
        self.assertEqual(result["timeslices"], 20)
        for change in ({"affinity": [3]}, {"cores": start}, {"cores": {}},
                       {"schedstat": [0, 20, 30]}, {"schedstat": [11, 1, 40]},
                       {"schedstat": [11, 21]}, {"cores": dict(end, cpu2=[0] * 8)},
                       {"schedstat": [2000000000, 20, 50]}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                report(dict(trace, scheduler=[a, b | change]), [start, end], [2])
        with self.assertRaises(ValueError):
            report(trace, [start], [2])

    def test_path_observations(self):
        report = lab["path_report"]
        stage = {"path_start": 10, "verified_ms": 3000}
        samples = [(9, 900), (10.1, 100), (10.6, 200), (12.1, 800)]
        queries = {}
        for family in (4, 6):
            data = snapshot(family)
            rib = json.loads(data["zebra"])
            key = list(rib)[-1]
            rib[key][0]["installed"] = False  # Selection may precede the kernel acknowledgement.
            linux = json.loads(data["linux"])[-1]
            fib = f"ipv{family}-VRF:0, test\n{key} fib:0 index:1\n forwarding:" + data["vpp"].split(key)[1]
            for source, miss, hit in (
                ("zebra", "{}", json.dumps({key: rib[key]})),
                ("linux", "[]", json.dumps([dict(linux, protocol="bgp")])),
                ("vpp", fib.replace("host-link2", "host-link1"), fib),
            ):
                queries[f"v{family}_{source}"] = [[10.1, 10.2, miss], [10.4, 10.5, hit]]
                self.assertFalse(lab["path_match"](source, hit, family, 0))
        trace = {"start": 10, "end": 12, "index": 1, "hz": 100, "queries": queries,
                 "before": dict.fromkeys(lab["RSS_PROCESSES"], 20),
                 "after": dict.fromkeys(lab["RSS_PROCESSES"], 170)}
        result = report(trace, stage, samples, 1)
        self.assertEqual(result["cpu_percent"]["zebra"], 75)
        self.assertEqual(result["peak_netlink_bytes"], 200)
        self.assertEqual(result["max_sample_gap_ms"], 500)
        self.assertEqual(result["v6_vpp"], {"match_ms": 500, "last_miss_start_ms": 100, "queries": 2})
        state = dict(kind="frr", ready=2, configured=3, disconnected=5, delay_ms=2000, opens=[6, 7],
                     reconnected=False, retries=[], restored={"at": 8}, fault=1,
                     after=dict(stage, started=9, received_ms=400, socket={"inode": 123}))
        with tempfile.TemporaryDirectory() as tmp, patch.dict(recovery["resume_report"].__globals__, COUNT=2):
            path = Path(tmp) / "after"
            path.mkdir()
            with gzip.open(path / "netlink.json.gz", "wt") as stream:
                json.dump([[t, size, 0, 123] for t, size in samples], stream)
            for begin in (10.6, 10.4):
                for af in (4, 6):
                    queries[f"v{af}_vpp_confirm"] = [[begin, 10.8, queries[f"v{af}_vpp"][-1][2]]]
                with gzip.open(path / "paths.json.gz", "wt") as stream:
                    json.dump(trace, stream)
                if begin == 10.6:
                    timing = recovery["resume_report"](Path(tmp), state)
                    self.assertEqual(timing["v6_vpp_confirm_ms"], 8800)
                    self.assertEqual(timing["received_ms"], 8400)
                else:
                    with self.assertRaisesRegex(ValueError, "VPP confirmation"):
                        recovery["resume_report"](Path(tmp), state)
            with self.assertRaisesRegex(ValueError, "timeline"):
                recovery["resume_report"](Path(tmp), dict(state, disconnected=4))
        miss, hit = queries["v4_linux"]
        for rows in ([], [miss], [miss, [10.15, 10.5, hit[2]]], [hit, [11, 11.1, hit[2]]],
                     [miss, [11, 12.1, hit[2]]]):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                report(dict(trace, queries=dict(queries, v4_linux=rows)), stage, samples, 1)
        for changes in ({"index": 2}, {"start": 9}, {"end": 14}, {"hz": 0},
                        {"after": dict(trace["after"], vpp=1)}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                report(trace | changes, stage, samples, 1)
        with self.assertRaisesRegex(ValueError, "Netlink"):
            report(trace, stage, [], 1)

    def test_cpu_ticks_includes_user_and_system(self):
        with patch.object(Path, "read_text", return_value="1 (a) b) S " + "0 " * 10 + "14 15 16"):
            procs = {name: Mock(pid=1) for name in lab["RSS_PROCESSES"]}
            self.assertEqual(lab["cpu_ticks"](procs), dict.fromkeys(procs, 29))

    def test_advertised_ends(self):
        ends = lab["advertised_ends"]
        for old, count in ((0, 100), (3, 9), (4, 7), (7, 8), (5, 7), (100, 1000)):
            order = sorted(range(old, count), key=lambda i: i % 2)
            self.assertEqual(ends(old, count), list(dict.fromkeys([order[0], order[-1]])))
        self.assertEqual(ends(100, 50), [])
        self.assertEqual(ends(100, 0), [])

    def test_forwarding_onset(self):
        onset = lab["forwarding_onset"]
        stage = {"started": 10, "ended": 11}
        target = "2001:db8:100::1"
        text = ("[9.950] no answer yet for icmp_seq=1\n"
                + "".join(f"[10.{i}00] 64 bytes from {target}: icmp_seq={i} ttl=63 time=1\n"
                          for i in (2, 4, 5, 6))
                + "8 packets transmitted, 4 received, 50% packet loss\n")
        self.assertEqual(onset(text, target, stage),
                         {"target": target, "first_ms": 200, "third_consecutive_ms": 600})
        for old, new in (("9.950", "10.010"), ("10.200", "9.999"), ("10.600", "12.100"),
                         ("seq=6", "seq=7"), ("seq=5", "seq=4"), ("10.400", "10.510"),
                         ("ttl=63", "ttl=64"), (target, "::2"), ("4 received", "3 received")):
            with self.subTest(old=old), self.assertRaises(ValueError):
                onset(text.replace(old, new), target, stage)

    def test_collection_timings(self):
        summarize = lab["collection_timings"]
        stage = {"per_family": 100000, "started": 10, "ended": 20, "bounded_fib": True}
        complete = ["zebra", "linux", "vpp-bounded", "verify", "compress"]
        records = []
        for family, phases in ((4, ["zebra", "verify"] + complete), (6, complete[:-1] + complete)):
            for phase in phases:
                start = 10 + len(records) / 2
                records.append(dict(dump=phase, family=family, target=100000, started=start, ended=start + 0.25))
        lines = [json.dumps(row) for row in records]
        result, = summarize(["other output", *lines], [stage])
        self.assertEqual(result["retries"], 2)
        self.assertEqual(result["operation_ms"], {
            "zebra": 1000, "linux": 750, "vpp-bounded": 750, "verify": 1000, "compress": 500,
        })
        for bad in (lines[:-1], lines + lines, lines[2:5] + lines[6:], lines[:2] + lines[6:],
                    lines[:1] + lines, lines[:7] + lines[:7]):
            with self.assertRaises(ValueError):
                summarize(bad, [stage])
        for change in ({"started": 11}, {"ended": 17}, {"bounded_fib": False}, {"per_family": 0}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                summarize(lines, [stage | change])

    def test_vpp_snapshot_keeps_each_stage_separate(self):
        snapshot_vpp = lab["vpp_snapshot"]
        with tempfile.TemporaryDirectory() as tmp, patch.dict(snapshot_vpp.__globals__, cli=lambda cmd: cmd):
            directory = Path(tmp)
            for label in ("initial", "250000", "0"):
                snapshot_vpp(directory, label)
            for label in ("initial", "250000", "0"):
                for name in ("memory", "logging"):
                    self.assertEqual((directory / f"{label}-{name}.txt").read_text(), f"show {name}\n")

    def test_bounded_fib_exact_lookup_and_batch_limit(self):
        for family in (4, 6):
            def reply(args, family=family, **kwargs):
                keys = [s.split()[-1] for s in args[-1].splitlines()]
                return "".join(f"ipv{family}-VRF:0, fib_index:0\n{k} fib:0 index:1\n"
                               "  path-list: ignored\n forwarding: chain\n  buckets:1\n" for k in keys)

            with patch("subprocess.check_output", side_effect=reply) as query:
                fib = lab["bounded_fib"](family, 513)
                self.assertEqual([len(c.args[0][-1].splitlines()) for c in query.call_args_list], [1, 512, 1])
                self.assertEqual(fib.count("buckets:1"), 514)
                self.assertNotIn("path-list", fib)
            fallback = f"ipv{family}-VRF:0,\n::/0 fib:0 \n forwarding: drop"
            for response, error in (("", "incomplete"), (fallback, "unexpected")):
                with patch("subprocess.check_output", return_value=response), self.assertRaisesRegex(ValueError, error):
                    lab["bounded_fib"](family, 2)

    def test_bounded_fib_checks_summary_before_and_after(self):
        for family, net, host in ((4, 24, 32), (6, 64, 128)):
            base = f"ipv{family}-VRF:0, fib_index:0\n  {net} 2\n  {host} "
            data = dict(snapshot(family), fib_baseline=base+"4", fib_before=base+"6", fib_after=base+"6")
            lab["verify"](data, family, 2)
            for name in ("fib_before", "fib_after"):
                for bad in (base+"7", base+"5", base+"6\n  8 1", base+"6\n  8 1\n  8 1", ""):
                    with self.assertRaises(ValueError):
                        lab["verify"]({**data, name: bad}, family, 2)

    def test_pool_view_preserves_forwarding_chains(self):
        outputs = {4: io.StringIO(), 6: io.StringIO()}
        text = "FIB Entries:\n"
        for family in (4, 6):
            for line in snapshot(family)["vpp"].splitlines(True):
                text += line if line.startswith(" ") else "13@" + line
        lab["split_fib"](io.StringIO(text), outputs)
        for family in (4, 6):
            lab["verify_fib"](outputs[family].getvalue(), family, lab["expected_paths"](family, 2))
        with self.assertRaises(ValueError):
            lab["split_fib"](io.StringIO("FIB Entries:\nerror\n"), outputs)

    def test_paged_capture_rejects_pending_counts_before_large_reads(self):
        tables = lab["tables"]
        with (
            patch.dict(tables.__globals__, run=Mock(return_value="{}")),
            patch("subprocess.check_output", return_value='{"routes":[{"type":"ebgp","rib":2,"fib":1}]}') as query,
            patch("builtins.print"),
        ):
            data = tables(4, 2, paged=True)
            self.assertEqual(query.call_count, 1)
            self.assertEqual(query.call_args.args[0][-1], "show ip route summary json")
            self.assertEqual(set(data), {"session", "zebra_summary"})
            with self.assertRaisesRegex(ValueError, "summary"):
                lab["verify_summary"](data, 2)

    def test_withdrawal_checks_empty_pages_and_extended_vpp_range(self):
        with patch("subprocess.check_output", side_effect=['{"routes":[]}'] + ["{}"] * 16) as query:
            data = lab["zebra_pages"](4, target=0)
        self.assertEqual(query.call_count, 17)
        data.update(linux="[]", vpp="10.42.2.0/24\n")
        lab["verify"](data, 4, 0)
        for address in ("172.30.0.1", "172.31.208.145"):
            with self.assertRaisesRegex(ValueError, "bad VPP path"):
                lab["verify"]({**data, "vpp": data["vpp"] + f"{address}/32\n"}, 4, 0)
        data["zebra:172.31.192.0/18"] = '{"172.31.208.145/32":[]}'
        with self.assertRaisesRegex(ValueError, "unexpected route"):
            lab["verify"](data, 4, 0)

    def test_extended_addresses_and_pages(self):
        for family, last in ((4, "172.31.208.145"), (6, "2001:db8:100::3:d090")):
            nets = lab["pages"](family)
            self.assertEqual(len(set(nets)), 16)
            self.assertTrue(all(n.num_addresses == 16384 for n in nets))
            self.assertEqual(str(lab["destination"](family, 249999)), last)
            for i in (0, 16383, 131070, 131071, 249999):
                self.assertEqual(sum(lab["destination"](family, i) in n for n in nets), 1)
            with self.assertRaises(ValueError):
                lab["destination"](family, 250000)
        self.assertEqual(str(lab["destination"](4, 131070)), "198.19.255.255")
        self.assertEqual(str(lab["destination"](4, 131071)), "172.30.0.1")

    def test_updates_across_ipv4_pool_boundary(self):
        for old, new in ((131069, 131073), (131073, 131069)):
            addresses = []
            for message in lab["updates"](4, old, new):
                withdrawn = int.from_bytes(message[:2], "big")
                if new < old:
                    nlri = message[2:2 + withdrawn]
                else:
                    size = int.from_bytes(message[2:4], "big")
                    nlri = message[4 + size:]
                for offset in range(0, len(nlri), 5):
                    self.assertEqual(nlri[offset], 32)
                    addresses.append(socket.inet_ntoa(nlri[offset+1:offset+5]))
            self.assertCountEqual(addresses, ["198.19.255.254", "198.19.255.255", "172.30.0.1", "172.30.0.2"])

    def test_pages_require_all_ranges_and_global_counts(self):
        for family in (4, 6):
            data = snapshot(family)
            keys = [f"zebra:{n}" for n in lab["pages"](family)]
            data.update(dict.fromkeys(keys, "{}"))
            data[keys[0]] = data.pop("zebra")
            data["zebra_summary"] = json.dumps({"routes": [{"type": "ebgp", "rib": 2, "fib": 2}]})
            lab["verify"](data, family, 2)
            with self.assertRaisesRegex(ValueError, "summary"):
                lab["verify"]({**data, "zebra_summary": '{"routes":[]}'}, family, 2)
            with self.assertRaisesRegex(ValueError, "unexpected route"):
                lab["verify"]({**data, keys[-1]: data[keys[0]]}, family, 2)
            del data[keys[-1]]
            with self.assertRaisesRegex(ValueError, "incomplete"):
                lab["verify"](data, family, 2)

    def test_zebra_profile_reads_only_after_both_families_converge(self):
        observe = zebra_lab["observe"]
        for read_json in (False, True):
            events = []

            def forwarding(family, count, events=events):
                events.append(family)
                data = snapshot(family)
                del data["zebra"]
                return data

            def dump(args, events=events, **kwargs):
                events.append(args[-1])
                return snapshot(6 if "ipv6" in args[-1] else 4)["zebra"]

            clock = Mock()
            clock.monotonic.side_effect = [0, 3]
            with (
                patch.dict(observe.__globals__, forwarding=forwarding, session=Mock(return_value=True),
                           memory=Mock(return_value={"rss_kib": 100, "hwm_kib": 150}), time=clock),
                patch("subprocess.check_output", side_effect=dump),
            ):
                result = observe({"bgpd": Mock(), "zebra": Mock()}, 2, read_json)
            self.assertEqual(events, [4, 6] + (["show ip route bgp json", "show ipv6 route bgp json"]
                                              if read_json else []))
            self.assertEqual("after_v6" in result, read_json)
            clock.sleep.assert_called_once_with(12)

    def test_forwarding_check_does_not_replace_zebra_verification(self):
        data = snapshot(6)
        del data["zebra"]
        expected = lab["expected_paths"](6, 2)
        lab["verify_forwarding"](data, 6, expected)
        with self.assertRaises(KeyError):
            lab["verify"](data, 6, 2)
        with self.assertRaisesRegex(ValueError, "bad VPP path"):
            lab["verify_forwarding"]({**data, "vpp": data["vpp"].replace("host-link2", "host-link1")}, 6, expected)

    def test_full_replay_checks_idle_time_and_original_sessions(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(
            "sys.modules", ha_quorum=Mock(ping_trace=Mock(return_value={"first": 0, "last": 100}))
        ):
            root = Path(tmp)
            binaries = {}
            for name in ("usr/bin/arca", "usr/sbin/arca-routerd"):
                path = root / name
                path.parent.mkdir(parents=True)
                path.write_bytes(b"test")
                binaries[str(path)] = {"sha256": hashlib.sha256(b"test").hexdigest()}
            (root / "environment.json").write_text(json.dumps({"os": "test", "binaries": binaries}))
            (root / "full-plan.json").write_text(json.dumps({"levels": [2], "cycles": 2}))
            stages = []
            for index, count in enumerate((2, 0, 2, 0)):
                start = 1 + index * 15
                values = dict.fromkeys(lab["RSS_PROCESSES"], 100)
                row = {"started": start, "ended": start + 1, "per_family": count, "verified_ms": 1000,
                       "before_rss_kib": values, "before_dump_rss_kib": values, "rss_kib": values}
                if not count:
                    row.update(idle_at=start + 11, idle_rss_kib=values)
                stages.append(row)
                directory = root / f"step-{index}"
                directory.mkdir()
                for family in (4, 6):
                    data = snapshot(family)
                    if not count:
                        data.update(linux="[]", zebra="{}", vpp=data["vpp"].splitlines()[0])
                    peer = {"state": "Established", "pfxRcd": count, "connectionsEstablished": 1,
                            "connectionsDropped": 0}
                    data["session"] = json.dumps({f"ipv{family}Unicast": {"peers": {lab["edge"](family, 2): peer}}})
                    lab["save_tables"](directory / f"{count}-v{family}.json.gz", data)
                    for n in range(count):
                        addr = lab["destination"](family, n)
                        (directory / f"{count}-v{family}-{n}.probe").write_text(
                            "".join(f"64 bytes from {addr}: icmp_seq={i} ttl=63 time=1\n" for i in (1, 2))
                            + "2 packets transmitted, 2 received, 0% packet loss\n")
            sock = {"inode": 1, "drops": 0, "initial_bytes": 100, "effective_bytes": 100}
            with gzip.open(root / "netlink.json.gz", "wt") as stream:
                json.dump({"before": sock, "after": sock, "samples": [[t, 0, 0, 1] for t in range(61)]}, stream)
            path = root / "stages.json"
            path.write_text(json.dumps(stages))
            report = lab["report"]
            self.assertEqual(report(root, root, full_cycles=2)["memory"]["vpp"]["idle_kib"], [100, 100])
            with self.assertRaisesRegex(ValueError, "missing forwarding capture"):
                report(root, root, full_cycles=2, require_forwarding=True)
            with self.assertRaisesRegex(ValueError, "missing path capture"):
                report(root, root, full_cycles=2, require_paths=True)
            env = root / "environment.json"
            original = env.read_text()
            env.write_text(json.dumps({**json.loads(original), "arguments": ["--probe-forwarding"]}))
            with self.assertRaises(FileNotFoundError):
                report(root, root, full_cycles=2)
            for index in (0, 2):
                start = stages[index]["started"]
                for family in (4, 6):
                    for n in (0, 1):
                        addr = lab["destination"](family, n)
                        (root / f"step-{index}/onset-v{family}-{n}.ping").write_text(
                            f"[{start - 0.1}] no answer yet for icmp_seq=1\n"
                            + "".join(f"[{start}.{i}] 64 bytes from {addr}: icmp_seq={i} ttl=63 time=1\n"
                                      for i in (2, 3, 4))
                            + "4 packets transmitted, 3 received, 25% packet loss\n")
            observed = report(root, root, full_cycles=2)["forwarding_onset"]
            self.assertEqual([(s["stage"], len(s["probes"])) for s in observed], [(0, 4), (2, 4)])
            env.write_text(original)
            with gzip.open(root / "netlink.json.gz", "wt") as stream:
                json.dump({"before": sock, "after": dict(sock, inode=2), "samples": [[0, 99, 5, 1]]}, stream)
            with (
                patch.dict("sys.modules", ha_quorum=Mock(ping_trace=Mock(side_effect=ValueError("long gap")))),
                self.assertRaisesRegex(ValueError, "IPv4: long gap; IPv6: long gap; Netlink.*minimum new drops=5"),
            ):
                report(root, root, full_cycles=2)
            with self.assertRaisesRegex(ValueError, "full withdrawal plan"):
                report(root, root, full_cycles=3)
            stages[-1]["idle_at"] -= 0.01
            path.write_text(json.dumps(stages))
            with self.assertRaisesRegex(ValueError, "observation time"):
                report(root, root, full_cycles=2)
            stages[-1]["idle_at"] += 0.01
            path.write_text(json.dumps(stages))
            final = root / "step-3/0-v6.json.gz"
            with gzip.open(final, "rt") as stream:
                data = json.load(stream)
            session = json.loads(data["session"])
            session["ipv6Unicast"]["peers"][lab["edge"](6, 2)].update(connectionsEstablished=2, connectionsDropped=1)
            data["session"] = json.dumps(session)
            lab["save_tables"](final, data)
            with self.assertRaisesRegex(ValueError, "unexpected BGP session"):
                report(root, root, full_cycles=2)

    def test_full_cycles_include_every_withdrawal(self):
        plan = lab["full_plan"]
        self.assertEqual(plan([100000], 3), [100000, 0] * 3)
        for levels, cycles in (([], 2), ([2, 4], 2), ([250001], 2), ([2], 1), ([2], 21), ([2], 2.5)):
            with self.assertRaises(ValueError):
                plan(levels, cycles)

    def test_withdrawal_memory_separates_warmup_and_duplicate_scrapes(self):
        def sample(value):
            return dict.fromkeys(lab["RSS_PROCESSES"], value)

        def scrape(gc, heap):
            return f"arca_routerd_go_gc_cycles_total {gc}\narca_routerd_go_heap_live_bytes {heap}\n"

        stages = [{"per_family": n, "before_rss_kib": sample(10), "before_dump_rss_kib": sample(20),
                   "rss_kib": sample(50)} for n in [100, 0, 100, 0]]
        stages[1]["idle_rss_kib"] = sample(30)
        stages[3]["idle_rss_kib"] = sample(25)
        summarize = lab["memory_summary"]
        scrapes = [scrape(1, 999)] * 2 + [scrape(3, 990)] * 2
        result = summarize(stages, scrapes)
        self.assertEqual(result["routerd"], {"initial_kib": 10, "idle_kib": [30, 25],
                                             "first_to_last_idle_delta_kib": -5})
        self.assertEqual([s["step"] for s in result["observed_collections"]], [0, 2])
        self.assertNotIn("observed_collections", summarize(stages, []))
        for invalid in (scrapes[:3], [*scrapes[:3], scrape(2, 500)], [*scrapes[:3], scrape(3, 123)],
                        [*scrapes[:3], ""], [*scrapes[:3], scrapes[-1] * 2]):
            with self.assertRaises(ValueError):
                summarize(stages, invalid)
        stages[3]["idle_rss_kib"]["zebra"] = 0
        with self.assertRaisesRegex(ValueError, "idle_rss_kib"):
            summarize(stages, scrapes)

    def test_memory_windows_do_not_carry_forward_heap(self):
        summarize = lab["memory_summary"]
        stages, scrapes = [], []
        for i in range(18):
            rss = dict.fromkeys(lab["RSS_PROCESSES"], 100 + i)
            stage = dict(per_family=0 if i % 2 else 100, before_rss_kib=rss,
                         before_dump_rss_kib=rss, rss_kib=rss, idle_rss_kib=rss)
            stages.append(stage)
            gc = 2 if i < 4 else 5 if i < 6 else 6 if i < 15 else 7
            scrapes.append(f"arca_routerd_go_gc_cycles_total {gc}\n"
                           f"arca_routerd_go_heap_live_bytes {gc * 100}\n"
                           f"arca_routerd_go_goroutines {10 + i if i % 2 else 99}\n")
        result = summarize(stages, scrapes, windows=True)
        windows = result.pop("routerd_windows")
        self.assertEqual(result, summarize(stages, scrapes))
        self.assertEqual([(w["first_cycle"], w["last_cycle"]) for w in windows],
                         [(1, 2), (3, 4), (5, 6), (7, 9)])
        self.assertEqual([w["fresh_heap_samples"] for w in windows], [0, 2, 0, 1])
        self.assertEqual([w["heap_live_bytes_median"] for w in windows], [None, 550, None, 700])
        self.assertEqual(windows[0]["idle_rss_kib_median"], 102)
        self.assertEqual(windows[-1]["idle_rss_kib_max"], 117)
        self.assertEqual(windows[-1]["withdrawal_goroutines_median"], 25)
        for bad in ("", "arca_routerd_go_goroutines 0\n", "arca_routerd_go_goroutines 1\n" * 2):
            with self.assertRaisesRegex(ValueError, "goroutine"):
                summarize(stages, [*scrapes[:-1], scrapes[-1].split("arca_routerd_go_goroutines")[0] + bad],
                          windows=True)
        for rows, metrics in ((stages, []), (stages[:14], scrapes[:14])):
            with self.assertRaisesRegex(ValueError, "eight cycles"):
                summarize(rows, metrics, windows=True)

    def test_both_speakers_must_finish_clearing(self):
        peers = [{"state": "Active", "connectionsEstablished": 1, "connectionsDropped": 1}
                 for _ in (4, 6)]
        summary = {f"ipv{family}Unicast": {"peers": {lab["edge"](family, 2): peer}}
                   for family, peer in zip((4, 6), peers, strict=True)}
        self.assertTrue(lab["ready_to_reconnect"](summary))
        peers[1]["state"] = "Clearing"
        self.assertFalse(lab["ready_to_reconnect"](summary))
        peers[1]["state"] = "Connect"
        peers[0]["connectionsDropped"] = 2
        self.assertFalse(lab["ready_to_reconnect"](summary))

    def test_reconnect_requires_exactly_one_reset(self):
        for family in (4, 6):
            data = snapshot(family)
            with self.assertRaisesRegex(ValueError, "missing BGP session"):
                lab["verify"](data, family, 2, reconnected=True)
            for established, dropped in ((1, 0), (2, 0), (2, 1), (3, 2), (2, None)):
                peer = {"state": "Established", "pfxRcd": 2, "connectionsEstablished": established,
                        "connectionsDropped": dropped}
                data["session"] = json.dumps({f"ipv{family}Unicast": {"peers": {lab["edge"](family, 2): peer}}})
                if (established, dropped) == (2, 1):
                    lab["verify"](data, family, 2, reconnected=True)
                    with self.assertRaisesRegex(ValueError, "unexpected BGP session"):
                        lab["verify"](data, family, 2, uninterrupted=True)
                else:
                    with self.assertRaisesRegex(ValueError, "unexpected BGP session"):
                        lab["verify"](data, family, 2, reconnected=True)

    def test_summary_waits_for_both_families(self):
        peers = [{"state": "Established", "pfxRcd": 100000} for _ in (4, 6)]
        summary = {f"ipv{family}Unicast": {"peers": {lab["edge"](family, 2): peer}}
                   for family, peer in zip((4, 6), peers, strict=True)}
        self.assertTrue(lab["received_both"](json.dumps(summary), 100000))
        peers[1]["pfxRcd"] = 99999
        self.assertFalse(lab["received_both"](json.dumps(summary), 100000))
        peers[0]["pfxRcd"] = peers[1]["pfxRcd"] = 0
        peers[0]["state"] = "Idle"
        self.assertFalse(lab["received_both"](json.dumps(summary), 0))

    def test_kernel_explicit_masks(self):
        for family, bits in ((4, 32), (6, 128)):
            data = snapshot(family)
            rows = json.loads(data["linux"])
            rows[0]["dst"] += f"/{bits}"
            lab["verify"]({**data, "linux": json.dumps(rows)}, family, 2)
            rows[0]["dst"] = rows[0]["dst"].split("/")[0] + f"/{bits-1}"
            with self.assertRaisesRegex(ValueError, "bad kernel path"):
                lab["verify"]({**data, "linux": json.dumps(rows)}, family, 2)

    def test_bgp_metrics_require_complete_fresh_families(self):
        text = "".join(
            f'arca_router_frr_bgp_{key}{{family="{family}"}} {value}\n'
            for family in ("ipv4", "ipv6")
            for key, value in (("available", 1), ("configured_peers", 1), ("established_peers", 1),
                               ("received_prefixes", 0), ("last_success_timestamp_seconds", 100))
        )
        check = lab["check_bgp_metrics"]
        check(text, 0, 99, 101)
        for invalid in (text * 2, text.replace("ipv6", "other"), text.replace(" 1\n", " 0\n"),
                        text.replace(" 0\n", " 1\n"), text.replace(" 100\n", " 80\n")):
            with self.assertRaises(ValueError):
                check(invalid, 0, 99, 101)

    def test_snapshot_preserves_escapes_across_chunks(self):
        data = {"vpp": "x" * 65535 + '\\\"\n経路🚦\t' * 20000, "zebra": "{}", "linux": ""}
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "tables.json.gz"
            lab["save_tables"](path, data)
            with gzip.open(path, "rt") as stream:
                self.assertEqual(json.load(stream), data)

    def test_pending_zebra_skips_fib_but_never_passes(self):
        data = snapshot(4)
        rib = json.loads(data["zebra"])
        next(iter(rib.values()))[0].pop("installed")
        session = json.dumps({"ipv4Unicast": {"peers": {
            "10.42.2.2": {"state": "Established", "pfxRcd": 2}
        }}})
        tables = lab["tables"]
        with (
            patch.dict(tables.__globals__, run=Mock(return_value=session)),
            patch("subprocess.check_output", side_effect=[
                json.dumps(rib), data["zebra"], data["linux"], data["vpp"]
            ]) as dump,
            patch("builtins.print"),
        ):
            pending = tables(4, 2)
            self.assertEqual(dump.call_count, 1)
            with self.assertRaisesRegex(KeyError, "installed"):
                lab["verify"](pending, 4, 2)
            lab["verify"](tables(4, 2), 4, 2)
            self.assertEqual(dump.call_count, 4)

    def test_loss_across_replacements_counts_each_counter_once(self):
        trace = {
            "before": {"inode": 11, "drops": 2},
            "samples": [[1, 0, 3, 11], [2, 0, 3, 11], [3, 0, 7, 12]],
            "after": {"inode": 13, "drops": 1},
        }
        detail = lab["netlink_loss_summary"](trace)
        self.assertIn("peak sampled drops=7", detail)
        self.assertIn("observed socket changes=2", detail)
        self.assertIn("minimum new drops=9", detail)

    def test_flap_requires_original_session_even_after_routes_return(self):
        data = snapshot(4)
        peer = {"state": "Established", "pfxRcd": 2}
        for established, dropped in ((1, 0), (2, 0), (2, 1), (1, None)):
            peer.update(connectionsEstablished=established, connectionsDropped=dropped)
            data["session"] = json.dumps({"ipv4Unicast": {"peers": {"10.42.2.2": peer}}})
            if (established, dropped) == (1, 0):
                lab["verify"](data, 4, 2, uninterrupted=True)
            else:
                with self.assertRaisesRegex(ValueError, "unexpected BGP session"):
                    lab["verify"](data, 4, 2, uninterrupted=True)

    def test_peer_drains_frames_and_reports_notification(self):
        def frame(kind, payload):
            return b"\xff" * 16 + struct.pack("!HB", 19 + len(payload), kind) + payload

        reader, writer = socket.socketpair()
        with reader, writer:
            writer.sendall(frame(2, b"\0" * 4) + frame(4, b"") + frame(3, b"\x06\x00"))
            writer.shutdown(socket.SHUT_WR)
            for _ in range(2):
                lab["receive_message"](reader, (2, 4))
            with self.assertRaisesRegex(ValueError, "message 3: 0600"):
                lab["receive_message"](reader, (2, 4))
            with self.assertRaises(ConnectionError):
                lab["receive_message"](reader, (2, 4))

    def test_dual_stack_updates_cross_16_bit_boundary(self):
        for family, final in ((4, "198.19.134.160"), (6, "2001:db8:100::1:86a0")):
            last = lab["destination"](family, 99_999)
            self.assertEqual(str(last), final)
            for old, new in ((65_534, 100_000), (100_000, 65_534)):
                messages = list(lab["updates"](family, old, new))
                self.assertTrue(all(len(msg) + 19 <= 4096 for msg in messages))
                tail = last.packed + (b"\0\0" if family == 4 and new < old else b"")
                self.assertEqual(sum(msg.endswith(tail) for msg in messages), 1)

    def test_unresolved_next_hop_preserves_failed_table_without_passing_replay(self):
        data = snapshot(4)
        data["vpp"] = data["vpp"].replace("ipv4 via", "unresolved")
        stage = lab["stage"]
        clock = Mock()
        clock.monotonic.side_effect = [0, 46]
        clock.time.return_value = 100
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.dict(stage.__globals__, time=clock, tables=lambda family, count, **kw: data),
        ):
            directory = Path(tmp)
            with self.assertRaisesRegex(ValueError, "bad VPP path"):
                stage(2, [], {}, directory)
            with gzip.open(directory / "failed-2-v4.json.gz", "rt") as stream:
                self.assertEqual(json.load(stream), data)
            with self.assertRaisesRegex(ValueError, "incomplete BGP run"):
                lab["report"](directory, directory)

    def test_session_loss_is_not_a_withdrawal(self):
        empty = {"zebra": "{}", "linux": "[]", "vpp": "2001:db8:2::/64\n"}
        for state, received in (("Idle", 0), ("Established", 1), ("Established", 0)):
            empty["session"] = json.dumps(
                {
                    "ipv6Unicast": {
                        "peers": {"2001:db8:2::2": {"state": state, "pfxRcd": received}}
                    }
                }
            )
            if state == "Established" and received == 0:
                lab["verify"](empty, 6, 0)
            else:
                with self.assertRaisesRegex(ValueError, "unexpected BGP session"):
                    lab["verify"](empty, 6, 0)

    def test_each_next_hop_must_match_in_all_three_tables(self):
        for family in (4, 6):
            data = snapshot(family)
            lab["verify"](data, family, 2)
            for table in data:
                with self.subTest(family=family, table=table):
                    wrong = data[table].replace(
                        lab["edge"](family, 3), lab["edge"](family, 2)
                    )
                    with self.assertRaises(ValueError):
                        lab["verify"]({**data, table: wrong}, family, 2)
            with self.assertRaises(ValueError):
                lab["verify"]({**data, "linux": "[]", "zebra": "{}"}, family, 0)

    def test_partial_update_then_full_withdrawal(self):
        for family in (4, 6):
            added = list(lab["updates"](family, 101, 1000))
            removed = list(lab["updates"](family, 1000, 0))
            self.assertTrue(all(len(msg) + 19 <= 4096 for msg in added + removed))
            for messages, count in ((added, 899), (removed, 1000)):
                # All routes are host routes. Decode the NLRI independently
                # of the sender's batching and parity choice.
                addresses = []
                for msg in messages:
                    withdrawn = int.from_bytes(msg[:2], "big")
                    pos = 2 + withdrawn
                    size = int.from_bytes(msg[pos : pos + 2], "big")
                    attrs = msg[pos + 2 : pos + 2 + size]
                    if family == 4:
                        nlri = msg[2:pos] if withdrawn else msg[pos + 2 + size :]
                    else:
                        while not attrs[0] & 0x10:
                            attrs = attrs[3 + attrs[2] :]
                        self.assertEqual(attrs[1], 15 if messages is removed else 14)
                        self.assertEqual(
                            int.from_bytes(attrs[2:4], "big"), len(attrs) - 4
                        )
                        self.assertEqual(attrs[4:7], b"\x00\x02\x01")
                        nlri = (
                            attrs[7:] if messages is removed else attrs[9 + attrs[7] :]
                        )
                    width = 5 if family == 4 else 17
                    self.assertEqual(len(nlri) % width, 0)
                    addresses.extend(
                        nlri[i + 1 : i + width] for i in range(0, len(nlri), width)
                    )
                self.assertEqual(len(addresses), count)
                self.assertEqual(
                    set(addresses),
                    {
                        lab["destination"](family, i).packed
                        for i in range(1000 - count, 1000)
                    },
                )
