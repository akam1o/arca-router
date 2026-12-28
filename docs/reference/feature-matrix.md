# Feature matrix and lab evidence

English | [日本語](feature-matrix.ja.md)

v1.x requires VPP **26.10** and FRR **8.4+**. Use FRR **10.3** for EVPN multihoming. The runtime column describes implementation scope. The last column is from the [v0.11 Debian lab](../operations/compatibility.md#verified-lab-v011) with VPP **24.10** and FRR 8.4.4 / 10.3. A dash means no evidence in that report.

| Feature | Configuration | Runtime path | v0.11 lab |
| --- | --- | --- | --- |
| NIC | `hardware.yaml`, `interfaces` | VPP + LCP | `af_packet` |
| Ethernet | `802.3ad`, `vlan-id`, `inner-vlan-id` | VPP LACP, routed VLANs, tagged EVPN access | — |
| Firewall | `firewall family`, `filter input/output` | [Stateless IPv4/IPv6 ACLs and counters](../configuration/advanced.md) | — |
| BGP | `protocols bgp`, `policy-options` | FRR bgpd | eBGP IPv4/IPv6, import/export |
| RPKI / FlowSpec | `protocols bgp` | Dual-stack origin validation, IPv4 discard and rate limiting | — |
| NAT | `forwarding-options nat44`, `forwarding-options nat64` | NAT44-ED and stateful NAT64 | — |
| OSPF | `protocols ospf`, `ospf3` | FRR ospfd / ospf6d | v2, v3 |
| BFD | `protocols bfd` | FRR bfdd | BFD |
| VRRP | `protocols vrrp` | FRR vrrpd + macvlan | Failover, preemption |
| VRF | `routing-instances` | Separate routing tables | VRF |
| IS-IS | `protocols isis` | FRR level-2 IPv4 point-to-point and passive interfaces; VPP LCP OSI forwarding | — |
| MPLS / LDP | `protocols mpls`, `protocols ldp` | IPv4 label distribution and VPP transit forwarding via Linux netlink | Enablement only |
| Segment routing | `protocols segment-routing` | [Explicit SR-MPLS and SRv6 paths](../configuration/advanced.md#segment-routing), destination steering in the default table | — |
| MP-BGP | `protocols bgp group … family` | VPNv4/VPNv6 iBGP, VRF route targets and VPP service labels (FRR 10.3, patched VPP) | — |
| EVPN/VXLAN | `protocols evpn` | Static VXLAN and [dynamic EVPN and symmetric IRB](../development/vxlan-lab.md) | — |
| Path diagnostics | `monitor twamp`, `show forwarding-path` | [Path comparison and forwarding decisions](../operations/troubleshooting.md) | — |
| EVPN multihoming | `esi`, `redundancy-mode`, `df-preference` | [Two-leaf LACP, DF election, aliasing and mass withdrawal](../operations/compatibility.md#evpn-multihoming-lab) | — |
| QoS | `class-of-service` | VPP output policing and DSCP marking; Linux HTB on AF_PACKET with `qdisc: true` | — |
| IPFIX | `forwarding-options ipfix` | IPv4/IPv6 ingress records and `arca show top-talkers` | — |
| Management | `security`, `system services`, daemon flags | NETCONF, gRPC, Web API | ncclient, mTLS, RBAC |
| Monitoring | `system services` | SNMP, Prometheus | SNMP, Prometheus |

**EVPN limitation:** FRR discovers VNIs from kernel VXLAN devices. A VPP tunnel alone does not enable EVPN route exchange. See [known limitations](../operations/compatibility.md#known-limitations).

On Debian `avf` uses `iavf` from `vpp-drivers`. An Intel VF must be bound to `vfio-pci`. For VM ports use [the af_packet lab](../getting-started/quick-start.md).
