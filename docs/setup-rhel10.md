# Setup Guide for RHEL 10 Family (AlmaLinux 10 / Rocky Linux 10 / RHEL 10)

This guide covers building and installing VPP 26.10, FRR, and arca-router on
RHEL 10 family hosts (x86_64) with SELinux enforcing.

---

## Prerequisites

- AlmaLinux 10, Rocky Linux 10, or RHEL 10 (x86_64)
- Root or sudo access
- Internet connection for package installation
- A dedicated NIC for each interface in `hardware.yaml` (do not use the
  management NIC)

---

## 1. Build VPP 26.10 RPMs

FD.io publishes VPP 26.10 packages for Debian and Ubuntu only, and VPP is not
packaged in the RHEL 10 family repositories or EPEL, so build the RPMs from
source.

### Install build dependencies

```bash
sudo dnf config-manager --set-enabled crb
sudo dnf install -y epel-release
sudo dnf groupinstall -y "Development Tools"
sudo dnf install -y git rpm-build dnf-plugins-core nasm ninja-build clang llvm \
  python3-setuptools glibc-static apr-devel numactl-devel check check-devel \
  selinux-policy selinux-policy-devel ccache xmlto elfutils-libelf-devel \
  libpcap-devel libnl3-devel libmnl-devel subunit subunit-devel openssl-devel \
  python3-devel python3-ply python3-virtualenv python3-jsonschema \
  infiniband-diags cmake chrpath libffi-devel
```

`make install-dep` in the VPP tree knows this package list for AlmaLinux but
does not install it, so install it explicitly as shown.

### Fetch the source and apply the EL10 patch

arca-router uses the same commit FD.io built its Debian packages from
(`26.10.0-27~g69027bb09`):

```bash
git clone https://gerrit.fd.io/r/vpp
cd vpp
git checkout 69027bb09
curl -fsSL https://raw.githubusercontent.com/akam1o/arca-router/v0.12.0/build/vpp/vpp-26.10-el10.patch \
  | git apply
# The RPM build packages the committed tree (git archive HEAD).
git -c user.name=build -c user.email=build@localhost commit -am "Build for EL10"
```

The patch ([build/vpp/vpp-26.10-el10.patch](../build/vpp/vpp-26.10-el10.patch))
adapts the build to the RHEL 10 toolchain. None of the changes affects the
plugins and drivers arca-router uses (`linux_cp`, `linux_nl`, `af_packet`,
`rdma`, and the `iavf` driver).

- DPDK, xdp-tools, and libdaq are not built; the `dpdk`, `af_xdp`, and `snort`
  plugins are left out. They do not build with the EL10 toolchain and
  arca-router does not use them.
- The `tlsopenssl` plugin is left out: EL10's OpenSSL is built without the
  ENGINE API it uses.
- Warnings are not treated as errors; GCC 14 with the RPM hardening flags
  reports new ones.
- The rdma-core shared libraries built for the `rdma` plugin, which links them
  statically, are not packaged. In `vpp-lib` they conflict with the system's
  `libibverbs`, `librdmacm`, and `libibumad`.
- The device drivers (`vpp_drivers`, including `iavf` for the `avf` interface
  driver) are packaged in `vpp-plugins`, and the tools new in 26.10 in `vpp`.

### Build

```bash
make pkg-rpm
ls build-root/*.rpm
# vpp-26.10.0-28~g<hash>.x86_64.rpm, vpp-lib-..., vpp-plugins-...,
# vpp-selinux-policy-..., and debug/devel packages
```

The build takes about 30-40 minutes on 4 cores.

---

## 2. Install and Configure VPP

```bash
cd build-root
sudo dnf install -y ./vpp-26.10.0-*.rpm ./vpp-lib-26.10.0-*.rpm \
  ./vpp-plugins-26.10.0-*.rpm ./vpp-selinux-policy-26.10.0-*.rpm
```

Enable the Linux Control Plane plugins in `/etc/vpp/startup.conf`:

```
plugins {
  plugin linux_cp_plugin.so { enable }
  plugin linux_nl_plugin.so { enable }
}

linux-cp {
  lcp-sync
  lcp-auto-subint
}
```

The arca-router package later adds `plugin vrrp_plugin.so { disable }` to the
`plugins` section. VPP's own VRRP plugin drops VRRP advertisements before FRR
vrrpd sees them.

```bash
sudo systemctl enable --now vpp
sudo vppctl show plugins | grep -E 'linux_(cp|nl)'
ls -l /run/vpp/api.sock   # group vpp
```

---

## 3. Install and Configure FRR

FRR comes from AppStream. `frr-reload.py`, which arca-router uses to apply
configuration, is part of the `frr` package on this platform.

```bash
sudo dnf install -y frr
sudo sed -i -e 's/^bgpd=no/bgpd=yes/' -e 's/^ospfd=no/ospfd=yes/' \
  -e 's/^ospf6d=no/ospf6d=yes/' -e 's/^bfdd=no/bfdd=yes/' \
  -e 's/^vrrpd=no/vrrpd=yes/' /etc/frr/daemons
sudo systemctl enable --now frr
```

---

## 4. Keep NetworkManager Away from the Dataplane

NetworkManager must not manage the NICs listed in `hardware.yaml` or the
devices arca-routerd creates. If it does, it runs DHCP on them or removes their
addresses, and linux-cp then removes the addresses from VPP as well.

The arca-router package installs
`/etc/NetworkManager/conf.d/90-arca-router.conf`, which covers the LCP taps
(`ge*-*-*`, `xe*-*-*`, `et*-*-*`), VRRP macvlans, and VRF devices. Add the
dataplane NICs yourself before starting arca-routerd, using `+=` so the lists
are merged:

```bash
sudo tee /etc/NetworkManager/conf.d/91-arca-dataplane.conf <<'EOF'
[keyfile]
unmanaged-devices+=interface-name:eth1
EOF
sudo nmcli connection delete "Wired connection 1" 2>/dev/null   # if NM created one
sudo systemctl reload NetworkManager
nmcli device   # the dataplane NICs show "unmanaged"
```

If you change these settings while arca-routerd is running, restart
NetworkManager and then arca-routerd so the addresses are restored.

---

## 5. Install arca-router

```bash
sudo dnf install -y ./arca-router-*.el10.x86_64.rpm
sudo systemctl restart vpp
```

The package:

- adds the `arca-router` user to the `vpp`, `frr`, and `frrvty` groups
- opens `/etc/frr` and `frr.conf` to the `frr` group
- disables VPP's `vrrp_plugin.so`
- loads the SELinux modules `arca-router-vpp` and `arca-router-frr`
- installs the NetworkManager snippet from step 4

The SELinux modules add permissions that the VPP and FRR policies lack. Without
them VPP hangs while creating af_packet interfaces, and FRR vrrpd stays in
`Initialize`. If `vpp-selinux-policy` is installed after arca-router, load the
VPP module by hand:

```bash
sudo semodule -i /usr/share/arca-router/selinux/arca-router-vpp.cil
sudo semodule -l | grep arca-router
```

Then configure `/etc/arca-router/hardware.yaml` and
`/etc/arca-router/arca-router.conf` as described in the README, and start the
daemon:

```bash
sudo systemctl enable --now arca-routerd
sudo usermod -aG arca-router <admin-user>
```

---

## Troubleshooting

### arca-routerd: "AF_PACKET create failed: no reply received"

VPP is blocked by SELinux. Check that the `arca-router-vpp` module is loaded
(`semodule -l | grep arca-router`) and restart VPP.

### SELinux denials that can be ignored

- `bfdd` `name_bind` on `traceroute_port_t`: bfdd picks BFD source ports from
  49152-65535 and moves on to the next port when one is denied.
- `zebra` `write` on `netlink_generic_socket`, once at startup.
- `vpp` `write` on `/dev/kmsg` (`kmsg_device_t`), once at startup: the line
  VPP tries to copy to the kernel log is dropped.

### Interfaces lose their addresses

NetworkManager is managing them; see step 4.
