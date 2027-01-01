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

### VPN 専用ピア

VPNv4・VPNv6 用に独立した iBGP グループを作成します。次の例では自 AS を 65000 とし、両端の IPv4 トランスポートアドレスにコア網から到達できることを前提とします。対向 PE で必要なアドレスファミリーだけを有効にしてください。

```text
set protocols bgp group CORE type internal
set protocols bgp group CORE family inet-vpn unicast
set protocols bgp group CORE family inet6-vpn unicast
set protocols bgp group CORE neighbor 192.0.2.3 peer-as 65000
set protocols bgp group CORE neighbor 192.0.2.3 local-address 192.0.2.1
```

VPNv6 の全ピアには同一の IPv4 `local-address` を指定します。FRR は IPv4 MPLS コア上で、この PE アドレスを IPv4 射影 IPv6 アドレスとしてネクストホップに設定します。Linux 側の LCP 上りポートでは `net.ipv4.conf.<interface>.arp_announce=2` を設定し、ARP 要求の送信元に PE の /32 ではなくリンク上のアドレスを使います。

このピアでは VPN 経路だけを交換します。経路の受け渡しは `vrf-target import` と `vrf-target export` で制御し、RD は PE・VRF ごとに異なる値を使います。VPN ファミリーを有効にすると、エクスポート先を指定した各 VRF で、そのファミリーの所属インターフェースに設定済みのサブネットを広告します。コミット前に全 VRF のエクスポート先を確認してください。両端の PE で `vtysh` の `show bgp ipv4 vpn` と `show bgp ipv6 vpn` を確認します。

PE には FRR 10.3 を使います。arca は 3 秒ごとに `show bgp ipv4 vpn json detail` と IPv6 版のローカル RD・サービスラベルを `show mpls table json` の登録済み BGP エントリーと照合します。一致したラベルだけを VPP のテナント別経路表に対応付けます。IPv4 のラベル付与経路は Linux netlink から取り込みます。IPv4 網上の VPNv6 では Linux が経路登録を拒否する場合があります（`B>r`）。arca は zebra が選択・解決した 2 段ラベルの経路を読み、MPLS 上りポートに設定します。VPP の `show ip6 fib` と `show mpls fib` を確認してください。サービスラベルは FRR と arca 専用にします。

## MPLS

**ラベル配布を有効にする前に**、[MPLS 経路削除時の上流修正](https://github.com/FDio/vpp/commit/02ee58d565f2322b0f9143ed59a8439668d52d16)を含む VPP 26.10 を用意してください。
`26.10.0-27~g69027bb09` 標準の Linux netlink プラグインでは最後の MPLS 経路が消えると VPP が異常終了する場合があります。
[修正の適用手順](../operations/compatibility.md#mpls-prerequisite)を参照してください。

```text
set protocols mpls interface ge-0/0/0
```

`sudo vppctl show mpls interface` で対象ポートを確認します。この設定はインターフェースで MPLS を有効にするもので、ラベル配布や端点間のラベル交換パス構築は含みません。

### IS-IS と LDP

`/etc/frr/daemons` で `isisd` と `ldpd` を有効にし、メンテナンス時に FRR を再起動します。コミット前に `sudo vtysh -c 'show daemons'` で起動を確認してください。NET とトランスポートアドレスはルーターごとに変えます。次の例では IPv4 のレベル 2 ポイントツーポイント回線で隣接関係を確立し、別ポートの /32 は隣接関係を作らずに広告します。

VPP で `linux_cp_plugin.so`、`linux_nl_plugin.so` と `lcp-sync` を有効にしてください。IS-IS を設定すると、arca は VPP と Linux の間で IS-IS フレームを渡すために OSI プロトコル `0x83` を LCP に登録します。IS-IS 設定を削除すると隣接関係は解消されますが、VPP 26.10 ではこの共通の登録は VPP 再起動まで残ります。回線の両端で MTU を合わせてください。

```text
set interfaces ge-0/0/0 unit 0 family inet address 10.0.12.1/30
set interfaces ge-0/0/2 unit 0 family inet address 192.0.2.1/32
set protocols isis net 49.0001.0000.0000.0001.00
set protocols isis interface ge-0/0/0
set protocols isis interface ge-0/0/2 passive
set protocols mpls interface ge-0/0/0
set protocols ldp transport-address 192.0.2.1
set protocols ldp interface ge-0/0/0
```

既定経路表のタグなし IPv4 unit 0 を使います。LDP はトランスポートアドレスをルーター ID にも使います。LDP の調査前に対向からこのアドレスへの経路を確認してください。Linux にラベルを登録するには `mpls_router`、`mpls_iptunnel`、0 より大きい `net.mpls.platform_labels` と、対象 Linux インターフェースでの MPLS 入力の有効化が必要です。

```sh
sudo vtysh -c 'show isis neighbor'
sudo vtysh -c 'show ip route isis'
sudo vtysh -c 'show mpls ldp neighbor'
sudo vtysh -c 'show mpls table'
ip -f mpls route
sudo vppctl show mpls fib
```

## Segment Routing

[ダイヤモンド構成の検証](../operations/compatibility.md#segment-routing-diamond) では、
A から D への通常経路は B 経由です。次の例では、指定した 2 宛先だけを
A → C → D に転送します。IPv4・IPv6 の IGP とタグなし unit 0 を設定し、
D、C、A の順に投入します。ローカルラベルと Binding SID は専用に確保し、
LDP や VPN のラベルと重複させないでください。

`srmpls_plugin.so` を有効にし、[MPLS の前提条件](../operations/compatibility.md#mpls-prerequisite) を満たしてください。
ラベル 2 段で 8 バイト、SRv6 の 2 SID で 80 バイト増えます。両方で
内側 1500 バイトを転送するには、下位回線の MTU を 1580 以上にします。

**出口 D** は C 側で最後のラベルまたは SID を受け取り、既定経路表を再検索します。
SRv6 の内側が IPv4 の場合は `end.dt6` の代わりに `end.dt4` を使います。

```text
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16004 lookup-inet
set protocols segment-routing locator 2001:db8:400::/48
set protocols segment-routing local-sid 2001:db8:400::1 behavior end.dt6
```

**中継 C** の A 側は `ge-0/0/1`、D 側は `ge-0/0/0` です。
`pop` は外側のラベルを外し、`end` は次の SID に進めます。

```text
set protocols mpls interface ge-0/0/1
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.34.2 out-label pop
set protocols segment-routing locator 2001:db8:300::/48
set protocols segment-routing local-sid 2001:db8:300::1 behavior end
```

**入口 A** は自身の `2001:db8:13::1` を外側の送信元にします。
ロケータはローカル SID の割り当て範囲です。経路は別途設定し、
A から C のロケータへは `2001:db8:13::2`、C から D のロケータへは
`2001:db8:34::2` を次ホップにします。転送順に MPLS ラベルを 2～16 個、
または IPv6 SID を 1～4 個指定します。SID 宛ての経路は `steering` の対象外にします。

```text
set protocols mpls interface ge-0/0/0
set protocols segment-routing locator 2001:db8:100::/48
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.13.2 out-label 16003
set protocols segment-routing policy BLUE binding-sid 24001 segment-list 16003 16004
set protocols segment-routing policy GREEN binding-sid 2001:db8:100::10 source 2001:db8:13::1 segment-list 2001:db8:300::1 2001:db8:400::1
set protocols segment-routing steering 10.0.46.130/32 policy BLUE
set protocols segment-routing steering 2001:db8:46::130/128 policy GREEN
```

A の `vppctl` で `show sr mpls steering policies` と `show sr steering` を確認します。
C と D では疎通の前後で `show sr localsids` のカウンターを比較します。
明示経路は固定です。C の障害時に IGP に戻すには `steering` の設定を削除します。
NETCONF からポリシーを編集するときは、順序を含めてセグメント全体を一度に指定します。

## EVPN / VXLAN

以下は静的な構成例です。FRR と VPP の同期については、[動的 L2 と Symmetric IRB の検証手順](../development/vxlan-lab.ja.md)を参照してください。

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

### EVPN マルチホーミング

CE を 2 台のリーフに接続し、各リーフにタグなしの専用 LACP 集約を作ります。先に EVPN ピアと VTEP 間の IPv4 到達性を設定します。この例では FRR 10.3（`mgmtd`、`zebra`、`bgpd`）、Linux bonding、LACP と VXLAN を有効にした VPP 26.10 を使います。集約と VNI は同時に設定します。

```text
set routing-options autonomous-system 65000
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 gigether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set protocols evpn vni 10100 type l2
set protocols evpn vni 10100 bridge-domain TENANT
set protocols evpn vni 10100 source-interface ge-0/0/0
set protocols evpn vni 10100 source-address 192.0.2.1
set protocols evpn vni 10100 access-interface ae0
set protocols evpn vni 10100 esi 03:02:00:00:00:00:01:00:00:64
set protocols evpn vni 10100 redundancy-mode all-active
set protocols evpn vni 10100 df-preference 500
```

リーフ 2 は 2 か所の IPv4 アドレスを `192.0.2.2`、優先度を `400` にします。VNI、モード、タイプ 3 ESI は両リーフで揃えます。ESI はシステム MAC `02:00:00:00:00:01` と 3 バイトの識別子（`00:00:64` = 100）を含みます。all-active ではこの MAC を両リーフの LACP で共有します。フラッド通信は DF 優先度の高い側が転送します。遠端リーフは宛先 MAC ごとに有効なトンネルを 1 本選びます。集約はこの VNI 専用とし、VLAN タグ・ゲートウェイ・静的な終端は指定しません。

`redundancy-mode single-active` では、異なる 2 つの LACP 対向システムから 1 つの集約を選択する CE を使います。Linux 802.3ad の高速タイマーと stable 選択で検証しています。各リーフは固有の actor MAC を使い、`distributing` の接続だけが転送します。使用回線は CE が選ぶため、DF 優先度では元の回線に切り戻せません。FRR 10.3 の ESI ラベルは両モードで all-active です。single-active は CE の選択で実現し、他社 PE への single-active ビットの通知には対応しません。actor の識別情報を変更するときは、先に集約と VNI を同時に削除してください。

`arca show evpn` は設定値を表示します。実際の DF と、接続ごとに 2 種類の Ethernet Auto-Discovery 経路が揃っていることは次のコマンドで確認します。

```bash
sudo vtysh -c 'show evpn es detail json'
sudo vtysh -c 'show bgp l2vpn evpn es-evi vni 10100 json detail'
sudo vppctl show lacp
sudo vppctl show l2fib verbose
```

## L3 VLAN とファイアウォールフィルター（v0.14）

`hardware.yaml` に登録した物理ポート 2 本を束ねます。対向側は LACP active、タグ付き VLAN 20 とし、VPP で `lacp_plugin.so` と `acl_plugin.so` を有効にします。論理ユニット番号と VLAN ID は別々に指定できます。

```text
set interfaces ge-0/0/1 gigether-options 802.3ad ae0
set interfaces ge-0/0/2 gigether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set interfaces ae0 unit 7 vlan-id 20
set interfaces ae0 unit 7 family inet address 192.0.2.1/24
set interfaces ae0 unit 7 family inet6 address 2001:db8:1::1/64
set firewall family inet filter EDGE term block-telnet from protocol tcp
set firewall family inet filter EDGE term block-telnet from destination-port 23
set firewall family inet filter EDGE term block-telnet then discard
set firewall family inet filter EDGE term rest then accept
set interfaces ae0 unit 7 family inet filter input EDGE
set firewall family inet6 filter V6 term control from protocol icmp6
set firewall family inet6 filter V6 term control then accept
set firewall family inet6 filter V6 term rest then discard
set interfaces ae0 unit 7 family inet6 filter input V6
```

この例で IPv6 の受信を許可するのは ICMPv6 のみです。各 term の初出順に評価し、最初に一致した `accept` または `discard` を適用します。フィルター適用時は不一致のパケットを破棄し、未適用のアドレスファミリーは通過させます。方向は `input` または `output` です。各 term で送信元・宛先 CIDR を各 1 個、プロトコル（`tcp`、`udp`、`icmp`、`icmp6`）を 1 個、TCP・UDP の送信元・宛先ポート番号を各 1 個指定できます。ステートレスなので、戻り通信や IPv6 近隣探索に必要な通信も許可してください。

`arca show interfaces ae0` で各メンバーを確認します。両端で同期・受信・送信が有効になると `distributing` と表示されます。`arca show interfaces ae0.7` では term ごとのパケット数を確認できます。ACL 変更・ロールバック時はユニット、方向、family、フィルター名、term 名が同じなら、動作を変えても直前の値を引き継ぎます。名前を変更すると新しいカウンターになります。切り替え中のパケットは集計から漏れることがあります。NETCONF の merge では指定したフィルターの term 一覧を順序も含めて置き換えます。

SQLite ファイルを使う場合は、約 3 秒ごとの状態確認、Ethernet 設定変更時、正常終了時に、変化したカウンターをデータベースと同じディレクトリに保存します（既定は `config.db.acl-counters.json`）。稼働中の ACL を引き継ぐ場合は過去の加算分のみ、VPP が ACL を再作成した場合は直近の保存合計を加えます。VPP 統計ソケットの読み取りと保存先への書き込みが必要です。異常終了時は最終保存後の加算分が失われる場合があります。etcd 構成ではメモリー上で保持します。

物理ポート単体でも同じ `unit` 設定を使えます。VLAN ID は親ポートごとに一意な 1～4094 とし、同じポートでタグなしユニットや EVPN アクセス回線と併用できません。上の例で IPv4・IPv6 を別の VRF に割り当て、対向が active の場合に自側を passive にするには、次の設定を追加します。

```text
set routing-instances BLUE instance-type vrf
set routing-instances BLUE interface ae0.7
set interfaces ae0 aggregated-ether-options lacp passive
```

親や VLAN ID ではなくユニット名を指定し、1 ユニットにつき 1 VRF に割り当てます。VPP のユニット専用の Linux LCP インターフェースは作成しません。

両端が passive だと双方が相手の開始を待つため、少なくとも片側を active にします。`passive-wait` は自側が passive で、active の対向を確認できていない状態です。対向の設定とリンクを確認してください。複数メンバーの LACP モードだけを変更するときは、1 本ずつ再登録します。変更前に `distributing` だったメンバーが 8 秒以内に復帰しない場合は変更を中止します。CLI のコミットとロールバックの既定タイムアウトは 2 分です。クライアント側で期限を指定する場合はメンバーごとの交渉時間を考慮してください。

VLAN ID の変更や、メンバーを 1 本以上残す構成変更は 1 回のコミットで行えます。変更先のタグが空いていれば、旧ユニットの停止前に新しいサブインターフェースを停止状態で作成します。ユニット間でタグを交換する場合は先に両方を撤去します。アドレス移行や近隣解決、対向側との再交渉で通信が途切れる可能性があるため、対向側と変更のタイミングを合わせてください。タグなしとタグ付きの切り替えには、引き続き先にユニットの削除が必要です。

### 3 台のルーターによる検証

Debian 12・13、AlmaLinux 10 の各 VM で 3 台ずつ、計 9 台が合格しました。片系停止の検出は 2.211～3.222 秒、各通信の最大損失は 140 回中 60 回でした。

AlmaLinux 10 の VPP `26.10.0-28~gfc97036` では `plugin default { disable }` でプラグインを絞ると出力 ACL 試験中に `ip6-punt-acl` で異常終了しました。標準のプラグイン構成で Linux CP・Linux NL を有効、VRRP を無効にしてください。TAP 検証では DPDK も無効にしています。[OS 別の測定結果](../operations/compatibility.md#ethernet-lab-v0140-candidate)

Ethernet 試験では送信側 TAP に対して `vppctl show interface features` を実行します。各ルーターで `acl-plugin-out-ip4-fa` と `acl-plugin-out-ip6-fa` の両方が `enabled=false` → `true` → `false` と遷移することを確認します。疎通試験と併せて、対象インターフェースへの適用とロールバックを検証します。

遮断中は同じ TAP の `output/inet/OUT/probe` と `output/inet6/OUT/probe` がそれぞれ正確に 3 件増えることを要求します。ロールバック後は送信側ポートのフィルターカウンターがなくなり、転送が再開することを確認します。

VPP 26.10、Linux bonding、802.1Q が使える Linux 検証ホストで実行します。

```bash
go test -tags integration -c -o vxlan.test ./internal/southbound/vpp
sudo python3 scripts/irb-lab.py ./vxlan.test --ethernet >ethernet.log 2>&1
```

正常終了後に `python3 scripts/ethernet-report.py ethernet.log` を実行します。試験ごとに別のログを使います。全 3 リーフで処理ノードの状態遷移、破棄カウンターの増分、復元の記録、試験の完了を再検証します。破棄件数を出力する試験バイナリが必要です。VPP のビルド識別や LACP 切替中の欠損判定はこの集計には含みません。

`--require-probes` を追加すると、同じ出力 TAP で出力 ACL の適用前・適用中・ロールバック後の転送を再検証します。各リーフから各段階で `198.51.100.2` と `2001:db8:2::2` にそれぞれ 3 回 ping を送り、宛先ごとに 3 → 0 → 3 件の応答を要求します。`probe_replies` はリーフごとの両アドレスファミリーの合計（6 → 0 → 6 件）です。応答記録が 1 件でもあれば、指定を省略しても全 3 リーフの全段階を検査します。応答記録のない旧ログは `--require-probes` では不合格です。

EL10 で既存ライブラリと隔離した修正候補を区別するには、`irb-lab.py --ethernet` に `--libvnet /usr/lib64/libvnet.so.26.10.0` を追加します（Python 3.11 以降）。通信前に各リーフで、開いたファイルのデバイス番号と inode を VPP の `/proc/PID/maps` にある `libvnet` の実行可能なマッピングと照合し、そのファイルのハッシュを記録します。この指定でライブラリを読み込んだり置換したりはしません。再検証では対象ビルドの SHA256 を小文字で `ethernet-report.py` に `--expect-libvnet-sha256 "$digest"` として渡します。各リーフで一致する記録を 1 件ずつ要求し、起動元が出力したハッシュだけでは合格しません。識別対象はマッピングされたファイルであり、RPM 全体やプラグイン構成は含みません。

AlmaLinux 10.3 では、既存ライブラリの標準 TAP 構成と policer ありの限定構成、隔離した修正候補ライブラリの policer なしの限定構成で、計 9 リーフすべてが `--require-probes` に合格しました。各構成の応答は出力 ACL 適用前が 18/18 件、遮断中が 0/18 件、復元後が 18/18 件でした。破棄カウンターは各構成で IPv4・IPv6 各 9 件増加し、復元後に消去されました。修正候補ライブラリの結果は配布 RPM の検証には含めません。

`--libvnet` を付けた再試験では全 9 リーフでマッピングされたファイルが一致し、各構成の応答数は再び 18 → 0 → 18 件でした。既存ライブラリと修正候補のハッシュを入れ替えて再検証すると、全構成で不合格になりました。以下の SHA256 は今回の EL10 ラボで使ったビルド固有の値です。

| 構成 | マッピングされた `libvnet` の SHA256 |
|---|---|
| 標準 TAP、policer ありの限定構成 | `f17e42379a7358c2d45076249c02cb3e740fde61c6cf7fed8ac49f4bd9d8b27a` |
| policer なしの限定構成、隔離した修正候補 | `91113f67d07a151fe3a4d41fc4c69b16a07dae2aadb4e2e5a4630140d7584091` |

比較試験では 2 行目に `--reduced-ethernet` を追加します。この構成はプラグインを既定で無効にし、ping、AF_PACKET、VXLAN、TAP、Linux CP、ACL、LACP、policer を有効にします。送信前に `vppctl show features` の `ip4-punt` と `ip6-punt` で、ACL、policer、redirect の順に並び、末尾が `error-punt` であることを検査します。登録順の確認であり、帯域制限は設定しません。運用環境では標準構成を使ってください。

AlmaLinux 10.3 で policer を有効にして 3 回実行し、punt の登録順 18 件（各リーフで IPv4・IPv6）と出力 ACL の状態 54 件（適用前・適用中・復元後）の検査にすべて合格しました。policer を含まない元の限定構成では `ip6-punt-acl` が `error-punt` より後に登録され、引き続きサポート対象外です。

隔離ラボで VPP の修正候補を試すには `--ethernet --reduced-ethernet --without-policer` を指定します。policer ノードがなく、各 punt ACL が redirect より前、`error-punt` が末尾であることを要求します。未修正の EL10 ビルドでは、IPv4 の punt ACL が `error-punt` より後にあったため、全 3 リーフで最初の疎通試験前に停止しました。登録順で停止した場合は転送試験の結果には含めません。

標準 TAP 構成の再検証では `scripts/ethernet-report.py` に `--require-punt-order standard` を追加します。policer ありの限定構成には `policer`、policer なしの修正候補には `without-policer` を指定します。各リーフは `TestEthernetLab` の開始前に選択した構成と IPv4・IPv6 の punt 処理順を記録します。構成名がある場合はオプションを省略しても処理順を検査します。出力破棄件数と併せて `ethernet_profile` と `verified_punt_order` を確認してください。構成名はラボの起動設定を表し、読み込まれた全プラグインの一覧ではありません。旧標準構成ログは処理順がないため `--require-punt-order standard` に合格できません。

EL10 標準構成は 3 リーフで計 6 件の punt 処理順検査に合格しました。IPv4・IPv6 とも STN、ACL、policer、Linux CP、redirect、`error-punt` の順で、両系統の合計応答数は 18 → 0 → 18 件でした。起動時には `ioam_plugin.so` が `vxlan6_gpe_rewrite` を解決できないエラーも記録されており、この ACL 試験では IOAM の動作は確認できません。

限定構成 2 種類も各 6 件の punt 処理順検査に合格しました。IPv6 では policer ありの場合は標準構成から STN を除いた順で、policer なしの隔離ビルドでは Linux CP、ACL、redirect、`error-punt` の順でした。各構成で応答数は 18 → 0 → 18 件、破棄数は IPv4・IPv6 各 9 件でした。再検証では標準構成と policer ありの限定構成のように同じライブラリを使う場合も含め、誤った構成指定 6 通りをすべて拒否しました。

VPP の `vnet_config_init` は並べ替えた処理列の末尾を既定の終端にします。修正候補では IPv4・IPv6 の各 punt ACL が対応する redirect より前に来るよう直接指定し、policer への依存をなくします。変更対象は `libvnet` で、出力 ACL プラグインとは異なります。検証時は同じ版の VPP ソースのコピーからビルドし、専用のマウント名前空間だけでライブラリを差し替えます。

修正候補の `libvnet` では、policer なしの限定構成で 3 リーフを 3 回検証し、punt の登録順 18 件と出力 ACL の状態 54 件がすべて合格しました。遮断と復元、既存 ACL の保持も確認しました。arca-router の配布パッケージにはこの修正を含みません。

同じ修正候補で TAP ラボの標準構成と policer を含む限定構成を各 1 回追加検証しました。3 構成を通じて延べ 15 リーフの試験と出力 ACL の状態検査 90 件すべてに合格しました。

ビルドにはルーティングサービスのない使い捨て VM を用意します。マウント名前空間ではメモリーを隔離できません。この版の RPM ビルドでは `ipsec-mb.mk` が並列数を指定せず `make -j` を呼び出し、8 GiB の VM でメモリー不足により VPP が強制終了しました。RPM ビルドは中止し、合格には含めていません。別のビルド VM で再試行する前に、依存ライブラリの並列数とビルドプロセス全体のメモリー使用量に上限を設定してください。

[EL10 隔離ラボでのビルドと検証手順](../operations/compatibility.md#el10-punt-ordering-isolated-vpp-candidate)

各 VPP は VLAN 20 を通す 2 本の Linux bond メンバーと、宛先用の名前空間の間をルーティングします。片系停止後の IPv4・IPv6 転送、入出力の破棄、カウンター、ロールバック、メンバー復帰、起動時の引き継ぎ、管理外 ACL との競合、撤去を検証します。切り替え中は各 family で 140 回の ping を約 50 ms 間隔で送信し、200 ms ごとにメンバー状態を確認します。停止側を使う通信では LACP 収束まで損失が発生することがあります。TCP と UDP の通信で term 順序、ポート条件、暗黙の破棄も検証します。

Debian 13 で SQLite の引き継ぎとプロセス復旧を検証する場合は、新旧デーモンと新 CLI を `/tmp` 以外に配置します。旧デーモンには v0.14.0 を使用します。

```bash
sudo python3 scripts/evpn-crash-lab.py ./arca-routerd ./old/usr/sbin/arca-routerd ./arca
```

隔離した VPP とデーモンを起動し、FRR コマンドは模擬します。設定ファイルなしでの復元、VRF 内の VLAN ID・LACP モード・メンバーの一括変更と `rollback 1`、デーモンの強制終了、インターフェース番号が変わる VPP 再起動を検証します。IPFIX データの受信と 2 ポートの DSCP 値も確認します。

## 動的送信元 NAT44

VPP の `nat_plugin.so`（NAT44-ED）を使用し、デフォルト経路表に属する異なる 2 ポートのタグなし unit 0 を指定します。プールには外側サブネットの未使用 IPv4 アドレスを 1～64 個指定します。NAT44-ED は arca 専用にしてください。変換は通信相手ごとに管理されるため、まず内側から送信し、同じ相手からの応答が戻ることを確認します。

```text
set interfaces ge-0/0/0 unit 0 family inet address 10.0.0.1/24
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat44 inside-interface ge-0/0/0
set forwarding-options nat44 outside-interface ge-0/0/1
set forwarding-options nat44 pool-address 198.51.100.10
set forwarding-options nat44 session-limit 4096
set forwarding-options nat44 udp-timeout 300
```

最後の 2 行は既定値です。セッション上限は VPP スレッドごとに 1～65,536、UDP の無通信タイムアウトは 1～86,400 秒です。NAT44 設定を変更するとプラグイン設定を再構築し、セッションを消去します。ロールバックで復元できるのは設定のみです。

```bash
arca show nat44 pool
arca show nat44 sessions
```

プールの統計は有効な動的セッションの合計で、期限切れにより減少します。セッション一覧では変換前・変換後・通信相手のアドレスとポート、IP プロトコル番号、無通信時間を最大 256 件表示します。

## ステートフル NAT64

VPP の `nat64_plugin.so` を使用し、内側に IPv6 専用ポート、外側に IPv4 ポートを指定します。どちらもデフォルト経路表のタグなし unit 0 を使います。プラグインは arca 専用とし、NAT44 とは別のポートとプールを用意してください。プールには外側サブネットの未使用 IPv4 アドレスを 1～64 個指定できます。

```text
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:64::1/64
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat64 inside-interface ge-0/0/0
set forwarding-options nat64 outside-interface ge-0/0/1
set forwarding-options nat64 pool-address 198.51.100.10
set forwarding-options nat64 udp-timeout 300
```

内側ポートには `64:ff9b::/96` 宛ての通信だけをルーティングしてください。VPP は入力時に変換を行い、ほかの IPv6 宛先からも下位 32 ビットを抽出する場合があります。通常の IPv6 通信には別経路を使います。たとえば `198.51.100.2` に接続する場合、クライアントは `64:ff9b::c633:6402` 宛てに送信します。AAAA レコードの合成が必要な場合は別途 DNS64 リゾルバーを用意してください。

```bash
arca show nat64 pool
arca show nat64 sessions
```

プール表示では、IPv4 アドレスごとに動的なアドレス・ポートの対応付け数とセッション数を確認できます。1 つの対応付けを複数の通信相手に使用できます。セッション一覧には変換前後のアドレスとポート、相手の IPv4 アドレスを最大 256 件表示します。UDP 無通信タイムアウトは 1～86,400 秒（既定値 300 秒）で、VPP は 10 秒ごとに期限切れを確認します。NAT64 設定の変更時にはセッションが消去されます。ロールバックや VPP 再起動で復元できるのは設定のみです。

## IPFIX の上位送信元

ルーター側で VPP の flowprobe プラグインを有効にし、次のように送信先を設定します。

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix collector-port 4739
set forwarding-options ipfix interface ge-0/0/0
```

`family` を省略すると `inet`（IPv4）になります。タグなしの受信ポートごとに `interface` を指定できます。例えば、最初の物理ポートで IPv4 と IPv6 の両方を、次のポートで IPv6 だけを監視するには次のように設定します。

```text
set forwarding-options ipfix interface ge-0/0/0 family dual
set forwarding-options ipfix interface ge-0/0/1 family inet6
```

監視するアドレスファミリーをあらかじめ各ポートの unit 0 に設定します。`dual` は VPP の Ethernet 受信プローブを使い、IPv4 と IPv6 を別々のテンプレートで記録します。

全ポートで既定のエクスポーターを共有し、収集先への送信には IPv4 を使います。送信元アドレスはデフォルト経路表のタグなしインターフェースに設定し、同じ経路表から収集先へ到達できるようにします。既定は UDP 4739 です。L3/L4 の記録はパケット単位、テンプレートの送信間隔は 10 秒です。収集ホストの処理能力と転送帯域を確認してください。既存の送信先や監視設定と競合するとコミットは失敗します。停止するには `delete forwarding-options ipfix` を使います。

IPFIX v10 を UDP で送信する機器がある場合、収集ホストで次のコマンドを実行します。`--listen` は収集ホストのローカルアドレスです。テンプレートとデータの両方が届く長さの集計時間を指定してください。

```bash
arca show top-talkers --listen 192.0.2.2:4739 --exporter 192.0.2.1 --duration 30s --limit 10 --bind-vrf 2=BLUE
```

観測ドメイン、受信インターフェース番号、VRF ごとに送信元をバイト数の多い順に表示します。レコードの `ingressVRFID` が優先されます。この項目がない VPP flowprobe では `--bind-vrf` を複数指定して受信番号と VRF を対応付けられます。未指定は `unknown` です。VPP 再起動後は番号を再確認してください。

1 回の実行で 1 組の送信元 IP・UDP ポートから受信します。固定長テンプレートの IPv4・IPv6 送信元、受信番号、パケット数・バイト数の差分を集計します。集計対象は期間中に届いたレコードで、UDP の損失やサンプリングの影響を受けます。送信側は別途設定してください。使い捨ての検証環境では `scripts/irb-lab.py <test-binary> --ipfix` で隔離した 3 台の VPP にバイナリー API 経由で flowprobe を設定し、IPv4・IPv6 の双方向の転送カウンターと照合できます。

## QoS

```text
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profiles WAN policing-rate 1000000
set class-of-service traffic-control-profiles WAN burst-size 16000
set class-of-service traffic-control-profiles WAN mark-dscp 46
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN
```

この例は出力を 1 Mbit/s、バーストを 16,000 バイトに設定し、許容範囲内の IP パケットに EF を付け、超過分を破棄します。`mark-dscp` 省略時は元の DSCP を保持し、`0` 指定時はクリアします。レートは 64 kbit/s～100 Gbit/s を 1,000 bit/s 単位、バーストは 1,500～1,073,741,824 バイトで最大フレーム以上に設定します。

タグなしの物理 L3 インターフェースごとにプロファイルを割り当てます。同じプロファイルを複数ポートで共有しても、帯域枠とカウンターはポートごとに独立します。共有プロファイルを変更すると、対象ポートすべてに 1 回のコミットで適用されます。

VPP API ではポリサーの一覧は取得できますが、出力への割り当ては照合できないため、ポリサーは arca 専用にして外部から変更しないでください。レート変更時はポリサーが再作成され、カウンターがリセットされます。`arca show class-of-service` と `arca show interfaces` で割り当てを、`vppctl show policer` でパケット数を確認できます。

### AF_PACKET のシェーピングと EF 優先制御

VPP がインターフェースを作成する前に、`hardware.yaml` で `qdisc: true` を設定します。既定では Linux のキューを迂回します。既存ポートのソケット設定はデーモンの再起動だけでは変わらないため、メンテナンス時にポートを再作成してください。

```yaml
interfaces:
  - { name: ge-0/0/1, pci: '0000:00:03.0', driver: af_packet, qdisc: true }
```

ポリシングを指定していない別のプロファイルを使います。次の例では出力の合計を 4 Mbit/s に整形します。

```text
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profiles EDGE shaping-rate 4000000
set class-of-service traffic-control-profiles EDGE scheduler-map linux-htb-ef
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile EDGE
```

VPP の転送後に Linux の HTB と FQ-CoDel を使います。IPv4・IPv6 ともに ECN にかかわらず DSCP 46（EF）を優先クラス、それ以外を通常クラスに分類します。各クラスに 25% ずつ帯域を確保し、余剰帯域は EF が優先して使います。片方が空いていればもう一方が全帯域を使用できます。

優先する DSCP と両クラスの保証帯域を選ぶには `linux-htb` を使います。次の例では同じ 4 Mbit/s の回線で AF31 に 1.6 Mbit/s、それ以外に 1.2 Mbit/s を確保します。

```text
set class-of-service traffic-control-profiles CUSTOM shaping-rate 4000000
set class-of-service traffic-control-profiles CUSTOM scheduler-map linux-htb
set class-of-service traffic-control-profiles CUSTOM priority-dscp 26
set class-of-service traffic-control-profiles CUSTOM priority-rate 1600000
set class-of-service traffic-control-profiles CUSTOM default-rate 1200000
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile CUSTOM
```

`priority-dscp` は 0～63 の値を 1 つ指定し、パケットの値は書き換えません。両クラスの保証帯域はそれぞれ 64,000 bit/s 以上、1,000 bit/s 刻みで指定します。合計は `shaping-rate`（1 Mbit/s～1 Gbit/s、4,000 bit/s 刻み）以下にします。余剰帯域は優先クラスから配分します。`forwarding-classes` のキュー番号と上記以外のスケジューラーマップは設定の保持のみです。

Linux のルート qdisc は arca 専用とし、`/usr/sbin/tc` と HTB・FQ-CoDel・flower が使用できる環境を用意します。デーモン再起動時は既存設定を引き継ぎます。レートや分類条件の変更時はツリーを再作成するためカウンターがリセットされます。`tc -s qdisc show dev <netdev>` で Linux 側の統計（`a710:` が優先、`a720:` が通常）を確認できます。コミット済みの割り当ては `arca show class-of-service` に `linux-htb` と表示されます。
