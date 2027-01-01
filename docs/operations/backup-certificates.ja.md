# 設定バックアップと証明書管理

[English](backup-certificates.md) | 日本語

## 稼働設定の世代管理

ルータごとに CLI 実行ユーザー所有の専用ディレクトリを用意します。**バックアップは秘密情報を含む平文です。** 親ディレクトリも含めてアクセスを制限してください。別ホストへの退避と、履歴を含む復旧用の [SQLite スナップショット](maintenance.ja.md)も別途必要です。鍵やハードウェア定義などの外部ファイルは含まれません。

```sh
install -d -m 0700 "$HOME/router-backups"
arca backup configuration managed "$HOME/router-backups" retain 30
arca show system configuration backups "$HOME/router-backups"
arca show system configuration backups "$HOME/router-backups" verify <id>
arca show system configuration backups "$HOME/router-backups" diff <id>
```

`<id>` には新しい順に表示されたファイル名全体を指定します。世代管理の対象は設定モードでも稼働設定です。権限 `0600` で保存し、ファイル名の SHA256 と設定内容を検証します。書き込み権限がある人はハッシュも変更できるため、用途は偶発的な破損の検出です。新規世代を検証してから古い世代を削除します。既存世代の検証に失敗すると削除を中断し、エラーを返します。一覧と検証はオフラインでも使えます。差分は稼働設定から保存設定への変更を示します。秘密情報の値だけの変更はマスクで見えないことがあります。

対話 CLI で復元する場合は絶対パスを指定します。

```text
configure
restore configuration managed <dir> <id>
run show configuration
compare
commit check
```

未反映の編集を含む候補設定全体が置き換わります。適用前に管理経路とコンソールを確保します。適用前に中止する場合は `discard-changes` を使います。

設定モードでは `run show configuration` で稼働設定を、`show` または `show configuration` で候補設定を表示します。シェルから稼働設定を確認する場合は `arca show configuration` を使います。

### 期限付きで適用する（confirmed commit）

永続 SQLite で直前の稼働設定が履歴にある場合、`commit check` の後に次を実行できます。

```text
commit confirmed 5
show system commit
run show interfaces
run show route
run show configuration | match bgp | count
```

別の端末から管理経路を確認し、変更を残す場合だけ期限内に設定モードで `commit` を単独で実行します。`show system commit` で確定待ちが解消したことを確認してください。分数は 1～65535、省略時は 10 分です。`commit check` は確定しません。確定にはロックと未編集の候補が必要です。確定待ちの間、追加のコミットと手動切り戻しはできません。etcd と NETCONF の confirmed-commit は未対応です。

CLI を終了してもデーモンが UTC の期限を管理します。再起動時も同じ期限を使い、停止中に期限を過ぎた場合は起動時に直前の設定へ戻します。強制切断でセッションのロックが残っても自動切り戻しは動作します。切り戻し後は候補の内容を控えてから `discard-changes` で同期します。期限後も確定待ちならデーモンログを確認してください。適用・保存に失敗すると再試行します。旧版は期限を保持できないため、確定待ちのままダウングレードしないでください。

対話 CLI の `show configuration | display set | except description` は説明行を除外します。`match` と `except` は Go の正規表現を使い、空白や `|` を含む式は二重引用符で囲みます。`display set` は先頭、`count` は末尾に置きます。`show | compare` で差分を確認できます。稼働設定はマスク済みですが、候補には秘密情報が含まれ得ます。

設定モードでは、`run show bgp summary` のように、運用モードの show コマンドをすべて `run show` で実行できます。`run ping 192.0.2.1` と `run traceroute 192.0.2.1` は CLI ホストで実行します（Debian の `iputils-ping` と `traceroute`、上限 35 秒）。宛先は実際の IP アドレスに置き換えます。運用モードでは `ping` と `traceroute` を直接実行できます。Tab で補完し、`run` や `commit` の後で `?` を入力すると候補を確認できます。

### 過去の設定を候補に読み込む

`rollback 1` は 1 世代前の設定で候補全体を置き換えます。`commit` するまで稼働設定は変わりません。未反映の編集は失われます。**v1.7 までの `rollback 1` は即時適用でした。** 当時の `rollback load 1` も引き続き受け付け、`rollback 1` と同じ動作をします。履歴番号は最新を 0 として数え、最大 999 です。

```text
configure
show system commit
rollback 1
show | compare
commit check
```

中止する場合は `rollback 0` で候補を稼働設定に戻します。確定待ちのタイマーは解除されません。適用する場合は、上記の期限付き適用手順を使えます。`commit check` は変更がある場合に最新の復元用履歴を検査し、アドレス変更、インターフェース無効化、静的経路の削除などを警告します。管理端末からの到達性は別途確認してください。

対話 CLI とデーモンがともに v1.5.2 以降の場合、デーモンは gRPC 接続の終了を検知すると、その接続で作成した対話セッションの候補を破棄し、ロックを解放します。SSH の通信断だけでは CLI プロセスが残る場合があります。確定待ちの変更は残るため、再接続時は最初に `show system commit` と稼働設定を確認します。CLI は失敗した操作を自動再送しません。

#### 管理経路の復旧試験

既存の readiness 試験に必要なツールを備えた使い捨ての Debian 検証 VM で、対象 OS 用の開発版 DEB を `pkg` に展開し、ソースツリーから実行します。

```bash
sudo timeout 250 unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/management-recovery-lab.py pkg
```

隔離した VPP・FRR と NETCONF リスナーを使い、`commit confirmed 1` で SSH クライアントへの戻り経路を削除します。接続不能を確認してから確定待ちの間に VPP を再起動し、最初の切り戻しが失敗するまで FRR を停止します。FRR の再起動後に NETCONF で再接続して `get-config` を実行し、稼働設定、SQLite、zebra、Linux、VPP の対象経路を照合します。切り戻し履歴が記録されても管理経路の復旧には時間がかかる場合があります。確認時間には SSH 接続処理と再試行を含みます。

次に、一時的な IPv4 アドレスを追加し、VPP を停止したまま期限を迎えます。初回の失敗後も確定待ちが維持され、VPP 再起動後に一時アドレスが稼働設定・Linux・VPP から消え、管理接続が復旧することを確認します。

2026-12-20 JST に `1.5.2~dev-1`（amd64）で両試験に合格しました。以下は最終試行各 1 回の観測値で、起点は FRR の再起動開始です。正式版の性能保証値ではありません。

| OS | 確定待ちの解消を確認 | NETCONF と経路の照合完了 |
|---|---:|---:|
| Debian 12 | 1.24 秒 | 10.88 秒 |
| Debian 13 | 1.00 秒 | 2.23 秒 |

Debian 12 では切り戻し直後の SSH 接続がタイムアウトした試行もありました。ロック解放は CLI プロセスの強制終了で検証しました。SSH 通信断後も CLI が動き続ける場合の解放時間は未測定です。

#### v1.5.2 正式版パッケージでの再検証

試験スクリプトが停止済み FRR の `.vty` ファイルを起動完了の印と誤認し、zebra の準備前に staticd が起動していました。通常のコミットで切り分けたところ、`show zebra client` で staticd の接続を初めて確認できたのは、FRR 起動開始から Debian 12 で 10.02～10.06 秒、13 で 1.05～1.10 秒後でした（各 2 回）。これは [FRR 8.4.4](https://github.com/FRRouting/frr/blob/frr-8.4.4/lib/zclient.c) と [10.3](https://github.com/FRRouting/frr/blob/frr-10.3/lib/zclient.c) の初回再接続待ち時間と一致します。

各 VTY への接続と zebra のコマンド応答を待つように試験手順を修正しました。上記のコマンド末尾に `--route-cycles 5` を付けると、期限切れ試験に代えて通常のコミットで経路の削除・FRR 再起動・再設定を繰り返します。出力は起動開始から各条件を確認するまでのミリ秒です。経路と隣接情報の照合後に NETCONF を試すため、最短の通信断時間は測れません。

v1.5.2 正式 DEB のまま各 5 回実行し、NETCONF 確認まで Debian 12 で 582.7～593.7 ms、13 で 457.5～501.5 ms でした。試験用の起動順序だけを変更しており、実運用の systemd 管理下での短縮効果は未検証です。

元の期限切れ試験も各 1 回再実行しました。FRR 起動開始から確定待ちの解消まで Debian 12 / 13 で 1.26 / 1.23 秒、NETCONF と経路の照合完了まで 1.47 / 1.42 秒でした。VPP 停止中の期限切れでも、再起動後に切り戻しと管理接続の復旧を確認しました。

同じ隔離環境で `recovery-load-lab.py` に `--cycles 5 --period 10 --receive-buffer 4194304 --check-recovery-metrics` を指定しました。別途 `readiness-lab.py --restarts --router-links` で計画再起動を各 1 回実施しました。

| 最大観測値（ms） | Debian 12 | Debian 13 | 目標上限 |
|---|---:|---:|---:|
| API 無応答検出 | 71.88 | 50.86 | 100 |
| 強制終了指示から対象 PID の終了ログ確認 | 14.62 | 18.84 | 100 |
| API ソケット交換直前から設定復元確認 | 259.73 | 233.71 | 500 |
| 負荷試験中の UDP 受信間隔 | 685.65 | 626.62 | 1,000 |
| VPP 計画再起動時の ping 応答間隔 | 668.01 | 603.35 | 1,000 |

検出・復元時間は観測処理を含む上限です。`--replay --require-targets` は新しい記録の `exit_detection_upper_ms` も判定します。旧記録では終了検出は未測定です。通常区間の UDP 欠損は両 OS でゼロ、障害区間を含む欠損は 30,770 / 28,339 件でした。計画再起動での ping 欠損は VPP が 27 / 24 件、FRR と routerd は両 OS ともゼロでした。

### 日次バックアップ（任意）

既定の Unix ソケット用の例を同梱します。内容を確認してから有効化してください。`arca-router` ユーザーで `/var/lib/arca-router-backups` に 30 世代保存します。閲覧・復元も同じユーザーで行います。TCP/mTLS を使用する場合は接続オプションとサービスの通信制限を先に調整してください。

```sh
sudo install -m 0644 /usr/share/arca-router/examples/arca-backup.service /usr/share/arca-router/examples/arca-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start arca-backup.service
sudo systemctl enable --now arca-backup.timer
sudo journalctl -u arca-backup.service
```

## gRPC サーバー証明書の更新

`show security certificates` は手元のファイル内の証明書一覧を表示します。インポート時は鍵の権限（`0600`）、鍵との一致、有効期間、証明書チェーン、サーバー用途、DNS 名または IP を検証します。デーモンの実行ユーザーで専用ディレクトリを使い、実際のサーバー名とサーバー証明書用の信頼ルートを指定します。出力は `0600` で新規作成し、上書きしません。

```sh
arca show security certificates chain.pem detail
arca request security certificate import chain.pem key.pem server-ca.pem router.example.org next.pem
arca show security certificates next.pem detail
```

初回は `next.pem` を `active.pem` に移動します。既存の mTLS の `--grpc-listen`、`--grpc-client-ca`、`--grpc-client-role` を維持し、次を指定して一度再起動します。

```text
--grpc-tls-cert=/etc/arca-router/tls/active.pem
--grpc-tls-key=/etc/arca-router/tls/active.pem
--grpc-server-ca=/etc/arca-router/tls/server-ca.pem
--grpc-server-name=router.example.org
```

更新時は次の `next.pem` を作成し、正常なファイルを非公開の場所に退避してから同じディレクトリ内で `mv -T next.pem active.pem` を実行します。10 秒ごとに交換を確認し、検証成功後の新規接続から切り替わります。既存接続は維持します。検証失敗時は直前の証明書をメモリ上に保持します。起動時は不正なファイルを拒否するため、再起動前に正常なファイルへ戻してください。更新後は新しい接続で確認します。クライアント CA と etcd の認証情報の変更には再起動が必要です。

Prometheus 有効時は TCP リスナーの `arca_router_grpc_certificate_not_after_seconds` で使用中のリーフ証明書の期限（Unix 秒）を確認できます。`arca_router_grpc_certificate_reload_failed` は自動再読込有効時のみ出力します。同梱の任意ルールでは期限まで 30 日以内（期限切れを含む）を警告、再読込失敗を重大として、各 1 分継続で通知します。

## 検証結果

Debian 12・13 amd64、VPP 26.10 の隔離環境で開発版 DEB を `scripts/backup-certificate-lab.py` で試験しました。3 回保存して 2 世代を保持し、整合性検証、差分、候補設定への復元、`commit check` に合格しました。不正な更新後は元の証明書、正常な更新後は新しい証明書で mTLS 接続でき、デーモンは稼働を継続しました。追加ルールは `promtool`、ユニット例は `systemd-analyze verify` で検証しました。日次タイマーは有効化していません。
