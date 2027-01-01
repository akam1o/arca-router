#!/bin/bash
# NoCloud user-data for disposable Debian guests only.
set -euo pipefail
[[ $(cat /sys/class/dmi/id/product_serial) == arca-disposable-upgrade ]]
[[ ! -e /etc/arca-router && ! -e /var/lib/arca-router ]]
systemctl mask --runtime --now serial-getty@ttyS0.service
exec > /dev/console 2>&1
trap 'systemctl poweroff' EXIT
set -E
trap 'echo "FAIL package lab line $LINENO"; journalctl --no-pager -n 30 -u arca-routerd -u vpp -u frr' ERR
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
mkdir /mnt/packages
mount -o ro /dev/disk/by-label/cidata /mnt/packages
cd /mnt/packages
sha256sum -c checksums
# The package otherwise reserves up to 2 GiB in hugepages during install.
# This small guest uses 4 KiB buffers and only starts VPP after configuration.
systemctl mask --runtime vpp.service
mapfile -t order <upgrade-order
[[ ${#order[@]} == 2 ]]
for name in "${order[@]}"; do
    [[ $name == arca-router_*.deb && $name != */* ]]
    [[ $(dpkg-deb -f "./$name" Package) == arca-router ]]
done
old_deb="./${order[0]}"
new_deb="./${order[1]}"
old=$(dpkg-deb -f "$old_deb" Version)
new=$(dpkg-deb -f "$new_deb" Version)
dpkg --compare-versions "$new" gt "$old"
# 1.8 renamed statements that 1.6 and 1.7 store. Start those sources with
# one, so the upgraded daemon has to read it from the datastore.
renamed=0
if dpkg --compare-versions "$old" ge '1.6.0~' && dpkg --compare-versions "$old" lt '1.8.0~' &&
    dpkg --compare-versions "$new" ge '1.8.0~'; then
    renamed=1
fi
export VPP_INSTALL_SKIP_SYSCTL=1
installed() { dpkg-query -W -f='${Version}' arca-router; }
upgrade=(dpkg -i "$new_deb")
rollback=(dpkg -i "$old_deb")
count=1500
if [[ -e offline ]]; then
    packages=()
    for file in ./*.deb; do
        [[ $file == "$new_deb" ]] || packages+=("$file")
    done
    apt-get -y --no-install-recommends install "${packages[@]}"
else
    apt-get -q -o Acquire::Languages=none -o Acquire::IndexTargets::deb-src::Sources::DefaultEnabled=false update
    apt-get -y --no-install-recommends install ./libvppinfra_*.deb ./vpp_*.deb ./vpp-plugin-core_*.deb \
        "$old_deb" iputils-ping
    if [[ -f readiness-lab.py ]]; then
        apt-get -y --no-install-recommends install ethtool openssh-client
    fi
fi
cat >/etc/vpp/startup.conf <<'EOF'
unix { nodaemon cli-listen /run/vpp/cli.sock gid vpp }
api-segment { gid vpp }
socksvr { default }
buffers { buffers-per-numa 4096 page-size 4K }
plugins {
  plugin linux_cp_plugin.so { enable }
  plugin linux_nl_plugin.so { enable }
  plugin vrrp_plugin.so { disable }
}
linux-cp { lcp-sync }
EOF
if [[ -f heap-mode && $(cat heap-mode) == hugetlb ]]; then
    grep -Eq '^HugePages_Total: +512$' /proc/meminfo
    echo 'memory { main-heap-size 1G main-heap-page-size 2M }' >>/etc/vpp/startup.conf
fi
sed -i -E 's/^(bgpd|ospfd|ospf6d|vrrpd|bfdd)=no$/\1=yes/' /etc/frr/daemons
if [[ -f zebra-request ]]; then
    [[ $(cat zebra-request) == 167772160 ]]
    grep -Eq '^zebra_options=.* -s 90000000"' /etc/frr/daemons
    sed -i '/^zebra_options=/s/ -s 90000000"/ -s 167772160"/' /etc/frr/daemons
fi
systemctl unmask --runtime vpp.service
dropin=/usr/lib/systemd/system/vpp.service.d/50-arca-netlink.conf
helper=/usr/lib/arca-router/netlink-buffer-floor
if dpkg --compare-versions "$old" ge 1.0.0; then
    [[ -f $dropin && -x $helper ]]
    sha256sum "$dropin" "$helper" >/run/original-netlink.sha256
else
    [[ ! -e $dropin && ! -e $helper ]]
fi
if [[ -f rmem-max ]]; then
    [[ $(cat rmem-max) == 16777216 ]]
    sysctl -qw net.core.rmem_max=16777216
fi
systemctl restart vpp frr
for i in {1..50}; do
    if vppctl show version; then break; fi
    sleep 0.2
done
vtysh -c 'show version' | sed -n '1p'
# FRR can re-enable kernel forwarding on reload. Exclude only the CE
# transit flow from Linux routing in this disposable guest.
ip -4 rule add pref 100 from 10.42.1.2 to 10.42.2.2 blackhole
ip -4 rule add pref 101 from 10.42.2.2 to 10.42.1.2 blackhole
cd /etc/arca-router
echo 'interfaces:' >hardware.yaml
echo 'set system host-name package-lab' >arca-router.conf
if [[ $renamed == 1 ]]; then
    # SNMP stays disabled: the earlier statement needs "enabled true".
    echo 'set system services snmp community package-lab' >>arca-router.conf
fi
# Match afPacketMACForHost on first boot and after a lab VPP restart.
# Both invocations use the same host veth; leave CE ARP resolution dynamic.
cat >/run/lab-links.sh <<'EOF'
set -eu
for attempt in {1..100}; do
    if vppctl show version; then break; fi
    sleep 0.1
done
for i in 1 2; do
    mac=$(<"/sys/class/net/link$i/address")
    if [[ -d /mnt/packages/recovery ]]; then
        [[ $mac == "02:00:00:00:01:0$i" ]] || { echo "unexpected link$i address: $mac" >&2; exit 1; }
    fi
    vppctl create host-interface name "link$i" hw-addr "02:fe:${mac#*:*:}"
    vppctl set interface tag "host-link$i" "pci=0000:0$i:00.0"
done
EOF
for i in 1 2; do
    ip netns add "ce$i"
    if [[ -d /mnt/packages/recovery ]]; then
        # Set both addresses in the creation request, before link discovery.
        ip link add name "link$i" address "02:00:00:00:01:0$i" type veth \
            peer name edge address "02:00:00:00:00:0$i" netns "ce$i"
    else
        ip link add "link$i" type veth peer name edge netns "ce$i"
    fi
    ip link set "link$i" arp off up
    ip -n "ce$i" link set edge up
    if [[ -f /mnt/packages/readiness-lab.py || -d /mnt/packages/recovery ]]; then
        # Match the CE offload settings used by the subsequent scale tests.
        ip netns exec "ce$i" ethtool -K edge tx off
    fi
    ip -n "ce$i" addr add "10.42.$i.2/24" dev edge
    ip -n "ce$i" route add default via "10.42.$i.1"
    printf "  - name: ge-0/0/%d\n    pci: '0000:0%d:00.0'\n    driver: af_packet\n" "$((i-1))" "$i" >>hardware.yaml
    echo "set interfaces ge-0/0/$((i-1)) unit 0 family inet address 10.42.$i.1/24" >>arca-router.conf
done
bash /run/lab-links.sh
chgrp arca-router hardware.yaml arca-router.conf
chmod 0640 hardware.yaml arca-router.conf
sha256sum /etc/arca-router/{hardware.yaml,arca-router.conf} /etc/vpp/startup.conf >/root/config.sha256

probe_ce() {
    local output=$1
    local unit="arca-ping-$BASHPID-$RANDOM"
    shift
    systemd-run --quiet --wait --collect --unit="$unit" \
        -p NetworkNamespacePath=/run/netns/ce1 -p StandardOutput=journal \
        /usr/bin/ping "$@" 10.42.2.2
    journalctl --sync
    journalctl -b --no-pager -o cat "_SYSTEMD_UNIT=$unit.service" >"$output"
}

verify() {
    ip -4 rule show pref 100 | grep -F 'from 10.42.1.2 to 10.42.2.2 blackhole'
    ip -4 rule show pref 101 | grep -F 'from 10.42.2.2 to 10.42.1.2 blackhole'
    for i in {1..50}; do
        if arca show configuration >/run/config.out; then break; fi
        sleep 0.2
    done
    grep -F "$1" /run/config.out
    [[ $(installed) == "$2" ]]
    local pid
    pid=$(systemctl show --property MainPID --value arca-routerd)
    [[ /proc/$pid/exe -ef /usr/sbin/arca-routerd ]]
    [[ $(stat -c %U "/proc/$pid") == arca-router ]]
    arca version
    systemctl is-active arca-routerd frr vpp
    systemctl is-enabled arca-routerd
    sha256sum -c /root/config.sha256
    arca show lcp | tee /run/lcp.out
    grep -w consistent /run/lcp.out
    grep -E '^Pairs[[:space:]]+2$' /run/lcp.out
    if [[ $1 == package-lab ]]; then
        # Resolve both next hops before starting the measurement window.
        probe_ce /run/warmup.log -c 3 -W 1 -i 0.2
    fi
    probe_ce /run/verify.log -c 3 -W 1 -i 0.2
    cat /run/verify.log
    if ! grep -q '3 received, 0% packet loss' /run/verify.log; then
        for ce in ce1 ce2; do
            ip -n "$ce" -s link show edge
            ip -n "$ce" neigh show
        done
        ip -br address
        vppctl show interface
        vppctl show ip neighbors
        return 1
    fi
}

change_hostname() {
    printf 'configure\nset system host-name %s\ncommit and-quit\nexit\n' "$1" | arca
    arca show configuration | grep -F "$1"
    arca check upgrade | grep -F 'rollback archive validation: ok'
}

export_config() {
    local path=$1
    arca check upgrade backup "$path" | grep -F "backup path: writable $path"
    arca backup configuration "$path"
    [[ -s $path && $(stat -c %a "$path") == 600 ]]
    grep -Fx "set system host-name $2" "$path"
}

verify_backup_restore() {
    local before=/root/before.conf after=/root/after.conf expected=/root/before.conf
    if [[ $renamed == 1 ]]; then
        # The old export keeps the earlier statement. Restoring it has to
        # give what the upgraded daemon read from the datastore.
        expected=/root/upgraded.conf
    fi
    export_config "$after" after-upgrade
    sha256sum "$after" >/root/after.sha256
    # Restore an export produced by the old CLI on the upgraded daemon.
    printf 'configure\nrestore configuration %s\ncommit check\ncommit and-quit\nexit\n' "$before" |
        arca | tee /run/restore.out
    grep -Fq 'configuration check succeeds' /run/restore.out
    grep -Fq 'commit complete' /run/restore.out
    export_config /root/roundtrip.conf before-upgrade
    [[ $(sha256sum "$expected" | cut -d' ' -f1) == "$(sha256sum /root/roundtrip.conf | cut -d' ' -f1)" ]]
    # The running text now differs from the file we must not overwrite.
    if arca backup configuration "$after" >/run/overwrite.out 2>&1; then
        echo "FAIL backup replaced an existing file"
        exit 1
    fi
    grep -Fq 'create backup file' /run/overwrite.out
    sha256sum -c /root/after.sha256
    [[ -z $(find /root -maxdepth 1 -name '.arca-backup-*.tmp' -print -quit) ]]
    echo "PASS configuration backup round trip and overwrite protection"
}

systemctl enable --now arca-routerd
verify package-lab "$old"
change_hostname before-upgrade
export_config /root/before.conf before-upgrade
if [[ $renamed == 1 ]]; then
    grep -Fx 'set system services snmp community package-lab' /root/before.conf
fi
cd /mnt/packages
vpp_invocation=$(systemctl show vpp --property=InvocationID --value)
[[ $vpp_invocation =~ ^[0-9a-f]{32}$ ]]
probe_ce /run/traffic.log -D -i 0.02 -c "$count" -W 1 &
probe=$!
sleep 1
start=$EPOCHREALTIME
db=/var/lib/arca-router/config.db
pid=$(systemctl show --property MainPID --value arca-routerd)
[[ $pid -gt 0 ]]
python3 backup-sqlite.py "$db" /root/backup.db | tee /run/online.json
[[ $(stat -c %a /root/backup.db) == 600 ]]
[[ $(systemctl show --property MainPID --value arca-routerd) == "$pid" ]]
digest=$(python3 -c 'import json; print(json.load(open("/run/online.json"))["sha256"])')
[[ $digest == "$(sha256sum /root/backup.db | cut -d' ' -f1)" ]]
echo "PASS online SQLite snapshot $digest"
systemctl stop arca-routerd
test ! -s "$db-wal"
upgrade_start=$EPOCHREALTIME
"${upgrade[@]}"
systemctl start arca-routerd
verify before-upgrade "$new"
if dpkg --compare-versions "$old" ge '1.6.0~'; then
    arca show system database | grep -E 'SQLite schema: 3 +Running version: 2'
    arca show system database | grep -F 'Worker running: true'
    if compgen -G '/var/lib/arca-router/.arca-rebuild-*' >/dev/null; then
        echo 'Unexpected SQLite rebuild on schema 3 upgrade' >&2
        exit 1
    fi
    echo 'PASS SQLite schema 3 retained without rebuild'
elif dpkg --compare-versions "$new" ge '1.6.0~'; then
    arca show system database | grep -F 'SQLite schema: 3'
    arca show system database | grep -F 'Worker running: true'
    python3 - <<'PY'
import json
import runpy
from pathlib import Path

backup, = Path("/var/lib/arca-router").glob(".arca-rebuild-*/backup.db")
saved = json.loads(Path("/run/online.json").read_text())
assert backup.stat().st_mode & 0o777 == 0o600
assert runpy.run_path("backup-sqlite.py")["verify"](backup) == {
    "schema": saved["schema"], "commit_id": saved["commit_id"]
}
print("PASS automatic SQLite upgrade, matching pre-upgrade snapshot and active worker")
PY
fi
if [[ $renamed == 1 ]]; then
    # Exports keep the community that show configuration redacts.
    export_config /root/upgraded.conf before-upgrade
    grep -Fx 'set snmp disable' /root/upgraded.conf
    grep -Fx 'set snmp community package-lab authorization read-only' /root/upgraded.conf
    if grep -F 'system services snmp' /root/upgraded.conf; then
        echo 'FAIL package lab kept an earlier statement'
        exit 1
    fi
    echo 'PASS earlier statements read in the Junos MX hierarchy'
fi
change_hostname after-upgrade
verify_backup_restore
# Make the new database distinguishable from the saved one on rollback.
change_hostname before-rollback
rollback_start=$EPOCHREALTIME
systemctl stop arca-routerd
test ! -s "$db-wal"
"${rollback[@]}"
[[ $(systemctl show --property MainPID --value arca-routerd) == 0 ]]
mkdir -m 700 /root/failed-state
for file in "$db" "$db-wal" "$db-shm" "$db-journal"; do
    if [[ -e $file ]]; then mv "$file" /root/failed-state/; fi
done
install -o arca-router -g arca-router -m 0600 /root/backup.db "$db"
python3 backup-sqlite.py --verify /run/online.json "$db" >/dev/null
echo "PASS restored SQLite snapshot $digest"
systemctl start arca-routerd
verify before-upgrade "$old"
change_hostname restored
end=$EPOCHREALTIME
# Let the final in-flight request finish. SIGINT can count it as a loss.
kill -0 "$probe"
wait "$probe"
[[ $(systemctl show vpp --property=InvocationID --value) == "$vpp_invocation" ]]
echo "PASS upgrade trace $vpp_invocation $start $upgrade_start $rollback_start $end $(sha256sum /run/traffic.log | cut -d' ' -f1)"
tail -4 /run/traffic.log
awk -v start="$start" -v end="$end" -v count="$count" '/bytes from/ {
    split($6, seq, "=")
    time=substr($1, 2, length($1)-2)+0
    if (!prev) first=time
    else if (time-last > gap) gap=time-last
    if (seq[2] != prev+1) {
        print "sequence gap:", prev, seq[2], $1
        bad=1
    }
    last=time
    prev=seq[2]
} END {
    printf "max_reply_gap_ms %.2f\n", gap*1000
    if (bad || prev != count || first >= start || last <= end) exit 1
}' /run/traffic.log
grep -F "$count packets transmitted, $count received, 0% packet loss" /run/traffic.log

# The scored upgrade must not restart VPP. Only after the rollback and
# traffic window, reinstall the candidate in this throwaway guest.
if [[ -f /run/original-netlink.sha256 ]]; then
    sha256sum -c /run/original-netlink.sha256
    [[ -x $helper ]]
else
    [[ ! -e $dropin && ! -e $helper ]]
fi
systemctl stop arca-routerd
"${upgrade[@]}"
systemctl stop arca-routerd
[[ -f $dropin && -x /usr/lib/arca-router/netlink-buffer-floor ]]
systemctl show vpp -p DropInPaths --value | grep -F "$dropin"
if dpkg --compare-versions "$new" ge '1.6.0~' && dpkg --compare-versions "$old" lt '1.6.0~'; then
    # Exercise the packaged unit against a deliberately incomplete copy.
    # Preserve the actual guest database for the second upgrade.
    [[ ! -e "$db-wal" && ! -e "$db-shm" && ! -e "$db-journal" ]]
    mv "$db" "$db.good"
    install -o arca-router -g arca-router -m 0600 /root/backup.db "$db"
    python3 - "$db" <<'PY'
import sqlite3
import sys
from contextlib import closing
with closing(sqlite3.connect(sys.argv[1])) as db:
    db.execute("CREATE TABLE unexpected(x)")
PY
    sha256sum "$db" >/run/rejected.sha256
    systemctl start arca-routerd || true
    for i in {1..50}; do
        if systemctl is-failed --quiet arca-routerd; then break; fi
        sleep 0.2
    done
    systemctl is-failed --quiet arca-routerd
    [[ $(systemctl show arca-routerd -p ExecMainStatus --value) == 78 ]]
    [[ $(systemctl show arca-routerd -p NRestarts --value) == 0 ]]
    sha256sum -c /run/rejected.sha256
    systemctl reset-failed arca-routerd
    for file in "$db" "$db-wal" "$db-shm" "$db-journal"; do
        if [[ -e $file ]]; then mv "$file" "$file.rejected"; fi
    done
    mv "$db.good" "$db"
    echo "PASS unsupported layout refused without restart or source modification"
fi
# Check the actual packaged service account and VPP CLI socket. Keep
# diagnostics outside the measured upgrade window and rollback history.
mkdir -p /run/systemd/system/arca-routerd.service.d
cat >/run/systemd/system/arca-routerd.service.d/lab.conf <<'EOF'
[Service]
ExecStart=
ExecStart=/usr/sbin/arca-routerd -config /etc/arca-router/arca-router.conf -hardware /etc/arca-router/hardware.yaml -datastore /var/lib/arca-router/config.db -route-watch 10.42.2.2,2001:db8:2::2 -metrics-listen 127.0.0.1:9090
EOF
systemctl daemon-reload
systemctl start arca-routerd
for i in {1..50}; do
    if arca show configuration >/run/lab-current.conf; then break; fi
    sleep 0.2
done
grep -q 'set system host-name restored' /run/lab-current.conf
[[ $(ps -o user:32= -p "$(systemctl show --property MainPID --value arca-routerd)" | xargs) == arca-router ]]
arca >/run/lab-filter.log <<'EOF'
configure
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64
set firewall family inet6 filter EDGE term default then accept
set interfaces ge-0/0/1 unit 0 family inet6 filter output EDGE
commit and-quit
exit
EOF
grep -q 'commit complete' /run/lab-filter.log
arca check upgrade | grep -F 'local ip6-punt order: ok'
for i in {1..40}; do
    arca show lcp >/run/watch.out
    # An earlier sample may still show agreement on the default route.
    if grep -Fxq 'Route watch 10.42.2.2: ok (zebra=10.42.2.0/24 linux=10.42.2.0/24 vpp=10.42.2.0/24)' /run/watch.out &&
       grep -Fxq 'Route watch 2001:db8:2::2: ok (zebra=2001:db8:2::/64 linux=2001:db8:2::/64 vpp=2001:db8:2::/64)' /run/watch.out; then
        break
    fi
    sleep 0.5
done
cat /run/watch.out
python3 - <<'PY'
from pathlib import Path
import urllib.request

lines = Path("/run/watch.out").read_text().splitlines()
with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=5) as response:
    metrics = response.read().decode().splitlines()
for addr, prefix in (("10.42.2.2", "10.42.2.0/24"), ("2001:db8:2::2", "2001:db8:2::/64")):
    assert f"Route watch {addr}: ok (zebra={prefix} linux={prefix} vpp={prefix})" in lines
    assert f'arca_router_route_watch_state{{destination="{addr}",state="ok"}} 1' in metrics
assert "arca_router_vpp_netlink_available 1" in metrics
print("PASS packaged route watch IPv4 IPv6 Netlink")
PY
if [[ -f /mnt/packages/package-recovery.py ]]; then
    python3 -u /mnt/packages/package-recovery.py
fi
if [[ -d /mnt/packages/recovery ]]; then
    modprobe virtio_console
    port=/dev/virtio-ports/org.arca.recovery
    [[ -c $port ]]
    mkdir -m 700 /root/bgp
    (
        cd /root/bgp
        trap 'journalctl -b --no-pager -u frr -u vpp -u arca-routerd >units.log; tar cf - . >"$port"' EXIT
        python3 -u /mnt/packages/recovery/package-bgp-recovery.py >capture.log 2>&1 ||
            { tail -20 capture.log | cut -c1-300; exit 1; }
        tail -1 capture.log
    )
fi
systemctl stop arca-routerd
for initial in 212992 16777216; do
    sysctl -qw net.core.rmem_max="$initial"
    systemctl restart vpp
    for i in {1..50}; do
        if vppctl show version; then break; fi
        sleep 0.2
    done
    # linux-nl subscribes when the first LCP pair appears. The original
    # AF_PACKET interfaces and taps disappear with the previous VPP.
    vppctl create host-interface name link1
    vppctl set interface state host-link1 up
    vppctl lcp create host-link1 host-if arca-lab0
    for i in {1..50}; do
        if vppctl show file | grep -q 'linux-cp netlink route socket'; then break; fi
        sleep 0.2
    done
    python3 - "$initial" <<'PY'
import ctypes
import os
import socket
import subprocess
import sys
from pathlib import Path

initial = int(sys.argv[1])
limit = int(Path("/proc/sys/net/core/rmem_max").read_text())
assert limit == max(initial, 8388608), (initial, limit)
pid = int(subprocess.check_output(["systemctl", "show", "vpp", "-p", "MainPID", "--value"]))
files = subprocess.check_output(["vppctl", "show", "file"], text=True)
row, = [line.split() for line in files.splitlines() if "linux-cp netlink route socket" in line]
fd = ctypes.CDLL(None).pidfd_getfd(os.pidfd_open(pid), int(row[0]), 0)
assert fd >= 0 and row[5] == f"socket:[{os.fstat(fd).st_ino}]"
with socket.socket(fileno=fd) as sock:
    assert (sock.family, sock.proto) == (socket.AF_NETLINK, socket.NETLINK_ROUTE)
    size = sock.getsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF)
    assert 16777216 <= size <= 2 * limit
print(f"PASS VPP Netlink startup initial={initial} limit={limit} effective={size}")
PY
    if [[ $initial == 212992 && -f readiness-lab.py ]]; then
        # Use a fresh network/PID/mount namespace in the guest with the
        # ceiling just applied by the installed VPP service drop-in.
        modprobe virtio_console
        port=/dev/virtio-ports/org.arca.scale
        [[ -c $port ]]
        mkdir -m 700 /root/scale
        (
            cd /root/scale
            trap 'tar czf - . >"$port"' EXIT
            cp /run/traffic.log upgrade.ping
            unshare -nm --propagation private -pf --kill-child --mount-proc \
                python3 -u /mnt/packages/readiness-lab.py / --routes 10000 \
                --dynamic-arp --route-traffic --sample-netlink --netlink-buffer default \
                --check-route-monitor --evidence-dir "$PWD/run" >scale.log 2>&1 ||
                { tail -12 scale.log; exit 1; }
            python3 /mnt/packages/route-scale-report.py scale.log \
                --evidence-dir run --package-dir / --require-default-10k >report.json
            python3 - <<'PY'
import json
from pathlib import Path

add, withdraw = json.loads(Path("report.json").read_text())
assert withdraw["verified_default_10k"]
assert all(r["netlink"]["before_bytes"] == 16777216 for r in (add, withdraw))
print("PASS packaged default 10000 routes", add["converged_ms"], withdraw["converged_ms"])
PY
            if [[ -f /mnt/packages/bgp-max ]]; then
                maximum=$(cat /mnt/packages/bgp-max)
                case "$maximum" in
                    10000|20000|25000|50000|100000) ;;
                    *) exit 2 ;;
                esac
                levels=(100 1000)
                for ((level=10000; level<=maximum; level+=5000)); do
                    levels+=("$level")
                done
                cycles=0
                placement=()
                if [[ -f /mnt/packages/bgp-split ]]; then
                    placement=(--split-cpu)
                fi
                if [[ -f /mnt/packages/bgp-flap ]]; then
                    [[ $maximum == 25000 && $(cat /mnt/packages/bgp-flap) == 3 ]]
                    cycles=3
                    levels=(100 1000 10000 25000)
                fi
                unshare -nm --propagation private -pf --kill-child --mount-proc \
                    python3 -u /mnt/packages/bgp-scale-lab.py / --levels "${levels[@]}" \
                    --flap-cycles "$cycles" "${placement[@]}" --evidence-dir "$PWD/bgp" >bgp.log 2>&1 ||
                    { tail -12 bgp.log; exit 1; }
                python3 /mnt/packages/bgp-scale-lab.py / --replay --require-sessions \
                    --flap-cycles "$cycles" --evidence-dir bgp >bgp.json
                python3 - "$cycles" "${levels[@]}" <<'PY'
import json
import sys
from pathlib import Path

report = json.loads(Path("bgp.json").read_text())
assert report.get("split_cpu", False) == Path("/mnt/packages/bgp-split").exists()
if report.get("split_cpu"):
    print("PASS split CPU VPP=1 zebra=0 reader=0")
assert report["buffer_mode"] == "default" and report["netlink"]["effective_bytes"] == 16777216
cycles = int(sys.argv[1])
levels = list(map(int, sys.argv[2:]))
assert [s["per_family"] for s in report["stages"]] == levels + levels[-2:] * cycles + [0]
print("PASS packaged BGP", sys.argv[-1], "per family" + (f" cycles={cycles}" if cycles else ""))
PY
            fi
        )
    fi
done
echo "PASS package upgrade and rollback"
