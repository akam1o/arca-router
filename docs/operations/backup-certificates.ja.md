# 設定バックアップと証明書管理（v1.5）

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

### 期限付きで適用する（v1.5.1）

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

設定モードでは `run show bgp summary`、`run show ospf neighbor`、`run show vrrp` も使えます。`run ping 192.0.2.1` と `run traceroute 192.0.2.1` は CLI ホストで実行します（Debian の `iputils-ping` と `traceroute`、上限 35 秒）。宛先は実際の IP アドレスに置き換えます。Tab で補完し、`run ?` や `commit ?` を入力して Enter で候補を確認します。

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
