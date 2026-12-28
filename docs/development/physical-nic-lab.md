# Physical NIC validation backlog

[日本語](physical-nic-lab.ja.md)

**Waiting for hardware.** Track physical NIC work identified during v0.15.0 development here across releases. Lab VMs 122, 123 and 124 use virtio. Use the TAP and veth measurements as a baseline.

## Equipment

- Connect a sender to a dedicated router ingress port and a receiver to a dedicated egress port. Keep management and IPFIX collection off the congested path.
- **NIC-01** requires a physical Linux NIC usable with `af_packet` and `tc` with HTB, FQ-CoDel and flower support.
- **NIC-02** requires a NIC whose VPP driver registers hardware TM via `vnet_tm_system_register`. Check the NIC model, driver and VPP version together before sourcing equipment. NIC-01 can proceed independently.

## Open items

### NIC-01 — IPFIX and class forwarding under congestion

- [ ] Enable `qdisc: true` and `linux-htb`. Shape to 4 Mbit/s, reserving 1.6 Mbit/s for AF31 (DSCP 26) and 1.2 Mbit/s for default traffic.
- [ ] Test IPv4 and IPv6 separately. Use a distinct source per class. Send 1,000 UDP datagrams per second per class concurrently for four seconds with 1,000-byte payloads. Record throughput, loss and one-way p95 delay with synchronized clocks.
- [ ] After queues drain and IPFIX export finishes, compare ingress records per class with received packets plus queue drops. In `tc -s qdisc`, `a710:` is priority and `a720:` is default. Investigate NIC drops and IPFIX UDP loss if totals differ.
- [ ] Compare throughput and delay between classes. Remove the profile and verify forwarding and restoration of the original queue configuration.

### NIC-02 — Native VPP hardware traffic management

- [ ] Check driver registration, supported levels, queue count, rate units and configuration/statistics read-back on the target port. The `tm_sys` API names alone do not establish support.
- [ ] Verify creation, modification and removal of shapers and priority queues. Repeat the NIC-01 load and compare hardware counters with receiver measurements.
- [ ] Check configuration and forwarding after rollback and independent daemon and VPP restarts. If unsupported, record the constraints and missing APIs and leave the item open.

## Recording results

For each ID record the date, commit, OS, kernel, VPP, NIC model, firmware, driver, link speed, MTU, offload settings, measurements and log location. Publish results in the compatibility guide and check off completed items.

[Configuration examples](../configuration/advanced.md#qos)

[Virtual lab baseline](../operations/compatibility.md#traffic-management-lab-v015-development)

[VPP hardware TM framework](https://github.com/FDio/vpp/blob/master/src/vnet/tm/FEATURE.yaml)
