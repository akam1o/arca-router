# Debian / EL10 へのインストール

[English](install.md) | 日本語

新規の検証用ホスト（x86_64、systemd、メモリ 4 GB 以上）に管理用と転送専用 2 本の NIC を用意します。既存ルータは[バックアップと更新](../operations/maintenance.ja.md)から始めてください。

[Releases](https://github.com/akam1o/arca-router/releases) から対象 OS 用の v0.13.x パッケージを空のディレクトリにダウンロードし、そこでパッケージの操作を行います。

## Debian 12 / 13

1. [VPP の導入と startup.conf の設定](../vpp-setup-debian.md)をサービス確認まで実施します。両 OS とも `fdio/2610` の bookworm リポジトリを使います。Debian 13 では `fdio/release` の鍵が拒否されます。
2. [FRR の設定](../frr-setup-debian.md)に従い `frr` と `frr-pythontools` を導入します。`/etc/frr/daemons` で `bgpd`、`ospfd`、`ospf6d`、`vrrpd`、`bfdd` を有効にして FRR を再起動します。
3. DEB を導入し、FRR 用に VPP の VRRP プラグインを無効化する変更を再起動で反映します。

```bash
sudo apt-get install -y ./arca-router_*.deb
sudo systemctl restart vpp
```

## AlmaLinux 10 / Rocky Linux 10 / RHEL 10

[EL10 手順](../setup-rhel10.md)の 1〜5 で RPM の導入と VPP 再起動まで進めます。EL10 パッチを適用して VPP 26.10 をビルドし、AppStream から FRR（`frr-reload.py` 同梱）を導入します。転送用ポートは NetworkManager の管理対象外にし、デーモン起動前に SELinux モジュールを確認します。

## 両サービスの確認

```bash
systemctl is-active vpp frr
sudo vppctl show version
sudo vppctl show plugins | grep -E 'linux_(cp|nl)'
sudo vtysh -c 'show version'
/usr/sbin/arca-routerd --version
arca --version
sudo usermod -aG arca-router "$USER"
```

`active` が 2 行、VPP 26.10、Linux プラグイン 2 個、FRR 8.4 以上を確認します。CLI 用グループを反映するため再ログインし、[2 ポートの疎通確認](quick-start.ja.md)へ進んでください。
