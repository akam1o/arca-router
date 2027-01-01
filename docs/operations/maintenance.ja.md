# 設定変更・復元・アップグレード

[English](maintenance.md) | 日本語

## 起動時に使われる設定

パッケージ版は `/etc/arca-router/hardware.yaml` からポートの割り当てを読みます。標準の SQLite 保存先は `/var/lib/arca-router/config.db` です。起動時に running 設定があれば VPP と FRR に再適用し、ない場合にだけ `/etc/arca-router/arca-router.conf` を読みます。自動生成される `/etc/frr/frr.conf` を直接編集しても変更は維持されません。

<a id="collect-local-diagnostics"></a>
## ローカル診断情報の収集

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

事前検査のエラーを解消します。設定エクスポートに含まれない `hardware.yaml`、VPP 起動設定、FRR デーモン設定、旧パッケージもルータ外に保管します。世代管理バックアップと gRPC 証明書の更新手順は[設定バックアップと証明書管理](backup-certificates.ja.md)を参照してください。

### SQLite データベースを保存する

**スキーマ 1・2（v1.5.x 以前）から v1.6.0 以降へ更新する前に**、[初回起動手順](#sqlite-startup)を確認してください。起動時にファイル形式をスキーマ 3 へ更新し、既定で 100 世代の履歴保持を有効にします。

単体の SQLite 構成では、コミット履歴と監査記録を保持するためデータベース全体も保存します。etcd は対象外です。最終的な設定書き出しと保存の前に設定変更を凍結し、編集中のセッションを終了します。ルータ上のソースツリーで `sqlite3` を含む Python 3.11 以降を使います。サービスの `-datastore` を変更している場合は入力パスを合わせてください。

```bash
set -o pipefail
dest=$(sudo mktemp -d /root/arca-backup.XXXXXXXX) &&
  sudo python3 scripts/backup-sqlite.py /var/lib/arca-router/config.db "$dest/config.db" |
  sudo tee "$dest/manifest.json"
```

稼働中に本体ファイルだけをコピーすると、先行書き込みログ（WAL）に残るコミット済みの変更を取りこぼすことがあります。SQLite バックアップ API でこれらを含めて保存し、単独ファイルの整合性、スキーマ（1・2・3）、稼働設定とコミット履歴の一致を検査してから、ハードリンクでモード `0600` のファイルを作成します。新規の非公開ディレクトリを使ってください。既存ファイルや付随ファイルがあれば拒否します。出力されたコミット ID と SHA256 をパッケージ版と一緒に記録し、本体は秘密情報として保管します。書き込み負荷でタイムアウトした場合は書き込みを止めて再実行します。

スキーマ 3 では Incremental Auto Vacuum、履歴への外部キー、現在の世代番号、確認待ちの参照先も検証します。欠番を含む残存履歴と元の確認期限を維持します。復元時のスキーマ変換はありません。旧版用に移行前のバックアップを保管してください。

保存時の JSON マニフェストは信頼できる場所に保管します。転送したファイルを使用する前に、元のマニフェストと照合してください。

```bash
sudo python3 scripts/backup-sqlite.py --verify "$dest/manifest.json" "$dest/config.db"
```

独立したオフライン復元用ファイルを作成するには、次を実行します。

```bash
sudo python3 scripts/backup-sqlite.py --restore "$dest/manifest.json" "$dest/config.db" "$dest/restored.db"
```

元とコピーの両方を検証し、復元先や SQLite 付随ファイルが既にある場合は拒否します。デーモン停止中にサービスの所有者を設定してから切り替えてください。

`--verify` は稼働中のデータベースには使わず、オフラインのコピーにだけ使います。シンボリックリンク、グループ・その他への権限、SQLite の付随ファイルがあれば拒否します。SHA256 の一致を確認してから読み取り専用で開き、整合性と履歴を再検査してスキーマとコミット ID を照合します。失敗したファイルは復元に使わないでください。

復旧時は `arca-routerd` を停止し、パッケージスクリプトによる自動起動も抑止します。障害時の本体と `-wal`、`-shm`、`-journal` があれば一緒に別ディレクトリへ退避します。旧パッケージと検証済みのデータベースを戻し、設定されたパス、サービス実行ユーザーの所有権、アクセス権限、SELinux コンテキストを確認します。別のデータベースの付随ファイルは流用しません。起動後に `arca show configuration`、`arca check upgrade` と転送を確認します。保存後の変更は復元したデータベースには含まれません。

<a id="sqlite-startup"></a>
### スキーマ 3 で SQLite を初めて起動する

1. インストール前に `arca check upgrade` を実行し、確認待ちを解消します。検証済みの SQLite バックアップとマニフェストをデータディレクトリの外に保存してください。設定ファイルの書き出しだけでは履歴と監査記録を復元できません。
2. daemon とバックアップタイマーを含む全 SQLite クライアントを停止し、DB と WAL を一緒に保管します。空き容量はスキーマ 2 で元 DB の 3 倍、スキーマ 1 で 4 倍以上を目安に、WAL の分も確保します。サービスアカウントが DB を所有し、親ディレクトリに書き込めることを確認します。
3. **既定の保持数は現在を含む 100 世代です。** 全履歴を残すには初回起動前に `--datastore-max-configurations=0` を指定します。systemd の場合はオーバーライドで `ExecStart=` を一度空にしてから、元の起動コマンド全体にこの引数を追加して再指定し、`systemctl daemon-reload` を実行します。
4. daemon を起動します。新規ファイルはスキーマ 3 で作成し、既存のスキーマ 1・2 はプロセスロック下で再構築します。`journalctl -u arca-routerd` でバックアップ先を、`arca show system database` でスキーマ 3、現行バージョン、実効保持数、ワーカーを確認します。初期復旧・設定適用後に GC が始まり、上限を超えた履歴が削除されます。
5. 再構築失敗時はパッケージのサービスが終了コード 78 で停止します。全ファイルを保全し、ログの `installed` とバックアップ先を確認して原因を解消後、手動で起動します。旧版に戻す場合は全クライアントを停止し、障害時のファイル一式を退避してから検証済みの移行前バックアップを空のパスに復元します。所有者を戻し、モードを `0600` にして旧版を起動します。バックアップ後の変更は含まれません。

<a id="inspect-sqlite-storage"></a>
### SQLite の稼働状態を確認する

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

### SQLite の履歴保持数を設定する（スキーマ 3）

スキーマ 3 では以下の設定で保持数を指定できます。

```text
set system configuration-database max-configurations 100
```

旧バイナリ（v1.5.x 以前）はこの構文を読み込めないため、旧版に戻す場合は移行前のバックアップを使用してください。
同様に、v1.7.x 以前は v1.8.0 以降でコミットした設定を読み込めません。v1.8.0 以降は [Junos MX の階層に合わせたステートメント](https://github.com/akam1o/arca-router/blob/main/SPEC.ja.md#syntax-compatibility)で保存します。旧版に戻す場合は更新前のバックアップを復元してください。
優先順位は `--datastore-max-configurations`、稼働設定、既定値 100 の順です。`1`～`10000` は現在の世代を含み、`0` は無制限です。保持数を増やしても削除済みの履歴は戻らないため、削減前にバックアップを取得してください。監査記録は削除対象外です。確認待ち中は履歴削除を停止します。

### 機能別の前提条件を確認する

コアルータでは更新先の CLI から稼働中のデーモンに対して `arca check upgrade` を実行します。稼働設定に応じて手動確認項目が表示されます。`/etc/frr/daemons` で IS-IS には `isisd=yes`、LDP には `ldpd=yes` が必要です。MPLS では更新先の VPP ビルド記録で[最終ラベル撤回時の修正](compatibility.md#mpls-prerequisite)を確認してください。`26.10` というバージョンだけではバックポートの有無を判別できません。SR-MPLS では更新先の検証機で `vppctl show plugins` に `srmpls_plugin.so` があることも確認します。CLI はリモートのファイルを検査しないため、確認後も警告は残ります。

ローカルの `arca check upgrade` は `net.core.rmem_max` が 8388608 未満の場合に警告します。TCP 接続では検査しません。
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

## v1.x のアップグレード

v1.6.0 以降は SQLite スキーマ 3 と VPP 26.10 を使用します。v1.x 内では文書化された `set` 構文と NETCONF 設定 XML の後方互換性を維持します。

1. 直接更新できるバージョンは[互換性とアップグレード要件](compatibility.md)を確認してください。v0.9.x 以前はまず v0.11.x に更新します。通信断を見込んで作業時間とコンソール接続を確保します。既存のマップ名が `linux-htb` または `linux-htb-ef` の場合は、更新前に別名に変更するか、[スケジューラーの要件](../configuration/advanced.ja.md#qos)を満たしてください。
2. 稼働設定と SQLite データベースをバックアップします。v1.5.x 以前から更新する場合は[スキーマ 3 で SQLite を初めて起動する](#sqlite-startup)を確認してください。
3. arca-router を更新します。VPP 24.10 を使用中の場合は、[パッケージ更新手順](compatibility.md)に従い、`fdio/2410` から `fdio/2610` に切り替えて `startup.conf` を保持したまま VPP 26.10 に更新します。
4. VPP と `arca-routerd` を再起動し、`arca show lcp`、`arca show routes`、`arca show system database`、隣接状態、端点間の疎通を更新前と比較します。
5. 互換性の問題で起動できない場合は、旧パッケージ一式と対応する設定に戻します。旧デーモン起動前に保存データのスキーマ互換性を確認します。設定の復元だけでは VPP API のバージョンや SQLite スキーマ 3 は戻りません。

## 公開済みパッケージを検証する

Python 3.11 以上、Git、認証済みの `gh` を使い、リポジトリ内で実行します。

```bash
git fetch origin tag v1.8.2
python3 scripts/verify-release.py v1.8.2 --pr 49
```

対象の正式版タグとマージ済み PR 番号を指定します。注釈付きタグ、マージコミット、正式公開状態を確認し、対象パッケージと `SHA256SUMS` を一時ディレクトリにダウンロードします。GitHub が記録したサイズ・ダイジェストと照合し、さらに全件の SHA256 が一覧と一致することを確認します。出力を作業記録に保存し、実際に導入するファイルも同じハッシュと照合してください。

## 検証手順とベンチマーク記録

パッケージ更新ゲスト試験、復旧時間計測、IPv4・IPv6 BGP 経路数試験、SQLite 容量計測、静的経路数試験、etcd 分断試験、IPv4 ゲートウェイ切替試験の手順と記録は[スケール・復旧・アップグレード検証記録](../development/scale-and-recovery-labs.ja.md)に分離しています。
