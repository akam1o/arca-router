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
printf '%s\n' "${1##*/}" "${2##*/}" >"$work/seed/upgrade-order"
network=(-netdev 'user,id=mgmt' -device 'virtio-net-pci,netdev=mgmt,romfile=')
cmdline='console=ttyS0 root=/dev/vda1 rw panic=5'
disk=6G
memory=2304
cpus=2
evidence=()
if [[ -n ${LAB_BGP_SPLIT_CPU:-} ]]; then
    [[ $LAB_BGP_SPLIT_CPU == 1 && -n ${LAB_BGP_MAX:-} ]] ||
        { echo 'LAB_BGP_SPLIT_CPU=1 requires LAB_BGP_MAX' >&2; exit 2; }
    echo 1 >"$work/seed/bgp-split"
fi
if [[ -n ${LAB_BGP_FLAP:-} ]]; then
    [[ $LAB_BGP_FLAP == 3 && ${LAB_BGP_MAX:-} == 25000 ]] ||
        { echo 'LAB_BGP_FLAP=3 requires LAB_BGP_MAX=25000' >&2; exit 2; }
    echo 3 >"$work/seed/bgp-flap"
fi
case ${LAB_BGP_MAX:-} in
    '') ;;
    10000|20000|25000|50000|100000)
        : "${LAB_SCALE_DIR:?LAB_BGP_MAX requires LAB_SCALE_DIR}"
        cp "$(dirname "$0")"/{bgp-scale-lab,ha_quorum}.py "$work/seed/"
        echo "$LAB_BGP_MAX" >"$work/seed/bgp-max"
        ;;
    *) echo 'LAB_BGP_MAX must be 10000, 20000, 25000, 50000 or 100000' >&2; exit 2 ;;
esac
for package in "$@"; do
    [[ $package == *.deb ]] || { echo "Expected DEB packages" >&2; exit 2; }
done
if (( $# > 5 )); then
    touch "$work/seed/offline"
    network=(-nic none)
    cmdline+=' systemd.mask=systemd-networkd-wait-online.service'
fi
cp "$(dirname "$0")/package-upgrade-lab.sh" "$work/seed/user-data"
cp "$(dirname "$0")/backup-sqlite.py" "$work/seed/"
if [[ ${LAB_RECOVERY:-0} == 1 ]]; then
    cp "$(dirname "$0")/package-recovery.py" "$work/seed/"
fi
if [[ -n ${LAB_BGP_ZEBRA_BUFFER:-} ]]; then
    [[ $LAB_BGP_ZEBRA_BUFFER == 160m && -n ${LAB_BGP_RECOVERY_DIR:-} ]] ||
        { echo 'LAB_BGP_ZEBRA_BUFFER=160m requires LAB_BGP_RECOVERY_DIR' >&2; exit 2; }
    echo 167772160 >"$work/seed/zebra-request"
fi
if [[ -n ${LAB_BGP_RECOVERY_DIR:-} ]]; then
    [[ ${LAB_RECOVERY:-0} == 1 && -z ${LAB_SCALE_DIR:-} && $# -gt 5 ]] ||
        { echo 'LAB_BGP_RECOVERY_DIR requires offline dependencies, LAB_RECOVERY=1 and no LAB_SCALE_DIR' >&2; exit 2; }
    mkdir -m 700 -- "$LAB_BGP_RECOVERY_DIR" "$work/seed/recovery"
    destination=$(realpath "$LAB_BGP_RECOVERY_DIR")
    [[ $destination != *,* ]] || exit 2
    evidence=(-device virtio-serial-pci
              -chardev "file,id=bgp,path=$destination/recovery.tar"
              -device virtserialport,chardev=bgp,name=org.arca.recovery)
    cp "$(dirname "$0")"/{readiness-lab,bgp-scale-lab,bgp_zebra,bgp_burst,bgp_stall,bgp_profile,bgp_heap,bgp_liveness,package-bgp-recovery}.py "$work/seed/recovery/"
    if [[ ${LAB_BGP_CPUS:-2} == 4 ]]; then
        cpus=4
    elif [[ ${LAB_BGP_CPUS:-2} != 2 ]]; then
        echo 'LAB_BGP_CPUS must be 2 or 4' >&2
        exit 2
    fi
fi
if [[ -n ${LAB_BGP_PACE_MS:-} ]]; then
    [[ -n ${LAB_BGP_RECOVERY_DIR:-} && $LAB_BGP_PACE_MS =~ ^(0|500|1000)$ ]] ||
        { echo 'LAB_BGP_PACE_MS=0, 500 or 1000 requires LAB_BGP_RECOVERY_DIR' >&2; exit 2; }
    echo "$LAB_BGP_PACE_MS" >"$work/seed/pace-ms"
fi
if [[ -n ${LAB_BGP_DUMP_DELAY:-} ]]; then
    [[ ${LAB_BGP_PACE_MS:-} == 0 && $LAB_BGP_DUMP_DELAY =~ ^(0|15)$ ]] ||
        { echo 'LAB_BGP_DUMP_DELAY=0 or 15 requires LAB_BGP_PACE_MS=0' >&2; exit 2; }
    echo "$LAB_BGP_DUMP_DELAY" >"$work/seed/dump-delay"
fi
if [[ -n ${LAB_BGP_PROFILE:-} ]]; then
    [[ $LAB_BGP_PROFILE == 1 && -n ${LAB_BGP_DUMP_DELAY:-} ]] ||
        { echo 'LAB_BGP_PROFILE=1 requires LAB_BGP_DUMP_DELAY and offline linux-perf' >&2; exit 2; }
    echo 1 >"$work/seed/profile-vpp"
fi
if [[ -n ${LAB_BGP_THP:-} ]]; then
    [[ $LAB_BGP_THP == never && -n ${LAB_BGP_DUMP_DELAY:-} && -n ${LAB_KERNEL:-} ]] ||
        { echo 'LAB_BGP_THP=never requires LAB_KERNEL and LAB_BGP_DUMP_DELAY' >&2; exit 2; }
    cmdline+=' transparent_hugepage=never'
    echo never >"$work/seed/thp-mode"
fi
if [[ -n ${LAB_BGP_HEAP:-} ]]; then
    [[ $LAB_BGP_HEAP =~ ^(default|hugetlb)$ && -n ${LAB_BGP_DUMP_DELAY:-} && -n ${LAB_KERNEL:-} ]] ||
        { echo 'LAB_BGP_HEAP=default or hugetlb requires LAB_KERNEL and LAB_BGP_DUMP_DELAY' >&2; exit 2; }
    if [[ $LAB_BGP_HEAP == hugetlb ]]; then
        cmdline+=' hugepagesz=2M hugepages=512'
    fi
    echo "$LAB_BGP_HEAP" >"$work/seed/heap-mode"
fi
if [[ -n ${LAB_BGP_LIVENESS:-} ]]; then
    [[ $LAB_BGP_LIVENESS =~ ^(observe|keepalive)$ && -n ${LAB_BGP_HEAP:-} ]] ||
        { echo 'LAB_BGP_LIVENESS=observe or keepalive requires LAB_BGP_HEAP' >&2; exit 2; }
    echo "$LAB_BGP_LIVENESS" >"$work/seed/liveness"
fi
if [[ -n ${LAB_BGP_WAIT_LINKS:-} ]]; then
    [[ $LAB_BGP_WAIT_LINKS == 1 && -n ${LAB_BGP_RECOVERY_DIR:-} ]] ||
        { echo 'LAB_BGP_WAIT_LINKS=1 requires LAB_BGP_RECOVERY_DIR' >&2; exit 2; }
    echo 1 >"$work/seed/wait-links"
fi
if [[ -n ${LAB_BGP_RMEM_MAX:-} ]]; then
    [[ $LAB_BGP_RMEM_MAX == 16777216 && -n ${LAB_BGP_RECOVERY_DIR:-} ]] ||
        { echo 'LAB_BGP_RMEM_MAX=16777216 requires LAB_BGP_RECOVERY_DIR' >&2; exit 2; }
    echo 16777216 >"$work/seed/rmem-max"
fi
if [[ -n ${LAB_SCALE_DIR:-} ]]; then
    # The guest can only stream bytes to a new file, not mount a host path.
    mkdir -m 700 -- "$LAB_SCALE_DIR"
    destination=$(realpath "$LAB_SCALE_DIR")
    [[ $destination != *,* ]] || { echo "Unsupported comma in evidence path" >&2; exit 2; }
    evidence=(-device virtio-serial-pci
              -chardev "file,id=scale,path=$destination/scale.tar.gz"
              -device virtserialport,chardev=scale,name=org.arca.scale)
    cp "$(dirname "$0")"/{readiness-lab,route-scale-report}.py "$work/seed/"
    memory=3072
fi
cd "$work/seed"
echo 'instance-id: arca-package' >meta-data
sha256sum -- *.deb *.py upgrade-order >checksums
if [[ -d recovery ]]; then sha256sum recovery/*.py >>checksums; fi
if [[ -f zebra-request ]]; then sha256sum zebra-request >>checksums; fi
if [[ -f wait-links ]]; then sha256sum wait-links >>checksums; fi
if [[ -f rmem-max ]]; then sha256sum rmem-max >>checksums; fi
if [[ -f pace-ms ]]; then sha256sum pace-ms >>checksums; fi
if [[ -f dump-delay ]]; then sha256sum dump-delay >>checksums; fi
if [[ -f profile-vpp ]]; then sha256sum profile-vpp >>checksums; fi
if [[ -f thp-mode ]]; then sha256sum thp-mode >>checksums; fi
if [[ -f heap-mode ]]; then sha256sum heap-mode >>checksums; fi
if [[ -f liveness ]]; then sha256sum liveness >>checksums; fi
if [[ -f bgp-max ]]; then sha256sum bgp-max >>checksums; fi
if [[ -f bgp-flap ]]; then sha256sum bgp-flap >>checksums; fi
if [[ -f bgp-split ]]; then sha256sum bgp-split >>checksums; fi
genisoimage -quiet -output ../seed.iso -volid cidata -joliet -rock .
cd ..
qemu-img create -f qcow2 -F qcow2 -b "$base" test.qcow2 "$disk"
boot=()
if [[ -n ${LAB_KERNEL:-} ]]; then
    boot=(-kernel "$LAB_KERNEL" -initrd "${LAB_INITRD:?set LAB_INITRD}" -append "$cmdline")
fi
limit=600
if [[ ${LAB_BGP_MAX:-} == 50000 || ${LAB_BGP_MAX:-} == 100000 || -n ${LAB_BGP_RECOVERY_DIR:-} ]]; then
    memory=3584
    limit=1800
fi
timeout "$limit" qemu-system-x86_64 -enable-kvm -cpu host -m "$memory" -smp "$cpus" \
    -smbios type=1,serial=arca-disposable-upgrade -display none -vga none -no-reboot \
    -serial stdio -monitor none -drive file=test.qcow2,if=virtio,format=qcow2 \
    -cdrom seed.iso "${network[@]}" \
    "${boot[@]}" "${evidence[@]}" </dev/null | tee serial.log
grep -q '^PASS package upgrade and rollback' serial.log
if [[ -n ${LAB_BGP_RECOVERY_DIR:-} ]]; then
    [[ -s $destination/recovery.tar ]]
    grep -q '^PASS systemd BGP recovery 250000 per family' serial.log
fi
if [[ ${LAB_RECOVERY:-0} == 1 ]]; then
    grep -q '^PASS packaged recovery sequence' serial.log
fi
if [[ -n ${LAB_SCALE_DIR:-} ]]; then
    gzip -t "$destination/scale.tar.gz"
    grep -q '^PASS packaged default 10000 routes' serial.log
    if [[ -n ${LAB_BGP_MAX:-} ]]; then
        grep -q "^PASS packaged BGP $LAB_BGP_MAX per family" serial.log
        if [[ -n ${LAB_BGP_FLAP:-} ]]; then
            grep -q '^PASS packaged BGP 25000 per family cycles=3' serial.log
        fi
    fi
fi
