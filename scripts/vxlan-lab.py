"""Run a static or dynamic VXLAN lab on two or three Linux/amd64 VPP hosts."""

import argparse
import contextlib
import ipaddress
import shlex
import subprocess
import tempfile
from pathlib import Path


@contextlib.contextmanager
def endpoint(binary, host, port, local, vteps, evpn, stability, mobility):
    # Use a single SSH session: transfer precisely the binary length, then
    # keep stdin open for the barriers. The remote shell owns cleanup.
    script = f"""set -eu
test "$(uname -m)" = x86_64
bin=$(mktemp)
trap 'rm -f "$bin"' EXIT
head -c {len(binary)} > "$bin"
test "$(wc -c < "$bin")" -eq {len(binary)}
chmod 700 "$bin"
LC_ALL=C ARCA_VXLAN_LAB=1 ARCA_EVPN_LAB={int(evpn)} ARCA_EVPN_STABILITY={int(stability)} ARCA_EVPN_IRB=0 ARCA_EVPN_MOBILITY={int(mobility)} LOCAL_VTEP={local} LAB_VTEPS={vteps} VPP_PORT={shlex.quote(port)} \
"$bin" -test.v -test.run '^TestVXLANLab$'
"""
    with subprocess.Popen(
        ["ssh", "-T", "-oBatchMode=yes", "-oConnectTimeout=8", "--", host,
         "sudo -n sh -c " + shlex.quote(script)],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE,
    ) as proc:
        try:
            proc.stdin.write(binary)
            proc.stdin.flush()
            yield proc
        finally:
            proc.stdin.close()
            for line in proc.stdout:
                print(host, line.decode().rstrip(), flush=True)
            if proc.wait():
                raise SystemExit(f"{host}: lab failed; inspect cleanup output")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--evpn", action="store_true", help="also test isolated FRR EVPN peers")
    parser.set_defaults(irb=False)
    parser.add_argument("--mobility", action="store_true", help="exercise repeated moves and duplicate MAC suppression")
    parser.add_argument("--stability", action="store_true",
                        help="exercise zebra read failures, bgpd restart and VTEP flaps with continuous probes")
    parser.add_argument("--third", nargs=3, metavar=("HOST", "PORT", "VTEP"),
                        help="third EVPN speaker; host A is the control transport hub")
    for suffix in ("a", "b"):
        parser.add_argument("host_" + suffix, help="SSH destination (user@host)")
        parser.add_argument("port_" + suffix, help="existing VPP interface name")
        parser.add_argument("vtep_" + suffix, type=ipaddress.IPv4Address)
    args = parser.parse_args()
    if (args.stability or args.mobility) and not (args.evpn and args.third):
        parser.error("--stability and --mobility require --evpn and --third")
    nodes = [(args.host_a, args.port_a, args.vtep_a), (args.host_b, args.port_b, args.vtep_b)]
    if args.third:
        if not args.evpn:
            parser.error("--third requires --evpn")
        host, port, addr = args.third
        nodes.append((host, port, ipaddress.IPv4Address(addr)))
    if len({n[0] for n in nodes}) != len(nodes) or len({n[2] for n in nodes}) != len(nodes):
        parser.error("provide distinct hosts and VTEP addresses")
    vteps = ",".join(str(n[2]) for n in nodes)
    with tempfile.TemporaryDirectory() as tmp:
        target = Path(tmp) / "vxlan.test"
        subprocess.run(
            ["env", "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "go", "test",
             "-c", "-tags", "integration", "-o", target, "./internal/southbound/vpp"],
            cwd=Path(__file__).resolve().parents[1], check=True,
        )
        binary = target.read_bytes()
    with contextlib.ExitStack() as stack:
        peers = {
            host: stack.enter_context(endpoint(binary, host, port, local, vteps, args.evpn, args.stability, args.mobility))
            for host, port, local in nodes
        }
        synchronize(args, peers)


def synchronize(args, peers):
    stages = ["READY"]
    if args.evpn:
        if args.irb:
            stages.append("TYPE5")
        stages.append("IMET")
        if args.irb:
            stages.extend(["ROUTED", "IRBOK", "ADOPTED5"])
            for cycle in range(args.cycles):
                stages.extend(f"{stage}5-{cycle}" for stage in ("WITHDRAW", "RESTORE", "REJOIN"))
            stages.append("DRAIN5")
        stages.extend(["ACCESS", "MAC", "FORWARDED"])
        if args.third:
            stages.extend(["BUM", "FLOODED", "LEARNED", "RELEASED", "MOVED", "UNICAST", "DELIVERED"])
            stages.extend(["PREEMPTED", "RETURN", "RETURNED"])
            if args.mobility:
                stages.extend(f"MOVE{i}" for i in range(1, 7))
                stages.extend(["THAW", "RELEARNED", "THAWPROBE", "THAWDELIVERED"])
        if args.stability:
            stages.extend(["PROBING", "BLIND", "READABLE"])
            for cycle in range(4):
                stages.extend([f"DOWN{cycle}", f"UP{cycle}", f"CHECKED{cycle}"])
            stages.append("STABLE")
        stages.extend(["WITHDRAW", "ISOLATED", "REJOINED"])
    for stage in stages + ["VERIFIED"]:
        marker = f"{stage}\n".encode()
        for host, proc in peers.items():
            for line in proc.stdout:
                print(host, line.decode().rstrip(), flush=True)
                if line == marker:
                    break
            else:
                raise SystemExit(f"{host} did not reach {stage}")
        for proc in peers.values():
            proc.stdin.write(marker)
            proc.stdin.flush()


if __name__ == "__main__":
    main()
