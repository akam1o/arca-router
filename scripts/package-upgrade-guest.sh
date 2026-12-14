#!/bin/bash
# Boot a fresh overlay, never install the packages on the host.
set -euo pipefail
if [[ $# -lt 6 ]]; then
    echo "usage: $0 IMAGE.qcow2 OLD NEW VPP CORE INFRA [DEPENDENCY ...]" >&2
    exit 2
fi
base=$(realpath "$1")
shift
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/seed"
cp -- "$@" "$work/seed/"
network=(-netdev 'user,id=mgmt' -device 'virtio-net-pci,netdev=mgmt,romfile=')
cmdline='console=ttyS0 root=/dev/vda1 rw panic=5'
disk=6G
memory=2304
format=${1##*.}
if [[ $format == rpm ]]; then
    cmdline='console=ttyS0 root=/dev/vda4 rw panic=5 systemd.mask=NetworkManager-wait-online.service'
    disk=12G
    memory=3328
elif [[ $format != deb ]]; then
    echo 'Expected DEB or RPM packages' >&2
    exit 2
fi
if (( $# > 5 )); then
    touch "$work/seed/offline"
    network=(-nic none)
    cmdline+=' systemd.mask=systemd-networkd-wait-online.service'
fi
cp "$(dirname "$0")/package-upgrade-lab.sh" "$work/seed/user-data"
cp "$(dirname "$0")/backup-sqlite.py" "$work/seed/"
cd "$work/seed"
echo 'instance-id: arca-package' >meta-data
sha256sum -- *."$format" backup-sqlite.py >checksums
genisoimage -quiet -output ../seed.iso -volid cidata -joliet -rock .
cd ..
qemu-img create -f qcow2 -F qcow2 -b "$base" test.qcow2 "$disk"
boot=()
if [[ -n ${LAB_KERNEL:-} ]]; then
    boot=(-kernel "$LAB_KERNEL" -initrd "${LAB_INITRD:?set LAB_INITRD}" -append "$cmdline")
fi
timeout 600 qemu-system-x86_64 -enable-kvm -cpu host -m "$memory" -smp 2 \
    -smbios type=1,serial=arca-disposable-upgrade -display none -vga none -no-reboot \
    -serial stdio -monitor none -drive file=test.qcow2,if=virtio,format=qcow2 \
    -cdrom seed.iso "${network[@]}" \
    "${boot[@]}" | tee serial.log
grep -q '^PASS package upgrade and rollback' serial.log
