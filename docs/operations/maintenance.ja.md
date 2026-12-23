# 設定変更・復元・アップグレード

[English](maintenance.md) | 日本語

## 起動時に使われる設定

パッケージ版は `/etc/arca-router/hardware.yaml` からポートの割り当てを読みます。標準の SQLite 保存先は `/var/lib/arca-router/config.db` です。起動時に running 設定があれば VPP と FRR に再適用し、ない場合にだけ `/etc/arca-router/arca-router.conf` を読みます。自動生成される `/etc/frr/frr.conf` を直接編集しても変更は維持されません。

## ローカル診断情報の収集（v1.4 開発版）

ルータ上で Unix ソケットの利用権限があるユーザーとして実行します。出力先には非公開のディレクトリ内の新しいファイル名を指定してください。2 番目の例は `127.0.0.1:9091` で有効化済みの routerd の `/metrics` も読み取ります。

```sh
arca collect diagnostics incident.json
arca collect diagnostics incident-with-metrics.json metrics-port 9091
```

JSON 形式 `arca.diagnostics.v1` で収集開始・終了時刻（UTC）、CLI ビルド、インストール済みの arca-router・VPP・FRR の Debian パッケージ版、HA・VRRP・BFD・LCP・Netlink・経路監視の集計状態を保存します。パッケージ版と実行中のバイナリの版は異なる場合があります。確認時刻が `null` の場合は未観測です。`metrics-port` 指定時は VPP 復元、VRRP 遷移、BGP ファミリー別の状態、設定同期などの数値を追加します。累積値と最終観測値を保存するため、時系列の確認には Prometheus を使用してください。

`collect` の前に `-socket` を指定できます。リモート gRPC は利用できません。設定原文・認証情報・ピアや監視宛先のアドレス・ログ・エラー本文は除外します。共有前に運用情報の内容を確認してください。出力権限は `0600` で、シンボリックリンクを含む既存パスを上書きしません。終了コード 0 は収集成功で、監視対象の正常性とは独立しています。1 は収集または書き込み失敗です。部分的に保存された場合は `failed_sections` で失敗箇所を確認できます。2 は引数エラーです。

## 設定変更の確認

シェルから `arca` を起動し、対話モードで以下を入力します。意図しない差分や検証エラーがあればコミット前に修正します。

矢印キーで呼び出せる入力履歴は現在のセッション内に限ります。旧版が `/tmp/.arca-history` に保存したコマンドには秘密情報が含まれる場合があるため、更新時に別途確認してください。新しい CLI はこのファイルを読み書きしません。ルータのコミット履歴はセッション終了後も参照できます。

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

ハードリンク対応のファイルシステムを使います。CLI は同じディレクトリにモード `0600` の一時ファイルを書き込み、同期して閉じた後に、既存のファイルを置き換えず指定名でリンクします。事前検査ではハードリンクの作成可否を調べ、リンク先が存在しないシンボリックリンクも使用済みの名前として扱います。CLI が強制終了した場合、共有前に秘密情報を含む `.arca-backup-*.tmp` が残っていないか確認してください。秘密情報が `<redacted>` に置き換わった設定は復元できないため、CLI は書き出しを拒否し、ロールバック用アーカイブでも警告します。`show` の出力を転用せず、`backup configuration` を使ってください。

`-grpc-address` を使う場合も保存先は CLI を実行するホストです。TCP 経由ではルータの稼働設定を検査し、パッケージ検査を省略した旨を警告します。ルータ上で Unix ソケット経由の `arca check upgrade` を実行し、配布ファイルの種類、バイナリの実行ビット、設定・状態ディレクトリを確認してください。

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

### SQLite データベースを保存する

**v1.6.0 への更新前に** [初回起動手順](#sqlite-startup) を確認してください。起動時にファイル形式を更新し、既定で 100 世代の履歴保持を有効にします。

単体の SQLite 構成では、コミット履歴と監査記録を保持するためデータベース全体も保存します。etcd は対象外です。最終的な設定書き出しと保存の前に設定変更を凍結し、編集中のセッションを終了します。ルータ上のソースツリーで `sqlite3` を含む Python 3.11 以降を使います。サービスの `-datastore` を変更している場合は入力パスを合わせてください。

```bash
set -o pipefail
dest=$(sudo mktemp -d /root/arca-backup.XXXXXXXX) &&
  sudo python3 scripts/backup-sqlite.py /var/lib/arca-router/config.db "$dest/config.db" |
  sudo tee "$dest/manifest.json"
```

稼働中に本体ファイルだけをコピーすると、先行書き込みログ（WAL）に残るコミット済みの変更を取りこぼすことがあります。SQLite バックアップ API でこれらを含めて保存し、単独ファイルの整合性、スキーマ（1、2、検証用の 3）、稼働設定とコミット履歴の一致を検査してから、ハードリンクでモード `0600` のファイルを作成します。新規の非公開ディレクトリを使ってください。既存ファイルや付随ファイルがあれば拒否します。出力されたコミット ID と SHA256 をパッケージ版と一緒に記録し、本体は秘密情報として保管します。書き込み負荷でタイムアウトした場合は書き込みを止めて再実行します。

スキーマ 3 では Incremental Auto Vacuum、履歴への外部キー、現在の世代番号、確認待ちの参照先も検証します。欠番を含む残存履歴と元の確認期限を維持します。復元時のスキーマ変換はありません。旧版用に移行前のバックアップを保管してください。

保存時の JSON マニフェストは信頼できる場所に保管します。転送したファイルを使用する前に、元のマニフェストと照合してください。

```bash
sudo python3 scripts/backup-sqlite.py --verify "$dest/manifest.json" "$dest/config.db"
```

v1.3 の `sudo python3 scripts/backup-sqlite.py --restore "$dest/manifest.json" "$dest/config.db" "$dest/restored.db"` で独立したオフライン復元用ファイルを作成できます。元とコピーの両方を検証し、復元先や SQLite 付随ファイルが既にある場合は拒否します。デーモン停止中にサービスの所有者を設定してから切り替えてください。

`--verify` は稼働中のデータベースには使わず、オフラインのコピーにだけ使います。シンボリックリンク、グループ・その他への権限、SQLite の付随ファイルがあれば拒否します。SHA256 の一致を確認してから読み取り専用で開き、整合性と履歴を再検査してスキーマとコミット ID を照合します。失敗したファイルは復元に使わないでください。

復旧時は `arca-routerd` を停止し、パッケージスクリプトによる自動起動も抑止します。障害時の本体と `-wal`、`-shm`、`-journal` があれば一緒に別ディレクトリへ退避します。旧パッケージと検証済みのデータベースを戻し、設定されたパス、サービス実行ユーザーの所有権、アクセス権限、SELinux コンテキストを確認します。別のデータベースの付随ファイルは流用しません。起動後に `arca show configuration`、`arca check upgrade` と転送を確認します。保存後の変更は復元したデータベースには含まれません。

### 機能別の前提条件を確認する

コアルータでは更新先の CLI から稼働中のデーモンに対して `arca check upgrade` を実行します。稼働設定に応じて手動確認項目が表示されます。`/etc/frr/daemons` で IS-IS には `isisd=yes`、LDP には `ldpd=yes` が必要です。MPLS では更新先の VPP ビルド記録で[最終ラベル撤回時の修正](../compatibility.md#mpls-prerequisite)を確認してください。`26.10` というバージョンだけではバックポートの有無を判別できません。SR-MPLS では更新先の検証機で `vppctl show plugins` に `srmpls_plugin.so` があることも確認します。CLI はリモートのファイルを検査しないため、確認後も警告は残ります。

v1.0.1 以降、ローカルの `arca check upgrade` は `net.core.rmem_max` が 8388608 未満の場合に警告します。TCP 接続では検査しません。
Debian パッケージは `vpp.service.d/50-arca-netlink.conf` で VPP 起動前にホスト全体の `net.core.rmem_max` を最低 8388608 に引き上げます。より大きな値と `rmem_default` は維持します。失敗はログに残し、VPP の起動を続行します。インストール時に既存の VPP は再起動されないため、保守時間内に再起動してください。

試験した VPP の標準設定で要求量は十分でした。`linux-nl` で明示する場合は `nl-rx-buffer-size` を 8388608 以上にします。Linux は上限適用後に要求値を倍にします。`sudo ss -a -f netlink -p -m` で経路通知ソケットの `rb` が 16777216 以上か、再作成後も含めて確認してください。

独自の管理方針を優先する場合は `/etc/systemd/system/vpp.service.d/50-arca-netlink.conf` を `/dev/null` へのシンボリックリンクにして `systemctl daemon-reload` を実行します。無効化やパッケージ削除では稼働中の上限は下がりません。以前の値への復元はホスト側で行ってください。

IPv6 出力フィルターを適用している場合は、対象の論理インターフェースが表示されます。`vppctl show features` で punt の処理順を確認してください。

`arca show telemetry paths live` と更新先 CLI の `arca show telemetry paths` を比較します。事前検査はイベントスキーマ・エンコーディングの相違、パスの重複、共通パスのペイロードスキーマ・集計単位の変更を警告します。負荷試験で使う `/system`、`/interfaces`、`/config/running` の欠落も検出します。ほかのパスの追加だけでは警告しません。

## ファイルまたは履歴から復元

バックアップ先で `arca` を起動します。復元すると未コミットの編集を含む候補設定全体が置き換わります。履歴を使う場合はシェルで `arca show configuration rollback 1` を確認し、以下の復元行を `restore configuration rollback 1` に置き換えます。

```text
configure
restore configuration before.conf
show | compare
commit check
commit comment "Restore known good configuration" and-quit
```

## v1.2.x への更新

v1.2 は SQLite スキーマ 2 と VPP 26.10 を維持します。v1.x 内では文書化された `set` 構文と NETCONF 設定 XML の後方互換性を維持します。実パッケージ試験の更新元は v0.20.0 または v1.0.0 です。v1.0.x は新しい VRRP 設定 `advertisement-interval-ms` を解釈できないため、旧版へ戻す際は更新前のスナップショットを復元してください。

1. v0.10.x～v0.20.x、v1.0.x、v1.1.x から直接更新できます。それ以前はまず v0.11.x に更新します。通信断を見込んで作業時間とコンソール接続を確保します。既存のマップ名が `linux-htb` または `linux-htb-ef` の場合は、更新前に別名に変更するか、[スケジューラーの要件](../configuration/advanced.ja.md#qos)を満たしてください。
2. バックアップ後、arca-router を更新します。VPP 24.10 を使用中の場合は、同時に VPP 26.10 に更新します。
    - Debian：[パッケージ更新手順](../compatibility.md)に従い、`fdio/2410` から `fdio/2610` に切り替えて `startup.conf` を保持します。
3. VPP と arca-routerd を再起動し、`arca show lcp`、`arca show routes`、隣接状態、端点間の疎通を更新前と比較します。
4. 互換性の問題で起動できない場合は、旧パッケージ一式と対応する設定に戻します。旧デーモン起動前に保存データのスキーマ互換性を確認します。設定の復元だけでは VPP API のバージョンは戻りません。

## 公開済みパッケージを検証する

Python 3.11 以上、Git、認証済みの `gh` を使い、リポジトリ内で実行します。

```bash
git fetch origin tag v1.0.0
python3 scripts/verify-release.py v1.0.0 --pr 30
```

対象の正式版タグとマージ済み PR 番号を指定します。注釈付きタグ、マージコミット、正式公開状態を確認し、対象パッケージ（v1.0 は 2 件、v0.20.0 は 5 件）と `SHA256SUMS` を一時ディレクトリにダウンロードします。GitHub が記録したサイズ・ダイジェストと照合し、さらに全件の SHA256 が一覧と一致することを確認します。出力を作業記録に保存し、実際に導入するファイルも同じハッシュと照合してください。

<a id="test-debian-package-scripts-and-systemd"></a>

## Debian のパッケージスクリプトと systemd を検証する

KVM を利用できる Linux ホストに `qemu-system-x86_64`、`qemu-img`、`genisoimage` を用意します。Debian 13 の **generic** クラウドイメージとパッケージを検証し、各パターンが 1 ファイルだけに一致するディレクトリを指定します。

```bash
bash scripts/package-upgrade-guest.sh "$lab/debian-13-generic-amd64.qcow2" \
  "$lab"/arca-router_1.0.0-*.deb "$lab"/arca-router_1.2.*.deb \
  "$lab"/vpp_*.deb "$lab"/vpp-plugin-core_*.deb "$lab"/libvppinfra_*.deb
```

ゲストは APT 用にユーザーモードネットワークを使います。FRR、`frr-pythontools` など追加の依存 DEB をすべて引数の末尾に指定すると NIC なしで実行します。カーネルを直接起動する場合は、同じイメージから取り出したカーネルと対応する initramfs の絶対パスを `LAB_KERNEL` と `LAB_INITRD` に設定します。

v1.6.0・v1.6.1 から後続の 1.6 パッチ版への更新では、スキーマ 3 のバックアップ、現行バージョンの維持、ワーカー稼働、再構築ディレクトリがないことを確認します。v1.5.2 からは引き続きスキーマ 2 からの移行証跡を要求します。

ゲスト起動時に `LAB_RECOVERY=1` を指定し、`scripts/package-upgrade-report.py` に `--require-recovery` を追加すると、更新・復元の通信測定後に候補版を再導入し、次の順に検証します。

1. VPP を強制終了し、再起動を待ちます。ゲスト専用の `ExecStartPost` が AF_PACKET の仮想リンクを 2 本再作成します。ルーターデーモンの再起動または稼働中の再適用後に設定と転送を確認します。
2. FRR を再起動して zebra の PID 変更を確認します。zebra・Linux・VPP の IPv4/IPv6 直結経路、LCP の整合性、IPv4 の 3 回の応答を検査します。
3. 1 分の確認待ち中にデーモンを強制終了します。systemd による再起動後も確認 ID と期限が維持され、CLI 要求から 59 秒以上 80 秒未満で元の設定に戻り、履歴に切り戻しが記録されることを確認します。

各所要時間には確認処理も含みます。連続通信の測定区間は障害注入前の更新・復元中です。BGP の再収束時間は測定しません。

`--require-vpp-phases` は復旧試験と各段階の記録を要求します。`recovery.vpp_elapsed_seconds` は強制終了要求から、新しい VPP の PID 検出、元の設定の読み出し、LCP と両直結経路の確認、ICMP の 3 回連続応答までの累積秒数です。順に確認するため、各サービス単独の起動時間とは異なります。以前のログには `--require-recovery` を使用できます。

`--require-independent` は、設定を読み出した後に並行して実施する次の 3 項目の記録も要求します。

- `direct`：zebra・Linux・VPP に直接問い合わせ、IPv4・IPv6 の直結経路を確認。
- `replies`：2 台の端末用ネットワーク名前空間の間で IPv4 の ICMP 応答を 3 回連続で確認。
- `routes`：`arca show lcp` で LCP と経路監視の一致を確認。起動直後と以降 5 秒ごとに採取し、初回に取得できなかった宛先は起動時に限り再確認します。

すべて強制終了要求を起点とし、`forwarding` は 3 項目の成功後に経路監視と通信を再確認した時刻です。試験通信で近隣キャッシュが更新される場合があります。所要時間は再試行を含み、正確な通信断時間や無通信時の収束時間を示すものではありません。

ゲストではデーモンと同様に、ホスト側 veth の MAC の下位 4 オクテットに `02:fe` を付けて AF_PACKET の MAC を決めます。復旧前後に VPP の両インターフェースと端末 2 台が動的に学習したゲートウェイの MAC を照合します。MAC が変わると、経路が一致していても ARP の更新まで端末が旧アドレスに送信し続けることがあります。

一時的な差分ディスクから起動し、シリアルコンソールに出力します。`scripts/package-upgrade-lab.sh` はこのゲスト専用の cloud-init ユーザーデータです。最初の DEB（例では v1.0.0）をインストールして配布ユニットを起動し、ホスト名のコミットと設定の書き出し後にデーモンの稼働中に SQLite をバックアップします。更新・復元中は 2 つの端末用名前空間の間で VPP 経由の ICMP を流します。終了時に差分ディスクを削除するため、コンソール出力を保存してください。

ゲストには `sqlite3` を含む Python 3.11 以降が必要です。起動用 ISO に `backup-sqlite.py` を収録し、ゲスト内でハッシュを確認します。停止前にデーモンの PID が不変であること、保存ファイルのモードが `0600` で SHA256 が出力と一致することを確認します。復旧時は更新後のデータベースと付随ファイルを退避し、保存したファイルの所有者をサービス実行ユーザーに設定します。旧デーモン起動前に再度 SHA256 を照合します。

更新後はホスト名を変更して設定を書き出し、旧版の設定ファイルを新しい CLI で読み込んで `commit check` と `commit and-quit` を実行します。再出力したファイルと旧版の SHA256 が一致し、3 ファイルともモード `0600` で、上書きの試行が失敗して 2 番目のファイルが変化しないことを確認します。コンソールの `PASS configuration backup round trip and overwrite protection` が目印です。CLI での復元とデータベースの復元を区別するため、別のホスト名をコミットしてから旧パッケージとデータベースを復元します。

各段階でインストール済みバージョン、サービス実行ユーザー、稼働プロセスと配布バイナリの inode の一致、起動設定のハッシュと LCP 2 ペアを確認します。最初のサービス停止前から最後のコミット後まで応答が届き、連番の欠損や逆転がないことを確認します。連続する応答のタイムスタンプから最大間隔 `max_reply_gap_ms` を算出します。

メモリ 2,304 MiB のゲストで VPP の既定インストーラーが 2 MiB の HugePages を 959 ページ予約し、カーネルが APT を強制終了しました。ラボでは導入時に `VPP_INSTALL_SKIP_SYSCTL=1` を指定し、4 KiB バッファで VPP を起動します。導入直後の sysctl 再読み込みだけを省略し、次回起動時の設定は変更しません。

Debian 13・FRR 10.3・VPP `26.10.0-27~g69027bb09` で v0.20.0 から `1.0.0~dev-1.debian13`（`d52c2bb`）へのオフライン更新と復元に成功しました。隣接解決後、更新・復元を通して 20 ms 間隔で 1,500/1,500 応答、各段階の確認もそれぞれ 3/3 応答でした。最後の要求の応答を待って判定するため、送信件数を固定しています。

Debian 12（カーネル `6.1.0-58-amd64`、FRR 8.4.4、同じ VPP ビルド）でも 1,500/1,500 応答で、最大応答間隔は 59.26 ms でした。`debian-12-generic-amd64.qcow2` と `debian12` 向けパッケージ、Bookworm の依存 DEB を指定します。両試験とも更新前・更新後・旧データベース復元後に新規コミットを確認しました。

EL10 と同じ systemd journal 経由の記録方式で再試験した結果、両ゲストとも 1,500/1,500 応答、最大応答間隔は Debian 12 で 40.11 ms、Debian 13 で 34.41 ms でした。

`d38d4c0` では設定の書き出し・復元・上書き拒否を含む試験にも両ゲストが合格しました。各 1,500/1,500 応答で、最大応答間隔は Debian 12 で 45.60 ms、Debian 13 で 31.96 ms でした。

試験ごとにコンソールを保存し、パッケージに合わせて `debian12`、`debian13` のいずれかを指定します。

```bash
python3 scripts/package-upgrade-report.py guest.log --target debian13 \
  --require-online --require-netlink --require-diagnostics
```

`--require-diagnostics` は復元後に再導入した候補で、配布サービスに経路監視を設定し、IPv4・IPv6 の `arca show lcp` と Prometheus の状態、および IPv6 出力 ACL 適用時のローカル `ip6-punt` 順序を確認した記録を求めます。旧記録では省きます。

`package-upgrade-guest.sh` の起動時に `LAB_SCALE_DIR` に**未作成**のディレクトリを指定すると、追加で経路数試験を実行します。ゲスト用メモリ 3 GiB、virtio コンソール、ゲスト側の `ethtool` と `openssh-client` が必要です（オフライン時は依存 DEB に含めます）。systemd が引き上げた上限でゲスト内の隔離転送ラボを起動し、virtio ポートから証跡を取り出します。展開済みの候補と次のように照合します。

```bash
tar -xzf "$LAB_SCALE_DIR/scale.tar.gz" -C "$LAB_SCALE_DIR"
python3 scripts/package-upgrade-report.py guest.log --target debian13 \
  --require-online --require-netlink --require-diagnostics --require-scale \
  --scale-dir "$LAB_SCALE_DIR" --package-dir "$lab/dev"
```

起動時に `LAB_BGP_MAX` に `10000`、`20000`、`25000`、`50000`、`100000` のいずれかを指定すると、静的経路試験後に別の名前空間で IPv4・IPv6 の eBGP 試験を実行します。5 万・10 万経路のゲストには 3.5 GiB を割り当て、証跡再検証込みで制限時間を 30 分とします。各 1 万経路を超える部分は各 5,000 経路ずつ追加します。ソケットを強制変更せず実効 16 MiB で、撤回後も両セッションが維持されることを求めます。上記の検査に `--require-bgp "$LAB_BGP_MAX"` を追加してください。`--scale-dir` を指定すると静的経路と BGP の証跡を再検証し、OS、ビルド、実効バッファ、静的経路の所要時間、BGP の段階をコンソールと照合します。

`LAB_BGP_MAX=25000 LAB_BGP_FLAP=3` では各 10,000 → 25,000 経路に一括で増やし、増分の撤回・再追加を 3 回繰り返して全撤回します。検証時は `--require-flap --require-bgp 25000`、BGP 単独の再検証では `--flap-cycles 3` を指定します。

2 vCPU の割り当て比較ではゲスト起動時に `LAB_BGP_SPLIT_CPU=1` を追加します。隔離 BGP 試験内でのみ、VPP は CPU 1、試験用の経路表取得・FRR・routerd・疎通プローブは CPU 0 を継承します。各段階で VPP、zebra、経路表取得プロセスのメインスレッドの CPU 設定を記録し、再検証時に照合して `split_cpu: true` と表示します。通常のスケジューリングとは別条件で、ホスト CPU は予約しません。

現在の BGP 試験は zebra JSON を証跡ディレクトリ内の一時ファイルに出力し、各系統の記録を圧縮してから次の系統を取得します。`verified_ms` はこの圧縮時間も含みます。`bgp.log` の `dump` には各コマンドの開始・終了時刻と、`/proc/pressure` が利用可能な場合はシステム全体の CPU・メモリ・I/O の待ち時間の増分（μs）が残ります。個々のプロセスが原因とは断定できません。

新しい Debian ゲストの統合再検証では `--require-upgrade-trace` を追加します。ゲスト内で復元終了まで VPP の systemd 起動識別子が変わらないことを確認します。再検証では `upgrade.ping` の SHA256 とコンソール記録、応答連番、測定範囲、最大応答間隔を照合します。`gap_phases` は最大間隔の前後の応答が属する段階を表し、遅延原因の特定には使えません。

`--require-netlink` は疎通測定と復元の終了後に使い捨てゲストで行う VPP 再起動 2 回の記録を検証します。候補を再導入し、再起動ごとに LCP ペアを作成して経路ソケットの実効値を測ります。上限 212,992 バイトは 8 MiB に上がり、16 MiB の上限は維持され、どちらも実効 16 MiB 以上になることを要求します。旧下限 4 MiB の記録だけに `--legacy-netlink` を追加します。起動検査がない旧記録では `--require-netlink` を省きます。

`--require-online` はスキーマ 2、保存時のコミット ID と更新前の短縮 ID の一致、更新前と復元後の SHA256 の一致を必須とします。デーモン停止中にコピーした旧記録ではこの指定を省きます。その場合 `online_snapshot_sha256: null` と表示します。

Debian のローカルビルド名（`-1~debian13`）と公開ファイル名（`-1.debian13`）の両方に対応します。パッケージのバージョンとアーキテクチャは変更しないでください。

パッケージ名、CLI ビルド、サービスと LCP の状態、バックアップ・復元の順序、各段階の疎通と最終送受信件数を照合します。異なる 5 件のコミットのバージョンは順に 2、3、4、5、3 である必要があります。最後のコミットはバージョン 2 のデータベースを復元した後に実行します。最大応答間隔はゲスト側で計算し、個々の応答時刻はコンソールに含みません。

<a id="rehearse-a-binary-upgrade-under-traffic"></a>

## 通信中のバイナリ更新を予行する

Python のラボはアサーションを有効にして実行します。ラボや呼び出し元の Go テストを起動する前に `-O`・`-OO` を外し、`PYTHONOPTIMIZE` を解除してください。コア網と RPKI のラボでは、転送・隔離の判定にアサーションを使います。

専用の Debian 13 VM に VPP 26.10（AF_PACKET、Linux CP、Linux Netlink）、FRR 10.3、Python 3.13、OpenSSH、iproute2、iputils-ping、ethtool、util-linux を用意します。Debian 12 では Python 3.11、FRR 8.4.4、`debian12` 用 DEB を使います。ソースツリーから、検証済みの DEB を `/tmp` と `/run` の外に展開します。試験は直列で実行してください。

```bash
lab=$(mktemp -d /var/tmp/arca-test.XXXXXXXX)
sudo mkdir -p /var/lib/arca-router  # 試験専用の状態を置くマウント先
dpkg-deb -x arca-router_0.19.0-1.debian13_amd64.deb "$lab/old"
dpkg-deb -x arca-router_0.20.0-1.debian13_amd64.deb "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/old" --upgrade "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/new" --seconds 300
```

最初の試験では VPP・FRR を稼働させたまま、履歴を確認し、デーモン停止後に SQLite を退避してバイナリを更新します。続いて旧 DB と旧バイナリに戻し、新規コミットを確認します。`ready_ms` は停止要求から設定を読み出せるまでの時間です。転送断の長さとは異なります。パッケージスクリプトや systemd の試験は別途必要です。

次の試験では 2 つの名前空間の間で 1,200 バイトの ICMP ペイロードを 20 ms 間隔で送り、5 秒ごとにインターフェースの説明を更新します。毎回 CLI、テレメトリー、NETCONF、Web/NMS、メトリクスを確認し、デーモンの RSS・ファイル記述子数・ソケット数を記録します。起動直後を除いて推移を比較してください。短時間の結果だけでは 24 時間の安定性は判定できません。v0.19・v0.20 で `close-session` 後に OpenSSH が 255 で終了した場合は別途記録し、最後の OK を含む NETCONF メッセージ 3 件の受信を必須とします。

テレメトリーは `/system`、`/interfaces`、`/config/running` のパスとスキーマが一致する JSON の `snapshot` を必須とします。CLI が正常終了しても `error` イベントなら失敗です。ホスト名と管理対象の両ポートを確認し、負荷試験の各コミットで返された設定バージョンを、稼働設定のテレメトリー、Web・NMS の状態、Prometheus と照合します。取得記録にはこの照合に使ったバージョン番号だけを追加します。`churn-report.py` に `--evidence-dir` を指定すると、再照合したサイクル数を `verified_management_cycles` に表示します。各応答のバージョンを保存していない旧形式では 0 です。

NETCONF ではサーバーの hello、`get-config` と `close-session` の応答を順に解析し、メッセージ ID も照合します。固定のホスト名だけでは古い設定を検出できないため、`ge-0/0/0` の説明が今回のコミット（初回は `cycle-0`）と一致することを確認します。XML からはこの識別子だけを記録します。旧形式では `verified_netconf_cycles: 0` と表示し、`--require-netconf` 指定時は拒否します。

12 サイクル以上実行すると、最後の `resources` に各指標の最大値と、全サンプルを 4 分割した第 2 区間・最終区間の中央値を出力します。一時的な接続と継続的な増加を区別するため両区間を比較してください。`churn_seconds` は最後の ICMP 送受信の完了待ちを含みません。任意の 24 時間試験では `--seconds 86400` を指定し、送受信の完了待ちを考慮して実行時間に余裕を持たせます。

`sqlite_bytes` は設定データベース・WAL・共有メモリファイルの論理サイズの合計です。コミット履歴の保存やチェックポイントによる変化を、デーモンの RSS と区別します。`commit_ms` は Web コミットでバージョンの応答を受け取るまで、`management_ms` はその後の CLI・テレメトリー・NETCONF・Web/NMS・Prometheus の確認全体にかかった時間です。どちらも実行間隔を調整する待ち時間を除き、全サイクルを昇順に並べた順位を切り上げて p50・p95・p99・p100（最大値）を求めます。

Debian 13 で `97cc416` を 30 分間動かし、`/interfaces` のテレメトリーを取得しながら 360 回コミットしました。ICMP は 90,100/90,100 応答（平均 RTT 17.799 ms、最大 24.354 ms）でした。全 4 区間でファイル記述子の中央値は 20、ソケットは 5 でした。RSS の中央値は第 2 区間の 43,496 KiB から最終区間の 59,192 KiB に増加し、最大 119,416 KiB でした。長期的にメモリ使用量が安定するかは引き続き検証が必要です。

Go の指標を公開するビルドでは、RSS と `arca_routerd_go_heap_live_bytes`、`arca_routerd_go_goroutines` の推移を比較します。メトリクス取得時には GC を強制しないため、ヒープの生存量は `arca_routerd_go_gc_cycles_total` が増えた後の測定値を比較します。

Go 指標のあるビルドで `--seconds` を指定し、12 サイクル以上の試験 1 回分の出力を省略せず保存します。`python3 scripts/churn-report.py churn.log` で経過時間を 4 等分し、前回の取得時から GC 回数が増えたサンプルだけを使って生存ヒープの中央値を求めます。`null` は新しい測定値がない区間です。サイクルの連続性、通信の欠損ゼロ、最後の PASS を確認します。実行中のログには `--partial` を付けます。`complete: false` は暫定値です。24 時間の安定性は実行時間と推移から別途判断してください。

完了した 4 時間試験には `--min-seconds 14400`、24 時間試験には `--min-seconds 86400` を付けます。設定変更の継続時間（`seconds`）と ping の経過時間（`ping_elapsed_ms`）が両方とも指定時間以上であることを要求します。ping が長く続いても設定変更時間には加算しません。指定時間の終了 5 秒前以降のサンプルと、`50 × (指定秒数 + 2)` 件以上の送信も確認します。これは総件数であり、各秒に 50 件の応答を保証するものではありません。ping の時間がない旧ログは `--min-seconds` を外すと集計できます。

`--min-seconds` と `--partial` は併用できません。リソースの推移は別途評価します。集計時は ICMP の重複応答やエラーを拒否し、ping の RTT 統計をミリ秒で表示します。コミットと管理操作の所要時間がある場合はパーセンタイルを再計算し、試験の最終集計と照合します。

`--min-seconds` では RTT 統計を必須とし、試験の開始・終了を含むサンプル間隔の上限を 10 秒（測定周期の 2 倍）とします。`peaks` と試験終了時の件数ベースの区間中央値はログから再計算して照合します。別途表示する `quarters` は経過時間で区切り、生存ヒープの古い測定値を除きます。

`--evidence-dir` を指定すると、準備作業と計画再起動を除き、各サイクルで Prometheus のデーモン稼働時間と試験の経過時間を照合します。`daemon_uptime.offset_range_ms` は「稼働時間 − 経過時間」の最大値と最小値の差です。起動時刻による一定の差は正常です。稼働時間の停滞・逆行、重複・一部欠落、差の変動幅が 1 秒を超える場合は不合格です。取得からサイクル記録までの長い遅延でも不一致が起こり得ます。`--require-uptime` は稼働時間がまったくない旧証跡も拒否します。

<a id="four-hour-configuration-churn"></a>

#### 4 時間の設定変更試験

各 OS とも 14,400 秒間に 2,880 回コミットし、ICMP は 720,100 件すべて応答しました。矢印は第 2 区間から最終区間までの中央値の変化です。生存ヒープは前回から GC 回数が増えたサンプルだけを集計しました。

| 測定項目 | Debian 12 | Debian 13 | AlmaLinux 10.3（SELinux enforcing） |
| --- | ---: | ---: | ---: |
| ビルド | `4be93d7` | `d52c2bb` | `4be93d7` |
| 平均 / 最大 RTT（ms） | 17.020 / 25.233 | 17.526 / 25.659 | 4.112 / 7.083 |
| 最長測定間隔（秒） | 5.052 | 5.079 | 5.070 |
| 最大 RSS（KiB） | 120,612 | 121,848 | 123,676 |
| RSS（KiB） | 67,960 → 68,252 | 64,538 → 64,756 | 64,376 → 64,816 |
| 生存ヒープ（バイト） | 3,009,704 → 3,015,896 | 3,028,276 → 3,044,848 | 3,045,720 → 3,054,132 |
| 生存ヒープの有効件数（第 2 / 最終区間） | 210 / 207 | 218 / 218 | 212 / 216 |
| ファイル記述子 | 22 → 20 | 22 → 20 | 20 → 20 |
| ソケット / goroutine（両区間） | 5 / 46 | 5 / 46 | 5 / 46 |

Debian 13 では Prometheus の 2,880 件がログと一致しました。管理 API 別のバージョン記録を追加する前の形式です（`verified_management_cycles: 0`）。WAL と共有メモリを含む SQLite の論理サイズの中央値は 7,053,464 → 10,772,728 バイトでした。Web コミットの p50 / p95 / p99 / 最大は 2.434 / 5.157 / 7.098 / 13.694 ms、その後の管理操作は 130.323 / 141.592 / 148.020 / 197.206 ms でした。

AlmaLinux の設定変更試験の前に routerd、FRR、VPP を個別に再起動し、準備完了までそれぞれ 288、177、1,312 ms でした。routerd と FRR は欠損ゼロ、VPP は連続する応答の間に 60 件欠損し、最大応答間隔は 1,279.92 ms でした。これらは再起動時の応答原本と管理 API 別のバージョン記録を追加する前のコンソール集計です。

<a id="measure-recovery"></a>

### 復旧時間を測る

隔離した仮想リンクでの復旧目標を実行ごとに判定します。3 種類の再起動とも 5 秒以内に準備完了を確認し、arca-routerd と FRR の再起動では欠損ゼロを求めます。VPP は 3 秒間隔の再照合を考慮し、最大応答間隔を 5 秒以内とします。これはラボの合格条件であり、サービス水準の保証値ではありません。

VPP の Linux Netlink プラグインを有効にし、TCP 試験用に iperf3 を導入します。`--throughput` では単一 TCP ストリームで片方向ずつ 10 秒間測定します。`--restarts` では各サービスを個別に再起動し、連続する ICMP 応答間の最大間隔を記録します。

`arca-routerd` の強制終了前に NETCONF で候補設定をロックし、ホスト名の変更を未コミットのまま保持します。SQLite に読み取り専用で接続し、ロックと変更が同じセッションに属することを確認します。再起動後はロックと候補設定の消去、それぞれ 1 件の削除を示す新しい `startup_cleanup` の成功監査記録 1 件、稼働設定とコミット履歴の一致、ロールバック用アーカイブの妥当性を確認します。すべての再起動後に新規コミットも実行します。

`--restarts` と `--evidence-dir` を併用すると、routerd・FRR・VPP ごとに時刻付きの `*.ping` と `*.timing.json` が残ります。コンソールログを別に保存し、リポジトリ内で再検証します。

```bash
python3 scripts/restart-report.py restart.log --evidence-dir "$lab/run-01"
```

v1.1 の目標を判定するには、再起動の再検証に `--require-vpp-500ms --require-cleanup`、VRRP の `ha-report.py` に `--require-one-second` を追加します。VPP は連続応答間の最大間隔、VRRP は障害発生から生存ルーター経由の最初の受信までを丸め前の時刻で判定します。従来の 5 秒以内の復旧確認だけでは目標達成を判定できません。VRRP 用の指定は `--quorum` と併用できません。

`--restarts --router-links --evidence-dir DIR` を指定すると、`vppctl` で事前作成したポートの引き継ぎとは別に、routerd 自身による AF_PACKET ポート作成を検証します。専用マウント名前空間で 2 つの仮想 PCI 名を veth に対応付けるため、物理 NIC の試験ではありません。`--crash-vpp` は通常停止の代わりにラボの VPP 子プロセスを強制終了（SIGKILL）します。両方式とも起動とアドレス再適用を含め、結果は別々に記録します。

`exit_wait: pidfd` の試行は、Python の周期的な終了確認に代えて Linux の子プロセス終了通知を使います。停止処理の全時間を応答間隔に含めます。試験側の起動管理だけの変更です。

隔離環境の起動構成を比較するには `--restarts --router-links` に `--lean-plugins` を追加します。再起動前後とも同じプラグイン一覧を明示し、再検証で両起動設定を照合して `lean_plugins` を表示します。標準の試験構成とは別に記録します。Python 3.11 以降では `restart-report.py` に `--package-dir "$lab/dev"` を追加すると、展開した候補の CLI と routerd の SHA256 を照合できます。

単調時計で測った準備完了時間、応答数、連番欠損数、最大応答間隔をログと照合します。各再起動前に 10 件以上、準備完了後に 20 件以上の応答が必要です。連番の重複・逆転や応答時刻の後退は失敗です。ping 停止時に応答待ちの要求が残り得るため、欠損は応答間の連番の抜けだけを数えます。

実行時には再起動前後の SQLite の行を比較します。`cleanup.json` には設定本文を含めず、件数、稼働設定とコミット履歴の SHA256、新しい消去監査の結果を保存します。再検証ではファイルの SHA256 をコンソールと照合し、件数・設定と履歴のハッシュ・監査 ID を検査します。消去成功のログだけを残した旧形式を拒否するには `--require-cleanup` を付けます。

Debian 12（`5bdc578`）で `--require-cleanup` を使い、ロックと候補設定が各 1 件消去され、稼働設定と履歴 2 件が変化しなかったことを再検証しました。routerd・FRR・VPP の準備完了は順に 523、79、1,281 ms、最大応答間隔は 31.92、35.97、1,263.96 ms でした。欠損は VPP 再起動時の 52 件のみです。復旧後は管理操作 12 回すべてで設定バージョンが一致し、ICMP は 3,100 件すべて応答しました。

AlmaLinux 10.3（`5bdc578`）でも同じ再検証に合格しました。準備完了は順に 232、176、1,307 ms、最大応答間隔は 24.01、23.93、1,277.94 ms でした。欠損は VPP 再起動時の 60 件のみです。復旧後は管理操作 12 回すべてで設定バージョンが一致し、ICMP は 3,100 件すべて応答しました。

Debian 13（`5bdc578`）でも同じ消去記録を再検証し、復旧後の管理操作 12 回すべてで設定バージョンが一致し、ICMP は 3,100 件すべて応答しました。routerd・FRR・VPP の準備完了は 339、178、1,181 ms、最大応答間隔は 39.92、31.94、1,220.00 ms で、欠損は VPP 再起動時の 50 件のみでした。

名前空間の撤去後も記録を残すには `--evidence-dir "$lab/run-01"` を追加し、標準出力と標準エラーを別ファイルに保存します。隔離されるマウント先の外に、既存の親ディレクトリと未使用の名前を指定します。ラボはモード `0700` でディレクトリを作成します。`environment.json` には OS・カーネル・FRR・VPP・実行引数と各 CLI・デーモンのバージョン・SHA256 が入ります。`router.log` は再起動をまたいで記録し、`metrics.jsonl.gz` には Prometheus の取得成功ごとに UNIX 時刻・パッケージのパス・メトリクス全文を JSON で 1 行ずつ保存します。共有前に機密情報の有無を確認してください。

試験後に保存した記録を照合します。

```bash
python3 scripts/churn-report.py churn.log --evidence-dir "$lab/run-01"
```

初期化・更新・再起動の確認分を除き、各サイクルに 1 件の取得記録が必要です。稼働設定のバージョンを Web コミットの応答と、GC 回数・生存ヒープ・goroutine 数を各ログ行と照合し、過不足や不一致があれば失敗します。完了した試験では指定した時間と送信件数も確認します。`daemon_sha256` は `environment.json` の記録値なので、検証済みパッケージから展開したバイナリと比較してください。`--partial` では両ファイルを同じサイクルまで切り出して使います。

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/new" --throughput --restarts
```

復旧判定は、arca-routerd の `SIGKILL` 後は直前にコミットした設定の読み出し、FRR 再起動後は zebra の直結経路、VPP 再起動後は送出アドレスの復元です。VPP のタグ付き AF_PACKET ポート 2 本は試験スクリプトが再作成し、IP 設定はデーモンが復元します。直結ネットワークでの最大応答間隔にはプローブ間隔やスケジューリング遅延が含まれ、経路制御プロトコルの収束時間を保証する値ではありません。

24 時間試験の集計には Python 3.11 以降を使い、別途検証したパッケージを集計用ホストに展開します。`--package-dir` は `usr/bin/arca` と `usr/sbin/arca-routerd` の SHA256 を記録と照合し、各サイクルの管理 API 別バージョン記録を必須とします。Prometheus だけを保存した旧形式は拒否します。承認前に `verified_package_binaries: true` とリソースの推移を確認します。

```bash
python3 scripts/churn-report.py churn.log --min-seconds 86400 --require-netconf \
  --evidence-dir "$lab/run-01" --package-dir "$lab/dev" --require-uptime \
  --require-resource-windows
```

### 稼働中の経路プレフィックスを照合する

`arca-routerd` に `--route-watch=192.0.2.5,2001:db8::5` を指定します。例の IP は経路が存在する監視対象のユニキャスト宛先に置き換えます（重複なし、最大 8 件）。5 秒周期、各宛先 1 秒以内で zebra の選択経路、Linux の main テーブルの `ip route get fibmatch`、VPP テーブル 0 のプレフィックスを比較します。ネクストホップ、VRF、疎通は対象外です。経路がない場合や読み取れない場合は `unavailable` です。

初回の採取後も `unavailable` の宛先だけを、各回の終了から 1 秒待って最大 3 回再確認します。最初の定期採取までに 1 秒の問い合わせ時間を確保できない場合は省略します。比較できた宛先は、不一致の判定待ち（`pending`）も含めて再確認を終了します。再確認しない宛先の採取時刻と状態は維持します。通常運用中の取得失敗は従来どおり 5 秒周期で確認します。

`arca show lcp` は最初の不一致で `pending`、2 回連続で `mismatch` と表示し、最初の検出時刻を保持します。3 表の一致を確認した時だけ復旧を記録します。Prometheus では `arca_router_route_watch_state{state="mismatch"} == 1` と `state="unavailable"` を別々に確認します。`arca_router_route_watch_` に続く `checked_timestamp_seconds`、`last_mismatch_timestamp_seconds`、`last_recovery_timestamp_seconds` は Unix 秒で、0 は起動後に該当記録がないことを示します。Netlink のカウンターとは独立した観測です。

隣接解決によって VPP にホスト経路が自動生成される場合があります。zebra と Linux が一致し、VPP のホスト経路の生成元が `adjacency`、一致するプレフィックスの生成元が `interface` で、両方とも同じインターフェースへの単一路であることを確認できた場合だけ、直結プレフィックスで比較します。CLI・API で明示したホスト経路は区別します。

`--route-watch` 有効時は `arca_router_route_watch_prefix_available` を宛先と `source`（`zebra`、`linux`、`vpp`）別に確認します。0 には経路なしと照会失敗を含みます。`arca_router_route_watch_prefix_equal` は両方を取得できた組（`zebra_linux`、`zebra_vpp`、`linux_vpp`）だけを表示します。各値は単発の観測です。不一致の確定には `state` を使います。zebra だけ取得できない場合は、Linux と VPP が一致していても zebra の選択経路とピアのネクストホップ追跡を確認します。

同じオプションで zebra の PID ファイルと procfs を毎秒読み取ります。`arca_router_zebra_checked_timestamp_seconds` で鮮度を確認します。`arca_router_zebra_process_observed == 0` はファイルを読み取れない場合も含みます。`increase(arca_router_zebra_process_changes_total[5m])` は PID または起動時刻の交代を示します。原因は FRR ログで確認してください。

`arca_router_zebra_netlink_candidate_available` は zebra を観測でき、Debian の FRR で確認した購読マスク（`800405f5` または `800404ec`）に一致する NETLINK_ROUTE ソケットが 1 個の場合に 1 です。所有者は未確認です。同じ接頭辞の `socket_drops` は候補を絞れない場合に非表示になります。`observed_drops_total` は初回を 0 とし、増分と交換後のソケットの初期値を加算します。短時間の欠落は見逃すことがあります。`recvmsg overrun` ログと照合し、これらの値だけで再起動しないでください。

隔離した readiness ラボで `--check-route-watch --evidence-dir "$lab/watch-01"` を指定すると、VPP だけにより長いプレフィックスを追加して撤去し、各段階の CLI とメトリクスを保存します。

別の試行で `--check-netlink-loss --evidence-dir "$lab/loss-01"` を指定すると、使い捨ての VPP だけを一時停止し、テーブル 4242 の更新で小さな受信キューをあふれさせます。ソケット交換後にカーネルの欠損数と CLI・Prometheus を照合し、転送復旧を確認します。デーモンは VPP に現在のソケットを問い合わせる前に、前回の inode のカウンターを読み取ります。1 秒の観測間隔内で欠損と交換が続くと見逃す場合があるため、独立した交換回数も確認します。

各試行のコンソールを別々に保存します。再検証ではパッケージ内の両バイナリ、CLI・Prometheus の障害時刻と試験記録を照合します。経路不一致試験には、影響を受けなかった隣接宛先の監視記録も必要です。

復旧後の管理操作を連続試験するには、新規試行で `--check-route-watch` と `--seconds 5400` を併用し、更新や再起動は組み合わせません。同じログと証跡に対して `churn-report.py` と `route-monitor-report.py` を実行します。後者は各サイクルの Prometheus 記録で、両宛先の `ok`、障害・復旧時刻の維持、ソケット交換・欠損がないことを確認します。`monitoring.max_age_seconds` は収集時点での観測値の最大経過秒数です（経路 10 秒、Netlink 4 秒が上限）。収集の合間の状態までは保証しません。

```bash
sudo python3 scripts/route-monitor-report.py "$lab/watch-01.log" \
  --evidence-dir "$lab/watch-01" --package-dir "$lab/dev"
sudo python3 scripts/route-monitor-report.py "$lab/loss-01.log" \
  --evidence-dir "$lab/loss-01" --package-dir "$lab/dev"
```

### IPv4・IPv6 BGP の経路数試験

静的経路試験と同じ Debian 検証環境、展開済みパッケージ、依存ツールを使用します。隔離した FRR・VPP・arca-routerd と疑似 CE の eBGP 2 セッションを起動します。各アドレスファミリーで同じ CE の 2 個のネクストホップアドレスに交互にホスト経路を割り当てます（同一 MAC、ECMP なし）。

```bash
sudo timeout 300 unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100 1000 10000 \
  --evidence-dir "$lab/bgp-01" >"$lab/bgp-01.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --evidence-dir "$lab/bgp-01"
```

`--require-sessions` は全段階で両ピアが Established であり、受信経路数が期待値と一致することを求めます。各ピアの接続確立は 1 回、切断は 0 回に限り、再接続後に全経路が復旧しても不合格です。全撤回後も接続を維持して 0 件になることを確認します。bgpd の記録がない旧試行ではこの指定を省き、`verified_sessions: false` として扱います。

同一セッションで一括変更を繰り返すには `--levels 100 1000 10000 25000 --flap-cycles 3` を指定します。各 25,000 経路まで増やした後、最後の 15,000 経路の撤回・再追加を 3 回繰り返し、全撤回します。再検証でも `--flap-cycles 3` を指定してください。各段階の証跡は `step-N/` に保存し、全撤回後を含めて各ピアの接続確立が 1 回、切断が 0 回であることを確認します。試行ごとに新規ディレクトリを用意し、繰り返し全表を取得する時間を見込んでください。

指定値は **IPv4・IPv6 それぞれの累計経路数**（各最大 250,000）です。最後に全経路を撤回します。再検証では両バイナリのハッシュ、全試験経路の zebra 選択状態・Linux BGP 経路・VPP の転送先 MAC、代表宛先への疎通、Netlink 欠損とソケット交換を確認します。撤回後に 3 表が一致しても、途中でソケット交換があれば不合格です。既存の CE アドレスへの連続 ping は全変更をまたぎ、応答間の連番欠損がなく、終了時の未応答は各系統 1 件までとします。`verified_ms` は UPDATE 送信、ポーリング、3 表の取得・照合を含む収束時間の上限です。RSS は各段階の値（KiB）で、最大値ではありません。

<a id="bgp-burst-results"></a>

#### BGP 一括追加の測定結果

2026-12-20 JST に v1.5.2 正式版 amd64 を Debian の隔離 VM（各 4 vCPU・8 GiB、試験用メモリー上限 3,400 MiB）で検証しました。`--netlink-buffer 8m --check-bgp-metrics`（専用ソケットの実効値 16 MiB）を指定し、BGP 広告間隔は既定のままです。各行は 1 回の実測です。段階追加は `100 25000 50000 75000 100000`、一括追加は `--levels 100000` で各系統をゼロから増やしました。両セッションを維持し、全経路が一致しました。Netlink 欠損・ソケット交換・応答の連番欠損は観測されませんでした。終了時に各系統最大 1 件が応答待ちでした。

| OS | 追加方法 | 最終追加 / 全撤回の照合完了（秒） | CE 最大応答間隔 IPv4 / IPv6（ms） |
|---|---|---:|---:|
| Debian 12 | 段階 | 17.834 / 5.766 | 362.318 / 354.426 |
| Debian 13 | 段階 | 14.443 / 4.158 | 345.643 / 345.593 |
| Debian 12 | 一括 | 16.325 / 6.477 | 351.786 / 351.735 |
| Debian 13 | 一括 | 12.836 / 4.308 | 298.508 / 300.640 |

一括追加からは全表取得前に bgpd の両系統の受信数を確認しました。`received_ms` は UPDATE 送信とポーリングを含み、事前の待ち時間を超えた場合は null です。10 万経路の受信確認まで Debian 12 / 13 で 1.743 / 1.072 秒でした。この時点で転送可能とは限りません。`verified_ms` は全表の順次取得・照合・圧縮を含みます。増分と測定方法が異なるため、表の差から高速化の効果は算出できません。

| 一括追加時の RSS（KiB）、VPP / routerd / zebra / bgpd | 開始前 | 追加後 | 全撤回後 |
|---|---|---|---|
| Debian 12 | 311604 / 101356 / 13464 / 18300 | 575592 / 103720 / 411480 / 158624 | 575592 / 105768 / 325352 / 100844 |
| Debian 13 | 468684 / 101780 / 13620 / 17356 | 586648 / 106656 / 131216 / 171448 | 586672 / 106916 / 125960 / 132284 |

全撤回後も RSS は開始前を上回りました。表取得の影響も含むため、メモリーリークの有無は判断できません。100 万経路の試験には FRR の表出力、VPP、カーネル経路、キュー負荷、測定側のメモリー見積もりと、IPv4 試験範囲・各 25 万件の上限の見直しが必要です。

再接続試験は同じバッファとメトリクスの指定で `--levels 100000 --reconnect` を使い、再検証では `--replay --require-sessions` を `--replay --reconnect` に変更します。`--flap-cycles` とは併用できません。各 10 万経路の確認後に両ピアの送信プロセスを終了します。Debian 12 では直後の再接続がリセットされたため、両ピアが Active または Connect に戻るのを待って経路広告なしで再接続します。全表が 0 件になったことを確認し、全経路を再広告してから全撤回します。再接続後は各ピアの確立がちょうど 2 回、切断が 1 回であることを求めます。

Debian 12 / 13 で切断から 0 件の照合完了まで 6.985 / 4.669 秒、続く再広告から照合完了まで 18.079 / 13.592 秒でした。両系統のうち長い方の CE 最大応答間隔は 364.999 / 377.339 ms でした。連続疎通の宛先は直結アドレスです。学習経路の代表宛先は追加・再広告の照合後に疎通を確認します。段階・一括・再接続の各試験を通じて観測した Netlink 受信メモリーの最大値は 7,517,440 / 5,760,000 バイトでした。全 6 件で BGP メトリクスとソケット維持を含む再検証に合格しました。

#### BGP 全撤回を繰り返した後のメモリー

`--levels` に 1 つの経路数を指定し、`--full-cycles N`（2～20 回）で一括追加と全撤回を繰り返します。両セッションの維持が必須です。各段階の記録は `step-N` に分けて保存します。隔離マウントの外に新しい証跡ディレクトリを指定してください。以下の例では試験用のスコープだけにメモリー上限を設けます。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 750 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100000 \
  --full-cycles 6 --netlink-buffer 8m --check-bgp-metrics \
  --evidence-dir "$lab/full-01" >"$lab/full-01.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 6 \
  --check-bgp-metrics --evidence-dir "$lab/full-01"
```

UPDATE 送信前の `before_rss_kib`、bgpd の事前確認後の `before_dump_rss_kib`、全表照合後の `rss_kib` を比較します。全撤回時は照合と任意のメトリクス取得後、経路更新を 10 秒間止めて `idle_rss_kib` も記録します。疎通確認は継続します。再検証では、初期割り当ての影響を分けるため、初回と最終回の待機後の差を示します。`memory.observed_collections` は待機前に観測した直近の Go GC の生存ヒープを記録し、同じ GC の重複を除きます。観測間の GC をすべて捕捉するものではありません。GC は強制しません。

長めの試験では上の取得例を `timeout 1800`、`--full-cycles 20`、新しい証跡ディレクトリ `"$lab/full-20"` に変更し、`--check-bgp-metrics` を維持します。再検証例です。

```bash
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 20 \
  --require-sessions --check-bgp-metrics --memory-windows \
  --evidence-dir "$lab/full-20"
```

`--memory-windows` は 8～20 回の反復に対応します。`memory.routerd_windows` は追加・全撤回の組を時系列で 4 区間（20 回なら各 5 回）に分けます。撤回後 10 秒待った RSS の中央値・最大値と、撤回確認直後に取得した goroutine 数の中央値を示します。生存ヒープの中央値には初回採取後、追加・撤回のいずれかで GC 回数が進んだときの観測だけを使います。飛んだ GC 番号は補間せず、新たな観測がない区間は `fresh_heap_samples: 0`、中央値は null です。RSS には Go の生存ヒープ以外のメモリーも含むため、起動直後を除いた各区間の推移を比較します。

2026-12-20 JST に v1.5.2 正式版で IPv4・IPv6 各 10 万経路を両 OS で 6 回ずつ追加・全撤回しました。3 表の経路、BGP メトリクス、両セッションの維持は再検証に合格しました。Netlink 欠損・ソケット交換はゼロでした。直結 CE の最大応答間隔は Debian 12 で 677.357 ms、13 で 380.839 ms でした。Debian 13 の IPv4 は終了時に 1 件応答待ちでした。

| 全撤回・10 秒待機後の RSS（KiB） | 1 回目 | 2 回目 | 3 回目 | 4 回目 | 5 回目 | 6 回目 |
|---|---:|---:|---:|---:|---:|---:|
| Debian 12 routerd | 107960 | 112296 | 118440 | 39880 | 39540 | 42292 |
| Debian 12 VPP | 583192 | 583192 | 585240 | 585240 | 585240 | 585240 |
| Debian 12 zebra | 333628 | 395008 | 403940 | 362888 | 362884 | 361064 |
| Debian 12 bgpd | 132320 | 131828 | 147648 | 152240 | 154900 | 154900 |
| Debian 13 routerd | 107008 | 113252 | 119600 | 123796 | 38212 | 38204 |
| Debian 13 VPP | 578388 | 582496 | 584552 | 584556 | 584556 | 584556 |
| Debian 13 zebra | 125200 | 126300 | 126300 | 126564 | 122656 | 126384 |
| Debian 13 bgpd | 108900 | 160476 | 172088 | 172892 | 172892 | 172892 |

初回追加から最終撤回までに routerd の直近 GC 後の生存ヒープは Debian 12 で 69,342,552 → 2,625,408 バイト、13 で 69,348,152 → 2,573,944 バイトに減少しました。待機後の RSS が全期間を通して増え続けたプロセスはありません。Debian 12 の zebra では**追加・全表照合後**の RSS が毎回増加（337724 → 523140 KiB）し、撤回後の RSS は 3 回目が最大でした。経路反映と表取得の時間帯が重なるため、それぞれの影響は未確定です。6 回の観測では緩やかなリークの可能性は残ります。

#### Debian 12：zebra の JSON 出力に伴うメモリー負荷

2026-12-20 JST に同じ Debian 12 VM と v1.5.2 正式版を使い、条件ごとに FRR 8.4.4 を新規起動しました。各条件で IPv4・IPv6 各 10 万経路の一括追加・全撤回を 3 回ずつ実施しました。両セッションの維持、Linux の全経路、VPP の転送先を確認してから 15 秒間観測し、`json` の場合だけ IPv4、IPv6 の順に zebra の BGP 全表を取得・照合します。全撤回の確認後は両条件で 10 秒待機します。Netlink 欠損・ソケット交換はありませんでした。この比較では連続疎通を測定しないため、合否判定には `bgp-scale-lab.py` を使用します。

```bash
for profile in control json; do
  sudo systemd-run --scope -p MemoryMax=3400M timeout 350 \
    unshare -nm --propagation private -pf --kill-child --mount-proc \
    python3 -u scripts/zebra-memory-lab.py "$lab/dev" --profile "$profile" \
    --evidence-dir "$lab/zebra-$profile" || break
done
```

| zebra（KiB） | 全表 JSON 取得なし | 取得あり |
|---|---:|---:|
| 初回の経路反映確認後・観測開始前の RSS | 132940 | 134396 |
| プロセス起動後の最大 RSS（`VmHWM`） | 148112 | 917860 |
| 全撤回・待機後の RSS（1 / 2 / 3 回目） | 131220 / 134252 / 134124 | 140472 / 148656 / 134540 |

初回の IPv4 全表取得中に `VmHWM` が 144424 から 907104 KiB に上がりました。両条件の差は**ピークで 751.71 MiB、最終撤回・待機後で 0.41 MiB** でした。全表取得に伴う一時的な負荷を確認しました。前回の追加後 RSS の連続増加は再現しませんでした。分割取得の比較には同じ条件で `--profile paged` を指定します。

Debian 12 の各 10 万経路・3 回の比較では、分割取得で zebra の最大 RSS が 917860 から 251772 KiB（896.35 → 245.87 MiB、**72.6% 減**）に下がりました。最終撤回・待機後の RSS は分割取得で 150920 KiB、一括取得で 134540 KiB でした。削減を確認したのはピーク時です。

#### zebra の分割取得による BGP 規模試験

`bgp-scale-lab.py` で各系統の最大経路数を 5 万以上に設定すると、全撤回を含む全段階で `longer-prefixes` を使います。IPv4 は `/18`、IPv6 は `/114` に分け、照会ごとの試験用ホスト経路を最大 16,384 件に制限します。空の範囲を含む各系統 16 範囲の全件と、BGP 全体の RIB・FIB 件数を照合します。取得は順次行います。従来の一括取得の証跡も再検証できます。測定側では zebra の応答を保持し、Linux の BGP 経路は全表を読み取ります。後述の VPP 分割照会試験までは VPP も全表を取得しました。

隔離環境での IPv4 ホスト経路は `198.18.0.1` から始め、`198.19.255.255` の次は `172.30.0.1` から割り当てます。追加したプライベートアドレスを実運用ネットワークに広告しないよう、試験ピアは使い捨ての名前空間内でのみ起動します。IPv6 は `2001:db8:100::/110` を使用します。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 600 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" \
  --levels 100000 150000 200000 250000 --netlink-buffer 8m \
  --check-bgp-metrics --evidence-dir "$lab/p250" >"$lab/p250.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay \
  --require-sessions --check-bgp-metrics --evidence-dir "$lab/p250"
```

2026-12-20 JST に v1.5.2 正式版 amd64 で両 OS の段階追加試験と再検証に合格しました。隔離 VM は各 4 vCPU・8 GiB、BGP 広告間隔は既定値です。最終版の測定処理は zebra の集計件数が一致してから範囲ごとの取得を開始します。以下は各段階の開始から送信、ポーリング、表取得、照合、圧縮を終えるまでの実測です。

| 各系統の経路数 | Debian 12（秒） | Debian 13（秒） |
|---|---:|---:|
| 0 → 100,000 | 16.041 | 13.579 |
| 100,000 → 150,000 | 22.426 | 17.912 |
| 150,000 → 200,000 | 31.267 | 22.511 |
| 200,000 → 250,000 | 38.555 | 30.677 |
| 250,000 → 0 | 9.041 | 6.590 |

両セッションを維持し、全経路と BGP メトリクスが一致しました。Netlink 欠損・ソケット交換はゼロでした。実効 16 MiB の受信メモリーの最大観測値は Debian 12 / 13 で 9,189,120 / 6,149,760 バイトでした。観測間隔が最大 602 / 427 ms まで開いたため、観測の間にこれを上回った可能性があります。zebra の最大 RSS は 410692 / 312224 KiB、直結 CE の最大応答間隔は 795.486 / 849.022 ms で連番欠損はありません。Debian 12 では終了時に各系統 1 件が応答待ちでした。合計 50 万経路への段階追加と一括全撤回を検証しました。

#### 合計 50 万経路の一括追加・再接続・反復撤回

2026-12-20 JST に同じ隔離環境と v1.5.2 正式版 amd64 で `--levels 250000`（各系統をゼロから一括追加）を試験しました。試験ごとに新しい証跡ディレクトリを使います。取得時に `--netlink-buffer 8m --check-bgp-metrics`、再検証時に `--check-bgp-metrics` を指定し、BGP 広告間隔は既定値を維持します。

| 試験 | 取得時の追加指定 | 再検証時の指定 |
|---|---|---|
| 一括追加・全撤回 | なし | `--replay --require-sessions` |
| 両ピア切断・空で再接続・再広告・全撤回 | `--reconnect` | `--replay --reconnect` |
| 同じセッションで追加・全撤回を 3 回反復 | `--full-cycles 3` | `--replay --full-cycles 3` |

全 6 試験の再検証に合格しました。全段階で zebra・Linux・VPP の経路と BGP メトリクスが期待値に一致し、意図しない切断、Netlink 欠損、ソケット交換、応答の連番欠損はありませんでした。Debian 13 の再接続試験では終了時に各系統 1 件が応答待ちでした。連続疎通の宛先は直結 CE です。

| 測定項目 | Debian 12 | Debian 13 |
|---|---:|---:|
| 一括追加：bgpd の両系統の受信数が目標に到達（秒） | 2.368 | 2.559 |
| 一括追加：追加 / 全撤回の照合完了（秒） | 46.366 / 9.989 | 35.419 / 7.300 |
| 再接続：両ピア停止から 0 件の照合完了（秒） | 10.117 | 6.215 |
| 再接続：再広告から全件の照合完了（秒） | 48.136 | 35.813 |
| 3 回反復：追加の照合完了（秒） | 46.153～49.681 | 35.401～35.929 |
| 3 回反復：全撤回の照合完了（秒） | 9.658～9.862 | 6.477～7.564 |
| CE 最大応答間隔：一括 / 再接続 / 反復（ms） | 954.089 / 955.615 / 932.040 | 831.013 / 911.263 / 886.755 |
| Netlink 受信メモリー最大観測値：一括 / 再接続 / 反復（実効 16 MiB に対する %） | 39.5 / 54.9 / 73.0 | 26.5 / 85.3 / 65.6 |

照合時間には表取得と圧縮を含みます。全 12 本の疎通記録で最大応答間隔のうち 766～914 ms が `show ip6 fib` の実行と重なりました。`ping -D` の前後の応答時刻と取得ログの `dump: vpp`、`family: 6` の時間帯を突き合わせた結果です。原因や実際の転送停止時間は確定できません。Netlink の観測間隔は最大 792 ms 開いたため、観測値から空き容量は保証できません。

1 回目と 3 回目の全撤回・10 秒待機後の routerd の RSS は Debian 12 で 112040 → 38300 KiB、13 で 112996 → 39804 KiB でした。Debian 12 の zebra は 328928 → 334916 → 343592 KiB、Debian 13 の VPP は 763208 → 841044 → 841044 KiB でした。3 回の観測ではリークの有無や長期安定性は判断できません。

**必要メモリーの概算：** IPv4 100 万＋IPv6 25 万経路を想定し、一括追加前後の VPP・routerd・zebra・bgpd の合計 RSS に `追加前 + 2.5 × (追加後 − 追加前)` を適用すると Debian 12 で 3.20 GiB、13 で 2.84 GiB です。各経路の負荷が同じで使用量が線形に増えると仮定した値です。共有ページの重複は補正せず、カーネル経路、他サービス、測定処理、一時的なピークは含みません。次の試験用には余裕を見て専用 16 GiB VM を候補とします。事前にアドレス範囲を拡張し、VPP の一度の取得量を抑え、VPP ヒープと Netlink 容量を確認します。この規模と物理 NIC での動作は未検証です。

標準では起動時の実効バッファを観測します。`--netlink-buffer` の `4m`、`8m`、`16m`、`32m`、`64m` は隔離ソケットへの強制要求です。Linux が返す実効値は要求値の 2 倍です。毎回新しいディレクトリを使い、標準設定と分けて記録します。

45 秒を過ぎても経路表が一致しない場合は、`failure.json` と `failed-COUNT-vFAMILY.json.gz` で失敗した段階の状態を確認します。`partial-stages.json` にある直前までの測定値は調査用です。途中まで一致していても再検証では不合格とします。

<a id="bounded-vpp-lookups"></a>

#### VPP の分割照会

`bgp-scale-lab.py` は各系統 5 万経路以上の段階で、`vppctl` 1 回につき最大 512 宛先を照会します。指定より短いプレフィックスへの一致を拒否し、転送に使う情報を保存して全件の次ホップと MAC を再検証します。単一 VRF の隔離環境で、系統ごとに照会前後のプレフィックス長別件数が広告前の件数に試験用ホスト経路を加えた値と一致することも確認します。順次照会のため取得時点には差があります。5 万件未満と全撤回時は全表を取得します。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 450 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/fib-read-lab.py "$lab/dev" --count 250000 \
  --evidence-dir "$lab/fib" >"$lab/fib.log" 2>&1
```

2026-12-20 JST に v1.5.2 で各 25 万経路を維持し、学習経路の宛先を各系統 1 件ずつ 50 ms 間隔で監視しました。取得なし（5 秒）、`show ip6 fib`、IPv6 分割照会の順に測定し、逆順でも測定しました。応答間隔は両系統・2 回の最大値です。取得時間は CLI 出力と、分割時には転送情報の抽出を含みます。

| 取得方式 | Debian 12 最大応答間隔（ms） | Debian 13 最大応答間隔（ms） | 両 VM の取得時間（秒） |
|---|---:|---:|---:|
| 取得なし | 64.083 | 64.094 | — |
| IPv6 全表 | 850.565 | 1000.714 | 3.571～3.823 |
| IPv6 分割 | 92.945 | 85.445 | 9.213～10.281 |

Debian 13 の比較試験は 2 回目の全表取得が 1 秒を超えたため**不合格**です。各方式の結果を保存し、どれか一つでも疎通基準を満たさなければ異常終了します。先に試した両系統の未ソート一括取得（`--profile pool`）も両 VM で 1.3 秒を超えました。別の Debian 13 試験では測定開始前に実効 16 MiB の Netlink ソケットが交換されたため不合格としました。上表と下記 6 試験では隔離ソケットに `--netlink-buffer 16m`（実効 32 MiB）を指定しました。前述の一括追加・再接続・反復の手順から取得時のバッファ指定だけを変更します。

| 両系統の分割照会・合計 50 万経路 | Debian 12 | Debian 13 |
|---|---:|---:|
| 一括追加 / 全撤回の照合完了（秒） | 56.278 / 9.193 | 44.622 / 6.616 |
| 直結 CE 最大応答間隔：一括 / 再接続 / 3 回反復（ms） | 100.812 / 124.755 / 108.633 | 201.143 / 116.766 / 118.518 |
| Netlink 受信メモリー最大観測値（バイト） | 10,885,120 | 19,724,160 |

全 6 試験で経路・セッション・メトリクスの再検証に合格しました。応答の連番欠損、ソケット交換、Netlink 欠損はありませんでした。観測間隔は最大 682 ms 開いており、実際のピークは観測値を上回る可能性があります。以前の一括追加試験とはバッファ容量が異なります。変更対象は試験用の測定処理のみです。

<a id="netlink-capacity-and-vpp-main-heap-at-500000-routes"></a>

#### 合計 50 万経路での Netlink 容量と VPP メインヒープ

2026-12-20 JST に v1.5.2 で分割照会を使い、一括追加・全撤回を繰り返しました。BGP 広告間隔は既定値で、毎回新しい隔離 VPP と証跡ディレクトリを使います。前述の取得コマンドで `--levels 250000 --check-bgp-metrics --vpp-diagnostics` を指定し、`--netlink-buffer` の値を `8m 16m 16m 8m 8m 16m` の順に変えました。再検証は `--replay --require-sessions --check-bgp-metrics` です。要求は試験用の既存ソケットだけに適用され、Linux での実効値は 2 倍の 16 MiB または 32 MiB です。

| 実効容量 | Debian 12 合格数 | Debian 13 合格数 | 直結 CE 最大応答間隔 Debian 12 / 13（ms） |
|---|---:|---:|---:|
| 16 MiB | 2/3 | 3/3 | 1001.876 / 160.120 |
| 32 MiB | 3/3 | 3/3 | 169.362 / 128.206 |

Debian 12 の不合格時は、最初の欠損観測時点で元のソケットの受信メモリーが 16,777,216 バイト中 16,776,960 バイトに達し、457 件のドロップを記録しました。VPP のログにはポーリングエラー、ソケットの閉鎖、2 秒待機後の再同期が記録され、[VPP 26.10 の Linux CP エラー処理](https://github.com/FDio/vpp/blob/69027bb09/src/plugins/linux-cp/lcp_nl.c#L574-L601)と一致しました。追加時 2 回、撤回時 4 回の交換を観測し、全ソケットで少なくとも 27,074 件のドロップがありました。最後のソケットはドロップ 0 件、実効容量 425,984 バイトでした。強制指定した容量は交換後に引き継がれません。最終経路が一致しても途中の欠損は否定できません。今回、受信容量不足による交換を再現できましたが、以前の Debian 13 の交換については同じ証拠がなく原因は未確定です。

この試験では `16m`（実効 32 MiB）を推奨します。全 6 回で欠損や交換がなく、経路、セッション、メトリクス、疎通の検査に合格しました。受信メモリーの最大観測値は今回の 6 回で 12,167,040 バイト、前述の別試験で 19,724,160 バイトです。今回も観測間隔は最大 640 ms 開きました。必要最小容量は未確定で、ホスト全体の設定変更は推奨していません。

`--vpp-diagnostics` は各段階の計測時間外に `show memory` と `show logging` を `{initial,250000,0}-{memory,logging}.txt` に保存します。実効 32 MiB の 6 回で、VPP の `main heap`（容量 1 GiB）の使用量は広告前 229.81～230.07 MiB、反映後 389.26～402.65 MiB、撤回後 344.34～357.44 MiB でした。各時点の値で、ピークや VM 全体の消費量は未測定です。IPv4 100 万＋IPv6 25 万経路への拡張には、系統別の件数指定、IPv4 試験範囲の拡張、専用 VM での一時割り当て・カーネル経路・証跡取得用メモリーの確保が必要です。

#### v1.6.3 の IPv4・IPv6 BGP 基準測定

Debian 12.15（FRR 8.4.4）と 13.8（FRR 10.3）、VPP `26.10.0-27~g69027bb09`、4 vCPU・8 GiB の環境で公開版 amd64 DEB を使用しました。試行ごとにネットワーク・PID・マウント名前空間を分離し、`MemoryMax=3400M` を設定しました。経路数は **IPv4、IPv6 それぞれの件数** です。各条件・各 OS で 1 回ずつ、新しい証跡ディレクトリと `--check-bgp-metrics` を使用します。試験用ソケットだけに `--netlink-buffer 8m`（実効 16 MiB）、各 25 万件では `16m`（実効 32 MiB）を指定しました。

| 条件 | 取得引数 | Debian 12（秒） | Debian 13（秒） |
|---|---|---:|---:|
| 段階追加の最後の増分 / 全撤回 | `--levels 100 10000 50000 100000` | 19.980 / 4.211 | 16.034 / 3.147 |
| 一括追加 / 全撤回 | `--levels 100000` | 21.705 / 5.266 | 17.485 / 3.042 |
| 切断から 0 件確認 / 再広告 | `--levels 100000 --reconnect` | 4.917 / 21.167 | 2.968 / 18.489 |
| 3 回反復時の追加時間の範囲 | `--levels 100000 --full-cycles 3` | 21.693～23.702 | 18.149～18.708 |
| 大規模一括追加 / 全撤回 | `--levels 250000` | 56.284 / 9.625 | 44.349 / 6.554 |

表は `verified_ms` を秒に換算した値です。再接続試験では経路広告なしで両セッションを再確立し、0 件を確認してから再広告します。一括追加時に bgpd が両系統の受信件数を確認するまでの時間は、Debian 12 / 13 の順に各 10 万件で 1.017 / 1.171 秒、各 25 万件で 2.881 / 2.674 秒でした。受信件数や全件の照合完了時刻だけでは、学習経路ごとの転送開始時刻は特定できません。

全 10 試験で経路・セッション・メトリクス・疎通の再検証に合格しました。Netlink 欠損、ソケット交換、応答の連番欠損は観測されませんでした。終了時の応答待ちは Debian 12 の再接続で各系統 1 件、大規模一括追加で Debian 12 の IPv6 と Debian 13 の IPv4 が各 1 件です。直結 CE の最大応答間隔は 122.433 / 118.324 ms、Netlink の受信メモリー最大観測値は 10,090,240 / 9,263,040 バイト、観測間隔は最大 630.785 / 421.964 ms でした。3 回反復で全撤回から 10 秒後の routerd RSS は 108024 → 114600 → 122792 KiB と 109504 → 115852 → 122208 KiB でした。採取間で GC 回数に変化がなく、3 回の測定からメモリーリークは判断できません。

取得時に `python3 -u` の出力を `> "$lab/burst.log" 2>&1` で保存します。一括追加の再検証例です。

```bash
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --check-bgp-metrics --evidence-dir "$lab/burst" --timing-log "$lab/burst.log"
```

再接続では `--require-sessions` を `--reconnect` に変更し、反復では `--full-cycles 3` を追加します。`collection_timings` は試験の段階順です。`retries` は両系統の表の再取得回数、`operation_ms` は再試行を含む処理別の合計時間です。初期の bgpd 件数確認や再試行の待機時間は含みません。各 25 万件の追加時は zebra 取得 17.971 / 8.494 秒、VPP 分割照会 17.697 / 16.437 秒、Linux 取得 1.318 / 1.008 秒、照合 10.622 / 9.942 秒、圧縮 2.074 / 2.008 秒でした。連続疎通は直結 CE 宛てです。学習経路の転送開始を比較するには、全件照合とは別に UPDATE 送信中から学習先への疎通を測定します。

#### BGP 広告中の学習経路の転送を測る

取得・再検証の両方に `--probe-forwarding` を追加します。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 540 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100000 \
  --netlink-buffer 8m --check-bgp-metrics --probe-forwarding \
  --evidence-dir "$lab/onset" > "$lab/onset.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --check-bgp-metrics --probe-forwarding --evidence-dir "$lab/onset" \
  --timing-log "$lab/onset.log"
```

再広告を含む各追加段階の開始約 250 ms 前から、各系統の追加分の広告順（偶数インデックス、次に奇数）の先頭・末尾に 50 ms 間隔で ICMP を送ります。追加が 1 件なら各系統 1 宛先です。取得時に指定すると再検証で `onset-v*.ping` を自動検査します。再検証時にも指定すると、未計測の試験を拒否します。

`forwarding_onset` は 0 始まりの段階番号と IPv4、IPv6 順の結果を含みます。広告を指示する直前の段階開始を起点に、初回応答までを `first_ms`、最初に連番で 3 応答が揃うまでを `third_consecutive_ms` に記録します。開始前に未応答の記録が必要で、開始前の応答があれば失敗です。計測値には UPDATE の生成、送信間隔による待ち、復路の時間も含みます。全件照合と並行する疎通確認には追加負荷があり、全経路の反映時刻やピア切断中の通信断時間は特定できません。

#### BGP 一括追加時の zebra 選択・Linux・VPP 反映を比較する

上の転送測定例で、取得と再検証の `--probe-forwarding` を `--probe-paths` に変更します。取得時の `--levels` には 1 件だけ指定し、試行ごとに新しいディレクトリを使います。ICMP 測定も含みます。再接続・部分撤回・反復とは併用できません。

各系統の広告末尾のホスト経路を 6 本の独立した処理で照会し、一致しない場合は問い合わせ終了から 100 ms 待ちます。zebra では有効なネクストホップを持つ選択済み BGP 経路（`installed` は待たない）、Linux では `ip route get fibmatch` の BGP 経路、VPP では期待する出力インターフェースと MAC 書き換えを持つ転送先を確認します。全件照合はこの並行照会と bgpd の受信件数の事前確認を終えてから開始するため、`verified_ms` の測定条件が通常と変わります。

再検証では `paths.json.gz` の照会結果から `path_observations` を再計算します。起点は広告指示前の段階開始です。`match_ms` は最初に一致した照会の終了時刻、`last_miss_start_ms` は直前に一致しなかった照会の開始時刻です（初回一致なら null）。区間が重なる場合は反映順を確定できません。照会自体にも負荷があり、CLI での確認より先に ICMP 応答が届くこともあります。測定対象は代表 2 経路です。

`window_ms` は段階開始から並行照会と bgpd 事前確認の終了までです。`cpu_percent` は同区間の各プロセスのユーザー・システム CPU 時間から計算します（論理 CPU 1 個で 100%、測定処理は集計外）。`peak_netlink_bytes` は同区間に観測した VPP 経路ソケットの受信メモリー最大値です。観測間隔は `max_sample_gap_ms` で確認でき、観測の間に実際のピークを逃す可能性があります。全撤回までの Netlink 検査も継続します。

#### VPP の CPU 配置と Linux-CP の通知処理を比較する

CPU 0～3 が使える使い捨ての 4 vCPU VM で、転送測定例の取得引数を `--levels 250000 --netlink-buffer 16m` に変更します。取得・再検証とも `--probe-forwarding` を `--probe-paths --path-profile shared` に置き換え、条件・試行ごとに新しいディレクトリとログを用意します。再検証では取得引数、VPP 起動設定（`path-startup.conf`）、追加後・全撤回後の測定プロセス、zebra、VPP メインスレッドの CPU 配置を照合します。

| `--path-profile` | VPP の CPU | FRR・測定側の CPU | `nl-batch-size` | `nl-batch-delay-ms` |
|---|---|---|---:|---:|
| `shared` | 3 | 0～3 | 省略 | 省略 |
| `pinned` | 3 | 0～2 | 省略 | 省略 |
| `2048-50` | 3 | 0～3 | 2048 | 50 |
| `2048-1` | 3 | 0～3 | 2048 | 1 |
| `256-1` | 3 | 0～3 | 256 | 1 |

CPU 配置は試験プロセスにだけ適用し、ホスト側で CPU 3 を予約しません。[試験対象の VPP](https://github.com/FDio/vpp/blob/69027bb0929940ae153b3267b9c5c195c0c5a543/src/plugins/linux-cp/lcp_nl.c#L550-L591) の既定値は 2,048 件・50 ms です。待ち時間は未処理の通知が残っている場合のタイムアウトで、読み取りイベントがあれば早く処理を再開できます。ソケットエラー時には別途再同期します。試験用の実効 32 MiB バッファは最初のソケットにだけ適用され、最終的に経路が一致してもソケット交換があれば不合格です。学習先の応答時間と併せて、試験全体を通した直結 CE の疎通も確認します。

#### 4 vCPU で VPP メインスレッドの CPU 競合を測る

同じ一括追加試験で `--probe-paths --path-profile auto` を指定し、`cpu0`、`cpu1`、`cpu2`、`cpu3` でも繰り返します。再検証でも取得時と同じ条件を指定します。`auto` は VPP が CPU 0～3 から選んだ配置を記録します。固定条件では試験用 VPP の起動時に指定 CPU だけを許可します。全条件で FRR・測定側には CPU 0～3 を許可し、Linux-CP のバッチ設定は省略します。試行順を入れ替え、毎回新しい証跡を保存します。名前空間を分離しても CPU は他のサービスと共有するため、使い捨て VM で実行してください。

`path_observations.scheduler` に次の項目を出力します。

- `vpp_cpu`：VPP メインスレッドの固定先です。観測区間の開始時・終了時と追加後・全撤回後の配置を照合します。
- `before_vpp` と `during`：試験用 VPP 起動前の 1 秒間（`core-baseline.json`）と経路照会区間（`paths.json.gz`）の各 vCPU の `/proc/stat` 差分です。`busy_pct` はアイドル・I/O 待ち・steal を除いた使用率、`steal_pct` はゲスト OS が記録したハイパーバイザーによる待ち時間の割合です。VM 内の他の処理も含みます。
- `run_ms`、`wait_ms`、`timeslices`：VPP メインスレッドの `/proc/PID/schedstat` の差分です。実行可能な状態で CPU を待った時間を `window_ms` と比較します。カーネルの計測が無効な場合も待ち時間が 0 になることがあります。プロセス単位の CPU 使用率には VPP の他のスレッドも含まれます。

観測は全件照合の前に終了します。起動前から CPU 使用率が高く、経路追加時の実行待ちが長ければ CPU 競合が疑われます。個々の待ち時間にどの処理が CPU を使ったかは特定できません。

#### BGP 経路変動中の管理操作の応答時間を測る

毎回新しい証跡ディレクトリを使用します。以下は VPP 自動配置、試験用受信バッファ実効 32 MiB の例です。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 750 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 250000 \
  --netlink-buffer 16m --full-cycles 3 --probe-management \
  --evidence-dir "$lab/reads" >"$lab/reads.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 3 \
  --require-sessions --probe-management --evidence-dir "$lab/reads" \
  --timing-log "$lab/reads.log"
```

`--probe-management` は通常の BGP メトリクス検査も有効にします。全件照合側の Python インタープリターのロックが計測に影響しないよう、別プロセスで 3 種類の読み取りを並行実行します。各クライアントは応答後 250 ms 待ちます。CLI は `arca show configuration` の起動から、NETCONF は毎回の SSH 新規接続、hello、running の `get-config`、切断までを含め、どちらも試験用ホスト名を検査します。HTTP では `/metrics` の両系統の受信経路数が変動中も範囲内にあることを確認します。段階ごとの検査では引き続き最新の件数の一致が必要です。`management.json` には時刻・所要時間と確認済みのホスト名または件数を残し、設定応答の全文は保存しません。

再検証の `management_ms` は要求開始時刻で分類します。`add`・`withdraw` は追加・撤回開始から bgpd 件数確認まで、`audit` はその後の全件照合終了まで、`idle` は撤回後の 10 秒の待機、`other` はその他の区間です。各クライアントが毎回の追加・撤回・待機中にそれぞれ要求を開始できる規模で試験します。読み取り失敗、5 秒を超える応答時間、要求間の 2 秒を超える休止は不合格です。

v1.6.3 正式版で各 OS・各規模 1 試験、各 3 回反復しました。各系統 10 万経路（`8m`）と 25 万経路（`16m`）で全 6,762 件の管理読み取りに成功しました。表は各系統 25 万経路の 3 回分を区間別に集計した中央値（ms）です。

| Debian | 操作 | 追加 | 撤回 | 照合 | 待機 |
|---|---|---:|---:|---:|---:|
| 12 | CLI | 36.129 | 40.320 | 13.230 | 10.883 |
| 12 | NETCONF | 109.500 | 110.074 | 98.368 | 97.066 |
| 12 | メトリクス | 1.035 | 0.933 | 1.007 | 1.009 |
| 13 | CLI | 21.032 | 20.708 | 13.176 | 9.748 |
| 13 | NETCONF | 107.106 | 100.614 | 98.920 | 94.531 |
| 13 | メトリクス | 1.003 | 1.054 | 1.153 | 1.008 |

ローカルで並行して読み取った結果です。遠隔回線の遅延、接続を維持した場合の応答、設定変更やコミットの所要時間は対象外です。

#### BGP 経路追加中のコミットと切り戻しを確認する

`bgp_commit.py` と `backup-sqlite.py` を試験スクリプトと同じ場所に置き、リポジトリから実行します。新しい証跡ディレクトリと隔離環境の一時 DB を使います。

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 500 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 250000 \
  --netlink-buffer 16m --probe-commits --evidence-dir "$lab/commits" \
  >"$lab/commits.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --probe-commits \
  --evidence-dir "$lab/commits" --timing-log "$lab/commits.log"
```

`--probe-commits` は一括追加 1 回を対象とし、元のセッションの維持と BGP メトリクスを検査します。両系統で一部の経路を受信した時点で `commit confirmed 1` によりホスト名を変更します。全件受信後、広告末尾の両宛先に対する疎通を監視しながら、期限切れによる自動復元、再度のホスト名変更と通常コミット、`rollback 1` を実行します。その後に全経路を照合し、全撤回します。受信確認には CLI の完了待ち、段階全体には期限待ちが含まれるため、収束時間の比較には使えません。

`commits.json` には 5 時点の記録を残します。試験時は読み取り専用トランザクションでスキーマ 3 と実行中・確認待ちの参照を検査します。再検証では CLI と DB の設定ハッシュ、履歴の連続性、期限、GC カウンターを確認します。上限 2 件で履歴数は 2 → 3 → 2 → 2 → 2、累積削除数は 0 → 0 → 2 → 3 → 4 となり、両方の切り戻しで元の設定に戻りました。Vacuum の領域回収はこの規模では未検証です。

v1.6.3 正式版、CPU 自動配置、各 OS 1 回の実測です。操作時間には CLI 起動を含みます。検知時間は DB の期限から 500 ms 間隔の照会で自動復元を確認するまでの時間です。

| Debian | 確認付きコミット (ms) | 通常コミット (ms) | 手動切り戻し (ms) | 検知時間 (秒) |
|---|---:|---:|---:|---:|
| 12 | 2395.858 | 309.796 | 315.105 | 0.629 |
| 13 | 2377.027 | 230.841 | 230.709 | 0.604 |

直結宛先は追加前から撤回後まで、学習宛先は最初の到達確認後から監視しました。学習宛先の監視には最初の確認付きコミットは含まれません。どちらも応答の途中に連番の欠落はなく、停止時に Debian 12 の学習先 IPv4 と Debian 13 の直結先 IPv6 で各 1 件が応答待ちでした。

#### 50 万経路保持中に個別のプロセスを再起動する

上と同じ試験用ゲストと展開済みパッケージを使います。`routerd`、`vpp`、`frr` のいずれかを指定し、毎回新しい証跡ディレクトリを使います。スクリプトは同じ場所に置きます。CPU は自動配置、試験用 VPP の受信バッファは指定 16 MiB、実効 32 MiB です。

```bash
kind=routerd
sudo systemd-run --scope -p MemoryMax=3400M timeout 600 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-recovery-lab.py "$lab/dev" "$kind" \
  --evidence-dir "$lab/$kind" >"$lab/$kind.log" 2>&1
sudo python3 scripts/bgp-recovery-lab.py "$lab/dev" "$kind" \
  --replay --evidence-dir "$lab/$kind"
```

隔離プロセスの再起動は試験側で行い、systemd の再起動ポリシーは対象外です。再起動の前後で各系統 25 万経路を照合し、最後に全撤回を検査します。再検証では対象 PID の変更、SQLite の記録、セッション、メトリクス、zebra・Linux・VPP の経路、各測定時点の Netlink ソケットとドロップ数を確認します。

- `routerd`：ホスト名変更の確認待ち（1 分）に SIGKILL を送ります。履歴・期限の引き継ぎ、自動切り戻し、履歴 2 件への整理、元のセッション維持を検査します。復旧後の全件照合は切り戻し後に開始します。
- `vpp`：SIGKILL 後に試験用 AF_PACKET リンクと CE の固定近隣情報を再作成します。新しい PID に対する設定復元を routerd のログで確認します。今回の測定では両系統の BGP が再接続しました。
- `frr`：起動の逆順で各デーモンを終了し、再起動後に生成済みの `/etc/frr/frr.conf` を `vtysh -f` で読み込みます。試験用ピアが再接続して全件を再広告します。FRR・VPP ともピアの状態確認と再接続の前に 2 秒待ちます。

v1.6.3 正式版、各条件 1 回の完了記録です。直結先は両系統のうち大きい方、学習先は広告末尾の各宛先について、50 ms 間隔の ICMP で観測した**最大応答間隔**を示します。最終列は障害発生から全件照合完了までで、期限待ちやテーブル取得も含みます。単位は秒です。

| Debian | 再起動 | 直結先 | 学習先 IPv4 | 学習先 IPv6 | 全件照合完了 |
|---|---|---:|---:|---:|---:|
| 12 | routerd | 0.091 | 0.091 | 0.085 | 108.071 |
| 13 | routerd | 0.079 | 0.079 | 0.077 | 94.841 |
| 12 | VPP | 2.312 | 10.728 | 11.713 | 62.484 |
| 13 | VPP | 1.412 | 11.660 | 11.660 | 49.372 |
| 12 | FRR | 0.173 | 9.779 | 5.357 | 60.306 |
| 13 | FRR | 0.171 | 10.736 | 6.683 | 47.484 |

routerd 再起動時の全宛先と FRR 再起動時の直結先で、応答途中の連番欠落はありませんでした。停止時の応答待ちは各系列最大 1 件まで別に集計します。学習先の応答間隔は試験用ピアの動作も含み、実運用での収束時間の上限を保証するものではありません。

#### BGP 再接続と転送再開を分けて測る

上の再起動例で `kind=frr` または `kind=vpp` を選び、取得・再検証の両方に `--resume-delay-ms 0` を追加します（取得時はリダイレクトの前）。比較用に新しいディレクトリで `--resume-delay-ms 2000` も実行します。省略時は従来の手順を維持します。待機開始はピア設定を確認した時点です。0 でも切断検知、FRR の後処理、OPEN 再試行、再広告には時間がかかります。OPEN 失敗時は Linux、zebra、ピアの診断情報を記録します。

`resume` は障害発生からのミリ秒です。`sessions_ms` は両ピアの接続確立、`received_ms` は bgpd の両系統の件数確認までです。広告末尾の各宛先を zebra、Linux、VPP で並行照会し、Linux で一致した後にも VPP を再確認します（`v*_vpp_confirm_ms`）。`third_ms` は再広告開始後、最初の 3 連続応答を確認するまでです。古い経路が一時的に応答してから消える場合があるため、`stable_third_ms` では記録中の最後の連番欠落後に 3 連続応答を確認します。記録終了後の安定性は保証しません。

v1.6.3 正式版、各系統 25 万経路での FRR 再起動結果です。各列で毎回の遅い方の系統を取り、条件ごとに 3 回の中央値（秒）を示します。全 12 回で経路照合・全撤回に合格しました。

| Debian | 待機 (秒) | 接続 | 受信 | zebra | Linux | VPP 再確認 | 最終欠落後の 3 連続応答 |
|---|---:|---:|---:|---:|---:|---:|---:|
| 12 | 0 | 7.276 | 9.969 | 14.638 | 14.678 | 14.793 | 14.846 |
| 12 | 2 | 7.721 | 10.187 | 14.572 | 14.517 | 14.882 | 14.913 |
| 13 | 0 | 4.662 | 7.550 | 11.492 | 11.489 | 13.637 | 13.717 |
| 13 | 2 | 5.304 | 8.167 | 12.222 | 12.240 | 14.296 | 14.430 |

即時接続は毎回 OPEN 再試行が 2 回、2 秒待機時は 0 回でした。IPv6 は 12 回とも初回の 3 連続応答後に欠落があり、最終欠落後の 3 連続応答との差は 5.914～9.296 秒でした。

**VPP 再起動後の復旧は不安定です。** 各待機条件の最初の 2 回ずつで、Debian 12 は 4 回とも IPv4 OPEN に失敗し、Debian 13 は 4 回中 3 回完了しました。Debian 12 では Linux に `ge0-0-1` 経由の `10.42.2.2` への経路があっても、zebra に `10.42.2.0/24` がなく、bgpd が `Waiting for NHT` を示す例がありました。

別の VPP 試験で待機を 0 にし、取得・再検証に `--zebra-buffer default` を追加すると、障害前とピア切断処理後に zebra の Netlink ソケット 2 個を比較します。ドロップ増加時は経路が復旧しても不合格です。`16m`、`64m`、`256m` は隔離した経路通知ソケットだけの受信バッファ指定です。既定の実効 8 MiB では各 OS 2 回で 191,758～216,323 件の通知欠落を記録しました。実効 512 MiB では各 OS 1 回でドロップ増加はありませんでしたが、Debian 12 は OPEN に失敗しました。通知欠落だけでは失敗を説明できません。

別条件の `--restart-frr-after-vpp` は VPP 設定復元後に隔離 FRR も再起動します。Debian 13 は 3 回とも完了し、Debian 12 は 3 回中 1 回完了しました。残り 2 回は試験側の停止操作前に zebra が終了コード 255 で終了しました。バッファ増量と連動再起動は本番に推奨しません。別試験の `frr-ha-lab.py` では両 OS で bgpd 再起動中に対向側が IPv4 経路 1 件を stale として保持しました。VPP や FRR 全体の再起動中にローカル転送を維持できるかは未検証です。大規模試験のピアは Graceful Restart をネゴシエートしません。

#### VPP 停止後の zebra を診断する

試験用ゲストで毎回新しいディレクトリを使い、`bgp_zebra.py` を復旧試験スクリプトと同じ場所に置きます。試験側が起動した VPP 子プロセスを強制終了します。この比較では FRR を再起動しません。

```bash
args=(vpp --resume-delay-ms 0 --zebra-buffer 256m --trace-zebra --wait-links
      --evidence-dir "$lab/links")
sudo systemd-run --scope -p MemoryMax=3400M timeout 500 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-recovery-lab.py "$lab/dev" "${args[@]}" \
  >"$lab/links.log" 2>&1
sudo python3 scripts/bgp-recovery-lab.py "$lab/dev" "${args[@]}" --replay
# 記録開始後の失敗でも診断情報を集計できます。
sudo python3 scripts/bgp_zebra.py "$lab/links"
```

`--trace-zebra` は障害前からピア再接続まで `zebra.log` と `links.jsonl` を記録します。Netlink のキュー容量・ドロップ数、Linux のアドレス、zebra のインターフェースと直結経路を順番に読み、次の採取まで 100 ms 待ちます。各項目の取得時刻は異なり、キューのピークや終了直前のドロップを取りこぼす場合があります。診断集計だけでは復旧合格と判定できません。

`--wait-links` は両方の旧インターフェース番号が zebra から消えるまで最大 20 秒待って VPP を起動します。番号を持たない疑似インターフェースは残っても構いません。設定復元後は両リンク・両系統で Linux と zebra の新しい番号とアドレスが一致し、直結経路が有効で転送表に反映されたことを 2 回連続で確認してから BGP を再接続します。こちらも上限 20 秒で、超過時は試験失敗です。即時起動との比較では取得・再検証の両方から `--wait-links` を外します。再通知を促すためのアドレス削除は行いません。

v1.6.3 正式版、各系統 25 万経路、CPU 自動配置で試験しました。Linux では zebra の経路通知ソケットの実効容量は指定値の 2 倍です。`128m`（実効 256 MiB）で即時起動した場合、Debian 12 は 0/3 回、Debian 13 は 2/3 回合格しました。Debian 12 ではドロップを観測せず、Linux と zebra の新しい番号が一致しても、zebra に直結経路がなく bgpd が `Waiting for NHT` を示しました。Debian 13 の不合格例では最終採取時に IPv6 の直結経路が 1 件欠けていました。両方の待機を有効にすると 4/5 回、5/5 回合格しました。Debian 12 の残り 1 回は 18,691 件の通知欠落があり、待機終了まで旧番号が残りました。

`256m`（実効 512 MiB）で両方の待機を有効にした場合は、全 10 回で全撤回まで合格しました。各 OS 5 回の中央値（秒）です。

| Debian | 旧番号消失 | 両リンク確認 | BGP 接続 | 直結先の最大応答間隔 | 学習先の最終欠落後の 3 連続応答 |
|---|---:|---:|---:|---:|---:|
| 12 | 5.251 | 7.919 | 8.150 | 5.952 | 16.141 |
| 13 | 0.826 | 3.678 | 4.099 | 1.640 | 17.479 |

応答間隔以外は障害発生からの時間です。通信の 2 列は毎回の遅い系統を集計しました。VPP の起動待ちは直結通信の再開も遅らせ、大きいソケットは負荷時にメモリー消費が増える可能性があります。本番の既定値は維持します。

別の測定では、Debian 13 の既定の実効 8 MiB で zebra が `netlink-listen (NS 0) recvmsg overrun: No buffer space available` を記録し、終了コード 255 で停止しました。[FRR 10.3 の該当処理は exit(-1) を呼びます](https://github.com/FRRouting/frr/blob/frr-10.3/zebra/kernel_netlink.c#L937-L943)。以前の Debian 12 の終了時には同じログがなく、原因は未確定です。直結経路の欠落は zebra が終了しない場合にも発生しました。

#### FRR を再起動せずに zebra の受信容量を比較する

上記の `--wait-links` 例で `--zebra-buffer` を表の各値に変更します。`--trace-zebra --resume-delay-ms 0` を維持し、再検証にも同じオプションを指定します。最初の 5 行では障害前に隔離した経路通知ソケットだけを変更します。最終行は `--zebra-startup` を追加し、zebra 起動時に `-s 167772160` を渡します。FRR は複数のソケットにこの値を適用します。再検証では起動引数と VPP 障害前後の両ソケットの実効容量を確認します。リンク通知用は最初の 5 行では 8 MiB、最終行では 320 MiB です。容量は受信上限であり、常駐メモリ量とは異なります。

`74887bd`、50 万経路、CPU 自動配置、VPP 実効 32 MiB で各 OS・各条件 3 回測定しました。数値は Debian 12 / 13 の順です。ピークは 3 回を通した zebra 経路通知キューの観測最大値、復旧は VPP 障害から両系統の学習先が安定して応答するまでの中央値です。

| 要求値 | 実効 MiB | ピーク MiB | 復旧 (秒) |
|---|---:|---:|---:|
| `128m` | 256 | 170.7 / 178.2 | 14.965 / 17.724 |
| `160m` | 320 | 192.2 / 214.0 | 15.384 / 18.535 |
| `192m` | 384 | 171.0 / 179.7 | 15.286 / 19.583 |
| `224m` | 448 | 233.8 / 176.8 | 16.618 / 19.644 |
| `256m` | 512 | 155.4 / 206.4 | 15.755 / 18.604 |
| `160m --zebra-startup` | 320 | 146.2 / 180.8 | 14.920 / 17.074 |

全 36 回で OPEN の再試行なしに両ピアが再接続し、全件照合・全撤回に合格しました。起動時指定での直結先の最大応答間隔の中央値は 5.292 / 1.456 秒でした。`peak_sampled_route_pct` の分母は実効容量です。`max_sample_gap_ms` は最大約 1,117 ms で、観測の間にさらに大きなピークがあった可能性があります。実効 256 MiB は過去に通知欠落があり、安全な最小値とは判断できません。整合性待機は試験限定で、本番既定値は変更しません。

別途、使い捨ての systemd ゲストで `LAB_RECOVERY=1` を指定し、正式版 1.6.3 から 1.7.0~dev（`74887bd`）への更新と切り戻しを確認しました。両 OS で Schema 3 を保持し、更新区間の応答は各 1,500/1,500 件でした。開発版の再インストール後、VPP 障害時には両 OS で routerd も再起動しました。復旧確認は VPP で 4.37 / 5.90 秒、FRR で 2.19 / 2.16 秒、確認付きコミットの自動復元は 61.19 / 60.82 秒でした。ゲスト試験は直結経路のみで、50 万学習経路を保持した systemd 配下の復旧は未検証です。

#### 障害復旧中の監視結果を測る

上記の再接続時間を測る例で、開発版を使って取得・再検証の両方に `--observe-recovery current` を追加します。`bgp_detection.py` を試験スクリプトと同じ場所に置きます。比較対象には zebra 監視追加前のビルドと `--observe-recovery baseline` を使います。いずれも `--route-watch` 対応が必要です。この指定は期待する指標を切り替えます。バイナリは別途用意し、試験ごとに新しいディレクトリを指定してください。

初回の全件照合後に 50 万経路を保持したまま 15 秒以上待ってから障害を発生させます。復旧後の全件照合まで `/metrics` と procfs の routerd CPU・RSS を取得し、次の取得まで 500 ms 待ちます。`detection.jsonl` には失敗した照会も残します。`signals_ms` は障害発生から変化を初めて確認した取得完了時点までの時間で、照会間隔と応答時間を含みます。経路監視は宛先と確認時刻が同じ結果を 1 回と数えます。監視先 2 件は直結ピアです。学習経路の疎通は別途確認します。CPU は 1 コアを 100% とし、平常時と障害直後 20 秒を分けます。RSS は採取したプロセスの最大値です。

不一致の検知試験は別途 current モードに `--test-watch-route` を追加します。初回全件照合後に隔離環境の VPP だけに `10.42.2.99/32` を追加し、`ok → pending → mismatch → ok`、VPP を含む 2 組の不一致、実ピア 2 件の `ok` 維持を検証します。再起動の測定前に試験経路を削除します。`test_route` は追加から各検知までと、削除から復旧確認までのミリ秒です。再起動中に失敗した場合も `sudo python3 scripts/bgp_detection.py "$lab/links"` で診断情報を集計できます。経路復旧と全撤回の判定には全件の再検証が必要です。

**50 万経路の比較結果。** `adeac12` → `5c380b1` のソースビルドを CPU 自動配置で比較しました。各条件の成功 3 回の中央値です。VPP 試験では両方の整合性待機と試験用の実効 512 MiB バッファを使用しました。学習先は最終欠落後の 3 連続応答が遅い系統を集計しました。Debian 12 の監視追加後の FRR 試験では、別の 1 回が全撤回時の VPP ソケット識別に失敗しました。

| Debian | 再起動 | 平常時 CPU % | 復旧時 CPU % | 最大 RSS MiB | 学習先通信再開 (秒) |
|---|---|---:|---:|---:|---:|
| 12 | FRR | 1.27 → 1.09 | 1.28 → 1.13 | 137.91 → 143.83 | 14.520 → 13.809 |
| 12 | VPP | 1.17 → 1.17 | 1.25 → 1.26 | 139.91 → 146.15 | 14.936 → 15.304 |
| 13 | FRR | 1.15 → 1.15 | 1.28 → 1.23 | 136.00 → 142.48 | 12.764 → 12.553 |
| 13 | VPP | 1.06 → 1.35 | 1.26 → 1.36 | 142.28 → 150.47 | 17.084 → 19.510 |

全撤回時の失敗を含む監視追加後の 13 回で、障害前の宛先別確認は 110 件すべて `ok` でした。VPP 終了は 6 回とも 0.390～0.472 秒、zebra の交代は 7 回とも FRR 停止開始から 3.097～6.563 秒で確認しました。プロセスを観測できない期間を捉えたのは 1 回だけです。Debian 13 では VPP 停止が短く、3 回中 2 回は 5 秒周期の監視で両ピアとも異常を観測しませんでした。zebra 欠測中は Linux との一致を前提とする VPP の直結経路補正が働かず、隣接ホスト経路が差として出る場合があります。カウンターと比較状態を併用してください。

別の不一致試験 4 回では 5.021～9.526 秒で VPP だけの不一致を確定し、削除後 5.015～5.018 秒で復旧を確認しました。既定バッファで即時起動した別の 4 回では、候補の通知欠落増分が試験側のソケット実測値（188,137～229,707 件）と一致し、0.895～1.515 秒で観測できました。Debian 12 は 2 回とも IPv4 再接続に失敗し、Debian 13 は 2 回とも通知欠落で不合格です。少数の試験で所有者は確定できません。Debian 13 の IPv4 で Linux 反映から VPP 反映までが延びた原因も未確定で、導入前に再検証が必要です。

#### メトリクス取得負荷と VPP 復旧時間を切り分ける

両方の整合性待機あり、`--zebra-buffer 256m`（試験限定）、再接続待機 0、CPU 自動配置で上記の VPP 試験を繰り返します。取得・再検証で同じモードと `--scrape-ms 500`（既定）または `--scrape-ms 2500` を指定します。`resume.profile` は末尾経路の Linux 確認から VPP 再確認までの時間を含みます。照会自体の時間も含まれます。`detection.resources` は匿名 RSS の初回から最終回までの増減、ファイル由来 RSS の最大値、直近の GC 完了時の生存ヒープを示します。期間中の GC 回数が 0 の場合、生存ヒープは期間開始前の値です。

Debian 13 で 50 万経路を保持し、順序を入れ替えて各条件 4 回測定しました。`baseline` は `adeac12`、`current` は `2dcb3f2` です。`pairs` は `2dcb3f2` の `management_plane.go` から `go monitor.watchZebra(monitorCtx)` だけを除き、経路の組み合わせ別比較を残した試験ビルドです。オプションは期待する指標を検証します。稼働中の監視は停止しません。

| ビルド | 取得後の待機 (ms) | IPv4 Linux → VPP 中央値 (秒) | 学習先通信再開中央値 (秒) | 最大 RSS 中央値 (MiB) |
|---|---:|---:|---:|---:|
| baseline | 500 | 4.043 | 17.488 | 141.42 |
| pairs | 500 | 3.139 | 17.146 | 146.28 |
| current | 500 | 3.983 | 17.514 | 146.89 |
| current | 2500 | 5.594 | 17.678 | 130.43 |

前回の 2.43 秒の遅延は一貫して再現せず、IPv4 の Linux 確認から VPP 再確認までの時間は 0.002～7.128 秒とばらつきました。原因は未確定です。取得頻度を下げると RSS は低下しました。Debian 13 の観測期間中は GC 完了がなく、生存ヒープの増加は判定できません。

別の比較では、メトリクス応答用に 24 KiB を事前確保し文字列を直接出力すると、1 回あたりの割り当てが 144,953 バイトから 31,545 バイトに減りました（Debian 13、応答記録先を再利用した `go test -run '^$' -bench BenchmarkRouteWatchScrape -benchmem ./cmd/arca-routerd` 3 回の中央値）。取得後の待機を 500 ms に保ち、各 OS で変更前後を各 4 回、順序を入れ替えて比較しました。

| Debian | 最大 RSS 中央値、変更前 → 後 (MiB) | 学習先通信再開中央値、変更前 → 後 (秒) |
|---|---:|---:|
| 12 | 147.05 → 131.72 | 14.896 → 14.703 |
| 13 | 144.07 → 130.39 | 16.582 → 15.690 |

全 32 回で全件照合・全撤回に合格し、メトリクス取得 4,010 件はすべて成功しました。VPP 終了カウンターは毎回増加しましたが、4 回では監視宛先の `unavailable` を観測しませんでした。警告ルール例 `ArcaRouterVPPProcessExit` と `ArcaRouterZebraProcessChange` は計画再起動を含む 5 分間のカウンター増加を通知します。事象の前後にサンプルが必要で、現在の転送可否は別途確認してください。

#### 同じ routerd で VPP 障害を繰り返す

再起動試験と同じ試験専用ゲストと展開済みバイナリを使います。`bgp-soak-lab.py` は routerd と SQLite DB を維持します。全件照合後に各系統 25 万経路を保持し、5 秒ごとに routerd と BGP を観測します。各回で隔離 VPP を強制終了し、隔離 FRR の各プロセスに続けて停止を通知します。全プロセスの停止を待ち、VPP を起動して設定復元を確認してから FRR を起動します。試験ピアを再接続して経路を再広告し、最後の保持後に全撤回します。試験内の全 BGP セッションを切断するため、本番の再起動ポリシーには使わないでください。

```bash
args=("$lab/dev" --evidence-dir "$lab/soak" --rounds 5 --hold-seconds 300
      --vpp-buffer default)
sudo systemd-run --scope -p MemoryMax=3400M timeout 5000 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-soak-lab.py "${args[@]}" >"$lab/soak.log" 2>&1
sudo python3 scripts/bgp-soak-lab.py "${args[@]}" --replay
```

毎回新しいディレクトリを指定します。`default` は両ソケットの設定を変更しません。両試験機では `net.core.rmem_max=212992` のため直接起動した VPP の実効容量は 425,984 バイトでした。DEB の起動前処理は通常この上限を 8 MiB 以上に引き上げます。比較用の `--vpp-buffer 8m` は隔離 VPP の起動ごとに実効 16 MiB を要求します。起動前処理は実行せず、ホストの sysctl も変更しません。VPP がソケットを開き直すと設定が失われることがあります。zebra の受信容量は変更しません。

再検証では PID の交代、設定復元、両系統の経路表、セッションカウンター、通信、Schema 3 の履歴、全撤回を確認します。保持区間別に RSS と goroutine 数の中央値、FD 数の範囲、その区間で GC 回数が進んだサンプルだけの生存ヒープ中央値を出力します。該当サンプルがなければ `null` です。再起動と照合中は ping、保持中は BGP メトリクスで確認します。全件照合が完了しても `issues` があれば非ゼロで終了します。zebra が先に 255 で終了した場合も、再起動で全経路が戻っても不合格です。高頻度の VPP 観測では inode 別の最大ドロップ数から初期値を引いて合算し、欠落数の下限とします。1 秒周期の監視では短時間で交換されたソケットの欠落をすべて見逃す場合があります。`arca_router_vpp_netlink_replacements_total` も併せて確認してください。

**v1.7.0 復旧判定基準案。** 両 Debian のパッケージ適用条件で全件復旧と全撤回を反復できること、予期しないプロセス終了・通知欠落・原因不明のソケット交換がないこと、稼働設定と履歴が変わらないこと、複数の GC 区間でリソースが安定することを確認します。インストール済みの試験専用ゲストで systemd の監督下でも検証が必要です。通常広告の 8 秒目標は障害復旧とは別です。短時間の試験だけで緩やかなリークは除外できません。

`ec0ddaa` のバイナリ、CPU 自動配置、zebra 実効 8 MiB での結果です。各行は独立した試験です。通信再開は VPP 障害から、再広告後かつ最後の欠落後に両系統で 3 連続応答するまでの時間の中央値です。VPP の欠落・交換は初回投入と全撤回を含む経路更新中の観測値です。

| Debian | VPP 実効容量 | 障害回数 × 保持秒数（別途初回保持） | 通信再開 (秒) | VPP 欠落下限 / 交換回数 | zebra 終了 255 |
|---|---:|---:|---:|---:|---:|
| 12 | 416 KiB | 3 × 60 | 25.392 | 15,829 / 22 | 0 |
| 13 | 416 KiB | 3 × 60 | 22.357 | 6,938 / 15 | 0 |
| 12 | 416 KiB | 5 × 300 | 25.097 | 64,055 / 33 | 2 |
| 13 | 416 KiB | 5 × 300 | 21.333 | 24,531 / 22 | 1 |
| 12 | 16 MiB | 3 × 60 | 9.775 | 0 / 0 | 1 |
| 13 | 16 MiB | 3 × 60 | 12.130 | 0 / 0 | 0 |

FRR 再起動後に全 22 回で復旧し、全 6 試験で全撤回を確認しました。全試験で zebra 候補のドロップを観測し、厳格な判定はすべて不合格です。早期終了 4 回すべてで `recvmsg overrun: No buffer space available` を記録しました。VPP 実効 16 MiB でも zebra の終了は防げませんでした。各 OS で 5 分間の保持を 6 回行った試験（照合込み約 37 分）では、生存ヒープ中央値は 2.57～2.65 MiB、goroutine 中央値は 49、FD は 22～24 でした。RSS 中央値は Debian 12 で 40.3 → 61.9 MiB、13 で 41.7 → 65.2 MiB と増え、最後の 3 区間はほぼ横ばいでした。設定復元は最終的に成功しましたが、その過程でそれぞれ延べ 13 回、11 回の失敗を記録しました。

**2 時間の追加試験（`74887bd`）。** `--rounds 3 --hold-seconds 1800 --vpp-buffer 8m` とし、外側のタイムアウトを 8,500 秒に延ばします。各 OS で 4 区間、合計 2 時間保持します。隔離 FRR を毎回再起動し、zebra は既定の実効 8 MiB、VPP は実効 16 MiB としました。前述の zebra 起動時の容量増加はこの試験には適用していません。

| Debian | 保持区間別 RSS 中央値 (MiB)、時系列順 | GC 後の生存ヒープ中央値 (MiB) | 学習先復旧中央値 (秒) | zebra 候補のドロップ数 |
|---|---|---|---:|---:|
| 12 | 37.67 → 62.85 → 63.17 → 63.55 | 2.596～2.617 | 10.192 | 417,378 |
| 13 | 40.06 → 59.72 → 59.90 → 60.27 | 2.588～2.609 | 13.277 | 632,467 |

各 OS の全 1,444 サンプルで両系統各 25 万経路を確認しました。全区間で goroutine 中央値は 48、FD は 19～24 でした。初回復旧後から最終区間までの RSS 中央値の増加は両 OS とも 1 MiB 未満でしたが、緩やかな増加は除外できません。復旧 6 回と全撤回 2 回で全件照合に合格し、厳格な復旧判定は両 OS とも不合格でした。zebra 候補カウンターは保持区間の間だけ増加しました。Debian 12 の初回障害ではカウンター増加を観測できず、ログで zebra の受信あふれと終了 255 を確認しました。両 OS とも経路更新中の高頻度観測で VPP の通知欠落・ソケット交換はありませんでした。

#### 停止中の旧 zebra ソケットを観測する

30 分 × 4 区間の試験で、取得・再検証の両方に `--zebra-buffer 160m` を指定します。`bgp-soak-lab.py` では隔離した zebra の起動ごとに `-s 167772160` を渡し、再検証で全段階の起動引数と経路通知用の実効上限 320 MiB を確認します。省略時はデーモンの既定値を使います。ホストの FRR 設定は変更しません。

新しい証跡では障害直前から旧ソケットが消えるか再起動が完了するまで、`/proc/net/netlink` で元の inode を追跡します。読み取りの間に 5 ms 待ち、複製した FD は保持しません。`events[].retiring_zebra` は標本数、最大観測間隔、受信メモリの観測最大値、ドロップ増加数です。欠落は厳格な判定で不合格です。読み取りの間にソケットが消える場合もあるため、終了コードと受信あふれのログも確認します。旧証跡にはこの観測はありません。

#### インストール済みサービスで 50 万学習経路を検証する

オフラインの使い捨て更新ゲストで依存パッケージに `ethtool` を含め、ホストで `LAB_RECOVERY=1` と `LAB_BGP_RECOVERY_DIR`（新規の出力先）を指定します。`LAB_SCALE_DIR` は指定しません。ゲストメモリは 3,584 MiB、制限時間は 30 分です。直結経路の復旧試験後に試験用 eBGP ピアを 2 個設定し、各系統 25 万経路を照合します。systemd 経由で VPP のメインプロセスを強制終了し、サービスの復旧を待ちます。ゲストが模擬 PCI リンクと試験用の隣接情報を再作成し、ピアの再接続、再照合、全撤回を実施します。FRR の再起動は強制しません。両系統の ping 確認までの時間は準備と逐次照会を含むため、同じゲスト試験内で比較してください。

ゲストは出力先に `recovery.tar` を転送し、失敗時も `capture.log` と `units.log` を保存します。非特権ユーザーで新しいディレクトリに展開し、`python3 scripts/package-bgp-recovery.py --replay DIRECTORY` で再検証します。更新時のコンソールは別途確認します。再検証では zebra・Linux・VPP の全経路、BGP 指標、セッション遷移、学習先通信、全撤回を確認します。照合前後のソケット検査では一時的な欠落を見逃す場合があるため、復旧してもサービスログを確認してください。

**実測結果（`318a2b2`、VPP 26.10）。** 隔離試験の `--rounds 3 --hold-seconds 1800 --vpp-buffer 8m --zebra-buffer 160m` は両 OS で厳格な再検証に合格しました。2 時間保持の全 2,888 サンプルで各系統 25 万経路を確認しました。計 6 回の障害で旧ソケットの最大受信量は Debian 12 / 13 の順に 277.2 / 206.7 MiB、最大観測間隔は 24.0 / 12.2 ms で、通知欠落は観測されませんでした。学習先復旧中央値は 11.904 / 13.915 秒です。RSS 中央値は初回障害の前後で 42.75 / 42.28 MiB から 70.30 / 65.67 MiB に増え、最終区間は 70.45 / 66.13 MiB でした。GC 後の生存ヒープ中央値は 2.60～2.62 MiB、goroutine 中央値は 48、FD は 19～24 です。設定復元が最終的に成功するまで延べ 8 / 6 回の失敗を記録しました。この試験では隔離 FRR を意図的に再起動します。

インストール済みゲストは Debian の `zebra_options`（`-s 90000000`、実効 180,000,000 バイト）を使用します。`LAB_BGP_ZEBRA_BUFFER=160m` はゲスト内だけで zebra の要求値を変更します。`LAB_BGP_WAIT_LINKS=1` は一時的な VPP の `ExecStartPre` で旧番号の消失を確認し、両系統が 2 回連続で整合してから再接続します。`LAB_BGP_CPUS=4` は CPU 固定を行わずゲストを 2 から 4 vCPU に変更します。`LAB_BGP_RMEM_MAX=16777216` は VPP 実効 32 MiB の比較用にゲスト内の上限を引き上げます。いずれも試験限定です。

最終比較は各条件 1 回で、数値は両系統の学習先 ping 確認までの秒数です。**V** は初回投入中の VPP ポーリングエラーとソケット交換、**Z** は zebra の通知欠落です。どちらも全件復旧しても厳格な判定では不合格です。照合が完了した 9 回は全撤回も確認しました。

| vCPU | zebra | 整合性待機 | VPP MiB | Debian 12 | Debian 13 |
|---:|---|---|---:|---|---|
| 2 | パッケージ既定 | なし | 16 | OPEN 失敗、V + Z | 27.128 Z |
| 2 | 320 MiB | なし | 16 | 30.325 V | 26.705 合格 |
| 2 | 320 MiB | あり | 16 | 33.627 V | 28.932 合格 |
| 4 | 320 MiB | あり | 16 | 19.511 V | 20.695 V |
| 4 | 320 MiB | あり | 32 | 19.391 V | 20.674 合格 |

パッケージ既定では 88,544 / 49,482 件の通知が欠落し、Debian 12 は `Waiting for NHT` を記録しました。別の Debian 12 の予備試験では 320 MiB、待機なしで zebra の通知欠落を観測しなくても直結経路が消え、OPEN に失敗しました。照合完了の 9 回では VPP と routerd が交代し、zebra と bgpd の PID は維持されました。厳格な判定の合格は最終比較の 10 回中 3 回で、復旧判定基準には未達です。

#### 経路変更中の VPP キューと転送を追跡する

`LAB_BGP_RECOVERY_DIR` と併せて `LAB_BGP_PACE_MS=0` を指定すると一括投入、`500` / `1000` では各系統 1 万経路ずつ 25 段階で投入します。両送信側が各段階を完了してから指定ミリ秒待機し、撤回は目標件数を逆順に減らします。未指定時は追跡しません。`sender_ms` は送信側の完了、`received_ms` は bgpd で両系統の件数を確認するまでの時間です。VPP の持続処理能力は別途測定が必要です。

再検証では各段階の `queue.json.gz` と時刻付き `*.trace` を読みます。観測間隔の指定は 1 ms ですが、空白期間は `max_sample_gap_ms` で確認します。`minimum_drops` は inode ごとの増加量を合計した下限です。初回の欠落・交換検出時刻は送信開始基準です。各照合中は全件取得も含め、両系統の直結先と、広告時は各系統の先頭・末尾の学習先を 100 ms 間隔で測ります。照合と照合の間は測りません。`third_ms` は最初の 3 連続応答の 3 回目です。最終応答までの連番欠落（学習先は初回応答以降）は厳格判定で不合格です。終了時に応答待ちの 1 件は許容します。`max_gap_ms` はスケジューリング遅延も含むため `max_rtt_ms` と比較します。障害発生からの別計測には従来どおり逐次 ping 確認を含みます。

投入間隔を比較した 10 回（4 vCPU、VPP 16 MiB、zebra 320 MiB、両整合性待機あり）では直結先は IPv4、学習先は両系統を測定しました。時間は秒で、復旧のみ VPP 障害発生が起点です。

| 待機 | 初回交換 / 試験数 | 両系統の BGP 件数確認 | 両末尾宛先の 3 連続応答 | 復旧 |
|---|---:|---:|---:|---:|
| 一括 | 4/4 | 2.848～4.220 | 10.193～40.432 | 20.409～22.435 |
| 500 ms | 2/2 | 16.691～22.184 | 31.040～42.492 | Debian 12 はピア切断待ちタイムアウト、13 は 26.216 |
| 1000 ms | 1/4 | 25.568～34.427 | 26.198～46.094 | 35.910～41.195 |

交換 7 件すべてで直前のキューは 16,776,960 バイト、各試験の通知欠落下限は 2,509～20,263 件でした。同じ VPP PID で旧ソケット最終観測から 2.001～2.291 秒後に新ソケットを確認し、[Linux-CP のエラー処理と既定の 2 秒待機](https://github.com/FDio/vpp/blob/69027bb09/src/plugins/linux-cp/lcp_nl.c#L577-L620) と整合します。9 回は復旧・全撤回まで追加交換を観測せず、厳格判定は 3 回合格しました。直結先の最長応答間隔 6.577 秒（最大 RTT 6.072 秒）は交換のない試験で発生し、別の試験では全件取得中にも遅延しました。応答途中の連番欠落は観測しませんでした。キュー観測自体に最長 8.980 秒の空白があります。投入間隔だけでは復旧を保証できません。

さらに IPv6 直結先を加えて一括投入を 8 回測定しました。各欄は復旧秒数と VPP ソケット交換回数（初回 / 再広告 / 全撤回）です。

| vCPU | VPP MiB | Debian 12 | Debian 13 |
|---:|---:|---|---|
| 2 | 16 | 29.473 (3/2/0) | 27.508 (0/0/0) |
| 2 | 32 | 29.641 (1/2/0) | 27.518 (0/0/0) |
| 4 | 16 | 21.256 (0/0/0) | 20.815 (1/0/0) |
| 4 | 32 | 24.575 (0/0/0) | 21.196 (0/0/0) |

8 回すべて全件復旧・全撤回を確認し、厳格判定は 5 回合格しました。Debian 12 の 2 vCPU では 32 MiB でもキューが 33,553,920 バイトに達し、初回 / 再広告で最低 16,095 / 21,302 件の通知が欠落しました。Debian 13 の 4 vCPU・32 MiB では交換がなくても全件取得前に IPv6 直結先の応答間隔が 7.728 秒（最大 RTT 7.630 秒）に達しました。応答途中の連番欠落は観測せず、初回投入中のキュー観測には最長 9.323 秒の空白がありました。両比較の合計は 18 回中 17 回完了、厳格判定 8 回合格で、復旧判定は保留します。

#### 転送遅延と全件照合の影響を切り分ける

`LAB_BGP_PACE_MS=0` と併せて `LAB_BGP_DUMP_DELAY=0` または `15`（秒）を指定します。両条件とも CE1 のループバック ping と、別プロセスによる VPP メインスレッドの `/proc/PID/task/PID/{schedstat,stat}` 観測（20 ms 間隔指定、`sched.json.gz`）を追加します。学習先の逐次応答確認後（撤回時は bgpd 件数確認後）に指定時間待ち、全件照合を実施します。再検証では投入中 `load`、待機中 `hold`、照合中 `audit` ごとに直結先の最長応答間隔を抽出し、境界をまたぐものは `boundary` に分けます。同じ時間帯に重なる対照応答の最長間隔と、対象区間を挟む最寄りのスケジューラ観測点の差分を併記します。集計区間 `span_ms` と観測間隔の最大値 `sample_gap_ms` を `gap_ms` と比較してください。前後の観測が揃わない場合は `null` です。`wait_accounted=false` では CPU 待ちの差分が 0 でも判断できません。

50 万経路、4 vCPU 自動配置、VPP 32 MiB、zebra 320 MiB、両整合性待機ありで各条件 3 回測定しました。表は**初回広告時**の各区間で直結先の応答間隔が最も長かった値（秒）です。

| Debian | 待機秒 | 投入中 | 待機中 | 照合中 |
|---|---:|---:|---:|---:|
| 12 | 0 | 1.642 | — | 0.858 |
| 12 | 15 | 0.423 | 2.253 | 1.084 |
| 13 | 0 | 5.267 | — | 2.340 |
| 13 | 15 | 7.418 | 0.218 | 0.559 |

Debian 13 の 6 回すべてでソケット交換を観測せず、照合前に 2.923～7.418 秒の応答間隔がありました。最長間隔を含む 7.431 秒間で VPP は 7.352 秒実行、CPU 待ち 0.080 秒、対照応答間隔は 0.285 秒でした。各条件の 3 回目はユーザー / カーネル時間も測定し、Debian 13 の投入中はそれぞれ 2.350 / 2.910 秒と 1.180 / 1.740 秒で、メジャーページフォルトはありませんでした。CPU 待ちや照合負荷だけでは説明できません。実行時間にはビジーポーリングも含まれ、関数単位の原因は未確定です。照合中には 2.340 秒の間隔に対照側の 2.271 秒の間隔が重なる例もあり、ゲストの実行遅延も考慮が必要です。応答途中の連番欠落は観測しませんでした。再検証では連番が単調増加していれば同一マイクロ秒の応答を許容します。

12 回すべてで復旧（21.082～23.643 秒）・全撤回を確認しました。厳格判定は 11 回合格で、Debian 12 の初回投入 1 回で最低 4,881 件の通知欠落後にソケット交換がありました。復旧判定は保留します。

#### 初回広告時のページフォルトを調べる

同じオフラインゲストで `LAB_BGP_PACE_MS=0 LAB_BGP_DUMP_DELAY=15` を指定し、対照側にも Debian の `linux-perf` と依存パッケージを含めます。`LAB_BGP_PROFILE=1` では初回照合時のみ VPP メインスレッドの CPU クロック（ソフトウェアイベント、99 Hz）、フレームポインタによる呼び出し履歴、ゲストの `/proc/vmstat` を記録します。対照側では未指定とします。`LAB_KERNEL`、`LAB_INITRD` と併せて `LAB_BGP_THP=never` を指定すると、使い捨てゲストの透過的巨大ページ（THP）を無効にします。再検証では実際の設定を表示し、`before/cpu.json.gz` と `before/sched.json.gz` を読みます。再検証側に perf は不要です。

`top` は実行地点、`inclusive` は各フレームをサンプルごとに 1 回集計します。`clear_during_realloc` はページのゼロ埋め、フォルト処理、VPP ヒープ再割り当てが同じスタックに出現した件数です。フレーム欠落やゲストの実行遅延があるため `perf.log` と `max_gap_ms` も確認します。サンプルの割合から実時間は算出できません。VM カウンターは他のプロセスも含むゲスト全体の値です。

最終比較 24 回は前節と同じ 4 vCPU・ソケット設定で実施しました。表は各試験の初回照合前（投入中・待機中）の直結先最長応答間隔について、各条件 3 回の中央値（秒）を示します。

| Debian | ゲスト THP | プロファイルあり | なし |
|---|---|---:|---:|
| 12 | always | 0.380 | 0.365 |
| 12 | never | 0.368 | 0.363 |
| 13 | always | 2.856 | 2.428 |
| 13 | never | 1.508 | 3.506 |

Debian 13 の各投入中の最長応答間隔で `clear_page_rep` を含むサンプルは THP 有効時 603/687 件、無効時 365/419 件でした。このうち 374 件 / 240 件は `handle_mm_fault` と `clib_mem_heap_realloc_aligned` も含みました。有効時は巨大ページ、無効時は通常の匿名ページのフォルト経路を確認しました。プロファイルした 12 回の照合前区間で直接回収・kswapd のページ走査やコンパクション待ちは観測されず、ヒープ拡張に伴う初回アクセス時のゼロ埋めが遅延の有力な要因です。対照試験では THP 無効化の効果を確認できず、OS 間で試験ホストも異なります。

24 回すべてで復旧（19.904～23.356 秒）・全撤回を確認し、厳格判定は 23 回合格しました。Debian 12 の THP 無効時に初回投入 1 回で最低 2,061 件の通知欠落とソケット交換がありました。別の予備試験でも交換が発生し、Debian 12 で IPv6 重複応答を伴うタイムアウトと perf 出力変換失敗が各 1 回ありました。これらは最終比較とは別に失敗として記録します。本番設定は維持し、復旧判定は保留します。

#### 既定ヒープと 1 GiB 事前確保を比較する

同じオフラインゲストで `LAB_KERNEL`、`LAB_INITRD`、`LAB_BGP_PACE_MS=0`、`LAB_BGP_DUMP_DELAY=15` を指定します。対照は `LAB_BGP_HEAP=default`、事前確保は `hugetlb` です。後者ではゲスト起動時に 2 MiB × 512 ページを予約し、ゲストの VPP に `memory { main-heap-size 1G main-heap-page-size 2M }` を設定します。THP とは独立です。再検証時には再起動後も含め、各段階の前後で VPP に 1,048,576 KiB 全量が割り当てられたことを確認します。FRR や検証処理の空きメモリが減るため、本番には適用しません。

Debian 12 の予備試験で CE2 の IPv6 応答送信 1,802 件に対し、CE1 は 3,604 件受信し、Linux 転送が 1,802 件増えました。Linux 側でも戻りの応答が転送された可能性が高いため、パッケージ試験では LCP 番号に依存せず対象アドレスの**往復両方向**で Linux 転送を除外しました。ヒープ比較では対照 ping を CE1 の外に移し、両 CE のカウンター、カーネル転送数、経路ポリシーを `heap-{start,end}.json` に保存します。応答超過や Linux 転送は厳格判定で不合格です。下記 32 MiB の完了 23 回ではいずれも観測しませんでした。

50 万経路、4 vCPU 自動配置、VPP 32 MiB、zebra 320 MiB、両整合性待機あり、ゲスト THP `always`、**プロファイルなし**で各条件 3 回の中央値です。応答間隔は初回投入・待機中の直結先最長値、キューは初回照合中の観測ピーク、末尾は送信開始から両学習先末尾の 3 連続応答まで、復旧は障害発生から逐次 ping 確認までです。

| Debian | ヒープ | 応答間隔 秒 | キュー MiB | 末尾 秒 | 復旧 秒 | 初回照合後の利用可能メモリ MiB |
|---|---|---:|---:|---:|---:|---:|
| 12 | default | 0.347 | 15.82 | 10.423 | 23.611 | 945 |
| 12 | hugetlb | 0.288 | 6.35 | 14.418 | 22.717 | 435 |
| 13 | default | 3.094 | 28.80 | 19.068 | 23.237 | 898 |
| 13 | hugetlb | 0.836 | 2.97 | 24.549 | 22.562 | 444 |

12 回すべて厳格判定に合格しました。同条件のプロファイルあり 12 回では 11 回合格し、Debian 12 の 1 回は障害注入前に perf 出力変換で失敗しました。空のスタックを同一スレッド・全時刻一致の再出力から実行地点だけ補う処理を追加し、別枠の 2 回は合格しましたが、補完処理の実行は単体試験のみです。Debian 13 では照合前に `clear_page_rep` を含むサンプル数の中央値が 321 件から 53 件に減りました。キューと応答間隔は改善しましたが、初回末尾応答は遅くなり、空きメモリも減少しました。予備試験では Debian 12 のメモリ不足で検証プロセスが 2 回終了しました。証跡をコマンドごと、Linux 経路を 1 件ずつ読み込むように変更し、同一証跡のローカル再検証 1 回でピーク RSS は 1,337,180,160 → 1,032,781,824 バイトでした。旧 JSON も再検証できます。

VPP 16 MiB の追加比較（プロファイルなし）は 12 回中 10 回全件復旧・全撤回、厳格判定は 6 回合格でした。既定ヒープは Debian 13 の初回 3 回、Debian 12 の再広告 1 回でソケット交換がありました。HugeTLB では Debian 13 の初回疎通失敗と Debian 12 の IPv6 送信側終了待ちタイムアウトが各 1 回あり、原因は未確定です。両比較の合計は 36 回中 33 回完了、厳格判定 29 回合格で、リリース判定は保留します。

#### ゲストのリンク異常と BGP 切断遅延を切り分ける

前節の Debian 13 初回疎通失敗では、CE1 が学習したゲートウェイ MAC は `02:fe:d1:35:48:70` でしたが、BGP 試験が `02:fe:00:00:01:01` を静的に設定していました。62 ログ中唯一の不一致で、直結先にも届かなかったことを説明できます。今回の Debian 12 予備試験でも BGP 開始前にリンクの MAC 検査が 1 回失敗しました。復旧試験では veth 作成時に両端の MAC を指定し、初回広告・再広告前にホスト側、CE、VPP、両系統のゲートウェイの実値を照合します。以前の MAC 変更の原因は未確定です。

前節の 16 MiB 条件で `LAB_BGP_HEAP=hugetlb`、`LAB_BGP_LIVENESS=observe` または `keepalive` を指定します。どちらも各広告前に IPv4・IPv6 直結先の 3 連続応答を確認し、確認ごとに約 0.42 秒を要します。後者だけ試験用送信側の TCP keepalive を有効化します（アイドル 10 秒、間隔 3 秒、4 回）。`*-mac.json`、`{initial,replacement}/preflight.json`、`disconnect.jsonl` を再検証します。設定復元後から両送信側の終了まで、元のポート番号に対応する TCP 両端、FRR、Linux 近隣表を順に観測します。

50 万経路で各 OS・各条件 3 回、全件復旧・全撤回は 12/12、厳格判定は 11/12 でした。Debian 12 の keepalive あり 1 回で再広告中に VPP ソケットが交換され、少なくとも 967 件の通知が欠落しました。12 回中 8 回は IPv6 で FRR が Established を抜けた後も CE が `ESTAB`、ルーターが `FIN-WAIT-1` の組み合わせを観測し、最初と最後の観測時刻の差は最長 1.636 秒でした。全 24 セッションが EOF で終了しました。障害から IPv6 の EOF までの中央値（observe → keepalive）は Debian 12 が 8.276 → 7.999 秒、Debian 13 が 4.414 → 4.446 秒です。前回の 60 秒タイムアウトは再現せず、原因は未確定です。TCP 設定と本番既定値は変更しません。

#### ゲストの MAC 修正後に VPP 受信容量を比較する

前節のゲストで `LAB_BGP_HEAP=default`、`LAB_BGP_LIVENESS=observe`、`LAB_BGP_CPUS=4`、`LAB_BGP_ZEBRA_BUFFER=160m`、`LAB_BGP_WAIT_LINKS=1`、`LAB_BGP_PACE_MS=0`、`LAB_BGP_DUMP_DELAY=15` を指定します。`LAB_BGP_RMEM_MAX` は実効 16 MiB なら未指定、32 MiB なら `16777216` です。ゲスト全体の上限が変わるため、各段階の前後でソケットの実効容量を照合します。50 万経路、CPU 自動配置、perf なしで各 OS・各容量 5 回、OS 間と反復ごとに試験順を反転しました。

20 回すべてで全件復旧・全撤回を確認しました。以下は秒単位の中央値です。初回末尾は送信開始から、右 3 列は VPP 障害から再広告開始、両末尾の安定応答、別途実行する逐次 ping 確認完了までです。安定応答は、各系統の学習先末尾で最後のシーケンス欠落後に 3 連続応答した時刻のうち、遅い方を使います。

| Debian | VPP MiB | 厳格合格 | 初回末尾 | 再広告開始 | 安定応答 | 逐次確認 |
|---|---:|---:|---:|---:|---:|---:|
| 12 | 16 | 5/5 | 8.963 | 11.159 | 20.463 | 21.878 |
| 12 | 32 | 5/5 | 9.191 | 11.062 | 20.301 | 21.603 |
| 13 | 16 | 1/5 | 23.805 | 8.714 | 19.587 | 20.520 |
| 13 | 32 | 5/5 | 13.609 | 8.538 | 20.161 | 21.117 |

ソケット交換 4 回はすべて Debian 13 の初回広告中で、毎回 16,777,216 バイト中 16,776,960 バイトに達し、合計で少なくとも 39,238 件の通知が欠落しました。旧ソケットの最終観測と新ソケットの初回観測の間隔は 2.001～2.006 秒です。再検証の `original_peak_pct` は開始時の inode だけを集計し、観測できなければ `null` とします。32 MiB では最大 30.581 MiB まで使用し、通知欠落・交換は観測しませんでした。観測間隔は最長 2.947 秒のため、ピークは下限値です。初回末尾の 8 秒目標を満たした試験はありません。Debian 13 の初回広告には効果がありましたが、障害復旧の短縮は一貫せず、増量は試験限定とします。

### SQLite の容量と再読み込み時間を測る

`TMPDIR` のあるファイルシステムに数 GiB の空きがある検証機を使います。試験は一時 DB に数 GiB を書き込み、条件ごとに削除します。稼働中のルーターには接続しません。環境変数を指定しない通常の CI は 4 KiB の設定を 3 回だけコミットします。

```bash
ARCA_SQLITE_BASELINE=1 go test -count=1 -v -timeout=15m \
  -run '^TestSQLiteStorageBaseline$' ./internal/store/sqlite
```

2026-12-20 JST に Debian 12.15・13.8 の VM（各 4 vCPU、8 GiB）で同一の Linux amd64 テストバイナリを実行しました。Go 1.26.12、SQLite 3.50.4、スキーマ 2、WAL を使用し、`73c2520` の Datastore とパーサーは v1.5.2 と同一です。書き込みは 1 系統で直列に行い、静的 `/32` 経路を固定してコミットごとにホスト名を変えました。全世代で `running_config` と `commit_history` の両方に同じ設定全文が保存されていることを確認しました。

| OS | 設定サイズ × 回数 | 閉じた DB（MiB） | WAL 最大観測値（MiB） | Commit p50 / p95 / p99（ms） | ロック＋候補保存＋確定 p99（ms） | 切り戻し（ms） |
|---|---|---:|---:|---:|---:|---:|
| 12 | 100 KiB × 1,000 | 197.27 | 4.24 | 1.896 / 6.851 / 8.362 | 12.270 | 2.931 |
| 13 | 100 KiB × 1,000 | 197.27 | 4.24 | 2.161 / 6.675 / 8.571 | 12.742 | 2.618 |
| 12 | 1 MiB × 1,000 | 2004.54 | 5.39 | 20.780 / 47.671 / 85.899 | 171.481 | 14.683 |
| 13 | 1 MiB × 1,000 | 2004.55 | 5.40 | 21.443 / 48.666 / 88.178 | 179.100 | 27.794 |
| 12 | 10 MiB × 100 | 2012.52 | 20.25 | 130.346 / 217.321 / 282.424 | 556.368 | 116.106 |
| 13 | 10 MiB × 100 | 2012.52 | 20.25 | 140.862 / 209.143 / 277.442 | 453.606 | 123.142 |

表は両 VM で並行実行した計測版の各 1 回の値です。パーセンタイルは各回の昇順データから順位を切り上げて求めます。先行試験の 100 KiB の Commit p99 は Debian 12 / 13 で 38.787 / 38.159 ms でした。性能の合否判定には同じストレージ条件での反復が必要です。`Commit` 単体にはロック取得と候補保存を含みません。WAL はコミット直後のファイル長、DB は切り戻し前に接続を閉じた時点の値です。再オープン後に ID・全文・ホスト名・経路数・バージョンを検査し、1 世代前に切り戻して再度開きました。バージョンは 1,000 → 1,001、100 → 101 と進みました。

v1.5.2 は履歴件数からバージョンを復元していました。`5246729` 以降はスキーマ 2 のまま、現在の `running_config.id` と設定本文を同時に取得します。両 VM の一時 DB で第 3 世代だけを残しても、再オープン時のバージョンは 3 を維持し、次のコミットで 4、切り戻しで 5 に進みました。履歴削除は試験で模擬したもので、デーモンは引き続き全世代を保持します。

| 静的経路数 | 再オープン＋一時状態整理＋最新設定取得（ms）12 / 13 | うち設定解析（ms）12 / 13 | 直後の GetRunning 再読（ms）12 / 13 |
|---:|---:|---:|---:|
| 1,561 | 10.822 / 10.684 | 5.082 / 5.772 | 0.168 / 0.117 |
| 15,789 | 359.550 / 346.601 | 326.406 / 314.463 | 0.590 / 0.924 |
| 156,429 | 111814.741 / 111876.793 | 111716.170 / 111789.195 | 8.032 / 6.163 |

v1.5.2 のパーサーは静的経路を 1 件追加するたび、既存の経路を走査してプレフィックスの重複を検査していました。`131e0d8` で、解析中だけプレフィックスの文字列をハッシュマップに保持する方式に変更しました。経路数に比例する一時メモリーを使い、入力順と重複時のエラーは維持します。

スキーマ 2 のまま両 VM で同一条件を再測定しました。各欄は Debian 12 / 13 の順で、単位は ms、各 OS で 1 回の実測です。

| 静的経路数 | 再オープン＋一時状態整理＋最新設定取得 | うち設定解析 | 切り戻し後の再オープン＋設定取得 |
|---:|---:|---:|---:|
| 1,561 | 7.443 / 8.389 | 2.510 / 3.375 | 7.110 / 7.081 |
| 15,789 | 106.890 / 99.076 | 27.518 / 30.553 | 68.540 / 62.055 |
| 156,429 | 371.883 / 371.403 | 299.640 / 297.782 | 384.678 / 365.630 |

156,429 経路の再読み込み時間は両 VM で従来の約 301 分の 1 になりました。全 6 条件で切り戻し前後の検査に合格しました。VPP・FRR への適用、デーモン起動、異常終了からの復旧は計測対象外です。パーサー単体の測定には `go test -run '^$' -bench '^BenchmarkParseStaticRoutes$' -benchmem ./pkg/config` を使います。

#### 検証用 SQLite スキーマ 3 とスキーマ 2 を比較する

`577c195` 時点でスキーマ 3 を選べるのはテストだけです。デーモンは引き続きスキーマ 2 を作成し、スキーマ 3 の読み込みを拒否します。この試験では既存 DB の移行も履歴削除も行いません。`TMPDIR` に数 GiB の空きがある検証機で実行します。

```bash
ARCA_SQLITE_BASELINE=1 go test -count=3 -v -timeout=15m \
  -run '^TestSQLiteV3StorageComparison$' ./pkg/datastore
```

前述の Debian VM で、各回スキーマ 2、3 の順に新規 DB を作成し、1 MiB の異なる設定を 1,000 回ずつ直列で保存しました。接続を閉じて DB 本体のサイズを測り、再オープン後の最新設定全文とバージョンを検査しました。スキーマ 3 は設定本文を `commit_history` に一元化し、順序とバージョンに `seq` を使います。稼働設定は 1 行の参照で管理し、現在の世代と `pending_confirmation` の両 ID を外部キーで保護します。全 1,000 世代を保持したまま、両 OS でファイルサイズの中央値が **49.9% 減少**しました。

| Debian | スキーマ | 閉じた DB の中央値（MiB） | 各回の Commit p99（ms） | p99 の中央値（ms） |
|---|---:|---:|---|---:|
| 12.15 | 2 | 2004.54 | 54.974 / 52.918 / 65.720 | 54.974 |
| 12.15 | 3 | 1004.27 | 54.618 / 79.566 / 65.007 | 65.007 |
| 13.8 | 2 | 2004.54 | 67.636 / 56.247 / 82.796 | 67.636 |
| 13.8 | 3 | 1004.27 | 49.646 / 59.202 / 75.609 | 59.202 |

両方の書き込み接続で `cache_size=-64000` を使用しました。スキーマ 3 は最大 4 接続とし、一時領域と mmap はドライバーの既定値です。`Commit()` の時間にロック取得、候補保存、実機適用は含みません。3 回の p99 の中央値は Debian 12 で 18.3% 増加、Debian 13 で 12.5% 減少しました。Debian 12 は GC 無効時の暫定目標（＋5% 以内）に未達です。改善後の結果は後述の保守処理併用試験を参照してください。

<a id="sqlite-startup"></a>
#### v1.6.0 で SQLite を初めて起動する

1. インストール前に `arca check upgrade` を実行し、確認待ちを解消します。検証済みの SQLite バックアップとマニフェストをデータディレクトリの外に保存してください。設定ファイルの書き出しだけでは履歴と監査記録を復元できません。
2. daemon とバックアップタイマーを含む全 SQLite クライアントを停止し、DB と WAL を一緒に保管します。空き容量はスキーマ 2 で元 DB の 3 倍、スキーマ 1 で 4 倍以上を目安に、WAL の分も確保します。サービスアカウントが DB を所有し、親ディレクトリに書き込めることを確認します。
3. **既定の保持数は現在を含む 100 世代です。** 全履歴を残すには初回起動前に `--datastore-max-configurations=0` を指定します。systemd の場合はオーバーライドで `ExecStart=` を一度空にしてから、元の起動コマンド全体にこの引数を追加して再指定し、`systemctl daemon-reload` を実行します。
4. daemon を起動します。新規ファイルはスキーマ 3 で作成し、既存のスキーマ 1・2 はプロセスロック下で再構築します。`journalctl -u arca-routerd` でバックアップ先を、`arca show system database` でスキーマ 3、現行バージョン、実効保持数、ワーカーを確認します。初期復旧・設定適用後に GC が始まり、上限を超えた履歴が削除されます。
5. 再構築失敗時はパッケージのサービスが終了コード 78 で停止します。全ファイルを保全し、ログの `installed` とバックアップ先を確認して原因を解消後、手動で起動します。旧版に戻す場合は全クライアントを停止し、障害時のファイル一式を退避してから検証済みの移行前バックアップを空のパスに復元します。所有者を戻し、モードを `0600` にして旧版を起動します。バックアップ後の変更は含まれません。

#### オフラインでのスキーマ 3 移行を試験する

以下の試験は新規の一時ファイルを使います。

```bash
go test -count=1 -run '^TestRebuild' ./pkg/datastore
ARCA_SQLITE_BASELINE=1 go test -count=1 -v -run '^TestRebuildStorage$' ./pkg/datastore
```

移行には DB 所有者の権限と、バックアップツールを含む全 SQLite クライアントの停止が必要です。接続を閉じてからファイルを置換するまでの間、プロセスロックは規約に従うプロセスにだけ有効です。WAL を反映し、組み込みのスキーマ 1・2 の定義と履歴の整合性を検査してから、元 DB と同じ親ディレクトリの `.arca-rebuild-*/backup.db` に全履歴を `0600` で保存します。スキーマ 1 のロック形式は作業用コピーで変換します。試行ごとに専用ディレクトリを作り、全ファイルを機密情報として扱います。中断時は元 DB、付随ファイル、バックアップを保全してください。`backup.partial`、`upgrade.db`、`new.db` は復元に使えません。

全世代の旧 `running_config.id` を `seq` に引き継ぎ、監査記録と確認待ちの期限・両 ID を維持します。通常の編集セッションとロックは失効します。検証後の新 DB を rename で元 DB と置き換え、ディレクトリを同期して再オープンします。置換後のエラーではスキーマ 3 が導入済みの場合があるため、復旧前に切り替え状態を確認してください。旧スキーマへの自動切り戻しはありません。

1 MiB × 100 世代のスキーマ 2 からの移行は Debian 12.15 で 1.30 秒、13.8 で 1.40 秒でした（各 1 回）。全世代の ID・本文が一致しました。両 OS でバックアップは 201.43 MiB、新 DB は 100.39 MiB、合計 301.83 MiB でした（一時ファイルを除く）。空き容量の事前検査では元 DB の 3 倍、スキーマ 1 では 4 倍を目安にします。実際の最大使用量は変動します。両 VM でプロセス強制終了と未反映 WAL の試験に合格しました。隔離した 8 MiB の tmpfs をバックアップ後に満杯にした試験では SQLite が書き込みを拒否し、元 DB とバックアップを読み出せました。空き容量を戻した後の再試行にも成功しました。物理的な電源断は未検証です。

#### SQLite の稼働状態を確認する

`arca show system database`（設定モードでは `run show system database`）を実行します。`get` 権限で `StateService.GetDatabaseStatus` を呼び出し、永続化したバージョン、履歴数、実効上限、確認待ちの有無、ファイル長、再利用可能な容量とワーカーの状態を表示します。スキーマ 2 は保持数無制限、ワーカー停止と表示します。対応するデーモンと SQLite バックエンドが必要です。

Prometheus を有効にすると `/metrics` に以下の SQLite 専用系列が追加されます。接頭辞は `arca_router_sqlite_` です。

| 接尾辞 | 意味 |
|---|---|
| `status_available` | 取得失敗時は 0。他の SQLite 系列は出力しません |
| `schema_version`、`history_revisions`、`max_configurations`、`confirmation_pending` | スキーマ、保持世代数、実効上限（0 は無制限）、確認待ちレコードの有無 |
| `database_bytes`、`wal_bytes`、`freelist_bytes` | 本体と WAL のファイル長、SQLite 内の空き容量 |
| `worker_running`、`gc_deleted_total`、`vacuum_reclaimed_bytes_total` | ワーカー稼働、削除世代数、空きページの回収バイト数 |
| `maintenance_busy_retries_total`、`maintenance_failures_total` | ロック競合による再試行回数、その他の失敗回数 |
| `checkpoint_busy`、`checkpoint_frames`、`checkpoint_copied` | ワーカーの直近のチェックポイント結果。初回取得前は省略 |

`_total` は再起動でリセットされるカウンター、他はゲージです。状態取得時にチェックポイントや削除処理を起動しません。ファイル長とワーカーのカウンターは取得中に変わる場合があります。WAL が大きくても再利用できるため、反映済みと全体のフレーム数を比較し、未反映が続く場合は長時間の読み取りを調べてください。これらの系列には設定本文、ファイルパス、コミット ID を含めません。

#### SQLite の履歴保持数（スキーマ 3）

以下の設定で保持数を指定できます。旧バイナリはこの構文を読み込めないため、旧版に戻す場合は移行前のバックアップを使用してください。

```text
set system configuration-database max-configurations 100
```

スキーマ 3 の優先順位は `--datastore-max-configurations`、稼働設定、既定値 100 の順です。1～10,000 は現在の世代を含み、0 は無制限です。100 なら過去 99 世代まで、1 なら削除後の手動切り戻しはできません。CLI の警告は設定値を比較するため、起動オプションで実効値が変わる場合があります。切り戻し先の保持設定も復元されます。保持数を増やしても削除済みの履歴は戻らないため、削減前にバックアップを取得してください。監査記録は削除対象外です。

起動時の復旧と初期適用が済んでからワーカーを開始し、コミット・切り戻し・確認完了の通知時と 5 分ごとに検査します。確認待ち・確認情報の不整合・切り戻し準備中は削除を停止します。書き込みトランザクションごとに現在の世代と確認状態を再検査します。1 バッチは古い順に最大 10 件、設定本文 16 MiB が目安です。単独で超過する世代は 1 件だけ処理します。バッチ間隔は 100 ms 以上です。書き込み競合時には回収を延期し、回収に失敗しても確定済みコミットは維持します。履歴数は一時的に上限を超えます。解放したページは再利用できますが、DB ファイルが縮小するとは限りません。

```bash
ARCA_SQLITE_GC_SCALE=1 go test -count=1 -v -timeout=15m \
  -run '^TestHistoryWorkerScale$' ./pkg/datastore
```

新規スキーマ 3 DB に 4 KiB の設定を 10,000 回直列にコミットし、両 VM で全件成功しました。9,901～10,000 世代が残り、再オープン後のバージョンも 10,000 でした。保守用接続のロック待ちは 75 ms、競合時の再試行間隔の上限は 1 秒です。各 OS で 1 回測定しました。

| Debian | ロック＋候補保存＋確定 p99 | 競合による再試行 | 最終コミットから 100 世代になるまで |
|---|---:|---:|---:|
| 12.15 | 67.42 ms | 433 | 105.84 秒 |
| 13.8 | 68.56 ms | 438 | 105.45 秒 |

候補保存を含む時間です。`Commit()` 単体の p99 への影響を評価するには、同一条件で GC 無効時との比較が必要です。

#### Incremental Vacuum と WAL チェックポイント（スキーマ 3）

スキーマ 3 の履歴管理ワーカーは履歴削除後と 5 分ごとの定期処理で空きページを調べます。空きが 16 MiB 以上かつ DB の 20% 以上、または空きが 256 MiB 以上で回収を開始し、再利用用に 8 MiB を残します。1 回の回収は空きページ換算で最大 4 MiB、間隔は 100 ms 以上です。合計 64 MiB の回収枠は 5 分ごとに更新し、コミット通知ではリセットしません。これらはストレージへの書き込み量の上限ではありません。通常運用中に完全な `VACUUM` は実行しません。

`wal_checkpoint(PASSIVE)` は一部だけ反映して終了する場合があります。古いスナップショットの読み取りを継続した試験では、両 VM で `busy=0` でも WAL の 48 フレーム中 29 フレームしか反映されませんでした。回収を延期した状態で新規コミットに成功し、読み取り終了後の再検査で回収を再開しました。保守処理の書き込みに失敗した場合も稼働設定を維持しました。WAL・SHM ファイルを手動で削除しないでください。

```bash
ARCA_SQLITE_BASELINE=1 go test -count=3 -v -timeout=10m \
  -run '^TestVacuum' ./pkg/datastore
```

容量試験では 1 MiB の設定を 100 世代保存し、保持数 1 の小さな設定を追加しました。5 分の待機を省略して 2 サイクルを明示的に実行しました。Debian 12.15・13.8 の計 6 回で DB 本体と空きページの容量は同じでした。表は接続を開いた状態で測ったファイル長と DB 内部の空き容量です。単位は MiB です。

| 測定時点 | DB 本体 | DB 内の空き | WAL（中央値） |
|---|---:|---:|---:|
| 履歴削除前 | 101.39 | 1.00 | 4.43 |
| 履歴削除後 | 101.39 | 101.15 | 4.43 |
| 1 サイクル後 | 37.32 | 37.15 | 4.43 |
| 2 サイクル後 | 8.13 | 8.00 | 4.43 |

DB 本体は 92.0% 縮小し、WAL は再利用のため残りました。再オープン後に DB の整合性、現在のコミット ID とバージョン 101 を確認しました。これは残す設定が非常に小さい場合の結果です。

遅延試験では、不要なデータ 80 MiB を削除した状態から、4 KiB の設定を 100 回コミットしました。各コミット後に 15 ms 待ち、`Commit()` 単体の時間を計測しました。両条件とも履歴削除は無効です。ワーカー稼働時は各回で 64 MiB を回収し、全コミットが成功しました。

| Debian | ワーカー停止時の各回 p99（ms） | 回収中の各回 p99（ms） |
|---|---|---|
| 12.15 | 2.916 / 2.343 / 2.057 | 2.228 / 2.193 / 37.083 |
| 13.8 | 2.593 / 2.342 / 2.149 | 1.981 / 3.160 / 61.616 |

両 VM の 3 回目に p99 が増大しました。この測定だけでは原因を特定できず、本番での遅延上限も保証できません。履歴削除と回収を併用した場合の結果は次節に記載します。

#### SQLite の保守処理併用試験と障害復旧（改善前）

Debian 12.15・13.8 amd64 で Datastore を測定しました。実機への設定適用は含みません。試験専用の領域で実行してください。

```bash
ARCA_SQLITE_COMPARISON=1 go test -v -count=1 -timeout=45m \
  -run '^TestMaintenanceComparison$' ./pkg/datastore
ARCA_SQLITE_RUNNING_POLICY=1 go test -v -count=3 -timeout=15m \
  -run '^TestMaintenance(RunningPolicy|Crash)$' ./pkg/datastore
ARCA_SQLITE_LARGE=1 ARCA_SQLITE_LARGE_OVERRIDE=1 ARCA_SQLITE_SWEEP=1 \
  go test -v -count=1 -timeout=15m -run '^TestMaintenance(Large.*|Sweep)$' ./pkg/datastore
ARCA_SQLITE_TRACE=1 go test -tags sqlite_trace -v -count=5 \
  -run '^TestMaintenanceTrace$' ./pkg/datastore
```

1 MiB の設定を各回 1,000 世代保存しました。最初の 200 世代を投入後、ワーカー稼働時は 100 世代まで削減してから計測を開始しました。残り 800 回の `Commit()` 単体を測り、各確定後に 15 ms 待機しました。表の最初の 3 条件は実行順を変えて 3 周し、既定値は別に測定しました。全件成功し、再オープン後に整合性、最新本文、ID、バージョン 1,000、保守稼働時は最新 100 世代の連番とサイズを確認しました。

| 条件 | Debian 12 の各回 p99（ms） | Debian 13 の各回 p99（ms） |
|---|---|---|
| スキーマ 2 | 54.04 / 62.21 / 58.84 | 56.34 / 57.91 / 57.80 |
| スキーマ 3、ワーカー停止 | 52.89 / 57.60 / 52.58 | 46.91 / 51.60 / 58.02 |
| スキーマ 3、起動時に 100 指定 | 57.32 / 54.56 / 50.99 | 47.13 / 54.40 / 58.01 |
| スキーマ 3、既定値 100 | 53.42 / 52.04 / 68.81 | 52.23 / 51.65 / 71.74 |

スキーマ 2 比の p99 中央値は Debian 12 / 13 の順に、停止時 −10.1% / −10.7%、起動時指定 −7.3% / −5.9%、既定値 −9.2% / −9.6% でした。中央値は暫定目標（停止時 +5%、稼働時 +10% 以内）を満たしました。既定値の 3 回目は両 OS で稼働時の目標を超えています。待機を挟まない以前の比較試験とは条件が異なります。

100 世代到達時点で DB 本体のファイル長の中央値は、起動時指定で 137.62 / 157.00 MiB、既定値で 713.51 / 773.66 MiB でした。その後の追加回収は含みません。別の 10 MiB 試験（200 回中後半 100 回を計測、各条件 1 回）では、既定値で書き込み中に削除できたのは 2 / 1 世代で、終了後さらに 11.31 / 11.37 秒かかりました。起動時指定では 99 / 97 世代を削除し、残りは 0.04 / 0.34 秒でした。起動時指定がない場合は稼働設定を解析し、その間に現在世代が変わると削除を延期します。滞留分の容量を確保してください。起動時指定は以降の設定変更にも優先します。

10 MiB の設定を 2 秒間隔で保存し、保持数を 5 とした試験では、両 OS で実際の 5 分周期の前後に各 64 MiB を回収しました。再オープン時のバージョンは 173 でした。確認した回収枠の更新は 1 回です。

4 KiB の Vacuum 試験を追跡すると、`BEGIN IMMEDIATE` に約 18 ms かかった例がありました。一方、回収中の 5 回目の p99 は 91.00 / 86.78 ms で、このうち SQL の `COMMIT` が 90.57 / 86.22 ms、書き込みロック取得は 0.02 ms 未満でした。I/O 遅延の根本原因は未特定です。追跡時の値は診断用です。

期限切れの確認待ち、履歴削除後、Vacuum 後の各状態で未確定の現在世代参照の削除を残して子プロセスを異常終了させました。各 OS で 3 回とも確定済み状態が残り、期限切れ時には直前の本文が第 4 世代として復元されました。`TestMaintenanceFullFilesystem` と `TestRebuildFullFilesystem` は `ARCA_SQLITE_FULL_TEST=1` と隔離した 8 MiB の tmpfs を `TMPDIR` に指定して実行します。確定、履歴削除、期限切れ時の切り戻し、移行のすべてで `SQLITE_FULL` を再現し、容量解放後の復旧を各 OS で 3 回確認しました。物理的な電源断は未検証です。

#### 保持数の取得と書き込み中の Vacuum

設定ストアと NETCONF は候補設定に対応する保持数を引き渡します。SQLite は保存した候補本文とバイト単位で一致した場合に限り、コミット成功後に保持数を登録します。削除直前に稼働世代の UUID を再確認します。バッチ間でワーカーが設定本文を保持することはありません。直接渡された 64 KiB 以上の `set` 形式の設定では、先頭の引用符を含まないホスト名・保持数の行を再解析し、残りの本文は SHA256 が一致した場合に解析済みの結果を再利用します。本文が変わった場合、境界が曖昧な場合、本文中に別の保持設定がある場合は通常のパーサーを使用します。JSON は従来のデコーダーで処理します。

Vacuum はページ検査前と PASSIVE チェックポイント後に通常の書き込み状況を確認します。書き込み終了通知を SQLite トランザクションの外で各回最大 75 ms 待ちます。直近 100 ms 以内に書き込みがあれば回収を 1 回 512 KiB までに抑え、アイドル時は 4 MiB に戻します。5 分ごとの回収枠と `synchronous=FULL` は維持しています。

Debian 12.15 / 13.8 の順に示します。前節と同じ静的経路でホスト名を変え、既定値 100 で再測定しました。100 世代への収束時間は最後の 15 ms の待機後から、ファイル長は収束時点で測定しました。

| 項目 | 改善前 | 改善後 |
|---|---|---|
| 10 MiB × 200 回、書き込み中の削除世代数 | 2 / 1 | 96 / 98 |
| 10 MiB、100 世代への収束時間 | 11.31 / 11.37 秒 | 0.43 / 0.24 秒 |
| 10 MiB、DB 本体（MiB） | 1994.95 / 2004.98 | 1052.70 / 1052.66 |
| 1 MiB × 1,000 回、収束時間の中央値 | 6.70 / 7.25 秒 | 0.032 / 0.166 秒 |
| 1 MiB、DB 本体の中央値（MiB） | 713.51 / 773.66 | 137.62 / 143.97 |
| 1 MiB、`Commit()` p99 の中央値 | 53.42 / 52.23 ms | 59.31 / 62.73 ms |

10 MiB は各 OS 1 回、1 MiB は各 3 回測定しました。この比較では履歴削除が早く進んだ一方、p99 の中央値は上がりました。別途、同じ VM でスキーマ 2 と改善後のスキーマ 3 を交互に 3 回ずつ測定した p99 は以下のとおりです（ms）。

| Debian | スキーマ 2 | 改善後のスキーマ 3、既定値 100 | 中央値の変化 |
|---|---|---|---:|
| 12.15 | 69.54 / 80.58 / 89.87 | 67.91 / 53.66 / 66.89 | −17.0% |
| 13.8 | 70.78 / 88.79 / 62.17 | 65.47 / 54.98 / 62.04 | −12.3% |

保守稼働時の全 6 回で書き込み中に 64 MiB を回収しました。別の 4 KiB 追跡試験（各 OS 5 回）では 100 コミットの間に毎回 13.5～14.5 MiB を回収しました。さらにシステムコールを追跡すると、**ワーカー停止中**でも SQL `COMMIT` の 86.17 / 122.98 ms の間に 84.61 / 121.42 ms の `fsync` を観測しました。追跡自体の負荷もあります。ストレージ側の根本原因と本番での遅延上限は未確定です。

```bash
ARCA_SQLITE_VALIDATED=1 ARCA_SQLITE_REPEATED_SWEEPS=1 \
  go test -count=1 -v -timeout=16m \
  -run '^TestMaintenance(Validated|RepeatedSweeps)$' ./pkg/datastore
```

検証済み候補の試験では、1 MiB の設定を毎回経路を変えて 300 回コミットし、保持数に対応する UUID と再オープン後のバージョン 300 を確認しました。最終コミットから 154 / 52 ms で 100 世代に収まりました。回収枠を 2 回更新する試験では、30 世代の投入後、保持数 5 で 10 MiB の設定を 2 秒間隔で保存しました。累計回収量は 64、128、192 MiB と推移し、約 604 秒後の再オープン時のバージョンは両 VM で 332 でした。

#### オフライン移行と daemon 復旧の統合試験

使い捨ての Debian amd64 VM に readiness 試験の依存パッケージ（VPP、FRR、OpenSSH など）を用意します。信頼できる v1.5.2 タグを含む作業ツリーを使用し、ビルド先は `/tmp` と `/run` の外に置いてください。名前空間内で実行時ディレクトリやルーティングサービスのディレクトリに一時ファイルシステムをマウントし、候補版の通常起動で `/run/lab/router.db` を自動移行します。

```bash
set -e
work=$(mktemp -d "$HOME/arca-sqlite.XXXXXXXX")
mkdir "$work/source"
git archive v1.5.2 | tar -xf - -C "$work/source"
go -C "$work/source" build -o "$work/old/usr/sbin/arca-routerd" ./cmd/arca-routerd
go -C "$work/source" build -o "$work/old/usr/bin/arca" ./cmd/arca
go build -o "$work/v3/usr/sbin/arca-routerd" ./cmd/arca-routerd
go build -o "$work/v3/usr/bin/arca" ./cmd/arca
sudo unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  python3 -u scripts/sqlite-upgrade-lab.py "$work/old" "$work/v3"
```

確認待ちの状態で移行し、全履歴の世代番号・UUID・設定本文を照合します。CLI／gRPC と NETCONF からのコミット、保持数、切り戻し、FRR・Linux 経路表・VPP IPv4 FIB を確認します。スキーマ 3 は稼働中にバックアップを作成し、daemon 停止後に空のパスへ復元します。旧版に戻す際は **移行前のスキーマ 2 のバックアップ** を使用します。確認期限も元の時刻に戻り、バックアップ以降の変更は含まれません。パッケージの導入は別途試験します。

Debian 12.15 / 13.8（amd64、VPP 26.10、FRR は順に 8.4.4 / 10.3）で合格しました。両 OS で v1.5.2 はスキーマ 3 の直接起動を拒否しました。NETCONF 単独のコミットで保持数を 3 から 2 に削減できました。経路を削除し保持数を 1 に下げた確認待ちの状態で、再起動後も全 4 世代が残りました。1 分の確認期限による切り戻しを CLI 起動から 60.69 / 60.77 秒後に観測し、経路の復旧と元の保持数 3 での GC 再開を確認しました。

#### Debian パッケージの更新と復旧

v1.5.2 タグ（`bb595f5`）と `1.6.0~dev`（`0f6f197`）を amd64 向けにビルドし、`scripts/package-upgrade-guest.sh` で VPP 26.10 を使用する隔離 KVM ゲストを各 OS 1 台ずつ起動しました。`scripts/package-upgrade-report.py` に `--require-online --require-netlink --require-diagnostics` を指定し、両 OS で合格しました。

| ゲスト | 更新・復元中の応答数 | 最大応答間隔 | 開発パッケージ SHA256 |
|---|---:|---:|---|
| Debian 12 | 1,500/1,500 | 52.00 ms | `2b0d0a3761336562d8610d7305b4ea9b2d8b9173375c0ede236eddd0a7809fa4` |
| Debian 13 | 1,500/1,500 | 33.07 ms | `fa5cc56ac139357d96630d4a94ae13b924a0d70d76f9fc1f6509e378b9c8fb2e` |

通信測定中は VPP の systemd 起動 ID が変わらず、自動バックアップのスキーマと現行コミット ID は移行前と一致しました。更新後はスキーマ 3、バージョン 2、ワーカー稼働を確認しました。旧版への復元では、稼働中に取得したスキーマ 2 のスナップショットを戻し、SHA256 を照合してから起動しました。通信試験後、使い捨てのコピーに未知のテーブルを追加すると終了コード 78 で停止し、再起動は 0 回、元ファイルの SHA256 は不変でした。小規模 DB での測定のため、大容量履歴の移行中に管理機能が停止する時間の上限は未確認です。

<a id="test-static-route-scale"></a>

### 静的経路数を増やして測る

大量更新時は HTTP クライアントと中継プロキシの待ち時間を 90 秒より長く設定してください。`POST /api/config/commit` は認可済みの設定を適用する直前に応答の書き込み期限を 90 秒に設定します。期限を過ぎても自動的にはロールバックされません。応答がないまま切断された場合は、再送前に `/api/config/history` と `/api/config` を確認してください。`expected_base_version` を指定すると、古い設定版を基にした更新を拒否できます。

`arca show lcp` と Prometheus の `arca_router_vpp_netlink_*` は、デーモンが毎秒取得する共通の観測値です。最初に `available` と `last_sample_timestamp_seconds` を確認します。`socket_drops` は現在のソケットの累積値、`observed_drops_total` は初回観測後に検出した増加数、`replacements_total` はソケット交換の観測数です。交換前の欠損は観測できない場合があります。交換は VPP 再起動時にも発生するため、VPP ログと `arca show forwarding-path` を併せて確認してください。

`--sample-netlink` と `--check-route-monitor` を併用すると、経路試験の前後に CLI と Prometheus の値を照合し、実際のソケット交換の有無と最終欠損カウンターを確認します。

`--throughput --restarts` を `--routes 1000` に置き換えると、同じネクストホップを使う IPv4 ホスト経路を一括追加・撤回します。zebra、Linux、VPP の全対象プレフィックスを照合し、先頭・中間・末尾の宛先について撤回前後の疎通を確認します。`converged_ms` にはコミットとテーブル読み出しの時間を含みます。

再検証時に `--require-kernel-routes` を指定すると、隔離名前空間での `ip -j -4 route show table main` の記録を追加・撤回の両方で必須とします。Linux には直結 2 経路と、撤回前だけ `ge0-0-1` の `10.42.2.2` を経由する指定の静的経路が過不足なく存在することを要求します。旧記録では `verified_kernel_routes: false` と表示し、測定時間には Linux 経路表の読み出しを含みません。3 表は順次取得するため、同一時点の記録ではありません。

FRR の静的経路（`RTPROT_ZSTATIC`、196）は Debian 12 で `static`、AlmaLinux 10.3 で `196` と表示され、どちらも検査対象です。Debian 12 の 1 万経路試験は全 4 回で追加・撤回後に 3 表が一致しました。標準バッファでは動的 ARP の追加時と固定隣接の撤回時に polling エラーとソケット交換が発生し、実効 8 MiB では両試験とも `--require-clean-netlink` に合格しました。最終的な経路表の一致だけでは Netlink の再同期を否定できません。

段階的な変更と比較するには `--routes 10000 --route-steps 2` で実行し、`--expect-route-steps 2` で再検証します。追加・撤回をそれぞれ 1（既定）、2、5、10 回の独立したコミットに分けます。各回の変更数が 3 経路以上で均等に分割できることが条件です。2 分割なら目標経路数は 5,000 → 10,000 → 5,000 → 0 です。各段階で 3 表を照合し、同じ 3 宛先の疎通がその時点の経路の有無と一致することを確認します。`--require-clean-netlink` ではコミット間を含め全段階で同じソケットを要求します。段階試験を一括変更と取り違えないよう、再検証の既定も 1 回です。`converged_ms` は各段階の値で、段階間の疎通確認は含みません。途中の設定が有効になり、複数コミットを一括でロールバックすることはできません。

Debian 12 で隣接を固定し、標準の受信バッファ（425,984 バイト）で 1 万経路を変更しました。下表の 3 条件を順番を変えて 3 巡し、途中と最終の全 48 段階で経路表と疎通の照合に合格しました。時間は試験ごとに追加・撤回別に `converged_ms` を合計した値の中央値です。

| 片方向のコミット数 | 厳格判定の合格数 | ソケット再作成数 | 観測した欠損数（下限） | 追加 / 撤回（ms） |
|---:|---:|---:|---:|---:|
| 1 | 1/3 | 2 | 196 | 9,438 / 3,747 |
| 2 | 2/3 | 2 | 616 | 11,149 / 5,458 |
| 5 | 3/3 | 0 | 0 | 16,979 / 10,412 |

5 分割では受信割当量の観測最大値が 128,000 バイトに下がりましたが、追加・撤回とも時間が延びました。コミット間に検証のための待ち時間がある条件での結果です。3 回の合格だけでは本番で安全な分割数は決められません。

同じ標準バッファで動的 ARP に切り替え、実行順を交互に入れ替えた 6 組では、全 72 段階で経路表と収束後の疎通が合格しました。Netlink の厳格判定は一括で 1/6 回、5 分割で 5/6 回合格しました。一括の不合格 5 回では Netlink の欠損が計 542 件以上、準備中の ICMP 欠損が計 10 件でした。5 分割でも最後の追加（8,000 → 10,000 経路）でソケットが交換され、Netlink の欠損 56 件と準備中の ICMP 欠損 2 件を観測しました。追加 / 撤回の合計時間の中央値は一括で 9,926 / 3,609 ms、5 分割で 16,650 / 10,608 ms でした。分割だけでは障害を解消できませんでした。

変更中も既存経路を監視するには `--evidence-dir` とともに `--route-traffic` を指定します。段階間も含め、CE1 からルーター直結の CE2（`10.42.2.2`）へ 20 ms 間隔で ICMP を送ります。追加・撤回対象の `/32` とは別の宛先です。連続送信が ARP 学習を促す場合があるため、同じ条件で比較してください。

再検証では `route-traffic.ping` と `route-traffic.timing.json` をコンソール出力と照合し、全経路変更が測定時間内に収まることを確認します。最後の記録の `traffic_in_run` は試験全体の最大応答間隔と応答間の連番欠損数を示します。送信数 `transmitted` には停止時の応答待ち `unanswered_tail` を含みます。`--require-lossless-traffic` は測定記録がない場合、応答間に連番欠損がある場合、または停止時の応答待ちが 2 件以上の場合に不合格とします。`--require-clean-netlink` や各段階の対象経路の疎通判定とは独立した検査です。

`route_marks` は追加・撤回ごとに、開始時（`start`）、コミット応答時（`committed`）、収束確認時（`converged`）に ping ログで確認できた累計応答数を記録します。再検証の `traffic_in_run.gap_recoveries` には、連番欠損ごとに欠損数 `missing`、次に届いた応答の連番 `resumed_seq`、その応答を含む最初の確認点 `next_mark`（最後の確認点より後なら `null`）を表示します。これで分かるのは応答再開を確認した段階で、欠損の正確な発生時刻や原因は特定できません。確認点のない旧記録では `gap_recoveries` を省略します。

Debian 12 の標準バッファで 1 万経路を一括変更し、固定隣接と動的 ARP の順番を入れ替えて 6 組を測定しました。全 12 回で収束後の照合に合格しましたが、全回で polling エラーが発生し、Netlink の厳格判定は不合格でした。固定隣接ではソケットが計 9 回交換されても直結先への応答の連番が保たれ、動的 ARP では毎回、応答間の連番に欠損がありました。

| 隣接 | ソケット交換数 | Netlink 欠損数（下限） | ICMP 受信 / 送信 | 応答間の欠損数 | 停止時の応答待ち合計 | 最大応答間隔 |
|---|---:|---:|---:|---:|---:|---:|
| 固定 | 9 | 1,045 | 5,759 / 5,764 | 0 | 5 | 63.84 ms |
| 動的 | 11 | 3,296 | 5,821 / 5,847 | 22 | 4 | 92.55 ms |

確認点を記録した動的 ARP の追加 6 回では 5,375 件中 5,353 件が応答し、停止時の応答待ちは計 4 件でした。ソケット交換があった 9 段階では各 1 回、連番が 2 件ずつ欠損しました。追加 6 回ではコミット応答までに、撤回 3 回ではコミット応答後から収束確認までに、欠損後の最初の応答を確認しました。残りの撤回 3 回は交換も連番欠損もありませんでした。全 6 回で polling エラーが発生し、3 表の照合には合格しました。Netlink 欠損は計 1,389 件以上を観測しましたが、交換があった 9 段階のうち 3 段階では観測値がゼロでした。この対応関係だけでは因果関係を断定できません。

同じ 6 組を `--netlink-buffer 4m`（使い捨て VPP のソケットで実効 8 MiB）で再試験し、全 12 回で `--require-clean-netlink` と `--require-lossless-traffic` の両方に合格しました。ソケット交換も Netlink 欠損も観測されませんでした。未応答の計 10 件はすべて停止時の応答待ちで、各試験で最大 1 件でした。

| 隣接 | ICMP 受信 / 送信 | 応答間の欠損数 | 停止時の応答待ち合計 | 最大応答間隔 | 受信割当量の観測最大値（バイト） |
|---|---:|---:|---:|---:|---:|
| 固定 | 5,418 / 5,422 | 0 | 4 | 88.03 ms | 2,954,240 |
| 動的 | 5,398 / 5,404 | 0 | 6 | 90.10 ms | 2,583,040 |

今回は VPP の起動設定ではなく、個別のソケットに受信バッファを強制設定しました。安全な最小値や再同期後も設定が維持されることを示す結果ではありません。

現在の試験では zebra が全 `/32` を選択・導入し、転送に使う有効なネクストホップが `10.42.2.2` の 1 件であることを確認します。VPP では各経路の負荷分散バケットが 1 個で、同じネクストホップを `host-link2` 経由で解決する必要があります。撤回後は直結経路 `10.42.2.0/24` が残り、試験経路がすべて消えていることを確認します。各宛先への 3 回の ping は追加後に全件応答、撤回後に応答ゼロを求めます。

実行時と保存証跡の再検証時に、各 zebra 経路のプレフィックスと `/32` キーの一致、VRF 0、テーブル 254、Linux の出力先 `ge0-0-1` を確認します。VPP の隣接情報では Ethernet ヘッダーの書き換え先を照合します。宛先は CE2 の `02:00:00:00:00:02`、送信元は link2 の `02:00:00:00:01:02`、EtherType は IPv4 の `0x0800` です。これらは隔離ラボ固有の値です。

再検証するには `--evidence-dir "$lab/scale-01"` を追加し、コンソール出力を `scale.log` に保存します。指定先には 3 表の圧縮記録、単調時計の時刻、6 件の ping ログが残ります。記録の圧縮時間と疎通確認の時間は収束時間に含めません。

既定では両 CE の隣接情報を VPP と Linux の LCP インターフェースに固定します。`routes-{add,withdraw}-neighbors.txt` から両 CE の IP、MAC、ポートと固定フラグを照合します。`--require-pinned-baseline` を付けると `routes-{add,withdraw}-before.txt` でも同じ対応を必須とします。旧形式は変更後の隣接表のみ保存しており、`verified_pinned_baseline: false` と表示します。

Debian 12 で VPP 側だけに固定した試験では Netlink ソケットエラーが発生し、zebra には全件導入されていても VPP の 10,000 経路すべてが ARP 未解決で不合格となりました。Linux 側にも同じ隣接情報を設定した `5bdc578` の試験では追加 9,969 ms、撤回 3,946 ms で収束しました。

再試験では Netlink エラーが再発しましたが、固定した隣接情報で追加 9,964 ms、撤回 4,004 ms と両方の検証に合格しました。

AlmaLinux 10.3（FRR 10.6.1、VPP 26.10、`5bdc578`）でも両側の隣接情報を固定し、10,000 経路の追加は 13,115 ms、撤回は 4,782 ms で収束しました。コミット時間は順に 12,790 ms、4,769 ms でした。保存した両テーブルと 6 件の疎通ログの再検証にも合格しました。

`--routes 10000 --dynamic-arp` ではルーターが両 CE の MAC を動的に学習します。CE 側のゲートウェイ MAC は固定です。各コミット後に `10.42.2.2` の応答と VPP の両隣接の動的学習を確認してから経路表を判定します。この準備時間は `converged_ms` に含みます。再検証ではコミット前・直後・収束後の隣接表を調べ、準備中の送信数 `warmup_sent` と欠損数 `warmup_lost` を経路の疎通試験と分けて表示します。

標準出力と標準エラー出力を一緒に保存します。VPP が `Error polling netlink socket` または `Error reading netlink socket` を記録した場合、再検証に合格しても `netlink_error_in_run: true` と表示します。`netlink_error_types_in_run` には検出した操作（`polling`、`reading`）を重複なく列挙します。同じエラーをコールバックが再度記録することがあるため、追加と撤回を区別せず試験全体での有無を示します。収束時間を評価する際は保存した隣接表と準備中の欠損も確認してください。

Debian 12（`5bdc578`）で 10,000 経路追加中に Netlink エラーが発生し、コミット直後に両隣接が消失しました。準備中の最初の 2 件は欠損し、3 件目で応答と両隣接の復旧を確認しました。追加は 9,655 ms、撤回は 3,456 ms で収束し、追加後は 9 件すべて応答、撤回後は応答ゼロでした。AlmaLinux 10.3 ではコミット直後も両隣接が残りました（追加 14,713 ms、撤回 4,801 ms）。試験開始時の ARP 学習では両 OS とも最初の 3 件中 1 件だけ応答しました。

Debian 13（`5bdc578`）の 10,000 経路試験では、隣接固定時の追加・撤回が 14,228 / 4,666 ms、動的 ARP では 13,479 / 4,604 ms でした。動的学習開始時の応答は 3 件中 1 件でした。各コミット直後も両隣接が残り、準備用の最初の 1 件で応答しました。

```bash
python3 scripts/route-scale-report.py scale.log --evidence-dir "$lab/scale-01" \
  --package-dir "$lab/dev"
```

Python 3.11 以降で `--package-dir` を指定すると、最初の管理操作の記録から経路変更時のビルドを特定します。コンソールの CLI バージョンを照合し、両バイナリの SHA256 を展開済みパッケージと比較します。追加・撤回とも `verified_package_binaries: true` を確認してください。

#### Netlink 受信バッファの比較

隔離ラボで `--routes 10000 --dynamic-arp` を指定し、試験ごとに新しい証跡ディレクトリを使います。まず `--netlink-buffer default` で変更前の設定を測定します。比較用には `default` の代わりに `512k`、`1m`、`2m`、`4m`、`8m` を指定できます。これらは KiB または MiB 単位の要求値です。Linux が返す実効値は管理領域込みで要求値の 2 倍、順に 1、2、4、8、16 MiB です。再検証時は `--expect-netlink-buffer` に同じモードを指定します。

全モードで Linux の `pidfd_getfd`（glibc 2.36 以降）と子プロセスを調べる権限が必要です。上記 5 サイズは `CAP_NET_ADMIN` 権限で `SO_RCVBUFFORCE` を使用し、各コミット前に使い捨て VPP の経路ソケットだけに設定します。ホストの sysctl は変更しません。

受信バッファを変えずに通知の処理件数を比較するには、`--netlink-buffer default --sample-netlink --netlink-batch-size 2048` と `256` の 2 通りで実行します。隣接を固定する場合は `--dynamic-arp` を省略します。隔離 VPP の `linux-nl { nl-batch-size N }` は 1 回に処理する通知件数を制限します。再検証では `--expect-netlink-buffer default --expect-netlink-batch-size N` で記録した引数と `route-startup.conf` を照合し、ソケットの欠損と経路の収束を別々に評価します。

通知処理の待ち時間だけを比較するには、処理件数を 2,048 件に固定し、`--netlink-batch-delay-ms 50` または `--netlink-batch-delay-ms 1` を追加します。VPP は 1 回の処理後に通知が残ると `nl-batch-delay-ms` を次の処理までの待ち時間の上限として使います。読み取りイベントがあれば早く処理を再開します。再同期の待ち時間やコミット間隔とは別の設定です。再検証では `--expect-netlink-batch-delay-ms 50` または `1` を指定し、引数と保存した起動設定の両方で値の一致を要求します。指定を省略した試験は 50 ms を明示した試験として扱いません。

Debian 12 で動的 ARP、CE 間の連続通信、1 万経路、実効 425,984 バイトの受信バッファ、1 回の処理件数 2,048 件に固定し、実行順を入れ替えて 6 組を比較しました。全 12 回で 3 表の照合と収束後の疎通に合格しましたが、`--require-clean-netlink` と `--require-lossless-traffic` は全回で不合格でした。待ち時間を短縮しても欠損は解消しませんでした。

| 待ち時間 | ソケット交換数 | Netlink 欠損数（下限） | ICMP 応答間の連番欠損数 | 最大応答間隔 | 追加 / 撤回の中央値（ms） |
|---:|---:|---:|---:|---:|---:|
| 50 ms | 12 | 1,231 | 26 | 115.37 ms | 9,313 / 5,603.5 |
| 1 ms | 10 | 1,797 | 20 | 135.96 ms | 9,652 / 5,565.5 |

ICMP 欠損数には停止時の応答待ち（50 ms で計 6 件、1 ms で計 3 件）を含めません。全回で polling エラーがあり、50 ms の 1 回では読み取りエラーも記録されました。

Debian 12 で隣接を固定し、1 万経路の追加・撤回を各条件 6 回、先に実行する条件を交互に入れ替えて比較しました。受信バッファの実効値はどちらも 425,984 バイトです。全 12 回で収束後の転送に成功しましたが、処理件数を減らしても Netlink の欠損は解消しませんでした。

| 1 回の処理件数 | 厳格判定の合格数 | ソケット再作成数 | 観測した欠損数（下限） | 追加 / 撤回の中央値（ms） |
|---:|---:|---:|---:|---:|
| 2,048 | 4/6 | 2 | 224 | 9,358.5 / 3,681 |
| 256 | 1/6 | 6 | 2,062 | 9,143 / 3,580.5 |

`--require-clean-netlink` は試験単位で判定します。再作成数は追加・撤回の合計で、1 試験で 2 回数える場合があります。256 件での中央値はわずかに短いものの、ソケットエラーのあった試験も含みます。

VPP の起動設定を調べるには `--netlink-buffer vpp-64k`、`vpp-2m`、`vpp-4m`、`vpp-8m` のいずれかを使います。`linux-nl { nl-rx-buffer-size N }` にバイト数を指定し、起動後のソケット設定は上書きしません。再検証では保存した `route-startup.conf` と指定モードを照合します。`below_requested_size` はコミット前の実効値が `startup_request_bytes` の 2 倍未満だったことを示します。欠損がなくても要求した容量を確保できたとは限りません。

Debian 12（`net.core.rmem_max` は 212,992 バイト）では、起動時に 65,536 バイトを要求すると実効値は 131,072 バイトでした。2 MiB、8 MiB の要求では、どちらも標準と同じ 425,984 バイトでした。以下の実効 4 MiB の比較で使った指定は `vpp-2m` ではなく `2m` です。

回帰検証では再検証コマンドに `--require-clean-netlink` を追加します。バッファの証跡があり、追加・撤回の前後 4 時点でソケットの inode が同一、欠損カウンターがすべてゼロで、ポーリング・読み取りエラーの記録がないことを要求します。各変更の欠損増分がともにゼロでも、変更間のソケット再作成を検出できます。標準出力と標準エラー出力を一緒に保存し、不合格の詳細を調べるときはこの指定を外します。ARP 準備中の欠損や最終測定後の事象はこの判定の対象外です。

`netlink.before_bytes` と `after_bytes` を ARP 準備中の欠損数と照合します。VPP がソケットを開き直すと `socket_replaced` は `true` になります。新しいカウンターでは旧ソケットの欠損を測れないため `drop_delta` は `null` です。一時的なバッファ設定も失われる場合があります。旧記録には `netlink` がないため `--expect-netlink-buffer` を省略します。

コミット中の経路ソケットを調べるには、選択したバッファモードに `--sample-netlink` を追加し、再検証時に `--require-netlink-samples` を指定します。FRR と VPP の経路照合が完了するまで `/proc/net/netlink` で対象 inode の行を読み、次の読み取りまで 1 ms 待ちます。inode が消えた場合、隔離 VPP が所有する通知購読中の経路ソケットが 1 個に特定できた時点で測定を再開します。旧ソケットを保持せず、新しいソケットのバッファも変更しません。測定自体に負荷がかかるため、同じ測定条件で比較してください。

`netlink.trace` は旧記録と比較できるようコミット応答までを集計します。`netlink.through_convergence` は同じ開始時点から経路照合完了までの累計で、コミット中の測定も含むため両方の欠損数を加算しません。こちらの `unsampled_tail_ms` は最終測定から経路照合完了までの時間です。`--require-netlink-followup` では追加・撤回の両方でコミット中と応答後に各 1 件以上の測定を要求します。応答後に初めて観測した交換でも、応答前に始まっていた可能性があります。

`replacement_windows` は測定中に inode の変更を観測するたびに、旧ソケット `old_inode` の最終観測と新ソケット `new_inode` の初回観測を記録します。`last_old_ms` と `first_new_ms` はコミット応答を基準とするミリ秒で、負は応答前、正は応答後です。最初の測定で既に交換されていた場合は `last_old_ms` が `null` になります。終了後の照合だけで判明した交換には観測区間を表示しません。この区間の長さは転送停止時間ではありません。

連続通信 45 回（Debian 12 で 42 回、Debian 13 で 3 回）の再検証で観測した交換 51 件はすべて Debian 12 でした。追加時の 29 件はすべてコミット応答前に新ソケットを確認しました。撤回時の 22 件はすべて旧ソケットの最終観測が応答前、新ソケットの初回観測が応答後で、応答時点で測定を打ち切るとこの 22 件の変化を捉えられません。応答件数の確認点を記録した 6 回のうち、交換があった撤回 3 回では旧ソケットの最終観測が応答の 237〜255 ms 前、新ソケットの初回観測が応答の 1,747〜1,773 ms 後でした（ミリ秒単位に四捨五入）。

`netlink.trace.peak_rmem_bytes` は観測した受信メモリー割当量の最大値です。`sampled_replacements` はコミット中に観測した inode の変更回数で、元のソケットだけを追跡した旧記録では `null` です。`observed_drops` は元のソケットの欠損数の増分と、新しいソケットごとの最終観測値を合計します。`drop_delta` が `null` でも下限値として使えます。観測値がゼロでも測定間の欠損は否定できません。`max_sample_gap_ms` と `unsampled_tail_ms`（最終測定からコミット応答まで）を確認してください。カーネルの欠損数は ARP 再学習中の ICMP 欠損数とは別の指標です。

Debian 12 の固定隣接・1 万経路でさらに 4 組を比較し、全 8 回で収束後の転送に成功しました。厳格判定は標準で 2/4 回、実効 4 MiB で 4/4 回合格しました。標準の追加中に旧ソケットで 49 件の欠損を観測し、2,000.799 ms の観測間隔を挟んで新しい inode で測定を再開した例がありました。別の標準試験では、撤回時の最終測定はコミット応答の 274.335 ms 前でした。観測中の欠損と交換はともにゼロでも、収束後に inode が変わり、ログに polling エラーが残りました。`sampled_replacements` がゼロでも `socket_replaced` とログを確認してください。観測間隔は転送停止時間を示しません。

収束まで測定を延長した Debian 12 の固定隣接試験 6 組では、追加・撤回計 24 回でコミット応答後に計 3,000 件（各 24〜250 件）を測定しました。全 12 試験で収束後の転送に成功し、厳格判定は標準で 2/6 回、実効 4 MiB で 6/6 回合格しました。標準の 4 試験で追加のコミット応答前にソケット交換を観測し、ログに polling エラーが残りました。欠損数がゼロでなかったのは 1 試験のみ（533 件）です。この 6 組では、応答後から収束までに新たな交換や欠損は観測しませんでした。

#### Debian 12 のバッファ比較

Debian 12（`73daaf8`、FRR 8.4.4、VPP 26.10）で標準設定から始め、両モードを交互に計 12 回試験しました。毎回、動的 ARP で 10,000 経路を追加・撤回し、全 12 回で収束後の疎通判定に合格しました。

| 受信バッファ実効値 | Netlink エラー発生試験数 | ソケット再作成数 | 準備中の欠損数 | 追加 / 撤回の中央値 (ms) |
| --- | ---: | ---: | ---: | ---: |
| 425,984 バイト | 2/6 | 2 | 4 | 9,389.5 / 3,559.5 |
| 16 MiB | 0/6 | 0 | 0 | 9,069.5 / 3,651 |

ソケットの再作成は 2 回とも追加中に発生しました。いずれもコミット直後には動的隣接情報が 2 件揃わず、準備用の 3 件目で応答しました。受信バッファ不足が疑われますが、旧ソケットの欠損数は取得できませんでした。バッファ拡張はラボ内の比較用であり、恒久対策ではありません。

AlmaLinux 10.3（`73daaf8`、10,000 経路、動的 ARP）で各モードを 1 回ずつ試験しました。追加・撤回の収束時間は実効値 425,984 バイトで 14,736 / 5,458 ms、16 MiB で 14,502 / 5,297 ms でした。両試験ともソケットの再作成、欠損カウンターの増加、コミット後の準備用パケットの欠損はありませんでした。

#### コミット中の測定

別の試験で `--sample-netlink` を追加し、Debian 12 で両モードを交互に計 12 回測定しました。各回で追加と撤回を行い、全回で収束後の転送と撤回を確認しました。

| 受信バッファ実効値 | エラー発生試験数 | ソケット再作成数 | 観測した最大割当量 (バイト) | Netlink 欠損観測数 | 準備中の ICMP 欠損数 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 425,984 バイト | 3/6 | 4 | 424,960 | ≥243 | 8 |
| 16 MiB | 0/6 | 0 | 2,209,280 | 0 | 0 |

再作成前の 3 ソケットで割当量が 424,960 バイトに達し、順に 2、192、49 件の欠損を観測しました。残る 1 回は欠損を観測できず、最終測定はコミット応答の 187.813 ms 前でした。拡張時は標準容量を超える一時的な受信量を処理できました。受信バッファ不足が再同期の一因と考えられますが、本番で必要な最小容量は未確定です。

#### 6 段階の容量比較

さらに Debian 12 で計 36 回、コミット中の測定を行いました。6 条件を 6 巡し、各条件が各順番に 1 回ずつ来るようにしました。毎回 `73daaf8` で動的 ARP を使い、10,000 経路を追加・撤回しました。全回で収束後の疎通判定に合格しました。エラーは発生した試験の数、再作成と欠損は追加・撤回の合計です。

| 受信バッファ実効値 | エラー発生試験数 | 再作成数 | Netlink 欠損観測数 | 準備中の ICMP 欠損数 | 追加 / 撤回の中央値 (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| 425,984 バイト | 4/6 | 4 | ≥251 | 8 | 9,715 / 3,630 |
| 1 MiB | 2/6 | 2 | ≥156 | 4 | 9,386 / 3,735 |
| 2 MiB | 1/6 | 1 | ≥1,744 | 2 | 9,481 / 3,740 |
| 4 MiB | 0/6 | 0 | 0 | 0 | 9,316.5 / 3,663 |
| 8 MiB | 0/6 | 0 | 0 | 0 | 9,400 / 3,611 |
| 16 MiB | 0/6 | 0 | 0 | 0 | 9,350.5 / 3,619 |

1 MiB では別々の試験で追加中と撤回中に各 1 回ソケットが再作成され、一方は読み取りエラーのみを記録しました。2 MiB で観測した 1,744 件の欠損はすべて 1 回の追加中に発生しました。今回エラーがなかった最小の実効値は 4 MiB（`--netlink-buffer 2m`）でした。瞬間的な受信量は試験ごとに異なります。

別途、実効 2 MiB と 4 MiB の実行順を交互に入れ替えて 12 組測定しました。2 MiB では 1 回の追加中にポーリングエラーを伴わない `Error reading netlink socket` が発生しました。ソケット再作成で実効値は 425,984 バイトに戻り、準備中の最初の 2 件が欠損しました。最終測定はコミット応答の 4.248 秒前で、旧ソケットの最終欠損数は不明です。4 MiB では全 12 回でソケット再作成、Netlink エラーの記録、準備中の欠損はありませんでした。

**実効 4 MiB でもエラーは発生しました。** その後の動的 ARP・1 万経路試験で、追加中に `Error reading netlink socket (fd 20): Out of memory (-5)` を記録しました。VPP がソケットを再作成し、実効値は 4,194,304 から 425,984 バイトに戻りました。受信割当量の観測最大値は 3,545,600 バイトで、観測した欠損数はゼロですが、2,001.657 ms の観測間隔中の欠損は否定できません。ARP 準備中は 3 件中 2 件が欠損しました。撤回前にラボがバッファを再設定しました。追加・撤回とも経路、Ethernet ヘッダー、収束後の疎通は合格しましたが、`--require-clean-netlink` は不合格です。対になる固定隣接試験は厳格判定にも合格しました。

その後、動的 ARP で先に実行する条件を交互に入れ替えて 12 組を追加測定しました。両条件とも全試験で厳格判定に合格し、ソケット交換、観測した欠損、準備中の疎通欠損はいずれもゼロでした。ただし、受信割当量の観測最大値はどちらも上記の失敗時の 3,545,600 バイトを下回りました。この結果から安全な最小バッファサイズは決められません。

| 実効バッファ | 厳格判定の合格数 | 受信割当量の観測最大値（バイト） | 追加 / 撤回の中央値（ms） |
|---|---:|---:|---:|
| 4 MiB | 12/12 | 1,967,360 | 9,270.5 / 3,644.5 |
| 8 MiB | 12/12 | 2,278,400 | 9,182 / 3,651 |

#### Debian 12 の固定隣接試験

Linux と VPP の隣接情報を固定し、標準設定と実効 4 MiB の実行順を交互に入れ替えて 6 組追加測定しました。10,000 経路の全 12 回で `--require-pinned-baseline`、パッケージのハッシュ照合、収束後の疎通判定に合格しました。`--require-clean-netlink` を加えた場合の結果は次のとおりです。

| 受信バッファ実効値 | 厳格判定の合格数 | ソケット再作成数 | 欠損観測数 | 追加 / 撤回の中央値 (ms) |
| --- | ---: | ---: | ---: | ---: |
| 425,984 バイト | 3/6 | 3 | ≥2,253 | 11,903.5 / 4,645 |
| 4 MiB | 6/6 | 0 | 0 | 11,132.5 / 4,757 |

再作成は 3 回とも追加中に発生し、2 回はポーリングエラー、1 回は読み取りエラーを記録しました。隣接情報を固定しても Netlink 欠損は発生しました。4 MiB の結果はこのラボの負荷条件に限ります。

#### AlmaLinux 10.3 の動的 ARP 試験

AlmaLinux 10.3（`73daaf8`、10,000 経路、動的 ARP）では全 6 条件で合格し、Netlink エラー、ソケット再作成、欠損カウンターの増加、準備中の ICMP 欠損はありませんでした。各条件 1 回の測定で、最大割当量は追加と撤回の観測値のうち大きい方です。推奨容量を決めるには追加の測定が必要です。

| 受信バッファ実効値 | 追加 / 撤回 (ms) | 観測した最大割当量 (バイト) |
| --- | ---: | ---: |
| 425,984 バイト | 14,815 / 5,634 | 297,600 |
| 1 MiB | 15,543 / 6,247 | 192,960 |
| 2 MiB | 16,123 / 5,354 | 706,560 |
| 4 MiB | 15,930 / 5,758 | 308,160 |
| 8 MiB | 14,250 / 5,908 | 802,560 |
| 16 MiB | 15,515 / 5,632 | 316,800 |

#### これまでの経路数・スループット試験

4 vCPU の Debian 13 VM（FRR 10.3、VPP 26.10、開発版 `97cc416`）で各条件を 1 回ずつ測定しました。

| 経路数 | 両テーブルに追加 | 両テーブルから撤回 |
| ---: | ---: | ---: |
| 100 | 275 ms | 197 ms |
| 1,000 | 1,347 ms | 561 ms |
| 10,000 | 12,319 ms | 4,219 ms |

試験した最大件数は 10,000 件です。別の試験では仮想リンク間の iperf3 で往路 2,950.05、復路 2,547.36 Mbit/s を記録しました。デーモン・FRR・VPP 再起動時の最大応答間隔は順に 32.02、35.93、1,420.03 ms で、欠損は VPP 再起動時の 58 件のみでした。復旧後に設定を 12 回変更し、3,100/3,100 応答、各測定時のファイル記述子は 20、ソケットは 5 でした。これらは仮想環境での値で、物理ポートの性能値ではありません。

Debian 12・FRR 8.4.4 では同じ開発版で 1,000 件の追加が 1,049 ms、撤回が 566 ms、TCP は往路 3,352.74、復路 2,779.57 Mbit/s でした。最大応答間隔は同じ順に 35.96、35.95、1,316.09 ms で、VPP 再起動時に 54 件欠損しました。復旧後は 12 回の設定変更中に 3,100 件すべてが応答しました。

AlmaLinux 10.3（FRR 10.6.1、VPP 26.10、SELinux enforcing）で `97cc416` を使用した場合、1,000 件の追加は 1,494 ms、撤回は 644 ms でした。TCP は往路 3,148.55、復路 2,964.14 Mbit/s で再送はありませんでした。最大応答間隔は順に 25.34、26.99、1,093 ms で、欠損は VPP 再起動時の 51 件のみでした。続く 12 回の設定変更中は 3,100 件すべてが応答しました。iperf3 の RPM と依存ライブラリを展開した場合は、`usr/lib64` を含む展開先を `--iperf-root` で指定します。

別の試験では、展開した v0.20.0 の EL10 RPM から `97cc416` への切替が 324 ms、復元が 377 ms で、400/400 応答でした。検証済み RPM ごとに空のディレクトリを用意し、`rpm2cpio /path/to/package.rpm | cpio -idm --no-absolute-filenames` で展開します。

Debian 12 で展開した v0.20.0 の DEB から `0b65851` のデーモンへの切替は 716 ms、旧版への復元は 652 ms で、400/400 応答でした。

### etcd 分断中の双方向通信を確認する

IPv4 ゲートウェイ試験と同じ Debian 検証環境を使います。`/tmp` の外に展開した etcd と、新しい証跡ディレクトリを指定します。外部クラスターには接続しません。

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/ha-lab.py "$lab/dev" --quorum --etcd "$lab/usr/bin/etcd" \
  --evidence-dir "$lab/quorum-01" >"$lab/quorum.log" 2>&1
sudo python3 scripts/ha-report.py "$lab/quorum-01" --quorum --package-dir "$lab/dev"
```

3 メンバーを個別のネットワーク名前空間で起動し、クライアント接続を残して TCP 2380 の複製通信だけを遮断します。状態の安定後、1 台分断時には両ルーターで設定版 2 を確認し、過半数喪失時にはコミット失敗を求めます。再接続時は稼働リビジョンが変わらず、次のコミットで設定版 3 になることを確認します。往路側は VRRP の仮想 IP、復路側は当初のマスターの実アドレスを経由して双方から ICMP を送信します。試験中はマスターの交代を許容しません。

<a id="test-ipv4-gateway-failover"></a>

### IPv4 ゲートウェイの切替試験

転送復旧の目標は 5 秒以内、主系への昇格と正常な同期を観測する `status_ms` は 15 秒以内です。両監視区間の各サンプルで状態が正常であり、復旧後最初の受信以降は連番の欠損・逆転・重複がないことを確認します。

開発版、`vrrpd`、`tc`、`bridge` と、隔離対象のマウント先以外に置いた etcd 実行ファイルを使います。次の例では障害中と再参加後を**各 10 分**監視します。既定値の 5 秒は簡易試験用です。

転送再開 1 秒以内の目標を検証するには `ha-lab.py` に `--interval-ms 200`、`ha-report.py` に `--require-one-second` を追加します。両側と再参加ノードの広告間隔を実行設定で確認します。`8729d56` 以降、1 グループでも 1 秒未満の広告間隔を明示した場合、routerd は FRR の VRRP 状態を 5 秒周期から 500 ms 周期に切り替えて取得します。役割の表示を早める変更で、VRRP の選出処理は変わりません。`status_ms` には試験側の 500 ms 周期の確認待ちも含まれます。

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/ha-lab.py "$lab/dev" --etcd /usr/bin/etcd --hold 600 \
  --evidence-dir "$lab/ha-01" >"$lab/ha-01.log" 2>&1
sudo python3 scripts/ha-report.py "$lab/ha-01" --min-hold 600 \
  --log "$lab/ha-01.log" --package-dir "$lab/dev"
```

Python 3.11 以降で `--package-dir` を指定すると、両ノードと再参加したノードの CLI・デーモンの SHA256 を指定ビルドと照合します。ノード番号と試験段階のディレクトリ、各測定記録のパッケージパスも検査します。`verified_package_binaries: true` を確認してください。

隔離マウントの外に未使用のディレクトリ名を指定し、コンソール出力は別に保存します。任意の `--evidence-dir` には etcd のバージョンとログ、`events.json`、`udp.csv.gz`（単調時計の秒数・連番・転送ノード）が残ります。各ノードのビルド情報、デーモンログ、Web 状態と対応する Prometheus の圧縮記録を保存し、再参加後は `-rejoin` 付きの別ディレクトリを使います。記録は root 専用ですが、オペレーターが読めるコピーでもオフライン集計できます。

`--min-hold 600` で各区間に 10 分以上の観測を求めます。`--log` は 2 つの復旧時間と `PASS HA` の受信・欠損件数を保存記録と照合します。切替時の欠損を再計算し、切替以外で 1 秒以上の通信停止がないこと、両監視区間の役割・同期・設定バージョンと Prometheus の値を確認します。

各サンプルで VRRP グループ 1 件の観測と LCP 2 ペアの整合を確認します。必須指標の欠落・重複、取得時刻の重複、10 秒を超える取得間隔は失敗です。`status_samples` はノード別・区間別の確認件数です。切替後のコミット直後は etcd の変更通知が遅れる場合がありますが、生存ノードの最終リビジョンは再参加後の両ノードと一致する必要があります。

主系停止前 1 秒以内の両ノードで設定バージョンとリビジョンの一致を確認します。生存ノードが初めて正常な主系になった記録は復旧イベントの直前 1 秒以内にあり、設定バージョンが維持されている必要があります。次のコミットで `previous_version` と `previous_revision` の両方が増加し、再参加後の各サンプルで Web と Prometheus のリビジョンが一致することを確認します。`5bdc578` の試験では 3 OS ともバイナリの照合に合格し、バージョン 2・リビジョン 10 からバージョン 3・リビジョン 14 に進みました。

実アドレスの異なる FRR/VPP ルーター 2 台と使い捨ての etcd 1 台を隔離環境に作成します。設定同期を確認して主系の名前空間を強制終了し、残ったルーターで設定を変更してから、旧主系をローカル状態が空の状態で再参加させます。役割・共有リビジョン・LCP・ARP 再解決と、仮想 MAC および ARP フィルターの撤去を確認します。

`failover_ms` は停止から、待機系が転送した最初の連番付き UDP が外部 LAN に届くまでの時間です。送信間隔は 50 ms です。両ポートの VPP が仮想 MAC を受け付けるため、スイッチの MAC 学習を前提とし、待機系が仮想 MAC を広告する前にフレームを受信しないようルーター向けの未知ユニキャストのフラッディングを抑止します。etcd の定足数喪失・ネットワーク分断・戻り通信は対象外です。

Debian 12・FRR 8.4.4・VPP 26.10・etcd 3.4.23 で `5bdc578` を使い、2,805 ms で転送が復旧し、3,013 ms で新主系の同期正常を確認しました。保存記録を再検証した結果、24,041 件を受信し、欠損は切替時の 55 件のみでした。主系停止中の 10 分間は生存ノードで 121 件、再参加後の 10 分間は両ノード各 121 件の状態を照合しました。最終リビジョンは両方とも 14、設定バージョンは 3 でした。仮想 MAC と ARP フィルターの設定・撤去はデーモンが自動で行いました。

AlmaLinux 10.3・FRR 10.6.1・VPP 26.10・etcd 3.4.23 で `0b65851` のデーモンを使い、2,812 ms で転送が復旧しました。主系停止中と再参加後を各 10 分監視し、24,067 件を受信、55 件が欠損しました。再参加後は両ノードでリビジョン 14、設定バージョン 3、同期正常、LCP 2 ペアの整合を確認し、仮想 MAC と ARP フィルターを撤去できました。この測定時点では `status_ms` を個別に計測していません。

AlmaLinux 10.3 で `5bdc578` を再試験したところ、転送復旧は 2,999 ms、新主系の同期正常確認は 3,523 ms でした。保存記録から 24,076 件の受信と切替時のみ 59 件の欠損を確認し、主系停止中は 121 件、再参加後は両ノード各 121 件の状態を照合しました。各 10 分の監視終了時点でリビジョンは 14、設定バージョンは 3 でした。

Debian 13・FRR 10.3・VPP 26.10・etcd 3.5.16 で `0b65851` を使い、3,664 ms で転送が復旧し、8,021 ms で新主系の同期正常を確認しました。各 10 分の監視を含めて 24,143 件を受信し、連番の欠損は切替時の 73 件のみでした。両ノードの最終リビジョンは 14、設定バージョンは 3 で、同期正常とフィルター・仮想 MAC の撤去を確認しました。

Debian 13 で `5bdc578` を再試験し、転送復旧は 3,120 ms、新主系の同期正常確認は 3,519 ms でした。保存記録から 24,055 件の受信と切替時のみ 62 件の欠損を確認しました。主系停止中の 10 分間で 121 件、再参加後の 10 分間で両ノード計 242 件の状態を照合しました。
