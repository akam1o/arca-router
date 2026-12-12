# VRF, MPLS, VXLAN and QoS

English | [日本語](advanced.ja.md)

Try each example independently on mapped lab ports. In configuration mode, run `show | compare` and `commit check` before committing. See the [feature matrix](../reference/feature-matrix.md) for the scope of lab verification.

FRR requires a local AS number for the VRF import/export and EVPN examples. If the router already has an AS number, keep it and skip the `set routing-options autonomous-system 65000` line.

## VRF

Moving a port to BLUE changes its routing table. Use a spare data port, never the management path.

```text
set routing-options autonomous-system 65000
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:100
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE interface ge-0/0/1
```

Check the BLUE membership with `arca show routing-instances` and compare the VRF and default tables before testing reachability.

## MPLS

```text
set protocols mpls interface ge-0/0/0
```

Inspect `sudo vppctl show mpls interface` for the mapped port. This enables MPLS on an interface; it does not distribute labels or construct an end-to-end label-switched path.

## EVPN / VXLAN

For experimental FRR-to-VPP synchronization instead of the static example
below, see the [dynamic L2 and symmetric IRB lab](../vxlan-lab.md).

> This example creates a VPP tunnel. FRR requires kernel VXLAN devices to discover VNIs, so the example cannot exchange EVPN routes end to end.

First verify underlay reachability between `192.0.2.1` and `192.0.2.2`. Set the local address on `ge-0/0/0` before referencing it.

```text
set routing-options autonomous-system 65000
set protocols evpn vni 10010 type l2
set protocols evpn vni 10010 bridge-domain BD-10
set protocols evpn vni 10010 source-interface ge-0/0/0
set protocols evpn vni 10010 source-address 192.0.2.1
set protocols evpn vni 10010 remote-vtep 192.0.2.2
```

Choose exactly one of `remote-vtep` and `multicast-group`. L3 VNIs require an existing routing instance instead of the L2 bridge domain. Compare `arca show evpn` with `sudo vppctl show vxlan tunnel`; tunnel creation alone does not verify remote MAC learning.

## QoS

```text
set class-of-service traffic-control-profile WAN shaping-rate 1000000000
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
```

Use `arca show class-of-service` and `arca show interfaces` to inspect capabilities and profile bindings. The profile records intent only; it does not enforce a shaping rate.
