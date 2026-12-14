# 設定変更・復元・アップグレード

[English](maintenance.md) | 日本語

## 起動時に使われる設定

パッケージ版は `/etc/arca-router/hardware.yaml` からポートの割り当てを読みます。標準の SQLite 保存先は `/var/lib/arca-router/config.db` です。起動時に running 設定があれば VPP と FRR に再適用し、ない場合にだけ `/etc/arca-router/arca-router.conf` を読みます。自動生成される `/etc/frr/frr.conf` を直接編集しても変更は維持されません。

## 設定変更の確認

シェルから `arca` を起動し、対話モードで以下を入力します。意図しない差分や検証エラーがあればコミット前に修正します。

```text
configure
set interfaces ge-0/0/0 description "Lab uplink"
show | compare
commit check
commit comment "Label lab uplink" and-quit
```

`and-quit` を付けると、コミット成功後に設定ロックを解放して運用モードに戻ります。そのまま `show configuration` と `show interfaces` を実行し、[疎通確認](../getting-started/quick-start.ja.md)を再度行います。

## 作業前のバックアップ

非公開ディレクトリに新しいファイル名を用意します。バックアップには秘密情報が含まれる可能性があり、上書きは拒否されます。`check upgrade backup` は保存先の検査で、ファイルを作成するのは `backup configuration` です。

```bash
umask 077
mkdir -p "$HOME/arca-backups"
cd "$HOME/arca-backups"
arca show compatibility
arca check upgrade
arca check upgrade backup "$PWD/before.conf"
arca backup configuration "$PWD/before.conf"
test -s before.conf
```

事前検査のエラーを解消します。設定エクスポートに含まれない `hardware.yaml`、VPP 起動設定、FRR デーモン設定、旧パッケージもルータ外に保管します。

## ファイルまたは履歴から復元

バックアップ先で `arca` を起動します。復元すると未コミットの編集を含む候補設定全体が置き換わります。履歴を使う場合はシェルで `arca show configuration rollback 1` を確認し、以下の復元行を `restore configuration rollback 1` に置き換えます。

```text
configure
restore configuration before.conf
show | compare
commit check
commit comment "Restore known good configuration" and-quit
```

## v0.20.x への更新

1. v0.10.x～v0.19.x から直接更新できます。それ以前はまず v0.11.x に更新します。通信断を見込んで作業時間とコンソール接続を確保します。既存のマップ名が `linux-htb` または `linux-htb-ef` の場合は、更新前に別名に変更するか、[スケジューラーの要件](../configuration/advanced.ja.md#qos)を満たしてください。
2. バックアップ後、arca-router を更新します。VPP 24.10 を使用中の場合は、同時に VPP 26.10 に更新します。
    - Debian：[パッケージ更新手順](../compatibility.md)に従い、`fdio/2410` から `fdio/2610` に切り替えて `startup.conf` を保持します。
    - EL10：[パッチ適用済み RPM](../setup-rhel10.md) を準備します。
3. VPP と arca-routerd を再起動し、`arca show lcp`、`arca show routes`、隣接状態、端点間の疎通を更新前と比較します。
4. 互換性の問題で起動できない場合は、旧パッケージ一式と対応する設定に戻します。旧デーモン起動前に保存データのスキーマ互換性を確認します。設定の復元だけでは VPP API のバージョンは戻りません。

## 通信中のバイナリ更新を予行する

専用の Debian 13 VM に VPP 26.10（AF_PACKET、Linux CP）、FRR 10.3、Python 3.13、OpenSSH、iproute2、iputils-ping、ethtool、util-linux を用意します。ソースツリーから、検証済みの DEB を `/tmp` と `/run` の外に展開します。試験は直列で実行してください。

```bash
lab=$(mktemp -d /var/tmp/arca-test.XXXXXXXX)
dpkg-deb -x arca-router_0.19.0-1.debian13_amd64.deb "$lab/old"
dpkg-deb -x arca-router_0.20.0-1.debian13_amd64.deb "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/old" --upgrade "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/new" --seconds 300
```

最初の試験では VPP・FRR を稼働させたまま、履歴を確認し、デーモン停止後に SQLite を退避してバイナリを更新します。続いて旧 DB と旧バイナリに戻し、新規コミットを確認します。`ready_ms` は停止要求から設定を読み出せるまでの時間です。転送断の長さとは異なります。パッケージスクリプトや systemd の試験は別途必要です。

次の試験では 2 つの名前空間の間で 1,200 バイトの ICMP ペイロードを 20 ms 間隔で送り、5 秒ごとにインターフェースの説明を更新します。毎回 CLI、テレメトリー、NETCONF、Web/NMS、メトリクスを確認し、デーモンの RSS・ファイル記述子数・ソケット数を記録します。起動直後を除いて推移を比較してください。短時間の結果だけでは 24 時間の安定性は判定できません。v0.19・v0.20 で `close-session` 後に OpenSSH が 255 で終了した場合は別途記録し、最後の OK を含む NETCONF メッセージ 3 件の受信を必須とします。
