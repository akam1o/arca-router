# Forward a packet between two Linux hosts

English | [日本語](quick-start.ja.md)

Start after [installation](install.md) with an empty datastore. Connect each endpoint to a different isolated VM network. Only connected routes are needed.

```mermaid
flowchart LR
  A["A: 192.0.2.2/30"] ---|ge-0/0/0| R["arca-router"]
  R ---|ge-0/0/1| B["B: 198.51.100.2/30"]
```

## 1. Identify the ports

```bash
ip -br link
lspci -D | grep -i ethernet
readlink -f /sys/class/net/*/device
```

Match the VM NICs by MAC and PCI address. **Never select the management NIC**: `af_packet` disables host ARP and IPv6 address generation. Leave the two data NICs unnumbered and up, with no DHCP client. Replace both sample PCI addresses in `/etc/arca-router/hardware.yaml`.

```yaml
interfaces:
  - name: ge-0/0/0
    pci: "0000:03:00.0"
    driver: af_packet
  - name: ge-0/0/1
    pci: "0000:04:00.0"
    driver: af_packet
```

## 2. Bootstrap the router

Put these lines in `/etc/arca-router/arca-router.conf`. Make both files readable by `arca-router`. Once a running configuration exists, use the [CLI workflow](../operations/maintenance.md) for edits.

```text
set system host-name lab-r1
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/30
```

```bash
sudo systemctl enable --now arca-routerd
arca show configuration
arca show interfaces
arca show lcp
arca show routes
```

Check for both addresses and one Linux Control Plane (LCP) pair per data port. If either is missing, [check the mapping](../operations/troubleshooting.md) before configuring the hosts.

## 3. Configure the endpoints

Replace `eth1` on each host with its lab interface. These settings last until reboot.

**Host A**

```bash
sudo ip link set eth1 up
sudo ip addr add 192.0.2.2/30 dev eth1
sudo ip route add 198.51.100.0/30 via 192.0.2.1
ping -c 3 192.0.2.1
```

**Host B**

```bash
sudo ip link set eth1 up
sudo ip addr add 198.51.100.2/30 dev eth1
sudo ip route add 192.0.2.0/30 via 198.51.100.1
ping -c 3 198.51.100.1
```

## 4. Verify forwarding from A

```bash
ping -c 3 198.51.100.2
```

Three replies from B confirm forwarding in both directions. If the gateway pings work but this fails, check B’s return route and ICMP policy. Next: [routing labs](../configuration/routing.md).
