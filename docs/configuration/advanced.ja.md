# VRF・MPLS・VXLAN・QoS の設定

[English](advanced.md) | 日本語

各例は割り当て済みの検証用ポートで個別に試してください。設定モードで `show | compare` と `commit check` を実行してからコミットします。ラボでの検証範囲は[機能対応表](../reference/feature-matrix.ja.md)を参照してください。

VRF の経路インポート・エクスポートと EVPN の例では、FRR 設定の生成に自 AS 番号が必要です。すでに設定済みの場合は既存の値を使い、`set routing-options autonomous-system 65000` の行は省略してください。

## VRF

BLUE に移すとポートの経路表が変わります。管理経路を避け、空いている転送用ポートを使ってください。

```text
set routing-options autonomous-system 65000
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:100
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE interface ge-0/0/1
```

`arca show routing-instances` で BLUE の所属を確認し、VRF とデフォルトの経路表を比較してから疎通を試します。

## MPLS

```text
set protocols mpls interface ge-0/0/0
```

`sudo vppctl show mpls interface` で対象ポートを確認します。この設定はインターフェースで MPLS を有効にするもので、ラベル配布や端点間のラベル交換パス構築は含みません。

## EVPN / VXLAN

以下は静的な構成例です。FRR と VPP の同期については、[動的 L2 と Symmetric IRB の検証手順](../vxlan-lab.ja.md)を参照してください。

> この例は VPP トンネルの作成までが対象です。FRR が VNI を学習するにはカーネルの VXLAN デバイスが必要なため、この構成では EVPN 経路を交換できません。

先に `192.0.2.1` と `192.0.2.2` の間の IP 到達性を確認します。`ge-0/0/0` に送信元アドレスを設定してから参照します。

```text
set routing-options autonomous-system 65000
set protocols evpn vni 10010 type l2
set protocols evpn vni 10010 bridge-domain BD-10
set protocols evpn vni 10010 source-interface ge-0/0/0
set protocols evpn vni 10010 source-address 192.0.2.1
set protocols evpn vni 10010 remote-vtep 192.0.2.2
```

`remote-vtep` と `multicast-group` はどちらか一方を指定します。L3 VNI には L2 のブリッジドメインの代わりに既存のルーティングインスタンスが必要です。`arca show evpn` と `sudo vppctl show vxlan tunnel` を比較します。トンネルの作成だけでは対向 MAC の学習は確認できません。

## QoS

```text
set class-of-service traffic-control-profile WAN shaping-rate 1000000000
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
```

`arca show class-of-service` と `arca show interfaces` で対応機能とプロファイルの割り当てを確認します。現状は設定の保持のみで、指定した帯域制限は適用されません。
