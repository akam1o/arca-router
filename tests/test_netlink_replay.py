"""Verify how route replay accounts for counters across VPP socket changes."""

import argparse
import json
import runpy
import tempfile
import unittest
from pathlib import Path

report = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/route-scale-report.py")
)


class NetlinkReplay(unittest.TestCase):
    def test_default_10k_rejects_comparison_workloads(self):
        check = report["check_10k"]
        options = {
            "routes": 10000,
            "route_steps": 1,
            "dynamic_arp": True,
            "netlink_buffer": "default",
            "netlink_batch_size": None,
            "netlink_batch_delay_ms": None,
        }
        check(argparse.Namespace(**options), "default")
        for change in (
            {"routes": 1000},
            {"route_steps": 5},
            {"dynamic_arp": False},
            {"netlink_buffer": None},
            {"netlink_buffer": "4m"},
            {"netlink_buffer": "vpp-4m"},
            {"netlink_buffer": "vpp-8m"},
            {"netlink_batch_size": 2048},
            {"netlink_batch_delay_ms": 50},
        ):
            with self.subTest(change=change), self.assertRaises(ValueError):
                check(argparse.Namespace(**(options | change)), "default")
        with self.assertRaisesRegex(ValueError, "requires --package-dir"):
            report["replay"](None, [], require_default_10k=True)

        options["netlink_buffer"] = "vpp-4m"
        check(argparse.Namespace(**options), "vpp-4m")
        for mode in ("default", "4m", "vpp-8m"):
            with self.assertRaises(ValueError):
                check(
                    argparse.Namespace(**(options | {"netlink_buffer": mode})), "vpp-4m"
                )

    def test_startup_10k_rejects_clean_but_capped_socket(self):
        sample = {"inode": 34, "drops": 0, "effective_bytes": 8 << 20}
        snapshots = [{"before": sample, "after": sample} for _ in range(2)]
        report["check_startup_capacity"](snapshots)
        snapshots[1]["after"] = sample | {"effective_bytes": 425984}
        report["check_clean_netlink"](snapshots, set())
        with self.assertRaisesRegex(ValueError, "8388608"):
            report["check_startup_capacity"](snapshots)

    def test_gap_recovery_uses_first_mark_that_includes_the_reply(self):
        check = report["gap_recoveries"]
        marks = [
            ["add", "start", 10],
            ["add", "committed", 11],
            ["add", "converged", 11],
        ]
        timing = {"before": 10, "at_ready": 12, "route_marks": marks}
        trace = "".join(
            f"[{n}.000000] 64 bytes from 10.42.2.2: icmp_seq={n} ttl=63 time=1 ms\n"
            for n in [*range(1, 11), 13, 15]
        )
        self.assertEqual(
            check(timing, trace, ["add"]),
            [
                {"missing": 2, "resumed_seq": 13, "next_mark": ["add", "committed"]},
                {"missing": 1, "resumed_seq": 15, "next_mark": None},
            ],
        )
        for invalid in (
            marks[:2],
            marks[::-1],
            marks[:2] + [["add", "converged", 10]],
            marks[:2] + [["add", "converged", 13]],
        ):
            with self.assertRaisesRegex(ValueError, "route traffic mark"):
                check(timing | {"route_marks": invalid}, trace, ["add"])

    def test_continuous_traffic_covers_changes_and_counts_only_internal_loss(self):
        check = report["route_traffic"]
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            timing = {
                "before": 10,
                "at_ready": 12,
                "start_ns": 10**9,
                "ready_ns": 11 * 10**9,
            }
            (directory / "route-traffic.timing.json").write_text(json.dumps(timing))
            for lost in (0, 2):
                seq = list(range(1, 11)) + list(range(11 + lost, 33 + lost))
                trace = (
                    "".join(
                        f"[{n}.000000] 64 bytes from 10.42.2.2: icmp_seq={n} ttl=63 time=1 ms\n"
                        for n in seq
                    )
                    + f"{33 + lost} packets transmitted, 32 received, "
                )
                (directory / "route-traffic.ping").write_text(trace)
                logged = [
                    {
                        "route_traffic": {
                            "elapsed_ms": 10000,
                            "received": 32,
                            "lost_between_replies": lost,
                            "max_reply_gap_ms": (lost + 1) * 1000,
                        }
                    }
                ]
                self.assertEqual(
                    check(directory, logged, 2, 10, False)["lost_between_replies"], lost
                )
                if lost:
                    with self.assertRaisesRegex(ValueError, "missing continuous"):
                        check(directory, logged, 2, 10, True)
                else:
                    result = check(directory, logged, 2, 10, True)
                    self.assertEqual(result["transmitted"], 33)
                    self.assertEqual(result["unanswered_tail"], 1)
                    (directory / "route-traffic.ping").write_text(
                        trace.replace(
                            "33 packets transmitted", "34 packets transmitted"
                        )
                    )
                    with self.assertRaisesRegex(ValueError, "multiple unanswered"):
                        check(directory, logged, 2, 10, True)
                for start, end in ((0, 10), (2, 12)):
                    with self.assertRaisesRegex(ValueError, "cover all changes"):
                        check(directory, logged, start, end, False)
                with self.assertRaisesRegex(ValueError, "console log"):
                    check(directory, logged * 2, 2, 10, False)
                with self.assertRaisesRegex(ValueError, "shorter"):
                    report["lab"]["interruption_summary"](
                        "route-traffic", trace, timing | {"ready_ns": 60 * 10**9}
                    )

    def test_staged_routes_and_retained_probe_targets(self):
        lab = report["lab"]
        plan = list(lab["route_stages"](10000, 2))
        self.assertEqual(
            plan,
            [
                ("add-1", 5000),
                ("add-2", 10000),
                ("withdraw-1", 5000),
                ("withdraw-2", 0),
            ],
        )
        _, probes = lab["route_batch"](10000)
        half, _ = lab["route_batch"](5000)
        self.assertEqual(
            [addr + "/32" in half for addr in probes], [True, False, False]
        )
        for count, steps in ((10001, 2), (10, 5), (10000, 3)):
            with self.assertRaises(ValueError):
                list(lab["route_stages"](count, steps))

    def test_staged_gate_checks_intermediate_socket_changes(self):
        check = report["check_clean_netlink"]
        zero = {"inode": 1, "drops": 0}
        clean = {"before": zero, "after": zero}
        check([clean] * 4, set(), 2)
        with self.assertRaises(ValueError):
            check([clean] * 2, set(), 2)
        with self.assertRaisesRegex(ValueError, "replaced"):
            check(
                [clean, clean, clean | {"after": zero | {"inode": 2}}, clean], set(), 2
            )

    def test_linux_main_table_requires_exact_routes_and_connected_baseline(self):
        check = report["lab"]["kernel_routes_match"]
        connected = [
            {
                "dst": f"10.42.{i}.0/24",
                "dev": f"ge0-0-{i - 1}",
                "protocol": "kernel",
                "scope": "link",
            }
            for i in (1, 2)
        ]
        route = {
            "dst": "198.18.0.1",
            "protocol": "static",
            "dev": "ge0-0-1",
            "gateway": "10.42.2.2",
        }
        expected = {"198.18.0.1/32", "198.18.0.2/32"}
        second = route | {"dst": "198.18.0.2/32"}
        self.assertTrue(check(connected + [route, second], expected))
        for protocol in ("196", 196, "zstatic"):
            self.assertTrue(
                check(connected + [route | {"protocol": protocol}, second], expected)
            )
        self.assertTrue(check(connected, set()))
        self.assertFalse(check([], set()))
        self.assertFalse(check(connected + [route], set()))
        self.assertFalse(check(connected[:1] * 2, set()))
        for change in (
            {"dst": second["dst"]},
            {"gateway": "10.42.2.3"},
            {"dev": "ge0-0-0"},
            {"protocol": "bgp"},
            {"flags": ["linkdown"]},
            {"type": "blackhole"},
            {"nexthops": [route]},
        ):
            with self.subTest(change=change):
                self.assertFalse(check(connected + [route | change, second], expected))

    def test_route_requires_matching_zebra_and_vpp_egress(self):
        check = report["lab"]["routes_match"]
        prefix = "198.18.0.1/32"
        hop = {
            "ip": "10.42.2.2",
            "interfaceName": "ge0-0-1",
            "active": True,
            "fib": True,
        }
        route = {
            "prefix": prefix,
            "prefixLen": 32,
            "vrfId": 0,
            "table": 254,
            "protocol": "static",
            "selected": True,
            "installed": True,
            "nexthops": [hop],
        }
        fib = """10.42.2.0/24
198.18.0.1/32
  [@0]: dpo-load-balance: [proto:ip4 index:19 buckets:1 uRPF:22 to:[0:0]]
    [0] [@5]: ipv4 via 10.42.2.2 host-link2: mtu:1500 next:6 flags:[] 0200000000020200000001020800"""
        rib = {prefix: [route]}
        self.assertTrue(check(rib, fib, {prefix}))
        for change in (
            {"prefix": "198.18.0.2/32"},
            {"prefixLen": 24},
            {"vrfId": 1},
            {"table": 100},
            {"nexthops": [hop | {"interfaceName": "ge0-0-0"}]},
        ):
            with self.subTest(change=change):
                self.assertFalse(check({prefix: [route | change]}, fib, {prefix}))
        for old, new in (
            ("020000000002", "020000000001"),
            ("020000000102", "020000000101"),
            ("0800", "86dd"),
            ("flags:[] ", "flags:[]\n    "),
        ):
            with self.subTest(new=new):
                self.assertFalse(check(rib, fib.replace(old, new), {prefix}))

    def test_batch_must_match_arguments_and_saved_startup(self):
        lines = ['{"routes": 1}', '{"routes": 1}', "PASS management and forwarding "]
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            args = [
                "--routes",
                "1",
                "--netlink-buffer",
                "default",
                "--netlink-batch-size",
                "256",
            ]
            (directory / "environment.json").write_text(json.dumps({"arguments": args}))
            conf = directory / "route-startup.conf"
            conf.write_text("linux-nl { nl-batch-size 256 }\n")
            with self.assertRaisesRegex(ValueError, "unexpected Netlink batch size"):
                report["replay"](directory, lines, expect_netlink_batch_size=2048)
            with self.assertRaisesRegex(ValueError, "unexpected Netlink batch delay"):
                report["replay"](directory, lines, expect_netlink_batch_delay_ms=50)
            for setting in (
                "nl-batch-size 2048",
                "nl-rx-buffer-size 65536 nl-batch-size 256",
            ):
                conf.write_text("linux-nl { " + setting + " }\n")
                with self.assertRaisesRegex(
                    ValueError, "startup configuration differs"
                ):
                    report["replay"](directory, lines, expect_netlink_batch_size=256)
            args.extend(["--netlink-batch-delay-ms", "1"])
            (directory / "environment.json").write_text(json.dumps({"arguments": args}))
            with self.assertRaisesRegex(ValueError, "unexpected Netlink batch delay"):
                report["replay"](directory, lines, expect_netlink_batch_delay_ms=50)
            for delay in (
                "",
                " nl-batch-delay-ms 50",
                " nl-batch-delay-ms 1 nl-batch-delay-ms 1",
            ):
                conf.write_text("linux-nl { nl-batch-size 256" + delay + " }\n")
                with self.assertRaisesRegex(
                    ValueError, "startup configuration differs"
                ):
                    report["replay"](directory, lines, expect_netlink_batch_delay_ms=1)

    def test_startup_request_is_not_a_forced_socket_size(self):
        samples = self.data["netlink"]
        capped = report["netlink_replay"](samples, "vpp-2m")
        self.assertEqual(capped["startup_request_bytes"], 2097152)
        self.assertTrue(capped["below_requested_size"])
        with self.assertRaises(ValueError):
            report["netlink_replay"](samples, "2m")
        for sample in samples.values():
            sample.update(initial_bytes=4194304, effective_bytes=4194304)
        full = report["netlink_replay"](samples, "vpp-2m")
        self.assertFalse(full["below_requested_size"])

    def test_clean_gate_covers_interval_between_commits(self):
        check = report["check_clean_netlink"]
        zero = {"inode": 123, "drops": 0}
        clean = {"before": zero, "after": zero}
        check([clean, clean], set())
        for change in ({"inode": 456}, {"drops": 1}):
            # Both individual deltas are zero despite an intervening event.
            second = {"before": zero | change, "after": zero | change}
            with self.subTest(change=change), self.assertRaises(ValueError):
                check([clean, second], set())
        with self.assertRaises(ValueError):
            check([], set())
        with self.assertRaisesRegex(ValueError, "reading"):
            check([clean, clean], {"reading"})

    def test_read_error_without_poll_callback(self):
        classify = report["netlink_error_type"]
        self.assertEqual(
            classify(
                "nl/nl [error ]: Error reading netlink socket (fd 20): Out of memory (-5)"
            ),
            "reading",
        )
        self.assertEqual(classify("Error polling netlink socket 29"), "polling")
        self.assertIsNone(classify("Error reading netlink sockets"))

    def setUp(self):
        before = {
            "inode": 123,
            "initial_bytes": 425984,
            "effective_bytes": 425984,
            "drops": 5,
        }
        self.data = {
            "start": 1.0,
            "committed": 1.5,
            "netlink": {"before": before, "after": before | {"drops": 9}},
            "netlink_samples": [[1.01, 100, 5], [1.1, 425000, 8], [1.2, 0, 8]],
        }

    def replay(self):
        summary = report["netlink_replay"](self.data["netlink"], "default")
        trace = report["netlink_trace"](self.data, summary["socket_replaced"])
        return summary["drop_delta"], trace

    def test_replay_checks_effective_size_even_after_replacement(self):
        samples = self.data["netlink"]
        samples["before"]["effective_bytes"] = 1048576
        samples["after"].update(inode=456, drops=0)
        result = report["netlink_replay"](samples, "512k")
        self.assertEqual(result["after_bytes"], 425984)
        with self.assertRaises(ValueError):
            report["netlink_replay"](samples, "1m")

    def test_observations_are_a_lower_bound(self):
        delta, trace = self.replay()
        self.assertEqual(delta, 4)
        self.assertEqual(trace["observed_drops"], 3)
        self.assertEqual(trace["peak_rmem_bytes"], 425000)
        self.assertEqual(trace["unsampled_tail_ms"], 300)
        self.data["netlink"]["after"]["drops"] = 7
        with self.assertRaises(ValueError):
            self.replay()

    def test_replacement_keeps_observations_but_invalidates_delta(self):
        self.data["netlink"]["after"].update(inode=456, drops=0)
        delta, trace = self.replay()
        self.assertIsNone(delta)
        self.assertEqual(trace["observed_drops"], 3)

    def test_reject_incomplete_or_inconsistent_samples(self):
        for rows in (
            [],
            [[0.9, 0, 5]],
            [[1.6, 0, 5]],
            [[1.1, -1, 5]],
            [[1.1, 0, 4]],
            [[1.1, 0, 8], [1.2, 0, 7]],
            [[1.2, 0, 5], [1.1, 0, 5]],
        ):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                self.data["netlink_samples"] = rows
                self.replay()

    def test_follow_replacements_with_independent_counters(self):
        self.data["netlink"]["after"].update(inode=789, drops=2)
        self.data["netlink_samples"] = [
            [1.01, 100, 8, 123],
            [1.1, 200, 4, 456],
            [1.2, 100, 6, 456],
            [1.3, 100, 1, 789],
        ]
        delta, trace = self.replay()
        self.assertIsNone(delta)
        self.assertEqual(trace["observed_drops"], 10)
        self.assertEqual(trace["sampled_replacements"], 2)
        self.assertEqual(
            trace["replacement_windows"],
            [
                {
                    "old_inode": 123,
                    "new_inode": 456,
                    "last_old_ms": -490,
                    "first_new_ms": -400,
                },
                {
                    "old_inode": 456,
                    "new_inode": 789,
                    "last_old_ms": -300,
                    "first_new_ms": -200,
                },
            ],
        )
        for last in (
            [1.3, 100, 1],
            [1.3, 100, 3, 789],
            [1.3, 100, 9, 123],
            [1.3, 100, 5, 456],
            [1.3, 100, 0, 0],
        ):
            self.data["netlink_samples"][-1] = last
            with self.subTest(last=last), self.assertRaises(ValueError):
                self.replay()

    def test_replacement_window_can_straddle_commit_or_lack_an_old_sample(self):
        data = self.data
        data["finished"] = 2.0
        data["netlink"]["after"].update(inode=456, drops=0)
        data["netlink_samples"] = [[1.25, 100, 5, 123]]
        data["netlink_followup"] = [[1.75, 0, 0, 456]]
        trace = report["netlink_trace"]
        self.assertNotIn("replacement_windows", trace(data, True))
        full = trace(data, True, through_convergence=True)
        self.assertEqual(
            full["replacement_windows"],
            [
                {
                    "old_inode": 123,
                    "new_inode": 456,
                    "last_old_ms": -250,
                    "first_new_ms": 250,
                }
            ],
        )
        data["netlink_samples"] = [[1.25, 0, 0, 456]]
        self.assertIsNone(trace(data, True)["replacement_windows"][0]["last_old_ms"])

    def test_followup_continues_counters_and_excludes_late_samples(self):
        data = self.data
        data["finished"] = 2.0
        data["netlink"]["after"].update(inode=456, drops=3)
        data["netlink_samples"] = [row + [123] for row in data["netlink_samples"]]
        data["netlink_followup"] = [[1.6, 0, 10, 123], [1.9, 0, 3, 456]]
        trace = report["netlink_trace"]
        self.assertEqual(trace(data, True)["observed_drops"], 3)
        full = trace(data, True, through_convergence=True)
        self.assertEqual(full["observed_drops"], 8)
        self.assertEqual(full["sampled_replacements"], 1)
        self.assertEqual(full["replacement_windows"][0]["last_old_ms"], 100)
        self.assertEqual(full["unsampled_tail_ms"], 100)
        for row in ([1.5, 0, 10, 123], [2.01, 0, 3, 456], [1.6, 0, 7, 123]):
            data["netlink_followup"] = [row]
            with self.subTest(row=row), self.assertRaises(ValueError):
                trace(data, True, through_convergence=True)


if __name__ == "__main__":
    unittest.main()
