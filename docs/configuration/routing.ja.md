# ルーティング設定ラボ

[English](routing.md) | 日本語

各例は独立しています。動的ルーティングではホスト A を `192.0.2.2` のルータに置き換えます。

- [2 ポート構成](../getting-started/quick-start.ja.md)のアドレスを使います。
- 設定の反映には [CLI コミット手順](../operations/maintenance.ja.md)を使います。
- BGP は別の[ルータ 2 台の構成例](bgp.ja.md)を参照してください。

## 静的経路

```text
set routing-options static route 203.0.113.0/24 next-hop 192.0.2.2
```

`arca show routes` で `203.0.113.0/24` のネクストホップが `.2` であることを確認します。対向には宛先への転送設定と送信元への戻り経路が必要です。

## OSPFv2 / OSPFv3

```text
set routing-options router-id 192.0.2.1
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8::1/64
set protocols ospf3 area 0.0.0.0 interface ge-0/0/0
```

対向は異なるルータ ID と `2001:db8::2/64` を使い、エリアを合わせます。`arca show ospf neighbor` と `arca show ospf3 neighbor` で 2 台間の Full 状態を確認します。passive の LAN 側に隣接はできません。ExStart で止まる場合は MTU を照合します。

## BFD

```text
set protocols bfd profile fast receive-interval 300
set protocols bfd profile fast transmit-interval 300
set protocols bfd profile fast detect-multiplier 3
set protocols bfd peer 192.0.2.2 local-address 192.0.2.1
set protocols bfd peer 192.0.2.2 profile fast
```

対向ではアドレスを逆に指定します。`arca show bfd status` と `arca show bfd counters` で Up 状態とカウンタの増加を確認します。この例ではルーティングプロトコルとの連動とは別に BFD 単体を確認します。

## VRRP

v1.3 開発版では各装置の `arca-routerd` に監視ポリシーを 1 件指定できます。

```text
--vrrp-track=group=10,interface=ge0-0-0,link=wan0,bfd=192.0.2.2,route=0.0.0.0/0,hold=5s
```

Linux 名を使い、`link`・`bfd`・`route` のうち 1 つ以上を指定します。BFD セッションはデフォルト VRF で別途設定します。リンク消失・停止、一意な BFD セッションの Down、main テーブルの完全一致ユニキャスト経路消失のいずれかで、実行中の VRRP を shutdown します。BFD 情報の欠落・重複や取得失敗だけでは停止も復帰も行いません。全条件が `hold`（既定 5 秒、0～1 時間）連続して正常なら再参加します。監視周期は BFD 指定時 50 ms、それ以外は 100 ms です。BGP の広告間隔や共有設定は変更しません。停止中に routerd を再起動すると shutdown の実行主体を判別できないため、停止が残る場合は `show vrrp json` を確認して手動で解除してください。

更新先の CLI から稼働中のルーターに `arca check upgrade` を実行すると、確認対象の IPv4・IPv6 VRRP ポートが表示されます。リモートの CLI からはドライバーとカーネル設定を検証できないため、各ルーター上で確認してください。

専用の AF_PACKET ポートで IPv4 VRRP を使う場合、`tc`（Debian は iproute2、EL は iproute-tc）と `flower` 分類器・`mirred` アクションが必要です。グループを適用する前に、**両ルーター**の LCP 親インターフェースに `net.ipv4.conf.ge0-0-0.arp_ignore=1` を設定します。TAP 再作成時にも適用されるよう `/etc/sysctl.d/90-arca-vrrp.conf` などに保存し、TAP 出現後に確認してください。親と `all` の設定値の最大値が 1 であることが必要です。これにより待機系の親が自分の MAC で仮想 IP に応答するのを防ぎます。

端末への戻り経路は親インターフェースを通ります。逆引き経路フィルターが strict の環境では、VRRP の macvlan に loose モードを設定します（`sysctl.d` で `net.ipv4.conf.arv4-*.rp_filter = 2`）。AlmaLinux 10 の strict モードでは、選出が成功しても ARP 解決ができませんでした。

VPP Linux CP は通常の ARP 要求を TAP にコピーしません。デーモンは仮想 IP 宛ての ARP 要求を LCP 親に複製し、仮想 MAC を VPP に登録します。背後の Linux ポートでは ingress の優先度 `42000 + VRID` を予約してください。グループ削除後も共有の `clsact` qdisc は残ります。グループ 10 では、端末が `00:00:5e:00:01:0a` を学習し、切替後もゲートウェイ経由で通信できることを確認してください。

AF_PACKET で IPv6 VRRP を使うときは LCP 親と macvlan の IPv6 を有効にします。両ルーターで `tc flower` と `mirred` を用意し、ingress 優先度 `43000 + VRID` を要請ノードマルチキャスト用、`44000 + VRID` をユニキャスト到達確認用に予約します。該当宛先の近隣要請（ICMPv6 タイプ 135）だけを複製します。グループ 10 では切替前後に端末の `ip -6 neigh` で `00:00:5e:00:02:0a` の学習を確認してください。

別の共有 LAN に R1 `192.0.2.2/24`、R2 `192.0.2.3/24`、仮想ゲートウェイ `192.0.2.1` を用意します。先の /30 構成とは併用しません。

```text
set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 192.0.2.1
set protocols vrrp group 10 priority 110
set protocols vrrp group 10 preempt
```

R2 は優先度 100 にします。`arca show vrrp` で Master と Backup が 1 台ずつであることを確認します。両方が Master の場合はマルチキャストの到達性と VPP 側 VRRP プラグインの無効化を確認します。

切替を早める場合は両側で `set protocols vrrp group 10 advertisement-interval-ms 200` を設定します。VRRPv3 の広告間隔は 10～40950 ミリ秒の範囲で 10 ミリ秒刻みです。省略時は FRR の既定値（通常 1000 ミリ秒）を維持します。両側で `vtysh -c 'show vrrp'` を実行し、設定値を確認してください。短い間隔では処理遅延や広告欠落により不要な切替が起きやすいため、負荷をかけて検証してください。広告間隔と転送再開までの時間は異なります。

既存グループに対して NETCONF の `merge` でグループ名と `advertisement-interval-ms` だけを送ると、インターフェース、仮想アドレス、優先度、プリエンプト設定を維持します。`<preempt>false</preempt>` を明示すると、広告間隔を維持したまま `preempt` の明示設定を解除し、生成設定では FRR の既定動作に従います。
