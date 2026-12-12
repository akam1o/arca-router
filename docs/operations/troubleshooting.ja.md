# 症状別トラブルシューティング

[English](troubleshooting.md) | 日本語

## CLI が接続できない

```bash
systemctl is-active vpp frr arca-routerd
sudo journalctl -b -u arca-routerd -n 50 --no-pager
sudo vppctl show version
id -nG
ls -l /run/arca-router/routerd.sock
```

再起動前に依存サービスを確認します。バージョン拒否なら VPP 26.10 系を導入します。CLI ソケットの権限エラーなら現在のログインセッションの `arca-router` グループ、VPP 接続の権限エラーならサービスの `vpp` グループと API ソケット設定を確認します。

## ポートがない・アドレスが消える

```bash
arca show interfaces
sudo vppctl show interface
arca show lcp
sudo vppctl show lcp
ip -br addr
```

VPP にポートがなければ PCI アドレスと `hardware.yaml` を照合します。`avf` では `vfio-pci` と `iavf` を含むパッケージも確認します。Linux 側だけなければ `linux_cp_plugin.so` と `linux_nl_plugin.so` を確認します。EL10 でアドレスが消える場合は [NetworkManager の除外設定](../setup-rhel10.md)を確認します。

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
