# 機能対応表とラボ検証実績

[English](feature-matrix.md) | 日本語

v1.x は VPP **26.10 系** と FRR **8.4 以上**が必須です。EVPN マルチホーミングには FRR **10.3** を使います。実行時の処理欄は実装範囲です。最終列は VPP **24.10** と FRR 8.4.4 / 10.3 を使用した [v0.11 の Debian ラボ](../operations/compatibility.md#verified-lab-v011)の記録です。ダッシュは同記録に記載がないことを示します。

| 機能 | 設定 | 実行時の処理 | v0.11 検証範囲 |
| --- | --- | --- | --- |
| NIC | `hardware.yaml`, `interfaces` | VPP + LCP | `af_packet` |
| Ethernet | `802.3ad`, `vlan-id`, `inner-vlan-id` | VPP LACP、L3 VLAN、EVPN タグ付き収容 | — |
| ファイアウォール | `firewall family`, `filter input/output` | [IPv4・IPv6 ステートレス ACL とカウンター](../configuration/advanced.ja.md) | — |
| BGP | `protocols bgp`, `policy-options` | FRR bgpd | eBGP IPv4/IPv6, import/export |
| RPKI / FlowSpec | `protocols bgp` | IPv4・IPv6 の経路起点検証、IPv4 の破棄・レート制限 | — |
| NAT | `forwarding-options nat44`, `forwarding-options nat64` | NAT44-ED、ステートフル NAT64 | — |
| OSPF | `protocols ospf`, `ospf3` | FRR ospfd / ospf6d | v2, v3 |
| BFD | `protocols bfd` | FRR bfdd | BFD |
| VRRP | `protocols vrrp` | FRR vrrpd + macvlan | 切り替え・切り戻し |
| VRF | `routing-instances` | 経路表の分離 | VRF |
| IS-IS | `protocols isis` | FRR の IPv4 レベル 2 ポイントツーポイント・パッシブ設定、VPP LCP の OSI 転送 | — |
| MPLS / LDP | `protocols mpls`, `protocols ldp` | IPv4 のラベル配布と Linux netlink 経由の VPP 中継転送 | 有効化のみ |
| Segment Routing | `protocols segment-routing` | [SR-MPLS・SRv6 の明示経路](../configuration/advanced.ja.md#segment-routing)、既定経路表での宛先別転送 | — |
| MP-BGP | `protocols bgp group … family` | VPNv4・VPNv6 専用 iBGP、VRF のルートターゲット、VPP サービスラベル（FRR 10.3、修正済み VPP） | — |
| EVPN/VXLAN | `protocols evpn` | 静的 VXLAN、[動的 EVPN と Symmetric IRB](../development/vxlan-lab.ja.md) | — |
| 経路診断 | `monitor twamp`、`show forwarding-path` | [経路比較と転送判定](../operations/troubleshooting.ja.md) | — |
| EVPN マルチホーミング | `esi`、`redundancy-mode`、`df-preference` | [2 リーフ LACP、DF 選出、MAC エイリアス、一括撤回](../operations/compatibility.md#evpn-multihoming-lab) | — |
| QoS | `class-of-service` | VPP 出力ポリシングと DSCP マーキング、`qdisc: true` の AF_PACKET で Linux HTB | — |
| IPFIX | `forwarding-options ipfix` | IPv4・IPv6 の受信記録と `arca show top-talkers` による集計 | — |
| 管理 | `security`, `system services`, 起動オプション | NETCONF, gRPC, Web API | ncclient, mTLS, RBAC |
| 監視 | `system services` | SNMP, Prometheus | SNMP, Prometheus |

**EVPN の制約：** FRR はカーネルの VXLAN デバイスから VNI を学習します。VPP のトンネルだけでは EVPN 経路を交換できません。[既知の制約](../operations/compatibility.md#known-limitations)も参照してください。

`avf` が使う `iavf` は Debian では `vpp-drivers` に含まれます。Intel VF を `vfio-pci` にバインドします。VM では [af_packet の構成例](../getting-started/quick-start.ja.md)を参照してください。
