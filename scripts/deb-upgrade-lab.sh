#!/bin/bash
# NoCloud user-data for a disposable Debian 13 guest only.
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
old=$(dpkg-deb -f ./arca-router_0.20.0-*.deb Version)
new=$(dpkg-deb -f ./arca-router_1.*.deb Version)
dpkg --compare-versions "$new" gt "$old"
# The package otherwise reserves up to 2 GiB in hugepages during install.
# This small guest uses 4 KiB buffers and only starts VPP after configuration.
export VPP_INSTALL_SKIP_SYSCTL=1
systemctl mask --runtime vpp.service
if [[ -e offline ]]; then
    packages=()
    for file in ./*.deb; do
        [[ $file == ./arca-router_1.* ]] || packages+=("$file")
    done
    apt-get -y --no-install-recommends install "${packages[@]}"
else
    apt-get -q -o Acquire::Languages=none -o Acquire::IndexTargets::deb-src::Sources::DefaultEnabled=false update
    apt-get -y --no-install-recommends install ./libvppinfra_*.deb ./vpp_*.deb ./vpp-plugin-core_*.deb \
        ./arca-router_0.20.0-*.deb iputils-ping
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
sed -i -E 's/^(bgpd|ospfd|ospf6d|vrrpd|bfdd)=no$/\1=yes/' /etc/frr/daemons
systemctl unmask --runtime vpp.service
systemctl restart vpp frr
for i in {1..50}; do
    if vppctl show version; then break; fi
    sleep 0.2
done
vtysh -c 'show version' | sed -n '1p'
cd /etc/arca-router
echo 'interfaces:' >hardware.yaml
echo 'set system host-name package-lab' >arca-router.conf
for i in 1 2; do
    ip netns add "ce$i"
    ip link add "link$i" type veth peer name edge netns "ce$i"
    ip link set "link$i" up
    ip -n "ce$i" link set edge up
    ip -n "ce$i" addr add "10.42.$i.2/24" dev edge
    ip -n "ce$i" route add default via "10.42.$i.1"
    vppctl create host-interface name "link$i"
    vppctl set interface tag "host-link$i" "pci=0000:0$i:00.0"
    printf "  - name: ge-0/0/%d\n    pci: '0000:0%d:00.0'\n    driver: af_packet\n" "$((i-1))" "$i" >>hardware.yaml
    echo "set interfaces ge-0/0/$((i-1)) unit 0 family inet address 10.42.$i.1/24" >>arca-router.conf
done
chgrp arca-router hardware.yaml arca-router.conf
chmod 0640 hardware.yaml arca-router.conf
sha256sum /etc/arca-router/{hardware.yaml,arca-router.conf} /etc/vpp/startup.conf >/root/config.sha256

verify() {
    for i in {1..50}; do
        if arca show configuration >/run/config.out; then break; fi
        sleep 0.2
    done
    grep -F "$1" /run/config.out
    [[ $(dpkg-query -W -f='${Version}' arca-router) == "$2" ]]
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
        ip netns exec ce1 ping -c 3 -W 1 -i 0.2 10.42.2.2 >/dev/null
    fi
    ip netns exec ce1 ping -c 3 -W 1 -i 0.2 10.42.2.2 | tee /run/verify.log
    grep -q '3 received, 0% packet loss' /run/verify.log
}

change_hostname() {
    printf 'configure\nset system host-name %s\ncommit\nexit\nexit\n' "$1" | arca
    arca show configuration | grep -F "$1"
    arca check upgrade | grep -F 'rollback archive validation: ok'
}

systemctl enable --now arca-routerd
verify package-lab "$old"
change_hostname before-upgrade
cd /mnt/packages
ip netns exec ce1 ping -D -i 0.02 -c 1500 -W 1 10.42.2.2 >/run/traffic.log &
probe=$!
sleep 1
systemctl stop arca-routerd
db=/var/lib/arca-router/config.db
test ! -s "$db-wal"
cp -p "$db" /root/backup.db
dpkg -i ./arca-router_1.*.deb
systemctl start arca-routerd
verify before-upgrade "$new"
change_hostname after-upgrade
systemctl stop arca-routerd
test ! -s "$db-wal"
dpkg -i ./arca-router_0.20.0-*.deb
cp -p /root/backup.db "$db"
systemctl start arca-routerd
verify before-upgrade "$old"
change_hostname restored
# Let the final in-flight request finish. SIGINT can count it as a loss.
kill -0 "$probe"
wait "$probe"
tail -4 /run/traffic.log
awk '/bytes from/ {
    split($6, seq, "=")
    if (seq[2] != prev+1) print "sequence gap:", prev, seq[2], $1
    prev=seq[2]
}' /run/traffic.log
grep -F '1500 packets transmitted, 1500 received, 0% packet loss' /run/traffic.log
echo "PASS package upgrade and rollback"
