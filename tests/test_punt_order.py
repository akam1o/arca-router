"""Reject unsafe VPP punt registration orders before Ethernet lab traffic."""

import runpy
import unittest
from pathlib import Path

check = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts/irb-lab.py"))[
    "check_punt_order"
]

FEATURES = """ip4-punt:
  ip4-punt-acl
  ip4-punt-policer
  linux-cp-punt-l3
  ip4-punt-redirect
  error-punt
ip6-punt:
  ip6-punt-acl
  ip6-punt-policer
  linux-cp-punt-l3
  ip6-punt-redirect
  error-punt
ip6-drop:
  error-drop
"""


class PuntOrder(unittest.TestCase):
    def test_without_policer_requires_direct_acl_ordering(self):
        features = FEATURES.replace("  ip4-punt-policer\n", "").replace(
            "  ip6-punt-policer\n", ""
        )
        check(features, policer=False)
        with self.assertRaisesRegex(RuntimeError, "ip4-punt"):
            check(FEATURES, policer=False)
        misplaced = features.replace("  ip6-punt-acl\n", "").replace(
            "ip6-drop:", "  ip6-punt-acl\nip6-drop:"
        )
        with self.assertRaisesRegex(RuntimeError, "ip6-punt"):
            check(misplaced, policer=False)

    def test_unrelated_features_and_next_arc(self):
        check(FEATURES.replace("ip6-punt:\n", "ip6-punt:\n  stn-ip6-punt\n"))

    def test_original_reduced_profile(self):
        check_input = (
            FEATURES.split("ip6-punt:")[0]
            + """ip6-punt:
  linux-cp-punt-l3
  ip6-punt-redirect
  error-punt
  ip6-punt-acl
"""
        )
        with self.assertRaisesRegex(RuntimeError, "ip6-punt"):
            check(check_input)

    def test_reject_missing_or_misordered_nodes_in_either_family(self):
        for arc in ("ip4-punt", "ip6-punt"):
            for features in (
                FEATURES.replace(f"  {arc}-policer\n", ""),
                FEATURES.replace(f"{arc}-redirect", f"{arc}-redirect\n  {arc}-acl"),
                FEATURES.replace(
                    f"{arc}-redirect\n  error-punt",
                    f"{arc}-redirect\n  error-punt\n  late",
                ),
                FEATURES.replace(
                    f"{arc}-acl\n  {arc}-policer", f"{arc}-policer\n  {arc}-acl"
                ),
            ):
                with (
                    self.subTest(arc=arc, features=features),
                    self.assertRaisesRegex(RuntimeError, arc),
                ):
                    check(features)


if __name__ == "__main__":
    unittest.main()
