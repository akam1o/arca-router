"""Exercise the output ACL replay gate without VPP or root access."""

import hashlib
import os
import runpy
import tempfile
import unittest
from pathlib import Path

replay = runpy.run_path(
    str(Path(__file__).resolve().parents[1] / "scripts/ethernet-report.py")
)["replay"]


def log():
    for leaf in (1, 2, 3):
        prefix = f"leaf{leaf}     ethernet_lab_test.go:100: "
        yield f"leaf{leaf} === RUN   TestEthernetLab"
        for enabled in ("false", "true", "false"):
            for family in ("ip4", "ip6"):
                yield (
                    prefix
                    + f"tap2 {family}-output: acl-plugin-out-{family}-fa enabled={enabled}"
                )
            if enabled == "true":
                for family in ("inet", "inet6"):
                    yield (
                        prefix + f"tap2 output/{family}/OUT/probe discard hits: 7 -> 10"
                    )
        yield (
            prefix
            + "foreign ACL preserved, partial apply reversed, output filters rolled back"
        )
        yield f"leaf{leaf} --- PASS: TestEthernetLab (67.00s)"
        yield f"leaf{leaf} PASS"


class EthernetReplay(unittest.TestCase):
    def test_library_identity_matches_executable_mapping_not_just_path(self):
        check = runpy.run_path(
            str(Path(__file__).resolve().parents[1] / "scripts/irb-lab.py")
        )["mapped_libvnet_digest"]
        with tempfile.TemporaryDirectory() as tmp:
            library = Path(tmp) / "libvnet.so.26"
            library.write_bytes(b"candidate")
            st = library.stat()
            dev = f"{os.major(st.st_dev):x}:{os.minor(st.st_dev):x}"
            mapping = f"1000-2000 r-xp 0000 {dev} {st.st_ino} /usr/lib64/libvnet.so.26"
            self.assertEqual(
                check(library, mapping), hashlib.sha256(b"candidate").hexdigest()
            )
            other = mapping.replace(f" {st.st_ino} ", f" {st.st_ino + 1} ")
            for invalid in (
                other,
                mapping.replace("r-xp", "r--p"),
                mapping + "\n" + other,
            ):
                with self.assertRaises(RuntimeError):
                    check(library, invalid)

    def test_mapped_digest_must_agree_on_all_leaves(self):
        digest = "a" * 64
        lines = [f"leaf{i} mapped libvnet sha256: {digest}" for i in (1, 2, 3)] + list(
            log()
        )
        self.assertEqual(
            replay(lines, expected_digest=digest)["leaf1"]["libvnet_sha256"], digest
        )
        for bad in (
            lines[1:],
            lines[:1] + lines,
            lines[1:] + lines[:1],
            [lines[0].replace(digest, "b" * 64)] + lines[1:],
        ):
            with self.assertRaises(ValueError):
                replay(bad)
        for bad in (lines, log()):
            with self.assertRaises(ValueError):
                replay(bad, expected_digest="c" * 64)

    def test_dual_stack_probes_follow_feature_state_on_every_leaf(self):
        with self.assertRaises(ValueError):
            replay(log(), require_probes=True)
        lines = []
        phases = iter(["baseline", "blocked", "restored"] * 3)
        for line in log():
            lines.append(line)
            if "ip6-output:" in line:
                phase = next(phases)
                prefix = line.split(" ip6-output:")[0]
                counts = "0 received, 100%" if phase == "blocked" else "3 received, 0%"
                for dst in ("198.51.100.2", "2001:db8:2::2"):
                    lines.append(
                        f"{prefix} output probe {phase} {dst}: 3 packets transmitted, {counts} packet loss"
                    )
        self.assertEqual(
            replay(lines, require_probes=True)["leaf2"]["probe_replies"],
            {"baseline": 6, "blocked": 0, "restored": 6},
        )
        for bad in (
            [s for s in lines if not (s.startswith("leaf3 ") and "output probe" in s)],
            [
                s.replace("restored 2001:db8:2::2", "restored 198.51.100.2")
                for s in lines
            ],
            [s.replace("0 received, 100%", "1 received, 66%") for s in lines],
            [s.replace("tap2 output probe", "tap3 output probe") for s in lines],
            [s.replace("probe restored", "probe baseline") for s in lines],
        ):
            with self.assertRaises(ValueError):
                replay(bad)

    def test_reduced_profile_requires_both_arcs_before_each_leaf(self):
        lines = []
        for line in log():
            if "=== RUN" in line:
                leaf = line.split()[0]
                for arc in ("ip4-punt", "ip6-punt"):
                    lines.append(f"{leaf} {arc}: {arc}-acl {arc}-redirect error-punt")
            lines.append(line)
        self.assertEqual(
            replay(lines, punt="without-policer")["leaf3"]["verified_punt_order"],
            "without-policer",
        )
        with self.assertRaisesRegex(ValueError, "ip4-punt"):
            replay(lines, punt="policer")
        with_policer = [
            line.replace("ip4-punt-acl", "ip4-punt-acl ip4-punt-policer").replace(
                "ip6-punt-acl", "ip6-punt-acl ip6-punt-policer"
            )
            for line in lines
        ]
        for result in replay(with_policer, punt="policer").values():
            self.assertEqual(result["verified_punt_order"], "policer")
        standard = [
            f"leaf{i} ethernet profile: standard" for i in (1, 2, 3)
        ] + with_policer
        self.assertEqual(replay(standard), replay(standard, punt="standard"))
        self.assertEqual(replay(standard)["leaf1"]["verified_punt_order"], "standard")
        with self.assertRaisesRegex(ValueError, "missing standard"):
            replay(with_policer, punt="standard")
        with self.assertRaisesRegex(ValueError, "unexpected Ethernet profile"):
            replay(standard, punt="policer")
        for bad in (
            standard[1:],
            standard[:1] + standard,
            [standard[0].replace("standard", "policer")] + standard[1:],
            standard[:3] + standard[4:],
            with_policer[:1] + standard[:3] + with_policer[1:],
        ):
            with self.assertRaises(ValueError):
                replay(bad)
        for bad in (
            lines[:1] + lines[2:],
            lines[:1] + lines,
            lines[:1] + [lines[2], lines[1]] + lines[3:],
            [
                line.replace(
                    "ip6-punt-redirect error-punt", "error-punt ip6-punt-redirect"
                )
                for line in lines
            ],
        ):
            with self.assertRaisesRegex(ValueError, "leaf1"):
                replay(bad, punt="without-policer")

    def test_nonzero_baseline(self):
        results = replay(log())
        self.assertEqual(results["leaf3"]["discard_hits"], {"inet": 3, "inet6": 3})

    def test_inconsistent_or_incomplete(self):
        lines = list(log())
        for bad in (
            lines[:-1],
            lines + lines,
            [line for line in lines if not line.startswith("leaf2 ")],
            [line.replace("7 -> 10", "7 -> 9") for line in lines],
            [line.replace("tap2 output/inet6", "tap3 output/inet6") for line in lines],
            [line.replace("enabled=true", "enabled=false") for line in lines],
        ):
            with self.assertRaises(ValueError):
                replay(bad)


if __name__ == "__main__":
    unittest.main()
