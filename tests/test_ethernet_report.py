"""Exercise the output ACL replay gate without VPP or root access."""

import runpy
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
