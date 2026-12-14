# 症状別トラブルシューティング

[English](troubleshooting.md) | 日本語

## CLI が接続できない

デーモン停止中も `arca version` と `arca help` を実行できます。旧版の CLI は `arca --version` と `arca --help` を使ってください。表示されるのはローカル CLI のバージョンです。デーモンのバイナリはルーター上で `arca-routerd --version` を実行して確認します。

```bash
systemctl is-active vpp frr arca-routerd
sudo journalctl -b -u arca-routerd -n 50 --no-pager
sudo vppctl show version
id -nG
ls -l /run/arca-router/routerd.sock
```

再起動前に依存サービスを確認します。バージョン拒否なら VPP 26.10 系を導入します。CLI ソケットの権限エラーなら現在のログインセッションの `arca-router` グループ、VPP 接続の権限エラーならサービスの `vpp` グループと API ソケット設定を確認します。

## 想定外の経路を通る・パケットが落ちる

```bash
arca show forwarding-path source 192.0.2.2 destination 198.51.100.2 ingress ge-0/0/0 protocol icmp
arca show forwarding-path source 2001:db8::2 destination 2001:db8:1::2 vrf BLUE ingress ae0.7 protocol tcp destination-port 443
```

入力論理インターフェースを指定すると、所属するルーティングインスタンスを選び、入力フィルターを評価します。所属先と異なる `vrf` は拒否します。両方とも省略するとテーブル 0 を使い、入力フィルターの判定を省きます。`tcp`・`udp` では `source-port` と `destination-port` を指定できます。省略した情報によって最初に一致する項目が変わる場合は `indeterminate` と表示します。

まず入力判定を確認します。`discard` の場合も、通過したと仮定した経路を併記します。FRR の経路と VPP の最長一致を照合してください。FRR が直結サブネット、VPP が隣接解決済みのホスト経路を示すのは正常です。隣接未解決時には元のパケットが届かなくても ARP 要求で出力カウンターが増えます。配送の成否は受信側でも確認します。

ECMP は候補を列挙し、フローハッシュの結果は予測しません。フィルター・出力トラフィック制御プロファイル・SR ポリシー名は稼働設定から取得します。実効 MTU は送出インターフェースの MTU からカプセル化分を引いた値で、経路全体の測定値とは異なります。QoS は設定を示し、実際のパケットの色やキューの混雑は時々刻々変化します。アドレス変換はシミュレートしません。

## 2 経路の遅延と損失を比較する

```bash
arca monitor twamp 192.0.2.2:862 source 192.0.2.1 count 20 interval 30ms timeout 200ms
arca monitor twamp 192.0.2.2:862 alternate 198.51.100.2:862 rounds 5
```

各経路の先に認証なしの TWAMP Light リフレクターを用意し、**CLI を実行するホスト**から測定します。IPv6 は `[2001:db8::2]:862` と指定します。`source` はローカルアドレスです。2 本目には `alternate-source` を指定できます。どちらも OS の経路表を使うため、測りたい経路を通る宛先や送信元別ルーティングを用意します。

既定値は 10 回、100 ms 間隔、応答期限 1 秒です。往復時間からリフレクターの処理時間を引きます。ジッターは有効な応答を送信順に並べ、隣り合う RTT の差の絶対値を平均します。期限後の応答と重複応答は受信数に含めません。ローカルソケットのエラーは損失に算入せず、測定を終了します。

2 経路の場合は既定で 3 ラウンド並行測定します。別経路が 3 回連続で優位なら推奨を切り替え、その後 30 秒は維持します。優位とする条件は、損失率が 5 ポイント以上改善する、全損に対して応答がある、または損失率が悪化せず平均 RTT とジッターの合計が 10% 以上かつ 1 ms 以上改善することです。推奨はコマンド実行中のみ有効で経路表は変更しません。`rounds` で最大 100 ラウンド、送信・応答待ちの予定時間が合計 5 分以内になるよう指定します。

## ポートがない・アドレスが消える

```bash
arca show interfaces
sudo vppctl show interface
arca show lcp
sudo vppctl show lcp
ip -br addr
```

VPP にポートがなければ PCI アドレスと `hardware.yaml` を照合します。`avf` では `vfio-pci` と `iavf` を含むパッケージも確認します。Linux 側だけなければ `linux_cp_plugin.so` と `linux_nl_plugin.so` を確認します。EL10 でアドレスが消える場合は [NetworkManager の除外設定](../setup-rhel10.md)を確認します。

`arca show lcp` と `arca show routes` は応答するのに `arca show interfaces` がタイムアウトする場合、`journalctl -u arca-routerd` で `receive TX queue placement: context canceled` を確認します。ポート障害と判断する前に `sudo vppctl show interface` と `sudo vppctl show interface address` を照合し、転送の成否は受信端でも確認してください。

VPP 26.10 では TX キューの取得に成功してもカーソルがゼロでない場合があります。v0.12.0 のデーモンは RPC がタイムアウトするまで同じページを要求し続けることがあります。v1.0 開発版は `EAGAIN` が返りカーソルが進んだ場合だけ次のページを要求し、最終応答のないストリーム終了は情報の欠落として扱います。CLI だけでなくデーモンのバージョンも確認してください。

## FRR に経路があるのに転送できない

例として `203.0.113.1` 宛ての経路とネクストホップをデフォルトの経路表で順に照合します。

```bash
sudo vtysh -c 'show ip route 203.0.113.1'
ip route get 203.0.113.1
sudo vppctl show ip fib 203.0.113.1
sudo vppctl show ip neighbors
```

Linux の経路が異なる場合は FRR の経路選択と VRF、VPP だけ異なる場合は LCP と Netlink を確認します。一致する場合はネクストホップのアドレス解決、戻り経路、端末側のフィルタを調べます。BGP では[セッションと経路受信を分けて確認](../configuration/bgp.ja.md)します。

## 変更が反映されない・拒否される

`arca show configuration` と候補設定の差分を照合します。保存済み running 設定が初期設定ファイルより優先されます。`commit check` が成功しても適用に失敗する場合はログで失敗箇所を特定します。FRR なら `frr-reload.py`、有効なデーモン、`/etc/frr` の書き込み権限を確認し、[復元](maintenance.ja.md)時は差分を確認します。
