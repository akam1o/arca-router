# Feature matrix and lab evidence

English | [日本語](feature-matrix.ja.md)

v0.13.x requires VPP **26.10** and FRR **8.4+**. The runtime column describes implementation scope, not a test result. The last column is from the [v0.11 Debian lab](../compatibility.md#verified-lab-v011) with VPP **24.10** and FRR 8.4.4 / 10.3. A dash means no evidence in that report. Do not infer v0.13 verification from it.

| Feature | Configuration | Runtime path | v0.11 lab |
| --- | --- | --- | --- |
| NIC | `hardware.yaml`, `interfaces` | VPP + LCP | `af_packet` |
| BGP | `protocols bgp`, `policy-options` | FRR bgpd | eBGP IPv4/IPv6, import/export |
| OSPF | `protocols ospf`, `ospf3` | FRR ospfd / ospf6d | v2, v3 |
| BFD | `protocols bfd` | FRR bfdd | BFD |
| VRRP | `protocols vrrp` | FRR vrrpd + macvlan | Failover, preemption |
| VRF | `routing-instances` | Separate routing tables | VRF |
| MPLS | `protocols mpls` | VPP interface enablement | Enablement only |
| EVPN/VXLAN | `protocols evpn` | Static VXLAN and experimental [dynamic EVPN and symmetric IRB](../vxlan-lab.md) | — |
| QoS | `class-of-service` | Intent and capability reporting only; no rate enforcement | — |
| Management | `security`, `system services`, daemon flags | NETCONF, gRPC, Web API | ncclient, mTLS, RBAC |
| Monitoring | `system services` | SNMP, Prometheus | SNMP, Prometheus |

**EVPN limitation:** FRR discovers VNIs from kernel VXLAN devices. A VPP tunnel alone does not enable EVPN route exchange. See [known limitations](../compatibility.md#known-limitations).

On Debian `avf` uses `iavf` from `vpp-drivers`; EL10 includes it in `vpp-plugins`. An Intel VF must be bound to `vfio-pci`. For VM ports use [the af_packet lab](../getting-started/quick-start.md).
