# Setup Guide for RHEL 10 Family (AlmaLinux 10 / Rocky Linux 10 / RHEL 10)

This guide covers building and installing VPP 24.10, FRR, and arca-router on
RHEL 10 family hosts (x86_64) with SELinux enforcing.

---

## Prerequisites

- AlmaLinux 10, Rocky Linux 10, or RHEL 10 (x86_64)
- Root or sudo access
- Internet connection for package installation
- A dedicated NIC for each interface in `hardware.yaml` (do not use the
  management NIC)

---

## 1. Build VPP 24.10 RPMs

FD.io publishes VPP 24.10 packages for Debian and Ubuntu only, and VPP is not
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

### Fetch the source

arca-router is verified against the same commit FD.io built its Debian
packages from (`24.10.0-1~gb3a21b9b0`):

```bash
git clone https://gerrit.fd.io/r/vpp
cd vpp
git checkout b3a21b9b0
```

### Adapt the build for EL10

Four changes are needed for RHEL 10. None of them affects the plugins
arca-router uses (`linux_cp`, `linux_nl`, `af_packet`, `avf`, `rdma`).

```bash
# 1. Skip DPDK and xdp-tools. DPDK 24.07 does not build against the EL10
#    kernel headers and xdp-tools does not build with clang 22; the dpdk and
#    af_xdp plugins are then left out automatically.
sed -i \
  -e 's/^install: \$(if \$(ARCH_X86_64), ipsec-mb-install) dpdk-install rdma-core-install quicly-install xdp-tools-install/install: $(if $(ARCH_X86_64), ipsec-mb-install) rdma-core-install quicly-install/' \
  -e 's/^config: \$(if \$(ARCH_X86_64), ipsec-mb-config) dpdk-config rdma-core-config/config: $(if $(ARCH_X86_64), ipsec-mb-config) rdma-core-config/' \
  build/external/Makefile

# 2. Leave out the tlsopenssl plugin: EL10's OpenSSL is built without the
#    ENGINE API it uses.
sed -i '/^vpp_cmake_args += -DCMAKE_PREFIX_PATH/a vpp_cmake_args += -DVPP_EXCLUDED_PLUGINS=tlsopenssl' \
  build-data/packages/vpp.mk

# 3. Do not treat warnings as errors; GCC 14 with the RPM hardening flags
#    reports new maybe-uninitialized warnings.
sed -i 's/add_compile_options(-g -Werror -Wall)/add_compile_options(-g -Wall)/' \
  src/CMakeLists.txt

# 4. Do not package the rdma-core shared libraries built for the rdma plugin
#    (it links them statically). In vpp-lib they conflict with the system's
#    libibverbs, librdmacm, and libibumad.
sed -i "s|find %{_mu_build_dir}/%{_vpp_install_dir}/\*/lib\* -type f|find %{_mu_build_dir}/%{_vpp_install_dir}/*/lib* -path '*/external/*' -prune -o -type f|" \
  extras/rpm/vpp.spec

# The RPM build packages the committed tree (git archive HEAD).
git -c user.name=build -c user.email=build@localhost commit -am "Build for EL10"
```

### Build

```bash
make pkg-rpm
ls build-root/rpmbuild/RPMS/x86_64/
# vpp-24.10.0-2~g<hash>.x86_64.rpm, vpp-lib-..., vpp-plugins-...,
# vpp-selinux-policy-..., and debug/devel packages
```

The build takes about 30-40 minutes on 4 cores.

---

## 2. Install and Configure VPP

```bash
cd build-root/rpmbuild/RPMS/x86_64
sudo dnf install -y ./vpp-24.10.0-*.rpm ./vpp-lib-24.10.0-*.rpm \
  ./vpp-plugins-24.10.0-*.rpm ./vpp-selinux-policy-24.10.0-*.rpm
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

### Interfaces lose their addresses

NetworkManager is managing them; see step 4.
