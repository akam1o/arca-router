# 設定変更・復元・アップグレード

[English](maintenance.md) | 日本語

## 起動時に使われる設定

パッケージ版は `/etc/arca-router/hardware.yaml` からポートの割り当てを読みます。標準の SQLite 保存先は `/var/lib/arca-router/config.db` です。起動時に running 設定があれば VPP と FRR に再適用し、ない場合にだけ `/etc/arca-router/arca-router.conf` を読みます。自動生成される `/etc/frr/frr.conf` を直接編集しても変更は維持されません。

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

コアルータでは更新先の CLI から稼働中のデーモンに対して `arca check upgrade` を実行します。稼働設定に応じて手動確認項目が表示されます。`/etc/frr/daemons` で IS-IS には `isisd=yes`、LDP には `ldpd=yes` が必要です。MPLS では更新先の VPP ビルド記録で[最終ラベル撤回時の修正](../compatibility.md#mpls-prerequisite)を確認してください。`26.10` というバージョンだけではバックポートの有無を判別できません。SR-MPLS では更新先の検証機で `vppctl show plugins` に `srmpls_plugin.so` があることも確認します。CLI はリモートのファイルを検査しないため、確認後も警告は残ります。

IPv6 出力フィルターを適用している場合は、対象の論理インターフェースが表示されます。EL10 では更新先の VPP 起動設定と[既知のプラグイン制約](../compatibility.md#ethernet-lab-v0140-candidate)を照合します。標準のプラグイン構成で Linux CP と Linux NL を有効にし、VPP の `vrrp_plugin.so` を無効にしてください。FRR の `vrrpd` とは別の設定です。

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

## v0.20.x への更新

1. v0.10.x～v0.19.x から直接更新できます。それ以前はまず v0.11.x に更新します。通信断を見込んで作業時間とコンソール接続を確保します。既存のマップ名が `linux-htb` または `linux-htb-ef` の場合は、更新前に別名に変更するか、[スケジューラーの要件](../configuration/advanced.ja.md#qos)を満たしてください。
2. バックアップ後、arca-router を更新します。VPP 24.10 を使用中の場合は、同時に VPP 26.10 に更新します。
    - Debian：[パッケージ更新手順](../compatibility.md)に従い、`fdio/2410` から `fdio/2610` に切り替えて `startup.conf` を保持します。
    - EL10：[パッチ適用済み RPM](../setup-rhel10.md) を準備します。
3. VPP と arca-routerd を再起動し、`arca show lcp`、`arca show routes`、隣接状態、端点間の疎通を更新前と比較します。
4. 互換性の問題で起動できない場合は、旧パッケージ一式と対応する設定に戻します。旧デーモン起動前に保存データのスキーマ互換性を確認します。設定の復元だけでは VPP API のバージョンは戻りません。

## 公開済みパッケージを検証する

Python 3.11 以上、Git、認証済みの `gh` を使い、リポジトリ内で実行します。

```bash
git fetch origin tag v0.20.0
python3 scripts/verify-release.py v0.20.0 --pr 28
```

対象の正式版タグとマージ済み PR 番号を指定します。注釈付きタグ、マージコミット、正式公開状態を確認し、5 パッケージと `SHA256SUMS` を一時ディレクトリにダウンロードします。GitHub が記録したサイズ・ダイジェストと照合し、さらに全 5 件の SHA256 が一覧と一致することを確認します。出力を作業記録に保存し、実際に導入するファイルも同じハッシュと照合してください。

## Debian のパッケージスクリプトと systemd を検証する

KVM を利用できる Linux ホストに `qemu-system-x86_64`、`qemu-img`、`genisoimage` を用意します。Debian 13 の **generic** クラウドイメージとパッケージを検証し、各パターンが 1 ファイルだけに一致するディレクトリを指定します。

```bash
bash scripts/package-upgrade-guest.sh "$lab/debian-13-generic-amd64.qcow2" \
  "$lab"/arca-router_0.20.0-*.deb "$lab"/arca-router_1.*.deb \
  "$lab"/vpp_*.deb "$lab"/vpp-plugin-core_*.deb "$lab"/libvppinfra_*.deb
```

ゲストは APT 用にユーザーモードネットワークを使います。FRR、`frr-pythontools` など追加の依存 DEB をすべて引数の末尾に指定すると NIC なしで実行します。カーネルを直接起動する場合は、同じイメージから取り出したカーネルと対応する initramfs の絶対パスを `LAB_KERNEL` と `LAB_INITRD` に設定します。

一時的な差分ディスクから起動し、シリアルコンソールに出力します。`scripts/package-upgrade-lab.sh` はこのゲスト専用の cloud-init ユーザーデータです。v0.20.0 をインストールして配布ユニットを起動し、ホスト名のコミットと設定の書き出し後にデーモンを停止して SQLite をバックアップします。更新・復元中は 2 つの端末用名前空間の間で VPP 経由の ICMP を流します。終了時に差分ディスクを削除するため、コンソール出力を保存してください。

更新後はホスト名を変更して設定を書き出し、旧版の設定ファイルを新しい CLI で読み込んで `commit check` と `commit and-quit` を実行します。再出力したファイルと旧版の SHA256 が一致し、3 ファイルともモード `0600` で、上書きの試行が失敗して 2 番目のファイルが変化しないことを確認します。コンソールの `PASS configuration backup round trip and overwrite protection` が目印です。CLI での復元とデータベースの復元を区別するため、別のホスト名をコミットしてから旧パッケージとデータベースを復元します。

各段階でインストール済みバージョン、サービス実行ユーザー、稼働プロセスと配布バイナリの inode の一致、起動設定のハッシュと LCP 2 ペアを確認します。最初のサービス停止前から最後のコミット後まで応答が届き、連番の欠損や逆転がないことを確認します。連続する応答のタイムスタンプから最大間隔 `max_reply_gap_ms` を算出します。

メモリ 2,304 MiB のゲストで VPP の既定インストーラーが 2 MiB の HugePages を 959 ページ予約し、カーネルが APT を強制終了しました。ラボでは導入時に `VPP_INSTALL_SKIP_SYSCTL=1` を指定し、4 KiB バッファで VPP を起動します。導入直後の sysctl 再読み込みだけを省略し、次回起動時の設定は変更しません。

Debian 13・FRR 10.3・VPP `26.10.0-27~g69027bb09` で v0.20.0 から `1.0.0~dev-1.debian13`（`d52c2bb`）へのオフライン更新と復元に成功しました。隣接解決後、更新・復元を通して 20 ms 間隔で 1,500/1,500 応答、各段階の確認もそれぞれ 3/3 応答でした。最後の要求の応答を待って判定するため、送信件数を固定しています。

Debian 12（カーネル `6.1.0-58-amd64`、FRR 8.4.4、同じ VPP ビルド）でも 1,500/1,500 応答で、最大応答間隔は 59.26 ms でした。`debian-12-generic-amd64.qcow2` と `debian12` 向けパッケージ、Bookworm の依存 DEB を指定します。両試験とも更新前・更新後・旧データベース復元後に新規コミットを確認しました。

EL10 と同じ systemd journal 経由の記録方式で再試験した結果、両ゲストとも 1,500/1,500 応答、最大応答間隔は Debian 12 で 40.11 ms、Debian 13 で 34.41 ms でした。

## AlmaLinux 10 で RPM の更新と復元を検証する

同じスクリプトに AlmaLinux 10.3 の **GenericCloud ext4** イメージ（ルートは第 4 パーティション）を指定します。[VPP の RPM](../setup-rhel10.md) 4 個を `vpp/` に、追加の依存 RPM を `deps/` に配置します。`frr` と `frr-selinux` を含め、ゲストのパッケージデータベースを基準に依存関係を解決します。配布元の署名とローカルビルドのハッシュを事前に検証してください。

```bash
bash scripts/package-upgrade-guest.sh "$lab"/AlmaLinux-10-GenericCloud-ext4-*.qcow2 \
  "$lab"/arca-router-0.20.0-*.rpm "$lab"/arca-router-1.*.rpm \
  "$lab"/vpp/*.rpm "$lab"/deps/*.rpm
```

ゲストには NIC を付けず、DNF のリポジトリを無効にして初期パッケージを導入します。SELinux が enforcing であることを確認し、`rpm -U` で更新、`--oldpackage` で復元します。ポリシーの導入時間を考慮して ICMP を 4,500 件送ります。

AlmaLinux 10.3（`6.12.0-264.24.1.el10_3.x86_64`、FRR 10.6.1、VPP `26.10.0-28~gfc97036`）で v0.20.0 から `1.0.0~dev-1.el10`（`d52c2bb`）への更新と復元を通して 4,500/4,500 応答、最大応答間隔は 390.72 ms でした。全 3 段階で SELinux は enforcing、LCP 2 ペアは整合し、CLI からホスト名の変更をコミットできました。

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

12 サイクル以上実行すると、最後の `resources` に各指標の最大値と、全サンプルを 4 分割した第 2 区間・最終区間の中央値を出力します。一時的な接続と継続的な増加を区別するため両区間を比較してください。`churn_seconds` は最後の ICMP 送受信の完了待ちを含みません。24 時間試験では `--seconds 86400` を指定し、送受信の完了待ちを考慮して実行時間に余裕を持たせます。

`sqlite_bytes` は設定データベース・WAL・共有メモリファイルの論理サイズの合計です。コミット履歴の保存やチェックポイントによる変化を、デーモンの RSS と区別します。`commit_ms` は Web コミットでバージョンの応答を受け取るまで、`management_ms` はその後の CLI・テレメトリー・NETCONF・Web/NMS・Prometheus の確認全体にかかった時間です。どちらも実行間隔を調整する待ち時間を除き、全サイクルを昇順に並べた順位を切り上げて p50・p95・p99・p100（最大値）を求めます。

Debian 13 で `97cc416` を 30 分間動かし、`/interfaces` のテレメトリーを取得しながら 360 回コミットしました。ICMP は 90,100/90,100 応答（平均 RTT 17.799 ms、最大 24.354 ms）でした。全 4 区間でファイル記述子の中央値は 20、ソケットは 5 でした。RSS の中央値は第 2 区間の 43,496 KiB から最終区間の 59,192 KiB に増加し、最大 119,416 KiB でした。長期的にメモリ使用量が安定するかは引き続き検証が必要です。

Go の指標を公開するビルドでは、RSS と `arca_routerd_go_heap_live_bytes`、`arca_routerd_go_goroutines` の推移を比較します。メトリクス取得時には GC を強制しないため、ヒープの生存量は `arca_routerd_go_gc_cycles_total` が増えた後の測定値を比較します。

Go 指標のあるビルドで `--seconds` を指定し、12 サイクル以上の試験 1 回分の出力を省略せず保存します。`python3 scripts/churn-report.py churn.log` で経過時間を 4 等分し、前回の取得時から GC 回数が増えたサンプルだけを使って生存ヒープの中央値を求めます。`null` は新しい測定値がない区間です。サイクルの連続性、通信の欠損ゼロ、最後の PASS を確認します。実行中のログには `--partial` を付けます。`complete: false` は暫定値です。24 時間の安定性は実行時間と推移から別途判断してください。

完了した 4 時間試験には `--min-seconds 14400`、24 時間試験には `--min-seconds 86400` を付けます。経過時間、指定時間の終了 5 秒前以降のサンプル、余裕の 2 秒を含め毎秒 50 件分以上の送信件数を確認します。`--partial` とは併用できません。リソースの推移は別途評価します。集計時は ICMP の重複応答やエラーを拒否し、ping の RTT 統計をミリ秒で表示します。コミットと管理操作の所要時間がある場合はパーセンタイルを再計算し、試験の最終集計と照合します。

`--min-seconds` では RTT 統計を必須とし、試験の開始・終了を含むサンプル間隔の上限を 10 秒（測定周期の 2 倍）とします。`peaks` と試験終了時の件数ベースの区間中央値はログから再計算して照合します。別途表示する `quarters` は経過時間で区切り、生存ヒープの古い測定値を除きます。

<a id="four-hour-configuration-churn"></a>

#### 4 時間の設定変更試験

`4be93d7` で各 OS とも 14,400 秒間に 2,880 回コミットし、ICMP は 720,100 件すべて応答しました。矢印は第 2 区間から最終区間までの中央値の変化です。生存ヒープは前回から GC 回数が増えたサンプルだけを集計しました。

| 測定項目 | Debian 12 | AlmaLinux 10.3（SELinux enforcing） |
| --- | ---: | ---: |
| 平均 / 最大 RTT（ms） | 17.020 / 25.233 | 4.112 / 7.083 |
| 最長測定間隔（秒） | 5.052 | 5.070 |
| 最大 RSS（KiB） | 120,612 | 123,676 |
| RSS（KiB） | 67,960 → 68,252 | 64,376 → 64,816 |
| 生存ヒープ（バイト） | 3,009,704 → 3,015,896 | 3,045,720 → 3,054,132 |
| 生存ヒープの有効件数（第 2 / 最終区間） | 210 / 207 | 212 / 216 |
| ファイル記述子 | 22 → 20 | 20 → 20 |
| ソケット / goroutine（両区間） | 5 / 46 | 5 / 46 |

AlmaLinux の設定変更試験の前に routerd、FRR、VPP を個別に再起動し、準備完了までそれぞれ 288、177、1,312 ms でした。routerd と FRR は欠損ゼロ、VPP は連続する応答の間に 60 件欠損し、最大応答間隔は 1,279.92 ms でした。これらは再起動時の応答原本と管理 API 別のバージョン記録を追加する前のコンソール集計です。24 時間のリーク検証は未完了です。

### 復旧時間を測る

隔離した仮想リンクでの復旧目標を実行ごとに判定します。3 種類の再起動とも 5 秒以内に準備完了を確認し、arca-routerd と FRR の再起動では欠損ゼロを求めます。VPP は 3 秒間隔の再照合を考慮し、最大応答間隔を 5 秒以内とします。これはラボの合格条件であり、サービス水準の保証値ではありません。

VPP の Linux Netlink プラグインを有効にし、TCP 試験用に iperf3 を導入します。`--throughput` では単一 TCP ストリームで片方向ずつ 10 秒間測定します。`--restarts` では各サービスを個別に再起動し、連続する ICMP 応答間の最大間隔を記録します。

`arca-routerd` の強制終了前に NETCONF で候補設定をロックし、ホスト名の変更を未コミットのまま保持します。SQLite に読み取り専用で接続し、ロックと変更が同じセッションに属することを確認します。再起動後はロックと候補設定の消去、それぞれ 1 件の削除を示す新しい `startup_cleanup` の成功監査記録 1 件、稼働設定とコミット履歴の一致、ロールバック用アーカイブの妥当性を確認します。すべての再起動後に新規コミットも実行します。

`--restarts` と `--evidence-dir` を併用すると、routerd・FRR・VPP ごとに時刻付きの `*.ping` と `*.timing.json` が残ります。コンソールログを別に保存し、リポジトリ内で再検証します。

```bash
python3 scripts/restart-report.py restart.log --evidence-dir "$lab/run-01"
```

単調時計で測った準備完了時間、応答数、連番欠損数、最大応答間隔をログと照合します。各再起動前に 10 件以上、準備完了後に 20 件以上の応答が必要です。連番の重複・逆転や応答時刻の後退は失敗です。ping 停止時に応答待ちの要求が残り得るため、欠損は応答間の連番の抜けだけを数えます。

実行時には再起動前後の SQLite の行を比較します。`cleanup.json` には設定本文を含めず、件数、稼働設定とコミット履歴の SHA256、新しい消去監査の結果を保存します。再検証ではファイルの SHA256 をコンソールと照合し、件数・設定と履歴のハッシュ・監査 ID を検査します。消去成功のログだけを残した旧形式を拒否するには `--require-cleanup` を付けます。

Debian 12（`5bdc578`）で `--require-cleanup` を使い、ロックと候補設定が各 1 件消去され、稼働設定と履歴 2 件が変化しなかったことを再検証しました。routerd・FRR・VPP の準備完了は順に 523、79、1,281 ms、最大応答間隔は 31.92、35.97、1,263.96 ms でした。欠損は VPP 再起動時の 52 件のみです。復旧後は管理操作 12 回すべてで設定バージョンが一致し、ICMP は 3,100 件すべて応答しました。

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

### 静的経路数を増やして測る

`--throughput --restarts` を `--routes 1000` に置き換えると、同じネクストホップを使う IPv4 ホスト経路を一括追加・撤回します。zebra と VPP の全対象プレフィックスを照合し、先頭・中間・末尾の宛先について撤回前後の疎通を確認します。`converged_ms` にはコミットとテーブル読み出しの時間を含みます。

現在の試験では zebra が全 `/32` を選択・導入し、転送に使う有効なネクストホップが `10.42.2.2` の 1 件であることを確認します。VPP では各経路の負荷分散バケットが 1 個で、同じネクストホップを `host-link2` 経由で解決する必要があります。撤回後は直結経路 `10.42.2.0/24` が残り、試験経路がすべて消えていることを確認します。各宛先への 3 回の ping は追加後に全件応答、撤回後に応答ゼロを求めます。

再検証するには `--evidence-dir "$lab/scale-01"` を追加し、コンソール出力を `scale.log` に保存します。指定先には両テーブルの圧縮記録、単調時計の時刻、6 件の ping ログが残ります。記録の圧縮時間と疎通確認の時間は収束時間に含めません。

経路数試験では両 CE の隣接情報を VPP と Linux の LCP インターフェースに固定します。両方の隣接表は `routes-{add,withdraw}-neighbors.txt` に保存します。Debian 12 で VPP 側だけに固定した試験では Netlink ソケットエラーが発生し、zebra には全件導入されていても VPP の 10,000 経路すべてが ARP 未解決で不合格となりました。Linux 側にも同じ隣接情報を設定した `5bdc578` の試験では追加 9,969 ms、撤回 3,946 ms で収束しました。これは隣接情報が既知の場合の計測で、Netlink エラー後の動的 ARP 復旧は未確認です。

再試験では Netlink エラーが再発しましたが、固定した隣接情報で追加 9,964 ms、撤回 4,004 ms と両方の検証に合格しました。

```bash
python3 scripts/route-scale-report.py scale.log --evidence-dir "$lab/scale-01"
```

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

### IPv4 ゲートウェイの切替試験

転送復旧の目標は 5 秒以内、主系への昇格と正常な同期を観測する `status_ms` は 15 秒以内です。両監視区間の各サンプルで状態が正常であり、復旧後最初の受信以降は連番の欠損・逆転・重複がないことを確認します。

開発版、`vrrpd`、`tc`、`bridge` と、隔離対象のマウント先以外に置いた etcd 実行ファイルを使います。次の例では障害中と再参加後を**各 10 分**監視します。既定値の 5 秒は簡易試験用です。

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/ha-lab.py "$lab/dev" --etcd /usr/bin/etcd --hold 600 \
  --evidence-dir "$lab/ha-01" >"$lab/ha-01.log" 2>&1
sudo python3 scripts/ha-report.py "$lab/ha-01" --min-hold 600 --log "$lab/ha-01.log"
```

隔離マウントの外に未使用のディレクトリ名を指定し、コンソール出力は別に保存します。任意の `--evidence-dir` には etcd のバージョンとログ、`events.json`、`udp.csv.gz`（単調時計の秒数・連番・転送ノード）が残ります。各ノードのビルド情報、デーモンログ、Web 状態と対応する Prometheus の圧縮記録を保存し、再参加後は `-rejoin` 付きの別ディレクトリを使います。記録は root 専用ですが、オペレーターが読めるコピーでもオフライン集計できます。

`--min-hold 600` で各区間に 10 分以上の観測を求めます。`--log` は 2 つの復旧時間と `PASS HA` の受信・欠損件数を保存記録と照合します。切替時の欠損を再計算し、切替以外で 1 秒以上の通信停止がないこと、両監視区間の役割・同期・設定バージョンと Prometheus の値を確認します。

各サンプルで VRRP グループ 1 件の観測と LCP 2 ペアの整合を確認します。必須指標の欠落・重複、取得時刻の重複、10 秒を超える取得間隔は失敗です。`status_samples` はノード別・区間別の確認件数です。切替後のコミット直後は etcd の変更通知が遅れる場合がありますが、生存ノードの最終リビジョンは再参加後の両ノードと一致する必要があります。

実アドレスの異なる FRR/VPP ルーター 2 台と使い捨ての etcd 1 台を隔離環境に作成します。設定同期を確認して主系の名前空間を強制終了し、残ったルーターで設定を変更してから、旧主系をローカル状態が空の状態で再参加させます。役割・共有リビジョン・LCP・ARP 再解決と、仮想 MAC および ARP フィルターの撤去を確認します。

`failover_ms` は停止から、待機系が転送した最初の連番付き UDP が外部 LAN に届くまでの時間です。送信間隔は 50 ms です。両ポートの VPP が仮想 MAC を受け付けるため、スイッチの MAC 学習を前提とし、待機系が仮想 MAC を広告する前にフレームを受信しないようルーター向けの未知ユニキャストのフラッディングを抑止します。etcd の定足数喪失・ネットワーク分断・戻り通信は対象外です。

Debian 12・FRR 8.4.4・VPP 26.10・etcd 3.4.23 で `5bdc578` を使い、2,805 ms で転送が復旧し、3,013 ms で新主系の同期正常を確認しました。保存記録を再検証した結果、24,041 件を受信し、欠損は切替時の 55 件のみでした。主系停止中の 10 分間は生存ノードで 121 件、再参加後の 10 分間は両ノード各 121 件の状態を照合しました。最終リビジョンは両方とも 14、設定バージョンは 3 でした。仮想 MAC と ARP フィルターの設定・撤去はデーモンが自動で行いました。

AlmaLinux 10.3・FRR 10.6.1・VPP 26.10・etcd 3.4.23 で `0b65851` のデーモンを使い、2,812 ms で転送が復旧しました。主系停止中と再参加後を各 10 分監視し、24,067 件を受信、55 件が欠損しました。再参加後は両ノードでリビジョン 14、設定バージョン 3、同期正常、LCP 2 ペアの整合を確認し、仮想 MAC と ARP フィルターを撤去できました。この測定時点では `status_ms` を個別に計測していません。

Debian 13・FRR 10.3・VPP 26.10・etcd 3.5.16 で同じデーモンを使い、3,664 ms で転送が復旧し、8,021 ms で新主系の同期正常を確認しました。各 10 分の監視を含めて 24,143 件を受信し、連番の欠損は切替時の 73 件のみでした。両ノードの最終リビジョンは 14、設定バージョンは 3 で、同期正常とフィルター・仮想 MAC の撤去を確認しました。
