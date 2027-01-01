# Changelog

## v1.8.2 - Package upgrade lab for v1.8 (current)

Debian 12/13 amd64 with VPP 26.10. The router and the CLI behave as in v1.8.1. Only the lab scripts and documents changed.

- **Lab:** `scripts/package-upgrade-report.py` rejected every v1.8 package. It now accepts v1.7.0 and v1.8.x as upgrade sources and v1.8 builds as candidates.
- From v1.6.x or v1.7.0 to v1.8, the guest starts with a statement that v1.8 renamed. It checks that the upgraded daemon exports the statement in the Junos MX hierarchy and that restoring the old export gives the same text. [Procedure](docs/development/scale-and-recovery-labs.md#test-debian-package-scripts-and-systemd)
- **Known limits:** The lab has still not been run against a v1.8 package, so the guest script changes are untested. The v1.6.x and v1.7.x upgrade sources in `show compatibility` still rest on automated tests.

### v1.8.2 日本語 — パッケージ更新試験の v1.8 対応

Debian 12・13 amd64、VPP 26.10 に対応します。ルーターと CLI の動作は v1.8.1 と同じです。変更したのは試験用スクリプトと文書だけです。

- **試験:** `scripts/package-upgrade-report.py` は v1.8 のパッケージをすべて拒否していました。更新元として v1.7.0 と v1.8.x、更新先として v1.8 系を受け付けます。
- v1.6.x・v1.7.0 から v1.8 への更新では、v1.8 で改名したステートメントをゲストの初期設定に加えます。更新後のデーモンがそれを Junos MX の階層で書き出すこと、更新前の書き出しを復元しても同じ内容になることを確認します。[手順](docs/development/scale-and-recovery-labs.ja.md#debian-のパッケージスクリプトと-systemd-を検証する)
- **既知の制約:** この試験は v1.8 のパッケージではまだ実施していないため、ゲスト側スクリプトの変更は未検証です。`show compatibility` の更新元 v1.6.x・v1.7.x は、引き続き自動テストに基づきます。

## v1.8.1 - Compatibility policy for v1.8

Debian 12/13 amd64 with VPP 26.10. Configuration, APIs and the datastore are unchanged from v1.8.0.

- **Fixed:** `show compatibility` and `check upgrade` still reported the v1.6.x policy, with direct upgrade sources ending at v1.5.2. They now report v1.8.x and list v1.6.x and v1.7.x as direct upgrade sources.
- Both commands print a downgrade note: v1.7.x and older cannot read a configuration committed by v1.8.0 or later, so restore the pre-upgrade datastore backup before downgrading.
- **Known limits:** The v1.6.x and v1.7.x entries rest on automated tests, not on the package upgrade lab, which has not been run against a v1.8 package. The datastore format is the same as in v1.7.0, and a unit test reads a configuration stored by v1.7.0. [Compatibility policy](docs/operations/compatibility.md)

### v1.8.1 日本語 — v1.8 の互換性ポリシーの表示を修正

Debian 12・13 amd64、VPP 26.10 に対応します。設定、API、データストアは v1.8.0 から変更していません。

- **修正:** `show compatibility` と `check upgrade` が v1.6.x のポリシーを表示し、直接更新できる版の一覧も v1.5.2 で止まっていました。v1.8.x のポリシーを表示し、直接更新できる版に v1.6.x と v1.7.x を加えました。
- 両コマンドに切り戻しの注意を追加しました。v1.7.x 以前は v1.8.0 以降でコミットした設定を読み込めないため、切り戻す前に、更新前のデータストアのバックアップを復元してください。
- **既知の制約:** v1.6.x と v1.7.x の記載は自動テストに基づきます。パッケージ更新の実機試験は v1.8 のパッケージでは実施していません。データストアの形式は v1.7.0 と同じで、v1.7.0 が保存した設定を読み込む単体テストがあります。[互換性ポリシー](docs/operations/compatibility.md)

## v1.8.0 - Junos MX command alignment

Debian 12/13 amd64 with VPP 26.10. SQLite schema 3, the Web API and the NETCONF XML/YANG model are unchanged. The gRPC API is unchanged except for the deprecation below.

- **`rollback N` now loads revision N into the candidate, as in Junos.** The running configuration changes only on `commit`. Up to v1.7 it applied immediately for N > 0: scripts must add `commit`. `rollback` and `rollback 0` discard edits. `rollback load N` remains as an alias.
- **Configuration statements follow the Junos MX hierarchy.** `show configuration`, diffs, backups and exports use the new statements. The earlier statements are still accepted by `set`, `delete`, restore and stored configurations, and are rewritten on input. [Statement table](SPEC.md#syntax-compatibility)
  - Users: `system login user <name> class <super-user|operator|read-only>` and `authentication <encrypted-password|plain-text-password|ssh-ed25519|ssh-ecdsa|ssh-rsa>`. `plain-text-password` prompts without echo. Passwords are hashed when entered, so the candidate never holds clear text. `encrypted-password` accepts only a hash; use `plain-text-password-value` for clear text in scripts and the Web editor.
  - Services: `system services netconf ssh` and top-level `snmp`, enabled by presence, with `disable` to stop them without removing the settings.
  - Static routes: `next-hop`, `preference` and `bfd-liveness-detection` are separate statements, so setting one keeps the others. The earlier one-line form still replaces the whole route.
  - Also renamed: `gigether-options 802.3ad`, `bfd-liveness-detection` on BGP neighbors and OSPF interfaces, `class-of-service forwarding-classes class <name> queue-num` and `traffic-control-profiles`.
  - Junos forms of statements that keep an arca-router form are accepted too: `system max-configuration-rollbacks`, `routing-options validation group … session … port …`, `routing-options rib inet.0|inet6.0 static route`, `interfaces … family iso address` and `firewall filter` without a family. They are stored in the arca-router form. [Table and limits](SPEC.md#junos-statement-forms)
- **CLI:** `edit`, `up` and `top` move by complete hierarchy level with the `[edit …]` banner on its own line. Tab, `?` and unambiguous abbreviations use one grammar. `show configuration <path>` shows one level. `ping` and `traceroute` run in operational mode.
- **One-shot commands:** `arca sh int` and other unambiguous abbreviations work from the command line, as in the interactive shell. `arca show history [N]` is new. The shell and the command line now run the same show code, so usage errors exit with 2 and other failures with 1 for every show command.
- **Operational commands:** The Junos names `show bgp neighbor`, `show bfd session`, `show interfaces terse`, `show route table inet.0`, `show route instance`, `show route receive-protocol bgp`, `show route advertising-protocol bgp` and `show system rollback` run the existing commands. Output layouts are unchanged. Added `show version`, `show system uptime` and `show bgp neighbor <ip> advertised-routes`. `run show` accepts every operational show command. [Command table](SPEC.md#junos-command-names)
- **Deprecated:** the gRPC `ConfigService.Rollback` RPC, which applies a rollback at once. The CLI no longer calls it. It still works and logs a warning, and will be removed in a later minor release. Use `GetCommit` and `ReplaceCandidate`, then `Commit`.
- **Removed:** the unused `Session` type and `ParseSetCommand` in the Go package `pkg/cli`. No command changes.
- **Fixed:** the daemon version and uptime in gRPC system information and the `/system` telemetry path were always `unknown` and 0. `show bgp n` is no longer ambiguous between `neighbor` and `neighbors`. Class-of-service errors from the VPP backend name the current statements.
- **Upgrade notes:** v1.7 and earlier cannot read a configuration committed by v1.8.0. Back up SQLite before upgrading and restore that backup to downgrade. Upgrade every node that shares a datastore together. Validation messages name the new statements. The earlier statements are not offered by completion.

### v1.8.0 日本語 — Junos MX とのコマンド体系の統一

Debian 12・13 amd64、VPP 26.10 に対応します。SQLite スキーマ 3、Web API、NETCONF の XML・YANG モデルは変更していません。gRPC API の変更は、下記の廃止予定の指定だけです。

- **`rollback N` は Junos と同じく、N 世代前の設定を候補に読み込みます。** 稼働設定は `commit` するまで変わりません。v1.7 までは N > 0 で即時適用だったため、スクリプトには `commit` の追加が必要です。`rollback` と `rollback 0` は編集を破棄します。`rollback load N` は別名として残しています。
- **設定ステートメントを Junos MX の階層に合わせました。** `show configuration`、差分、バックアップ、エクスポートは新しい書き方で出力します。以前の書き方も `set`、`delete`、復元、保存済みの設定で引き続き受け付け、入力時に書き換えます。[対応表](SPEC.ja.md#syntax-compatibility)
  - ユーザー: `system login user <name> class <super-user|operator|read-only>` と `authentication <encrypted-password|plain-text-password|ssh-ed25519|ssh-ecdsa|ssh-rsa>`。`plain-text-password` はエコーなしで入力を求めます。パスワードは入力時にハッシュ化するため、候補に平文は残りません。`encrypted-password` はハッシュのみを受け付けます。スクリプトや Web エディターで平文を渡す場合は `plain-text-password-value` を使います。
  - サービス: `system services netconf ssh` と最上位の `snmp` は、記述があれば有効になります。設定を残したまま停止するには `disable` を指定します。
  - 静的経路: `next-hop`、`preference`、`bfd-liveness-detection` は独立したステートメントで、1 つを設定しても他は残ります。以前の 1 行形式は従来どおり経路全体を置き換えます。
  - そのほかの名称変更: `gigether-options 802.3ad`、BGP ネイバーと OSPF インターフェースの `bfd-liveness-detection`、`class-of-service forwarding-classes class <name> queue-num`、`traffic-control-profiles`。
  - arca-router の書き方を残したステートメントも、Junos の書き方で入力できます。対象は `system max-configuration-rollbacks`、`routing-options validation group … session … port …`、`routing-options rib inet.0|inet6.0 static route`、`interfaces … family iso address`、ファミリーを省いた `firewall filter` です。保存と表示は arca-router の書き方になります。[対応表と制限](SPEC.ja.md#junos-statement-forms)
- **CLI:** `edit`、`up`、`top` は階層単位で移動し、`[edit …]` を別の行に表示します。Tab、`?`、一意な省略入力は同じ文法を使います。`show configuration <path>` は指定した階層だけを表示します。`ping` と `traceroute` は運用モードで実行できます。
- **単発実行:** `arca sh int` のような一意な省略入力が、対話シェルと同じくコマンドラインからも使えます。`arca show history [N]` を追加しました。対話シェルと単発実行で show の処理を共通化したため、どの show コマンドでも、使い方の誤りは終了コード 2、それ以外の失敗は 1 になります。
- **運用コマンド:** Junos のコマンド名 `show bgp neighbor`、`show bfd session`、`show interfaces terse`、`show route table inet.0`、`show route instance`、`show route receive-protocol bgp`、`show route advertising-protocol bgp`、`show system rollback` で、既存のコマンドを実行できます。出力形式は変わりません。`show version`、`show system uptime`、`show bgp neighbor <ip> advertised-routes` を追加しました。`run show` は運用モードの show コマンドをすべて受け付けます。[対応表](SPEC.ja.md#junos-command-names)
- **廃止予定:** 即時にロールバックを適用する gRPC の `ConfigService.Rollback` RPC。CLI からは呼ばなくなりました。現在も動作しますが、呼び出すと警告をログに出します。今後のマイナーリリースで削除します。代わりに `GetCommit` と `ReplaceCandidate` で候補に読み込み、`Commit` してください。
- **削除:** Go パッケージ `pkg/cli` の、使われていなかった `Session` 型と `ParseSetCommand`。コマンドの動作は変わりません。
- **修正:** gRPC のシステム情報と `/system` テレメトリーで、デーモンのバージョンが常に `unknown`、稼働時間が常に 0 になっていました。`show bgp n` が `neighbor` と `neighbors` のどちらにも一致して曖昧になることはなくなりました。VPP バックエンドが返す class-of-service のエラーは、現在のステートメント名で表示します。
- **更新時の注意:** v1.7 以前は、v1.8.0 でコミットした設定を読み込めません。更新前に SQLite をバックアップし、切り戻す場合はそのバックアップを復元してください。データストアを共有するノードは同時に更新してください。検証エラーの文言は新しいステートメント名になります。以前の書き方は補完候補に出ません。

## v1.7.0 - Route monitoring and Prometheus efficiency

Debian 12/13 amd64 with VPP 26.10. Existing configuration, APIs, metric names and forwarding defaults are unchanged.

- With `--route-watch`, Prometheus now reports covering prefix availability and agreement across zebra, Linux and VPP. It also reports zebra process changes and drops on a matching Netlink socket. Socket ownership is unverified. These checks do not repair routes.
- A dual-stack route-watch benchmark reduced memory allocated per scrape from 144,953 to 31,545 bytes (78%).
- **Known limits:** In the final 500k-route guest comparison, no run met the eight-second initial reply target. With the default 16 MiB VPP receive capacity, four of five Debian 13 runs lost notifications and replaced a socket. The tests used extra zebra capacity and link checks. Loss-free recovery at packaged defaults remains unverified. The experimental 32 MiB guest setting is not enabled. [Test results](docs/development/scale-and-recovery-labs.md#compare-vpp-receive-capacity-after-fixing-guest-mac-addresses)
- Verify the `.deb` against `SHA256SUMS` and back up SQLite before upgrading. Upgrades from v1.6.x retain schema 3. For earlier versions, follow the [migration and rollback procedure](docs/operations/maintenance.md#sqlite-startup). Downgrading across the schema change requires the pre-upgrade database.

### v1.7.0 日本語 — 経路監視の拡充と Prometheus のメモリ割り当て削減

Debian 12・13 amd64、VPP 26.10 に対応します。既存の設定、API、メトリクス名、転送の既定値は維持します。

- `--route-watch` 有効時に、宛先を含むプレフィックスの取得可否と zebra・Linux・VPP 間の一致状況、zebra のプロセス交代、Netlink ソケット候補の通知欠落を Prometheus で確認できます。ソケットの所有者は未確認です。経路の自動修復は行いません。
- IPv4・IPv6 経路監視のベンチマークで、メトリクス取得 1 回あたりのメモリ割り当てを 144,953 バイトから 31,545 バイトに削減しました（約 78%）。
- **既知の制約：** 50 万経路の最終ゲスト比較では初回応答の 8 秒目標は未達です。VPP 既定の実効 16 MiB では Debian 13 の 5 回中 4 回で通知欠落とソケット交換を観測しました。試験では zebra 受信容量の増量とリンク整合性待機を併用しており、配布時の既定設定で通知欠落なく復旧できることは未確認です。試験用の実効 32 MiB 設定は適用していません。[試験結果](docs/development/scale-and-recovery-labs.ja.md#ゲストの-mac-修正後に-vpp-受信容量を比較する)
- 更新前に対象の `.deb` を `SHA256SUMS` で検証し、SQLite をバックアップしてください。v1.6.x からの更新ではスキーマ 3 を維持します。それ以前の版からは[移行・復旧手順](docs/operations/maintenance.ja.md#sqlite-startup)を確認してください。旧スキーマへの切り戻しには移行前の DB が必要です。

## v1.6.0 - SQLite migration and configuration history

- **Before first start:** save and verify a full SQLite backup, stop all database clients and allow at least 3× the source size free for schema 2 or 4× for schema 1, plus WAL headroom. Startup automatically rebuilds recognized databases as schema 3. **Downgrade requires the pre-upgrade database.** [Upgrade and recovery](docs/operations/maintenance.md#sqlite-startup)
- **History defaults to 100 revisions including current.** To keep all revisions, set `--datastore-max-configurations=0` before starting. Otherwise configure `set system configuration-database max-configurations N` (0–10,000). A startup override takes precedence. Confirmed commits suspend pruning.
- SQLite stores one copy of each revision and reclaims space incrementally. Inspect storage and maintenance with `arca show system database` and Prometheus. Large static-route configurations load faster. Supports direct upgrades from v1.5.2 on Debian 12/13 amd64 with VPP 26.10.

### v1.6.0 日本語

- **初回起動前に** SQLite の完全バックアップを取得・検証し、全 DB クライアントを停止してください。空き容量はスキーマ 2 で元 DB の 3 倍、スキーマ 1 で 4 倍以上を目安に、WAL の分も確保します。起動時にスキーマ 3 へ自動移行します。**旧版への切り戻しには移行前の DB が必要です。** [更新・復旧手順](docs/operations/maintenance.ja.md#sqlite-startup)
- **既定の保持数は現在を含む 100 世代です。** 全履歴を残す場合は起動前に `--datastore-max-configurations=0` を指定してください。設定コマンドは `set system configuration-database max-configurations N`（0～10,000）で、起動オプションが優先されます。確認待ち中は履歴削除を停止します。
- 設定本文の二重保存を解消し、空き領域を段階的に回収します。`arca show system database` と Prometheus で稼働状況を確認できます。大量の静的経路を含む設定の読み込みも高速化しました。Debian 12・13 amd64、VPP 26.10 に対応し、v1.5.2 から直接更新できます。

## v1.5.2 - Candidate locks and management recovery

- Upgrade both the CLI and daemon to release interactive candidate locks when the gRPC connection closes. Pending confirmation timers survive disconnects.
- `rollback load 1` replaces the candidate with the previous revision for review. **`rollback 1` still applies immediately.** `rollback 0` discards edits. `commit check` warns about management access risks, rollback archive issues and pending confirmation.
- Direct upgrades include v1.5.1. Debian 12/13 amd64, VPP 26.10 and SQLite schema 2 remain supported. In the development package test, NETCONF and route verification completed 10.88 s after FRR restart began on Debian 12 and 2.23 s on Debian 13. The cause of the difference remains open. [Recovery tests and procedures](docs/operations/backup-certificates.md)

### v1.5.2 日本語

- CLI とデーモンの両方を更新すると、gRPC 接続終了時に対話セッションの候補設定ロックを解放します。確定待ちのタイマーは切断後も維持します。
- `rollback load 1` で前の世代を候補に読み込んで確認できます。**従来の `rollback 1` は即時適用です。** `rollback 0` は編集を破棄します。`commit check` に管理経路への影響、復元履歴の問題、確定待ちの警告を追加しました。
- v1.5.1 から直接更新できます。Debian 12・13 amd64、VPP 26.10、SQLite スキーマ 2 を維持します。開発版での FRR 再起動開始から NETCONF と経路の照合完了までは Debian 12 で 10.88 秒、13 で 2.23 秒でした。差の原因は未特定です。[復旧試験と運用手順](docs/operations/backup-certificates.ja.md)

## v1.5.1 - CLI filters and confirmed commits

- Use `commit confirmed [minutes]` on persistent SQLite to roll back automatically unless you enter `commit` (default 10 minutes). Check the deadline with `show system commit`. The deadline survives disconnects and daemon restarts. **Confirm or let rollback finish before downgrading.** etcd and NETCONF confirmed-commit are unsupported.
- Filter interactive configuration output with `display set`, `match`, `except` and `count`. Use `run show` while editing. `run ping` and `run traceroute` execute on the CLI host.
- Direct upgrades include v1.5.0. Debian 12/13 amd64, VPP 26.10 and SQLite schema 2 remain supported. [Operations guide](docs/operations/backup-certificates.md)

### v1.5.1 日本語

- 永続 SQLite で `commit confirmed [分]` に対応しました。期限内に `commit` で確定しなければ自動で切り戻します（既定 10 分）。`show system commit` で期限を確認できます。切断・デーモン再起動後も期限を保持します。**旧版に戻す前に確定または切り戻しを完了してください。** etcd と NETCONF の confirmed-commit は未対応です。
- 対話 CLI で `display set`、`match`、`except`、`count` が使えます。編集中の `run show` を拡張しました。`run ping` と `run traceroute` は CLI ホストで実行します。
- 直接更新元に v1.5.0 を追加しました。Debian 12・13 amd64、VPP 26.10、SQLite スキーマ 2 を維持します。[運用手順](docs/operations/backup-certificates.ja.md)

## v1.5.0 - Configuration backups and certificate management

- Save, verify, compare and retain running configuration backups. Restore into the candidate and review before committing. **Backups contain plaintext secrets.** The daily systemd timer is opt-in.
- Use `run show configuration` in configuration mode to inspect the running configuration without leaving your edit session.
- Inspect PEM certificates and stage verified gRPC server identities. Opt-in rotation keeps the active identity on reload failure. Two optional Prometheus alerts cover expiry and reload failures.
- Debian 12/13 amd64, VPP 26.10 and SQLite schema 2 remain supported. Direct upgrade preflight includes v1.4.x. [Setup and recovery](docs/operations/backup-certificates.md).

### v1.5.0 日本語

- 稼働設定の世代管理、整合性検証、差分表示、候補設定への復元に対応しました。**バックアップは秘密情報を含む平文です。** 日次 systemd タイマーは任意で有効化できます。
- 設定モードのまま `run show configuration` で稼働設定を確認できます。
- PEM 証明書の表示、gRPC サーバー証明書の検証と更新に対応しました。自動再読込は任意で、更新失敗時は直前の証明書を維持します。期限と再読込失敗の Prometheus アラートを追加しました。
- Debian 12・13 amd64、VPP 26.10、SQLite スキーマ 2 を維持し、直接更新元に v1.4.x を含めました。[設定・復旧手順](docs/operations/backup-certificates.ja.md)

## v1.4.1 - Grafana status corrections

- Dashboard revision 5 displays `Disabled` for inactive etcd sync and `Not configured` for inactive HA and CoS. Related panels stay together. Export local edits before reimporting `/usr/share/arca-router/grafana/arca-routerd-dashboard.json` with the same UID.
- Include v1.4.0 in upgrade preflight. No changes to forwarding, metric names or types, APIs or SQLite schema 2. [Monitoring overhead, dashboard and webhook tests](docs/development/v1.4-monitoring.md).

### v1.4.1 日本語

- Grafana 第 5 版で etcd 同期無効時は `Disabled`、HA・CoS 未設定時は `Not configured` と表示し、関連パネルの配置を修正しました。独自の変更を保存してから、同じ UID の `/usr/share/arca-router/grafana/arca-routerd-dashboard.json` を再インポートしてください。
- 更新元に v1.4.0 を追加しました。転送処理、メトリクス名・型、API、SQLite スキーマ 2 に変更はありません。[監視負荷・実画面・通知配送の検証結果](docs/development/v1.4-monitoring.ja.md)

## v1.4.0 - Observability and diagnostics

- Track VPP failures and configuration replay, VRRP role changes and BGP unicast peers and received prefixes by family. Prometheus remains opt-in. Scrapes use cached observations.
- Ship seven optional Prometheus alerts and 12 additional Grafana panels. See the [monitoring guide](docs/operations/observability.md).
- Run `arca collect diagnostics incident.json` locally to save a private report, with `metrics-port <port>` for optional loopback metrics. Partial reports retain successful results.
- Include v1.3.x in direct upgrade preflight. Debian 12/13 amd64, VPP 26.10 and SQLite schema 2 remain supported. [Validation and limits](docs/development/v1.4-monitoring.md): monitoring overhead, Grafana rendering and Alertmanager delivery remain unverified.

### v1.4.0 日本語

- VPP 障害と設定復元、VRRP 役割遷移、IPv4・IPv6 別の BGP ユニキャストピア数と受信経路数を監視できます。Prometheus は既定で無効です。収集時はキャッシュを参照します。
- Prometheus アラート 7 件を同梱し、Grafana に 12 パネルを追加しました。[監視ガイド](docs/operations/observability.md)
- `arca collect diagnostics incident.json` で権限 `0600` の診断資料を保存できます。`metrics-port <port>` でローカルの監視値を追加でき、一部取得失敗時も取得済みの情報を残します。
- 直接更新元に v1.3.x を追加しました。Debian 12・13 amd64、VPP 26.10、SQLite スキーマ 2 を維持します。監視の有無による負荷差、Grafana 実画面、Alertmanager の通知配送は未検証です。[検証結果と制約](docs/development/v1.4-monitoring.ja.md)

## v1.3.0 - HA and recovery

- Track link, BFD and route failures per router with `--vrrp-track`. Delay re-entry after recovery and preserve administrative shutdown. Improve IPv6 VRRP forwarding and neighbor discovery on AF_PACKET. BGP advertisement timers are unchanged.
- Detect VPP exits and API stalls, use staged reconnect delays, verify the replacement PID and roll back partial LCP replay. `--recovery-neighbors` probes selected directly connected neighbors.
- Accept v1.2.x in upgrade preflight. Restore verified SQLite snapshots to new offline paths with `backup-sqlite.py --restore`. SQLite schema 2 and VPP 26.10 remain supported.
- [Candidate results and limits](docs/operations/readiness.md): the 500 ms HA target was not consistently met for BFD-triggered failover.

### v1.3.0 日本語

- `--vrrp-track` で装置ごとにリンク・BFD・経路を監視し、復帰待機と管理者による停止を尊重します。AF_PACKET の IPv6 VRRP 転送・近隣探索を改善しました。BGP 広告間隔は変更していません。
- VPP の終了・API 無応答を検出し、段階的に再接続します。新 PID を照合し、LCP 復元の途中失敗時は切り戻します。`--recovery-neighbors` で直接接続先の再学習を促せます。
- 更新前検査に v1.2.x を追加し、`backup-sqlite.py --restore` で検証済みバックアップをオフラインの新規パスに復元できます。SQLite スキーマ 2、VPP 26.10 を維持します。BFD 連携時の 500 ms 目標は一部未達です。[候補版の検証結果と制約](docs/operations/readiness.ja.md)

## v1.2.1 - VPP recovery after socket replacement

- Limit the old connection probe to 50 ms on API socket replacement. Recheck the PID after reconnecting and log time from first observing the new PID through successful configuration replay, including retries.
- The [roadmap](ROADMAP.md) and [日本語版](ROADMAP.ja.md) target 500 ms each for HA failover and configuration recovery after API availability, and a one-second maximum reply gap for single-instance VPP restarts. These are targets, not measured improvements.

## v1.2.0 - Dual-stack BGP scale validation

- Extend the BGP lab and replay checks to 100,000 prefixes per address family. Verify both sessions, all zebra, Linux and VPP paths, continuous probes, Netlink counters and full withdrawal. Capture upgrade probe timing and VPP service continuity.
- Integrated candidate `fbdddd3` passed staged growth on Debian 12 and 13 with a 16 MiB effective socket. Above 10,000, each step added 5,000 prefixes per family. This is not a single-burst or physical NIC guarantee. See [results and limitations](docs/operations/readiness.md) and [日本語の検証結果](docs/operations/readiness.ja.md).
- Include v1.1.x in the upgrade preflight policy. Keep SQLite schema 2 and VPP 26.10. The VPP restart target of 500 ms remains unmet.

## v1.1.0 - VRRP timing and VPP restart recovery

- Configure `advertisement-interval-ms` on both VRRPv3 peers via CLI or NETCONF. Subsecond settings enable 500 ms role refresh. Restore the previous configuration and database when reverting to v1.0.x.
- Detect VPP API socket replacement and check the process ID before replaying the running configuration. This shortens recovery but does not provide hitless restart.
- In integrated candidate `fbdddd3`, six virtual VRRP failovers resumed forwarding in 399–798 ms. **All 24 VPP restarts missed the 500 ms target**, including the reduced-plugin profile. Physical NICs were not tested.

## v1.0.1 - Bulk routing and datastore timeout fixes

- Raise the Debian VPP startup floor for `net.core.rmem_max` from 4 to 8 MiB to reduce Netlink loss during bulk route changes. Higher values are preserved. Installation does not restart VPP. Schedule a restart to apply the new floor and verify the [effective socket size](docs/getting-started/vpp-setup-debian.md#netlink-buffer-sizing).
- Report wrapped etcd 3.4 deadline failures as HTTP 504 instead of HTTP 500 without exposing backend errors. SQLite schema 2 and VPP 26.10 are unchanged.

## v1.0.0 - Debian production readiness

- **Release scope**: Debian 12 and 13 amd64, VPP 26.10, SQLite schema 2. See the [release evidence](docs/operations/readiness.md) and [日本語の検証結果](docs/operations/readiness.ja.md) for candidate hashes and per-OS results.
- **Large commits**: allow 90 seconds to write the HTTP response after authentication and commit request parsing. Route watches account for VPP adjacency host routes on the matching connected interface.
- **Scale and recovery**: candidate `0931548` passed three upgrade/rollback and 10,000-static-route trials per OS. Staged BGP tests reached 25,000 prefixes per address family. This is not a capacity guarantee. A larger single jump failed on an earlier build. VPP restarts interrupted traffic; physical NICs remain untested.

- **Route diagnostics**: optional `arca-routerd --route-watch` compares selected destination prefixes across zebra, Linux and VPP, with incident and recovery times in `arca show lcp`, gRPC and Prometheus.

- **Multi-endpoint etcd**: check each configured endpoint with a linearizable count-only read of the running key at startup and every two seconds. When at least one succeeds, use the responsive endpoints for subsequent operations. Keep probing excluded members for recovery. This does not replay failed commits. See the [partition lab](docs/development/scale-and-recovery-labs.md#test-etcd-partitions-with-bidirectional-traffic).

- **Debian packaging**: before VPP starts, the systemd drop-in raises the host `net.core.rmem_max` ceiling to 4 MiB if lower. It preserves higher limits and does not restart VPP during installation. See [sizing and opt-out](docs/getting-started/vpp-setup-debian.md#netlink-buffer-sizing).
- **Route notifications**: `arca show lcp` and [Prometheus](docs/operations/observability.md#route-notifications) report VPP Netlink socket changes and observed drops separately. The gRPC `GetLCPReconciliation` response gains an optional `netlink` field.

- **Platform support**: v1.0 targets Debian 12 and 13 (amd64) only. EL9, EL10 and Ubuntu 24.04 packages end with the v0.x line. Plan a separate Debian installation when migrating from those systems.

- **Upgrade policy**: v1.0 adds v0.20.x to the preflighted direct upgrade sources. SQLite remains at schema 2 and VPP at 26.10. Keep the previous packages and a matching datastore backup for rollback.
- **CLI**: `arca version` and `arca help` now work while the daemon is stopped.
- **Interactive history**: command recall is session-only. The CLI no longer reads or writes `/tmp/.arca-history`. Review any existing file as sensitive data.
- **Configuration backups**: publish a completed, synced file without overwriting an existing entry. The destination must support hard links. `arca check upgrade backup` checks this requirement. Exports with redacted secrets are rejected.
- **SQLite rollback**: `scripts/backup-sqlite.py` saves a standalone snapshot including committed WAL changes and checks the running configuration against commit history before publication. Use `--verify` to check an offline copy against the saved JSON manifest. See the [backup procedure](docs/operations/maintenance.md#save-the-sqlite-database).
- **Upgrade preflight**: `arca check upgrade` flags the FRR daemons, [VPP last-label fix](docs/operations/compatibility.md#mpls-prerequisite) and SR-MPLS plugin needed by the running core configuration.
  Local checks validate package file types and binary execute bits. TCP clients skip local package checks and direct operators to the router.
  Preflight also compares live telemetry schemas with the target CLI and checks local VPP `ip6-punt` order for IPv6 output filters in running and latest rollback configurations. TCP clients retain manual guidance.
  Local checks warn when `net.core.rmem_max` limits [Netlink buffer sizing](docs/getting-started/vpp-setup-debian.md#netlink-buffer-sizing) for large route changes.
- **IPv4 VRRP on AF_PACKET**: register the virtual MAC in VPP and mirror ARP requests for the virtual IP to the LCP parent. Before upgrading, run the target CLI's `arca check upgrade` and review [the host settings](docs/configuration/routing.md#vrrp) on both routers. An incompatible `arp_ignore` setting prevents applying the group.
- **NETCONF**: return a successful SSH exit status after `close-session` without disconnecting other channels. Avoid rehashing disabled passwords for unchanged key-only users on unrelated commits.
- **Monitoring**: expose live Go heap bytes, completed collections and goroutine count in [Prometheus](docs/operations/observability.md#prometheus).
- **Validation**: added [upgrade, recovery, resource and HA tests](docs/operations/maintenance.md)
  and [dual-stack IRB isolation and recovery checks](docs/development/vxlan-lab.md#overlapping-vrfs-during-a-daemon-crash).

## v0.20.0 - Path Diagnostics and Optimization

- **Path measurements**: `monitor twamp` measures RTT, jitter and loss from the CLI host to a provisioned TWAMP Light reflector. Compare two paths with three consecutive wins and a 30-second hold-down. Recommendations do not change forwarding.
- **Forwarding diagnostics**: `show forwarding-path source <ip> destination <ip>` compares FRR and VPP with VRF, ingress, filter, next-hop, SR encapsulation, local MTU and QoS context. See the [operator guide](docs/operations/troubleshooting.md).
- **Upgrade**: v0.19.x upgrades retain SQLite schema 2 and VPP 26.10. Upgrade the daemon and CLI together for the new read-only `DiagnosticService.GetForwardingPath` RPC.
- **Validation**: the [path lab](docs/operations/compatibility.md#path-diagnostics-lab) checked netem loss and delay, ACL counters, ARP, MPLS labels and SRv6 headers on the receiving host.

## v0.19.0 - EVPN Multihoming

- **Two-leaf attachment**: configure a type 3 ESI, redundancy mode and DF preference on a dedicated untagged LACP aggregate. See the [configuration example](docs/configuration/advanced.md#evpn-multihoming).
- **Forwarding**: use FRR Type 1 and Type 4 routes, DF election and mass withdrawal to control VPP flooding and per-MAC next hops. Deliver peer-only MACs through either all-active PE.
- **Single-active**: the CE selects one of two LACP systems. FRR 10.3 uses all-active ESI labels; the single-active bit is not signaled to other PEs.
- **Upgrade**: direct upgrades from v0.18.x retain SQLite schema 2 and VPP 26.10. Multihoming needs Linux bonding and FRR 10.3 with `mgmtd`, `zebra` and `bgpd`.
- **Validation**: the [three-leaf lab](docs/operations/compatibility.md#evpn-multihoming-lab) verified worker restarts, link and leaf loss, recovery, MAC aliasing and withdrawal.

## v0.18.0 - Segment Routing

- **SR-MPLS**: configure explicit label stacks, transit swap or pop and IPv4 lookup at the egress.
- **SRv6**: configure a locator, End, End.DT4 and End.DT6 local SIDs, an encapsulation source and up to four ordered SIDs.
- **Steering**: select destination prefixes in the default table with [Junos-style configuration](docs/configuration/advanced.md#segment-routing) or NETCONF. Changes roll back in dependency order.
- **Upgrade**: direct upgrades from v0.17.x retain SQLite schema 2 and VPP 26.10. Enable `srmpls_plugin.so` for SR-MPLS. File-backed SQLite records SR ownership alongside the database.
- **Validation**: the [diamond lab](docs/operations/compatibility.md#segment-routing-diamond) captured ordinary and explicit paths before, during and after an IGP link failure. Effective MTUs were 1500, 1492 and 1420 bytes.

## v0.17.0 - Service Provider Routing

- **IS-IS and LDP**: configure IPv4 level-2 point-to-point and passive interfaces, an LDP transport address and MPLS uplinks. See the [core configuration guide](docs/configuration/advanced.md#mpls).
- **MPLS L3VPN**: exchange VPNv4 and VPNv6 routes on dedicated iBGP sessions. Export configured member subnets, select VRFs by route target and forward overlapping tenant prefixes through VPP.
- **PE forwarding**: match local BGP service labels with zebra's installed MPLS entries. Program VPNv6 paths over an IPv4 LDP core and checkpoint managed entries for file-backed SQLite.
- **Upgrade**: direct upgrades from v0.16.x retain SQLite schema 2 and VPP 26.10. Enable `isisd` and `ldpd` for the corresponding protocols. Before using MPLS, install a VPP build with the [last-label withdrawal fix](docs/operations/compatibility.md#mpls-prerequisite).
- **Validation**: the [PE–P–PE lab](docs/operations/compatibility.md#mpls-l3vpn-lab) verified overlapping dual-stack networks, service-label counters, link recovery, selective import withdrawal and reconciliation worker restart.

## v0.16.0 - Internet Edge

- **RPKI**: match IPv4 and IPv6 BGP imports on `valid`, `invalid` or `unknown`. Inspect received and filtered paths and check prefix origins with `arca show bgp validation`.
- **IPv4 FlowSpec**: accept discard and rate-limit rules from one trusted peer on a filtered ingress port. See the [BGP guide](docs/configuration/bgp.md).
- **NAT44 and NAT64**: configure NAT44-ED or stateful NAT64 with `64:ff9b::/96`, inspect pools and sessions, and recover configuration after VPP restarts. See the [configuration guide](docs/configuration/advanced.md).
- **Upgrade**: direct upgrades from v0.15.x retain SQLite schema 2 and VPP 26.10. Enable the FRR RPKI module before configuring an RTR cache. NAT configuration changes clear sessions.
- **Validation**: [virtual lab results](docs/operations/compatibility.md) cover RTR expiry, dual-stack forwarding, FlowSpec enforcement, NAT pool exhaustion and recovery.

## v0.15.0 - Traffic management and visibility

- **IPFIX**: export per-packet IPv4 and IPv6 records from multiple untagged ingress ports over IPv4. Rank sources by domain, ingress and VRF with `arca show top-talkers`.
- **Policing**: apply independent VPP output policers, optionally mark conforming traffic with DSCP and drop excess packets. Reserve the VPP policer pool for arca.
- **Shaping**: opt in to Linux HTB and FQ-CoDel on AF_PACKET ports with `qdisc: true`. Use the EF preset or select a priority DSCP and reserve bandwidth for both classes. See the [configuration guide](docs/configuration/advanced.md#qos).
- **Upgrade**: direct upgrades from v0.14.x retain SQLite schema 2 and VPP 26.10. Review existing scheduler maps named `linux-htb` or `linux-htb-ef` before upgrading: these names now select active schedulers. Other maps remain intent-only.
- **Validation**: [virtual lab results](docs/operations/compatibility.md#traffic-management-lab-v015-development) cover competing flows, export, rollback and process recovery. Physical NIC qualification and native hardware scheduling are deferred.

## v0.14.0 - Ethernet and firewall filters

- **EVPN access**: share a trunk across VNIs using exact 802.1Q or QinQ tag stacks. Access tags are removed on ingress and restored on egress. Untagged access remains dedicated.
- **Routed Ethernet**: bind tagged logical units on physical ports or active/passive LACP aggregates to a VRF. Prepare free VLAN tags before cutover and roll mode-only changes one member at a time on multi-member aggregates.
- **Firewall**: apply ordered, stateless IPv4 and IPv6 filters on input or output. Unmatched packets in a filtered family are discarded. Preserve same-name term counters across replacement and rollback, with local restart checkpoints for file-backed SQLite.
- **Operations**: inspect members and per-term counters with `arca show interfaces`. See the [configuration examples](docs/configuration/advanced.md).
- **Upgrade**: v0.13.x is a direct upgrade source. SQLite schema 2 and VPP 26.10 remain required. Enable the VPP LACP and ACL plugins for the corresponding features.
- **EL10**: use the default VPP plugin set for output filters. A reduced plugin set crashed in `ip6-punt-acl` during testing. See the [verified configuration and limitations](docs/operations/compatibility.md#ethernet-lab-v0140-candidate).

## v0.13.0 - Dynamic EVPN/VXLAN and VPP recovery

- **VPP recovery**: `arca-routerd` detects VPP process replacement, rediscovers interfaces and reapplies committed configuration, including on routers without EVPN.
- **Dynamic EVPN**: omit `remote-vtep` and `multicast-group` and set an IPv4 `source-address` to synchronize remote VTEPs and MACs from FRR. A dedicated untagged `access-interface` enables kernel VNI provisioning, local MAC advertisement and duplicate suppression.
- **Symmetric IRB**: pair L2 and L3 VNIs in a routing instance. `gateway-address` and optional `gateway-address-v6` provision gateways and network advertisements. VPP follows installed equal-cost paths and router MACs from zebra.
- **Operations**: gateway settings are available through CLI, NETCONF/YANG and telemetry. Persisted startup checks ownership before adopting live forwarding state. See the [EVPN lab and limitations](docs/development/vxlan-lab.md).
- **Upgrade**: VPP 26.10 and FRR 8.4+ remain required. Static endpoints retain their existing behavior. Remove the development-only `--evpn-sync` flag from launch commands. Withdraw imported routes before removing a managed L3 VNI.

## v0.12.0 - VPP 26.10

### Breaking changes

- **VPP 26.10 required**: arca-router moves from the VPP 24.10 to the 26.10 release series. arca-routerd refuses other series at connect, and the packages depend on `vpp`/`vpp-plugin-core` (DEB) or `vpp`/`vpp-plugins` (RPM) `>= 26.10, < 27.0`. [Upgrade VPP and arca-router together](docs/operations/maintenance.md).
- **Debian VPP repository**: install VPP from FD.io's `fdio/2610` repository (pinned build `26.10.0-27~g69027bb09`). Debian 13's apt rejects the `fdio/release` signing key

### Dataplane (VPP)

- **Generated binapi**: all VPP bindings are generated from the VPP 26.10 API files, including the modules previously taken from govpp's bundled bindings (`af_packet`, `l2`, `mpls`, `vrrp`, `vxlan`), so message CRCs match the running VPP
- **AVF**: VPP 26.10 removed the `avf` plugin. The `avf` driver now attaches the VF through VPP's device infrastructure with the `iavf` driver (`dev_attach` + `dev_create_port_if`). The DEB recommends `vpp-drivers`, which ships `iavf`
- **RHEL 10 family**: [v0.12.0 setup guide](https://github.com/akam1o/arca-router/blob/v0.12.0/docs/setup-rhel10.md) builds VPP 26.10 RPMs with `build/vpp/vpp-26.10-el10.patch`, which also packages the device drivers in `vpp-plugins`

### CI

- `softprops/action-gh-release` moved to v3 (Node.js 24)

## v0.11.1 - RHEL 10 Support

- **RHEL 10 family**: AlmaLinux 10, Rocky Linux 10, and RHEL 10 (x86_64) are supported. [v0.11.1 setup guide](https://github.com/akam1o/arca-router/blob/v0.11.1/docs/setup-rhel10.md) covers building the VPP 24.10 RPMs from source for EL10, FRR from AppStream, NetworkManager, SELinux, and installing arca-router
- **RPM dependencies**: the RPM depends on `vpp-plugins`, the plugin package of VPP's RPM spec, instead of the Debian name `vpp-plugin-core`, which made it uninstallable
- **SELinux**: the RPM loads `arca-router-vpp` and `arca-router-frr` modules. Without them VPP hung creating af_packet interfaces and FRR vrrpd stayed in `Initialize` with SELinux enforcing
- **NetworkManager**: the RPM installs a `conf.d` snippet that leaves LCP taps, VRRP macvlans, and VRF devices unmanaged. NetworkManager removed their addresses, and linux-cp then removed them from VPP
- **frr-reload.py**: found in `/usr/libexec/frr` (RHEL) as well as `/usr/lib/frr` (Debian), and on FRR 10.6+ its log goes to the temporary directory; it opened `/var/log/frr/frr-reload.log` even with `--stdout`
- **CI**: GitHub Actions moved to the Node.js 24 majors (`checkout@v5`, `setup-go@v6`, `upload-artifact@v6`, `download-artifact@v7`, `golangci-lint-action@v9`)

## v0.11.0 - Debian Lab Validation

First release validated end to end on real hosts: two KVM routers (Debian 13.8 with FRR 10.3, Debian 12.15 with FRR 8.4.4, VPP 24.10.0-1~gb3a21b9b0~b12) connected back to back through VPP. Verified: interfaces, addresses, and LCP pairs; eBGP IPv4/IPv6 with import and export policies; OSPFv2 and OSPFv3; BFD; VRRP failover and preemption; routing instances; MPLS enable; recovery after VPP, FRR, and arca-routerd restarts; NETCONF (ncclient), gRPC mTLS with role mapping, Web/NMS API RBAC, SNMP, and Prometheus.

### Breaking changes

- **RHEL setup guides withdrawn**: `docs/frr-setup-rhel9.md` and `docs/vpp-setup-rhel9.md` described the removed transactional backend and are deleted. The el9 and el10 RPMs are still built in CI but are not lab-verified; AlmaLinux 10 validation and a new RHEL-family guide are planned for v0.11.1
- **Transactional FRR backend removed**: FRR mgmtd only manages staticd, zebra, and RIP in every release up to 10.3, so it could never apply BGP, OSPF, BFD, or VRRP. arca-routerd always writes `frr.conf` and applies it with `frr-reload.py`. `--frr-apply-mode` is deprecated: `file` is accepted, `transactional` fails at startup. `make frr-mgmtd-smoke` is removed
- **FRR 8.4+ required**: the DEB now depends on `frr (>= 8.4)` and `frr-pythontools (>= 8.4)`, the RPM on `frr >= 8.4`
- **web-ui listen-address must be loopback**: commit now rejects other addresses; the daemon already refused to serve plaintext HTTP on them, so such a commit left it unable to start

### Packaging

- The systemd unit grants the `frr` group and `/etc/frr` write access, and postinst opens `/etc/frr` to the `frr` group (`dpkg-statoverride`); no manual drop-in is needed
- postinst disables VPP's `vrrp_plugin.so` in `/etc/vpp/startup.conf`; it dropped VRRP adverts before FRR vrrpd saw them
- Release `SHA256SUMS` lists the asset names GitHub publishes, so `sha256sum -c` works on downloaded files

### Dataplane (VPP)

- **af_packet driver**: `driver: "af_packet"` in `hardware.yaml` attaches VPP to a NIC's kernel netdev (for example virtio NICs in VMs); the PCI lookup follows `virtio<N>/net`. The VPP L3 MTU follows the host netdev, the MAC is stable across VPP restarts, the LCP tap uses the VPP MAC, and the kernel is kept off the host netdev
- **Startup reconciliation**: the persisted configuration is reapplied at startup, so interfaces, addresses, LCP pairs, and routing come back after a VPP restart or reboot; existing VPP objects are adopted
- **Routing instances**: a Linux VRF device with the VPP table ID is created per instance and the instance's LCP taps are enslaved to it, so FRR VRF configuration and kernel-to-VPP route sync work
- **MPLS**: MPLS table 0 is created before MPLS is enabled on an interface
- **Known limitation**: EVPN/VXLAN is applied to VPP and rendered into FRR, but FRR only learns VNIs from kernel VXLAN devices, so EVPN routes are not exchanged

### Control plane (FRR)

- BGP: `no bgp ebgp-requires-policy` (Junos semantics), `redistribute` for protocols matched by export policies, and a soft refresh after BGP or policy changes
- `frr.conf` closes every node with `exit` (FRR 8.4 rejected OSPFv3 configs otherwise), anchors every managed interface so `frr-reload.py` never runs `no interface`, and emits VRF stanzas only when they carry settings
- A failed `frr-reload.py` is no longer retried with `vtysh -f`, which could not remove deleted configuration
- VRRP macvlans are created without `addrgenmode` in `RTM_NEWLINK`, which Linux rejects
- vtysh stdout is read separately from stderr, so BFD/VRRP status no longer fails on PAM warnings
- BGP neighbor state no longer randomly shows `OK` instead of `Established`

### Management plane

- NETCONF, metrics, web, and SNMP follow `system services` and `security netconf` on every commit without a restart
- NETCONF authenticates users from `security users`; read-only users may send `<close-session>`; `<commit>` keeps the session's candidate lock
- `arca` reports the TLS error behind a failed gRPC TCP connection instead of `context deadline exceeded`
- A startup interrupted by a stop request is logged as a shutdown, not a daemon failure

## v0.10.x - Stabilization and Compatibility

- **Debian 13 support**: Debian 13 (Trixie) is now a documented target, verified on Debian 13.8 with FD.io VPP 24.10 (bookworm packages) and Debian's FRR 10.3; Debian 12.15 was re-verified with the same VPP build and Debian's FRR 8.4.4, and the VPP/FRR Debian setup guides cover both releases
- **FRR version-based backend selection**: `arca-routerd` detects the FRR version at startup and uses the file backend outside FRR 9.x, because FRR 8.x has no mgmtd and FRR 10 mgmtd does not accept the generated bgpd/ospfd/bfdd/vrrpd paths
- **postinst FRR checks**: the package no longer asks for `mgmtd=yes` when FRR has no mgmtd (Debian 12) or always starts it (FRR 9.0+)
- **FRR transactional apply sessions**: the transactional backend now loads, checks, and commits each transaction in a single `vtysh` session under `configure terminal file-lock`, because mgmtd discards candidate changes when a session ends
- **frr-reload.py under service hardening**: the file backend now runs `frr-reload.py --stdout --rundir <tmp>` so it does not need write access to `/var/log/frr` or `/var/run/frr`; previously it failed under `ProtectSystem=strict` and fell back to additive `vtysh -f`, which could not remove deleted routes
- **FRR validation command**: file backend validation now uses `vtysh --dryrun --inputfile`; vtysh has no `--check` option
- **vtysh warning classification**: unreadable `vtysh.conf` and `vtysh_pam` warnings no longer turn FRR command failures into permission errors
- **frr.conf group preservation**: the file backend keeps the original `frr.conf` group when it cannot restore the owner
- **VPP LCP pair listing**: `lcp_itf_pair_get` is now read as a cursor stream; reading it as a dump desynchronized the GoVPP channel and caused interface dump timeouts
- **VPP interface dumps**: interface address dumps no longer interleave with the interface dump on the same channel, and single-interface lookups drain the dump before returning
- **DEB control fields**: DEB packages no longer emit duplicate `Priority`/`Section` fields, which `dpkg -i` rejects; release verification now parses control fields with `dpkg-deb -f`
- **DEB maintainer scripts**: install/upgrade/remove handling now recognizes Debian maintainer script arguments (`configure`, `remove`) in addition to RPM's numeric arguments
- **systemd unit**: `StartLimitIntervalSec`/`StartLimitBurst` moved to `[Unit]`, where systemd honors them
- **Security audit on systemd 257**: capability checks accept the lower-case names that systemd 257 reports
- **Tests under umask 0002**: datastore tests set umask `0022` so they pass on Debian 13 login sessions
- **Go toolchain and dependency security updates**: builds use Go 1.26.12, and `golang.org/x/net` v0.65.0, `golang.org/x/crypto` v0.61.0, and `google.golang.org/grpc` v1.86.0 resolve the standard library and module vulnerabilities reported by `govulncheck`
- **SNMP shutdown race**: the SNMP endpoint now runs its own UDP serve loop around the GoSNMPServer agent, because the library's `Shutdown` cleared the listener without synchronization while the serve loop read it

- **v0.10 PR release gate**: release readiness and sign-off docs now treat PR CI plus required evidence as sufficient for v0.10, without requiring RC package artifacts
- **NETCONF standard XPath default**: `arca-routerd` and NETCONF interop helpers now advertise standard `:xpath` by default, while `--netconf-standard-xpath=false` and `-standard-xpath=false` remain available for compatibility suppression tests
- **NETCONF startup datastore policy**: startup datastore support is now formalized as intentionally unsupported and unadvertised instead of a v0.11 deferred gate
- **Package architecture guard**: `make deb-package` and `make rpm-package` now reject non-Linux-amd64 binaries before packaging because v0.10 package metadata targets amd64/x86_64
- **Local release evidence gate**: `make release-evidence-check` now reruns local release checks and verifies default plus standard XPath NETCONF evidence before sign-off
- **NETCONF evidence CI verification**: NETCONF client interoperability workflow now downloads ncclient and libnetconf2 artifacts and runs `make netconf-evidence-verify` before sign-off
- **NETCONF client helper lint**: `make release-check` now syntax-checks NETCONF client helper scripts without importing external client packages
- **Ubuntu 24.04 package target**: Release packaging now builds and verifies Ubuntu DEB artifacts on Ubuntu 24.04 only, dropping the older Ubuntu 22.04 target from the v0.10 matrix
- **VPP socket permission preflight**: govpp startup checks now reject VPP API sockets that are not writable by the daemon user or its groups before attempting to connect
- **FRR permission preflight**: file-based FRR apply now checks config directory write access before replacing `frr.conf`, and FRR command permission failures are reported with the FRR permission error code
- **Secure configuration backup writer**: CLI configuration backups now use a shared `pkg/config` writer that creates new `0600` files only and preserves the no-overwrite behavior
- **Permission error integration coverage**: Integration tests now exercise restricted-directory failures across configuration backup writes and FRR file apply preflight
- **Security audit target**: `make security-audit` now runs an installed-host audit for service user, capabilities, file permissions, VPP socket access, and FRR file-backend readiness
- **Shell helper lint**: `make release-check` now runs `script-lint` across package, repo, integration, and NETCONF shell helpers
- **Security audit release evidence**: v0.10 readiness, runbook, and release process docs now call out `make security-audit` output as installed-host evidence
- **Security audit sign-off field**: v0.10 sign-off templates now include installed-host `make security-audit` evidence or accepted deferred host evidence
- **Local NETCONF evidence target**: `make netconf-client-evidence` now collects ncclient and libnetconf2 interop artifacts for release sign-off, with `make netconf-pyez-evidence` available for supplementary PyEZ smoke
- **NETCONF evidence verification**: `make netconf-evidence-verify` now checks required ncclient and libnetconf2 artifact files, required capabilities, and unsupported capability absence before sign-off
- **NETCONF client evidence artifacts**: ncclient, libnetconf2, and scheduled PyEZ interop jobs now upload capabilities, RPC payloads, replies, logs, and client version evidence for release sign-off
- **v0.10 sign-off NETCONF evidence**: release sign-off templates now require ncclient and libnetconf2 interop artifact links before approving the release
- **Release checklist NETCONF evidence**: release process guidance now calls out NETCONF client interop workflow artifacts as a pre-release gate
- **libnetconf2 interop CI**: NETCONF client workflow now runs a Ubuntu 24.04 apt-installed libnetconf2 smoke against the Arca interop server for second-family XPath evidence
- **NETCONF XPath evaluation timeout**: experimental XPath evaluation now fails deterministically with a timeout `rpc-error` when expression evaluation exceeds the guardrail
- **NETCONF XPath client-family policy**: clarified that PyEZ is supplementary ncclient-family smoke and that standard `:xpath` promotion requires libnetconf2-family evidence
- **NETCONF XPath interop runbook**: documented ncclient and second-client evidence collection before standard `:xpath` advertisement
- **NETCONF experimental XPath guardrails**: XPath evaluation now enforces expression length, element count, depth, and attribute limits before response shaping
- **v0.10 release process examples**: release guide and development quick reference now use v0.10 tag, artifact, and announcement examples
- **Release readiness make target**: `make release-check` now runs package metadata lint, tests, vet, and whitespace checks for v0.10 sign-off evidence
- **v0.10 sign-off template**: added English and Japanese release sign-off records for evidence links, accepted warnings, and v0.11 deferred gate approval
- **Compatibility deferred gates**: `arca show compatibility` now lists v0.11-deferred lab gates and NETCONF capability scope
- **v0.10 sign-off and deferred gates**: release readiness now records v0.11-deferred lab evidence, NETCONF startup non-support, standard XPath evidence, and final sign-off fields
- **Upgrade release-readiness guidance**: `arca check upgrade` now points operators at the v0.10 operational runbook and release-readiness evidence checklist
- **v0.10 release readiness checklist**: documented docs-freeze criteria, support matrix release gates, release-candidate evidence, and deferred compatibility gates
- **v0.10 operational runbook**: documented release-candidate checks for management security, HA failover, FRR/VPP restart recovery, datastore lock recovery, resource churn, and upgrade rollback
- **Web API token file permissions**: `--web-api-token-file` now rejects token files that are not restricted to `0600`
- **Upgrade package preflight guidance**: `arca check upgrade` now reports packaged install path checks when a packaged layout is detected and prints rollback guidance for package upgrade windows
- **Web API token authentication**: `arca-routerd --web-api-token-file` enables Bearer token or `X-API-Key` authentication for Web/NMS automation, using the existing read-only/operator/admin RBAC checks
- **CLI TLS gRPC connections**: `arca` can connect to remote TCP/TLS gRPC endpoints with CA verification, server-name override, and client certificate/key options for mTLS
- **gRPC TLS listener**: `arca-routerd --grpc-listen` exposes the internal gRPC API over TCP/TLS, and `--grpc-client-ca` enables client certificate verification for mTLS deployments
- **Shared TLS policy**: etcd and gRPC TLS paths now use a common TLS 1.2+ minimum policy
- **Web audit export**: authenticated Web API now exposes admin-only `GET /api/audit` with schema `arca.audit.v1`, pagination, user/action/result filters, and RFC3339 time range filters
- **Audit event listing**: SQLite and etcd datastores can list audit events in newest-first order for export workflows
- **CLI upgrade compatibility policy**: `arca check upgrade` now reports supported v0.10 direct upgrade sources, API compatibility IDs, and SQLite schema guardrails
- **CLI compatibility report**: `arca show compatibility` prints the v0.10 compatibility policy, schema IDs, and VPP/FRR/NETCONF/datastore support matrix without requiring a daemon connection
- **SQLite schema downgrade guard**: SQLite datastore startup now rejects schema versions newer than the binary supports instead of silently opening a future datastore

## v0.9.x - NETCONF/YANG and Operational Safety

- **CLI route-policy dry-run preview**: `commit check` now reports route-policy dry-run details for prefix-list, route-map, and BGP policy binding changes
- **CLI upgrade preflight checks**: `arca check upgrade` verifies running config availability, rollback archive coverage, telemetry catalog metadata, and QoS capability snapshots before maintenance
- **CLI QoS post-commit diagnostics**: successful commits that change class-of-service intent now print post-commit QoS enforcement and capability diagnostics
- **CLI configuration restore**: interactive configuration mode can replace the candidate from a backup file or rollback archive without committing automatically
- **Config restore candidate replacement**: internal gRPC can replace a locked candidate with validated set-command text so restore workflows do not merge backups into existing edits
- **CLI one-shot configuration backups**: one-shot `arca backup configuration [rollback <N>] <path>` writes running or archived configuration backups without overwriting existing files
- **CLI one-shot rollback archive inspection**: one-shot `arca show configuration rollback <N>` can print archived configuration for shell-based backup workflows
- **CLI configuration backups**: interactive CLI can write running, candidate, or archived rollback configuration to a new backup file without overwriting existing files
- **CLI rollback archive inspection**: interactive CLI can show archived configuration for `show configuration rollback <N>` before operators perform a rollback
- **Config rollback archive exposure**: internal gRPC commit history now includes archived set-command config text for rollback and backup tooling
- **NETCONF error reply fallback handling**: SSH NETCONF sessions now retry error reply marshaling without inherited reply attributes instead of writing empty fallback messages
- **NETCONF config helper text validation**: direct config XML helper output now rejects unexpected text in generated config containers before returning XML bytes
- **NETCONF config helper XML limit validation**: direct config XML helper output now applies element and depth limits before returning XML bytes
- **NETCONF reply data XML limit validation**: RPC reply marshaling now applies element, depth, and attribute limits to hand-built data payload XML
- **NETCONF RPC namespace context validation**: direct RPC operation unmarshaling now rejects reserved namespace declarations before constructing operation XML
- **NETCONF config helper XML validation**: direct config XML helper output now rejects oversized, unsafe, malformed, text-only, or reserved-namespace content before returning XML bytes
- **NETCONF filter reserved namespace validation**: direct filter validation now rejects reserved namespace declarations on filter attributes and inherited namespace context
- **NETCONF reserved namespace declaration validation**: reply and config XML helpers now reject hand-built declarations that rebind `xml`, declare `xmlns`, or use reserved XML namespace URIs incorrectly
- **NETCONF RPC error-info normalization**: RPC reply marshaling now omits empty hand-built error-info blocks without mutating caller-owned errors
- **NETCONF RPC error enum validation**: RPC reply marshaling now rejects hand-built errors with unsupported error type, tag, or severity values
- **NETCONF RPC error field normalization**: RPC reply marshaling now fills missing required error fields on hand-built errors without mutating caller-owned values
- **NETCONF reply marshal size validation**: RPC reply marshaling now rejects oversized generated envelopes before returning XML bytes
- **NETCONF hello marshal size validation**: hello XML marshaling now rejects oversized generated payloads from hand-built capability sets
- **NETCONF reply data XML validation**: RPC reply marshaling now rejects oversized, unsafe, malformed, or text-only data payloads before writing `<rpc-reply>` XML
- **NETCONF RPC XML size guard ordering**: RPC parsing now rejects oversized payloads before directive scanning and normalizes directive checks for direct calls
- **NETCONF hello XML size validation**: direct hello XML parsing now rejects oversized payloads before XML decoding
- **NETCONF hello XML directive validation**: hello XML parsing now rejects DTD and ENTITY declarations before decoding client capabilities
- **NETCONF hello XML trailing content validation**: hello XML parsing now rejects content after the first `<hello>` payload instead of accepting only the first root
- **NETCONF config XML trailing content validation**: config XML parsing now rejects additional root elements after an explicit `<config>` payload instead of decoding only the first root
- **NETCONF subtree filter helper path validation**: direct subtree filter application now rejects non-element filters and invalid model paths before filtering data
- **NETCONF subtree filter helper type validation**: direct subtree filter application now rejects XPath and unsupported filter types instead of returning unfiltered data
- **NETCONF subtree filter limit parsing**: direct subtree filter depth and element limit checks now use XML token parsing so malformed filters fail and comments or CDATA do not count as elements
- **NETCONF operational filter type validation**: operational section selection now rejects unsupported filter types instead of treating empty content as match-all output
- **NETCONF unsupported filter type validation**: direct output filtering and filter limit checks now reject unsupported filter types instead of treating empty content as a match-all subtree filter
- **NETCONF empty XPath filter validation**: direct output filtering and filter limit checks now reject `type=xpath` filters without a select expression instead of treating them as match-all filters
- **NETCONF XPath limit namespace validation**: filter depth and size validation now parses XPath selectors with declared namespace context before applying limits
- **NETCONF output XPath namespace validation**: config and operational output filtering now parses XPath filters with declared namespace context instead of silently accepting undeclared or mismatched prefixes
- **NETCONF YANG path namespace validation**: direct YANG element path validation now rejects undeclared or mismatched XPath namespace prefixes and accepts explicit namespace declaration context
- **NETCONF filter attribute validation**: filter validation now rejects empty direct attribute names before reporting unknown attributes
- **NETCONF namespace declaration validation**: XML helpers now reject empty-prefix namespace declarations from direct attribute construction before malformed `xmlns:` output can be produced
- **NETCONF client hello validation clarity**: client hello validation now reports nil and empty capability inputs before base capability negotiation checks
- **NETCONF XML attribute name validation**: reply and config XML helpers now reject empty direct attribute names before writing malformed XML
- **NETCONF hello capability normalization**: hello capability helpers now trim surrounding whitespace before matching base versions or reporting client capability names
- **NETCONF config attribute namespace validation**: config payload helper XML generation now rejects namespaced attributes without matching namespace declarations instead of emitting unqualified attributes
- **NETCONF RPC dispatch zero-value safety**: RPC dispatch now returns a stable operation error when called with a zero-value RPC operation
- **NETCONF RPC zero-value operation safety**: RPC operation unmarshaling and namespace validation now return stable operation errors when called on zero-value RPCs
- **NETCONF user list pagination normalization**: user listing pagination now clamps negative limits and offsets before issuing database queries
- **NETCONF public key listing stability**: user public key listings now use fingerprint tie-break ordering when keys share the same creation timestamp
- **NETCONF session lock listing stability**: session lock listings now return datastore names in sorted order for deterministic direct helper output
- **NETCONF YANG module listing stability**: YANG module listing now returns module names in sorted order for deterministic direct helper output
- **NETCONF filter validation immutability**: filter validation now normalizes type and XPath select values without rewriting caller-owned filter fields
- **NETCONF subtree filter copy safety**: unfiltered subtree filter helper paths now copy returned XML bytes so caller-side buffer mutation cannot alter the source data
- **NETCONF XPath parser input normalization**: direct XPath filter parsing now trims surrounding whitespace before validating absolute paths
- **NETCONF output filter type normalization**: configuration and operational output filtering now trims filter type values before selecting XPath behavior in direct helper calls
- **NETCONF filter limit validation normalization**: direct filter depth and size validation now trims filter type values before applying XPath-specific checks
- **NETCONF error reply copy safety**: error reply construction now copies RPC error payloads so caller-side error mutation cannot change queued replies
- **NETCONF data reply copy safety**: data reply construction now copies response payload bytes so caller-side buffer mutation cannot change queued replies
- **NETCONF reply payload validation**: RPC reply marshaling now rejects hand-built replies with no payload or conflicting payload types instead of emitting invalid reply envelopes
- **NETCONF reply marshal safety**: RPC reply marshaling now normalizes nil error entries from hand-built replies into operation-failed errors instead of emitting empty error payloads
- **NETCONF multi-error reply safety**: multi-error reply construction now emits a default operation-failed RPC error for empty error lists instead of producing incomplete replies
- **NETCONF hello marshal safety**: hello marshaling now rejects nil hello messages with an explicit error instead of producing incomplete output
- **NETCONF user database operation safety**: user and public-key database operations now return stable initialization errors or authentication failures on nil or zero-value receivers instead of panicking
- **NETCONF hello helper safety**: hello capability helpers now tolerate nil inputs and return conservative fallback results instead of panicking
- **NETCONF namespace attribute setter safety**: RPC request namespace propagation setters now no-op on nil receivers instead of panicking in direct embedded callers
- **NETCONF framing receiver safety**: framing reader and writer setters and I/O methods now tolerate nil or zero-value receivers and return initialization errors instead of panicking
- **NETCONF RPC error helper safety**: RPC error chain helpers and error reply constructors now tolerate nil errors and still produce marshalable operation-failed replies
- **NETCONF RPC accessor safety**: RPC operation accessors and source/target datastore selectors now return stable empty values or RPC errors when called on nil receivers
- **NETCONF user database lifecycle safety**: user database close, health-check, audit logger, and auth logging helpers now tolerate nil or zero-value receivers without panics
- **NETCONF session receiver safety**: session manager and session helper methods now tolerate nil or zero-value receivers, lazily initializing defaults where direct embedded callers create managers by hand
- **NETCONF SSH server lifecycle safety**: SSH server start, stop, metrics, and health-check methods now handle nil or partially initialized receivers and skipped startup cleanup without panics
- **NETCONF rate limiter receiver safety**: rate limiter checks, stats, and cleanup methods now tolerate nil or zero-value receivers without panicking
- **NETCONF hook setter safety**: server and SSH server hook setters now no-op on nil receivers so embedded lifecycle cleanup paths do not panic
- **NETCONF YANG validator zero-value safety**: uninitialized validators now return stable errors or empty module lists instead of dereferencing nil module state
- **NETCONF user database defaults**: direct user database construction now installs a default logger when callers pass nil so schema initialization and auth audit logging stay stable
- **NETCONF SSH server config defaults**: `NewSSHServer` now fills default listen, timeout, session-limit, rate-limit, and SSH algorithm settings for partial embedded configs without mutating caller values
- **NETCONF rate limiter shutdown**: rate limiter cleanup shutdown is now idempotent so repeated embedded `Stop` calls do not panic
- **NETCONF rate limiter defaults**: direct rate limiter construction now fills default lockout thresholds and windows for nil or partial SSH config values without mutating caller config
- **NETCONF session close lock cleanup**: session shutdown now removes successfully released datastore locks from session bookkeeping and reports the actual release count
- **NETCONF session lock tracking hardening**: session lock bookkeeping now initializes missing lock maps on demand so hand-built embedded sessions can acquire locks without panicking
- **NETCONF session manager defaults**: direct `SessionManager` construction now fills default SSH timeouts, max-session limits, and logger dependencies when embedded callers pass nil or partial config values
- **NETCONF RPC entrypoint hardening**: `HandleRPC` now returns stable `operation-failed` replies for missing server, session, or RPC context instead of panicking in embedded callers
- **NETCONF commit failure mapping**: datastore commit failures now surface as `datastore-error` RPC replies instead of being reported as backend validation failures
- **NETCONF commit candidate read diagnostics**: `commit` now distinguishes datastore read failures from missing candidate configuration instead of reporting backend errors as an empty candidate
- **NETCONF datastore availability guards**: datastore-backed RPC paths now return stable `operation-failed` replies when a server is embedded without a datastore while inline `validate` remains usable
- **NETCONF nil lock state handling**: write RPC lock checks now return `lock-denied` when an embedded datastore reports no lock state instead of panicking on nil lock metadata
- **NETCONF session manager hardening**: `kill-session` and lock-owner reporting now return stable RPC errors when a server is embedded without a session manager instead of dereferencing nil session state
- **NETCONF option value normalization**: `edit-config` operation options and filter `type` attributes now trim surrounding whitespace before capability and enum validation for better client interoperability
- **NETCONF candidate read fallback**: `get-config`, `copy-config`, `validate`, and first candidate edits now treat a missing session candidate as the current running baseline instead of failing or depending on nil datastore values
- **NETCONF confirmed-commit rejection**: `commit` confirmed-commit options now parse and return `operation-not-supported` with precise error paths when confirmed-commit capability is not advertised
- **NETCONF continue-on-error support**: `edit-config` now accepts `error-option=continue-on-error` while preserving atomic validation and candidate writes for the current edit engine
- **NETCONF operational XPath predicate filtering**: `<get>` operational state output now applies XPath list predicates to route, neighbor, routing-instance, interface, and BFD peer entries
- **NETCONF XPath predicate output filtering**: `get-config` XML output now applies XPath list predicates to interface and static route entries instead of only pruning top-level sections
- **NETCONF XPath multiple predicates**: XPath filters now accept multiple simple key-value predicates on the same path segment while still rejecting duplicate keys and complex predicate expressions
- **NETCONF edit-config none default-operation**: `edit-config` now accepts `default-operation=none` and treats implicit config payloads as no-op edits while continuing to reject unsupported per-element operations
- **NETCONF writable-running rejection**: running datastore write RPCs now consistently return `operation-not-supported` with operation-specific target paths when writable-running is not advertised
- **NETCONF startup datastore rejection**: startup datastore RPC requests now consistently return `operation-not-supported` with source/target error paths when startup capability is not advertised
- **NETCONF rollback-on-error support**: server hello now advertises rollback-on-error and `edit-config` accepts `error-option=rollback-on-error` while preserving atomic candidate writes
- **NETCONF edit-config replace default-operation**: `edit-config` now accepts `default-operation=replace` and replaces edited top-level configuration subtrees while preserving unrelated candidate state
- **NETCONF edit-config test-option coverage**: `edit-config` now supports `test-only` validation without candidate writes and `test-then-set` validation before saving
- **NETCONF validate inline source**: `<validate>` now accepts inline `<source><config>` payloads and validates them with the same YANG/XML and semantic checks as datastore-backed sources
- **NETCONF copy-config inline source**: `copy-config` now accepts inline `<source><config>` payloads, validates them, and converts them to candidate configuration safely
- **NETCONF copy-config semantic validation**: `copy-config` now parses and semantically validates source datastore content before saving candidate state
- **NETCONF subtree filter model validation**: subtree filters now validate nested element paths and namespaces against the implemented NETCONF/YANG path schema before request handling
- **NETCONF subtree filter namespace matching**: subtree filters now honor explicit model namespaces when selecting data so same-name elements from other namespaces are not returned
- **NETCONF subtree filter extraction**: subtree filters now use XML token-based extraction so namespace-qualified data and nested same-name elements are handled without string matching
- **NETCONF namespace-aware XPath filters**: XPath filters now accept declared namespace prefixes for implemented IETF and Arca model paths while rejecting undeclared or mismatched prefixes
- **NETCONF XPath model validation**: XPath filters now validate nested element paths and predicate keys against the implemented NETCONF/YANG path schema before request handling
- **NETCONF capability URI compliance**: hello negotiation now uses RFC 6241 capability URIs and accepts base:1.1-only clients while preserving the XML namespace separately
- **NETCONF capability accuracy**: server hello now advertises the Arca XPath filter subset separately while avoiding unsupported standard XPath, startup, and writable-running capabilities
- **NETCONF validate source coverage**: `<validate>` now checks both running and candidate datastore sources while continuing to reject unsupported startup validation
- **NETCONF semantic candidate validation**: `edit-config`, `commit`, `validate`, and YANG XML validation now enforce the internal config semantic rules before accepting candidate state
- **NETCONF XPath filter subset**: `get` and `get-config` now accept simple absolute XPath filters and use them for configuration and operational section pruning
- **CLI interface impact summaries**: commit impact previews now list representative interface changes and warn when address changes can affect connected route reachability
- **CLI QoS preflight diagnostics**: `commit check` and failed commit diagnostics now include VPP class-of-service capability gaps when class-of-service changes are pending
- **CLI policy impact summaries**: commit impact previews now list representative prefix-list, route-map, and BGP import/export route-map binding changes before commit
- **CLI route impact summaries**: commit impact previews now list representative static route prefixes and next-hops, including routing-instance scoped routes, before commit
- **CLI failed commit diagnostics**: failed `commit` operations now print the candidate impact summary and keep the original failure while reporting diagnostics collection errors separately
- **CLI disruptive change warnings**: commit impact previews now flag BGP, OSPF, BFD, EVPN, routing-instance, and class-of-service changes before commit
- **CLI change impact preview**: `commit check` now validates the candidate and prints a pre-commit impact summary for changed lines, static routes, policy-options updates, and disruptive routing warnings

## v0.8.x - Overlay and Streaming Telemetry (complete)

- **NMS collector QoS capability validation**: the example HTTP collector now validates class-of-service capability diagnostics and last-check relationships before using status responses
- **NMS collector schema field type validation**: the example HTTP collector now rejects unsupported telemetry payload field type hints before using schema registry responses
- **NMS telemetry filter normalization**: `/api/nms/v1/telemetry/paths`, `/schemas`, and `/snapshot` now ignore empty metadata filter values and accept comma-separated filter lists
- **NMS collector schema field uniqueness validation**: the example HTTP collector now rejects duplicate telemetry payload field names before using schema registry responses
- **NMS collector snapshot path uniqueness validation**: the example HTTP collector now rejects duplicate emitted telemetry snapshot paths before using snapshot responses
- **NMS collector snapshot guardrail cap validation**: the example HTTP collector now rejects snapshot guardrails that exceed the advertised NMS caps before using snapshot responses
- **NMS collector snapshot guardrail validation**: the example HTTP collector now rejects negative snapshot `max_payload_bytes` and `max_events` guardrails before using snapshot responses
- **NMS collector snapshot event timing bounds**: the example HTTP collector now rejects telemetry snapshot event timestamps that are later than the snapshot envelope `generated_at`
- **NMS collector path alias validation**: the example HTTP collector now validates telemetry path aliases against the supported NMS path mappings before using discovery responses
- **NMS collector path metadata mapping validation**: the example HTTP collector now validates telemetry path, cardinality, and payload schema mappings before using discovery and snapshot responses
- **NMS collector payload schema hint validation**: the example HTTP collector now validates telemetry payload schema hints against the supported NMS schema IDs before using discovery and snapshot responses
- **NMS collector cardinality hint validation**: the example HTTP collector now validates telemetry cardinality hints against the supported NMS values before using discovery and snapshot responses
- **NMS collector default path validation**: the example HTTP collector now validates default telemetry path hints as unique absolute paths before using discovery and snapshot responses
- **NMS collector status build metadata validation**: the example HTTP collector now validates operational status build timestamps before printing status responses
- **NMS collector status datastore validation**: the example HTTP collector now validates operational status datastore backend values and etcd endpoint consistency before printing status responses
- **NMS collector status sync validation**: the example HTTP collector now validates config-sync health/timestamp ordering and cluster etcd-sync endpoint consistency before printing operational status responses
- **NMS collector status timing validation**: the example HTTP collector now rejects operational status section timestamps that are later than the status envelope `generated_at`
- **NMS collector status relationship validation**: the example HTTP collector now validates HA and CoS boolean, state, and counter relationships before printing operational status responses
- **NMS collector status text validation**: the example HTTP collector now rejects empty operational status strings and empty diagnostic list entries before printing status responses
- **NMS collector status counter validation**: the example HTTP collector now validates EVPN VNI counter relationships and NETCONF handshake counters in operational status responses
- **NMS collector status state validation**: the example HTTP collector now validates CoS enforcement status values and FRR VRRP/BFD state consistency in operational status responses
- **NMS collector status metadata validation**: the example HTTP collector now validates optional operational status revision, commit, and last-error metadata before printing status responses
- **NMS collector status aggregate validation**: the example HTTP collector now validates operational status issue counts, FRR VRRP/BFD counters, and VPP LCP inconsistency counts against decoded status arrays
- **NMS collector status timestamp validation**: the example HTTP collector now validates optional RFC3339 operational status section timestamps before printing status responses
- **NMS collector status array validation**: the example HTTP collector now validates optional operational status arrays, including issue lists, VPP LCP inconsistencies, FRR VRRP groups, and FRR BFD peers
- **NMS collector status section validation**: the example HTTP collector now validates required nested operational status section fields for datastore, cluster, overlay, HA, CoS, FRR, VPP, and NETCONF status data
- **NMS collector status field validation**: the example HTTP collector now validates required top-level operational status fields and section objects inside status `data`
- **NMS collector status data validation**: the example HTTP collector now validates that operational status envelopes include a non-empty JSON `data` object before printing status responses
- **NMS collector generated timestamp validation**: the example HTTP collector now validates RFC3339 `generated_at` timestamps across status, telemetry catalog, schema registry, and snapshot envelopes
- **NMS collector snapshot event timing validation**: the example HTTP collector now validates positive, increasing `sequence` values and RFC3339Nano `timestamp` values in telemetry snapshot events
- **NMS collector snapshot event metadata validation**: the example HTTP collector now validates per-event `cardinality` and `payload_schema` metadata in telemetry snapshot responses before printing or exporting events
- **NMS collector discovery entry validation**: the example HTTP collector now validates telemetry catalog path metadata, schema registry entries, and payload field declarations before using discovery responses
- **NMS collector telemetry hint validation**: the example HTTP collector now validates telemetry default path lists and sample interval hints in catalog, schema registry, and snapshot envelopes
- **NMS collector snapshot aggregate validation**: the example HTTP collector now validates telemetry snapshot emitted paths, total payload bytes, and advertised guardrails against decoded events
- **NMS collector snapshot event validation**: the example HTTP collector now validates per-event schema, encoding, type, path, and payload byte lengths in telemetry snapshot responses before printing or exporting events
- **NMS collector telemetry metadata validation**: the example HTTP collector now validates telemetry `event_schema_version` and `encoding` values in discovery and snapshot envelopes
- **NMS collector result count validation**: the example HTTP collector now validates telemetry catalog `path_count`, schema registry `schema_count`, and snapshot `event_count` values against decoded result arrays
- **NMS collector status validation**: the example HTTP collector now validates operational status `schema_version` and `resource` values before printing status responses
- **NMS collector snapshot validation**: the example HTTP collector now validates telemetry snapshot `schema_version` and `resource` values before printing or exporting snapshot events
- **NMS collector discovery validation**: the example HTTP collector now validates telemetry discovery `schema_version` and `resource` values before using catalog or schema responses
- **NMS collector schema default hints**: the example HTTP collector now decodes default paths, sample interval hints, and result counts from telemetry schema discovery responses
- **NMS telemetry schema default hints**: `/api/nms/v1/telemetry/schemas` now echoes default telemetry paths and sample interval hints so schema-only discovery responses remain self-contained
- **NMS telemetry result counts**: `/api/nms/v1/telemetry/paths` and `/api/nms/v1/telemetry/schemas` now report filtered result counts so collectors can distinguish empty filters from missing arrays
- **NMS snapshot event counts**: `/api/nms/v1/telemetry/snapshot` now reports `event_count` alongside `max_events` so HTTP-only collectors can distinguish emitted event fan-out from the configured guardrail
- **NMS snapshot default paths**: `/api/nms/v1/telemetry/snapshot` now echoes the default telemetry path set so HTTP-only collectors can discover default polling inputs from the snapshot envelope
- **NMS snapshot interval hints**: `/api/nms/v1/telemetry/snapshot` now echoes default, minimum, and maximum sample interval hints so HTTP-only collectors can poll filtered snapshots without a separate catalog lookup
- **NMS collector snapshot filters**: the example HTTP collector now pushes include path, default, cardinality, payload schema, and encoding filters directly to `/api/nms/v1/telemetry/snapshot` when catalog exclusion or discovery is not needed
- **NMS snapshot metadata filters**: `/api/nms/v1/telemetry/snapshot` now accepts default, cardinality, payload schema, and encoding filters so HTTP-only collectors can select snapshot paths without a separate catalog request
- **Telemetry event cardinality hints**: gRPC, CLI, NMS snapshot, and OTLP-exported telemetry events now carry `cardinality` so collectors can distinguish single-object snapshots from higher-cardinality payloads without a catalog lookup
- **Telemetry event payload schemas**: gRPC, CLI, NMS snapshot, and OTLP-exported telemetry events now carry `payload_schema` so collectors can route and validate events without a separate catalog lookup
- **QoS capability gRPC telemetry**: `GetClassOfService`, `arca show class-of-service`, and the `/class-of-service` telemetry payload now include VPP QoS capability support, diagnostics, errors, and last-check time
- **QoS capability SNMP OIDs**: the read-only SNMP subtree now exposes VPP QoS metadata binding, scheduler, policer, counter, capability error, and last-check gauges
- **QoS capability Grafana panels**: the packaged Grafana dashboard now shows metadata binding, scheduler, policer, counter, capability error, and last-check gauges from the VPP QoS capability metrics
- **VPP LCP Grafana panels**: the packaged Grafana dashboard now includes VPP LCP pair, inconsistency, reconcile error, and last-check panels backed by the Prometheus LCP metrics
- **NMS telemetry schema registry**: `/api/nms/v1/telemetry/schemas` and the example HTTP collector expose per-path payload schema IDs and stable top-level JSON fields so collectors can validate and route snapshot payloads before polling or subscribing
- **NMS OTLP snapshot exporter**: the example HTTP collector can forward bounded telemetry snapshot events to an OpenTelemetry OTLP/HTTP logs endpoint as JSON log records
- **NMS snapshot event guardrail**: `/api/nms/v1/telemetry/snapshot` and the example HTTP collector now support `max_events` to bound one-shot telemetry event fan-out alongside timeout and payload byte budgets
- **NETCONF session scale validation**: NETCONF session counting now has regression coverage for hundreds of active sessions, numeric session lookup, CloseAll cleanup, and lock release accounting
- **Telemetry scale validation**: gRPC route telemetry snapshots now have regression coverage for larger route sets, payload byte accounting, and high-cardinality path de-duplication
- **EVPN remote VTEP dataplane**: EVPN VNI intent now accepts `remote-vtep` unicast endpoints and VPP southbound creates unicast VXLAN tunnels for L2/L3 VNIs while keeping multicast groups mutually exclusive
- **VPP VXLAN L3 dataplane plumbing**: VPP southbound validation and apply now support multicast VXLAN for L3 EVPN VNIs by creating L3 VXLAN tunnel interfaces, binding them to the routing-instance table, and deleting tunnels before stale routing-instance tables
- **NMS collector catalog interval hints**: the example HTTP collector decodes default, minimum, and maximum sample interval hints from telemetry catalog discovery responses
- **Telemetry CLI catalog interval hints**: `arca show telemetry paths` and `arca show telemetry paths live` print default, minimum, and maximum sample intervals when the catalog advertises them
- **NMS telemetry catalog interval hints**: `/api/nms/v1/telemetry/paths` advertises default, minimum, and maximum sample intervals in milliseconds for HTTP collector discovery
- **gRPC telemetry catalog interval hints**: `TelemetryService.GetTelemetryCatalog` advertises default, minimum, and maximum sample intervals in milliseconds for stream collectors
- **NMS collector encoding exclude filters**: the example HTTP collector can skip catalog-discovered snapshot paths when the advertised payload encoding matches `-exclude-encoding`
- **NMS collector alias exclude filters**: the example HTTP collector applies path, cardinality, and payload schema exclusions to snapshot paths selected by catalog aliases
- **NMS collector path exclude filters**: the example HTTP collector can skip selected telemetry paths or aliases after catalog discovery before requesting bounded snapshots
- **NMS collector catalog encoding filters**: the example HTTP collector can pass `-include-encoding` filters to telemetry catalog discovery before deriving snapshot paths
- **NMS telemetry catalog encoding filters**: `/api/nms/v1/telemetry/paths` accepts repeated `encoding` query parameters for HTTP collector discovery
- **Telemetry CLI catalog encoding filters**: `arca show telemetry paths` and `arca show telemetry paths live` can filter the catalog by payload encoding before showing collector inputs
- **gRPC telemetry catalog encoding filters**: `TelemetryService.GetTelemetryCatalog` accepts repeated payload encoding filters so collectors can explicitly discover JSON-compatible telemetry paths
- **NMS collector catalog default filters**: the example HTTP collector can pass `-include-default` to catalog discovery before deriving snapshot paths
- **NMS telemetry catalog default filters**: `/api/nms/v1/telemetry/paths` accepts `default=true` to return only default subscription paths
- **Telemetry CLI catalog default filters**: `arca show telemetry paths` and `arca show telemetry paths live` can show only the default subscription paths
- **gRPC telemetry catalog default filters**: `TelemetryService.GetTelemetryCatalog` can return only the default subscription paths alongside path, cardinality, and payload schema filters
- **NMS collector catalog path filters**: the example HTTP collector can pass `-include-path` filters to the telemetry catalog endpoint before deriving snapshot paths
- **NMS telemetry catalog path filters**: `/api/nms/v1/telemetry/paths` accepts repeated `path` query parameters that match canonical telemetry paths or advertised aliases such as `/evpn`
- **Telemetry CLI catalog path filters**: `arca show telemetry paths` and `arca show telemetry paths live` can filter the catalog by canonical path or advertised alias before showing collector inputs
- **gRPC telemetry catalog path filters**: `TelemetryService.GetTelemetryCatalog` accepts repeated path filters, including advertised aliases such as `/evpn`, alongside cardinality and payload schema filters
- **NMS collector catalog filters**: the example HTTP collector can pass include cardinality and payload schema filters to the telemetry catalog endpoint before deriving snapshot paths
- **Telemetry CLI live filter pushdown**: `arca show telemetry paths live` now sends cardinality and payload schema filters to `TelemetryService.GetTelemetryCatalog` instead of always fetching the full daemon catalog first
- **gRPC telemetry catalog filters**: `TelemetryService.GetTelemetryCatalog` accepts repeated cardinality and payload schema filters so gRPC collectors can discover only the path classes they plan to subscribe to
- **NMS telemetry catalog filters**: `/api/nms/v1/telemetry/paths` can filter the advertised catalog with repeated `cardinality` and `payload_schema` query parameters for HTTP collector discovery
- **Telemetry CLI catalog filters**: `arca show telemetry paths` and `arca show telemetry paths live` can filter the catalog by cardinality hint or payload schema ID before operators subscribe to high-churn paths
- **NMS collector payload schema filters**: the example HTTP collector can discover telemetry paths from the catalog and exclude selected payload schema IDs, such as `arca.telemetry.routes.v1`, before requesting bounded snapshots
- **Telemetry payload schema hints**: gRPC, NMS, and CLI telemetry catalogs now advertise stable per-path payload schema IDs so collectors can route and validate path-specific JSON payloads before subscribing
- **Telemetry path alias hints**: gRPC, NMS, and CLI telemetry catalogs now advertise accepted path aliases such as `/evpn`, `/running`, and `/cos` alongside canonical paths
- **Telemetry CLI live catalog**: `arca show telemetry paths live` now queries `TelemetryService.GetTelemetryCatalog` so operators can compare the connected daemon's telemetry catalog with the local CLI catalog
- **gRPC telemetry catalog**: `TelemetryService.GetTelemetryCatalog` now exposes supported telemetry paths, default paths, cardinality hints, event schema version, and encoding to gRPC collectors
- **Telemetry CLI path catalog**: `arca show telemetry paths` now prints the supported telemetry paths, cardinality hints, default membership, and descriptions without requiring a daemon connection for local collector discovery
- **Telemetry payload byte counts**: structured gRPC telemetry events and `arca show telemetry` output now include `payload_bytes` so local collectors can budget high-cardinality paths before forwarding events
- **NMS snapshot payload sizing**: telemetry snapshot responses now include per-event `payload_bytes` so collectors can identify which paths consume the configured payload budget
- **NMS collector cardinality filters**: the example HTTP collector can discover telemetry paths from the catalog and exclude selected cardinalities, such as `per-route`, before requesting bounded snapshots
- **Telemetry cardinality hints**: the NMS telemetry catalog now advertises per-path cardinality hints so collectors can distinguish single-object snapshots from per-route, per-interface, per-peer, and per-VNI payloads before subscribing
- **NMS collector example**: `examples/nms` now includes a standard-library HTTP collector for the schema-versioned status, telemetry catalog, and bounded telemetry snapshot APIs
- **EVPN CLI status**: `arca show evpn` now renders the EVPN/VXLAN overlay telemetry snapshot as a human-readable VNI summary
- **EVPN SNMP counters**: the read-only SNMPv2c subtree now exposes EVPN/VXLAN overlay configured, total VNI, L2 VNI, L3 VNI, and multicast VNI counters
- **EVPN Grafana panels**: the packaged Grafana dashboard now includes EVPN/VXLAN overlay configured, total VNI, L2 VNI, L3 VNI, and multicast VNI panels backed by the Prometheus overlay metrics
- **EVPN observability summary**: `/metrics`, `/api/status`, and `/api/nms/v1/status` now expose EVPN/VXLAN configured, total VNI, L2 VNI, L3 VNI, and multicast VNI counts for overlay intent monitoring
- **EVPN telemetry path**: structured telemetry and NMS snapshots now expose `/overlays/evpn` with sorted EVPN/VXLAN VNI intent, including L2 bridge-domain metadata, route targets, multicast source settings, and L3 routing-instance bindings
- **NMS telemetry snapshot API**: `/api/nms/v1/telemetry/snapshot` exposes one-shot structured telemetry snapshots over the Web API for HTTP-only collectors, with repeated `path` query parameters, timeout and payload byte budget guardrails, and the same telemetry event payloads used by the gRPC stream
- **VPP QoS capability diagnostics**: VPP southbound initialization now records class-of-service dataplane capability detection, including metadata binding, scheduler, policer, and operational counter support, and exposes the result through metrics and the Web/NMS status API
- **NMS telemetry catalog API**: `/api/nms/v1/telemetry/paths` exposes the supported structured telemetry paths, default path set, event schema version, and payload encoding for collector discovery
- **NMS operational status API**: the Web API now exposes `/api/nms/v1/status`, a schema-versioned JSON envelope for external NMS and collectors that need a stable read-only operational status shape
- **Telemetry CLI snapshots**: `arca show telemetry` now consumes the structured gRPC telemetry stream and prints selected telemetry events as JSON lines for local debugging and collector validation
- **Structured gRPC telemetry stream**: the internal gRPC API now exposes `TelemetryService.SubscribeTelemetry` for selected config, daemon, interface, routing, BFD, LCP, HA, routing-instance, and class-of-service paths with JSON payload events, interval sampling, one-shot snapshots, and gRPC flow-control backpressure
- **VPP VXLAN L2 dataplane plumbing**: VPP southbound validation and apply now support multicast VXLAN for L2 EVPN VNIs by creating bridge domains, creating VXLAN tunnel interfaces, bringing them up, and attaching them to L2 bridge domains with rollback coverage
- **FRR EVPN control-plane generation**: FRR file-backend generation now renders global BGP `l2vpn evpn` with `advertise-all-vni`, explicit L2 VNI route-targets, L3 VNI VRF bindings, and per-VRF EVPN route-targets while transactional mgmtd support is pending
- **EVPN/VXLAN VNI intent model**: CLI parser/serializer, validation, internal model conversion/clone/diff, NETCONF XML/YANG, and commit-time southbound safety gates cover L2/L3 `protocols evpn vni` configuration with explicit rejection for unsupported VPP dataplane modes

## v0.7.x - Core Router Parity (previous)

- **BFD peer/profile configuration**: parser, serializer, validation, internal model, diff, NETCONF XML/YANG, FRR file backend generation, and transactional `frr-bfdd` operations cover `protocols bfd profile` and `protocols bfd peer`
- **BFD protocol bindings**: BGP neighbors and OSPF/OSPFv3 interfaces can enable BFD directly, including reusable `protocols bfd profile` references
- **BFD static route monitoring**: static routes can be monitored by BFD with optional source address, multihop, and BFD profile settings in the FRR apply backends
- **Transactional static route validation**: direct FRR management operations reject invalid static route prefix, next-hop, distance, address-family, and BFD option combinations before building the candidate
- **Static route generation validation**: FRR generation rejects duplicate static route paths and address-family mismatches before file or transactional apply emits route configuration
- **Static route BFD profile validation**: transactional FRR apply rejects static route BFD profile references that are not part of the generated BFD profile set
- **BFD VRF reference validation**: transactional FRR apply rejects explicit BFD peers that reference VRFs outside the generated VRF set before building the candidate
- **BFD duplicate detection**: FRR config generation rejects duplicate BFD profiles and peers before file or transactional apply emits overlapping daemon configuration
- **BFD backend fallback**: the default transactional FRR backend applies explicit BFD sessions/profiles, static route BFD, profile-less BGP BFD, and profile-less OSPF BFD; arca-routerd falls back to the file backend for BGP/OSPF BFD profile bindings and OSPFv3 until FRR exposes those management YANG paths
- **BFD candidate editing**: candidate `set` replacement handles BFD profile, peer, BGP neighbor, and OSPF/OSPFv3 interface binding paths so updated BFD settings do not leave stale set lines behind
- **Standard FRR BFD daemon**: `bfdd` is documented and checked as part of the required arca-router FRR daemon set for BFD support
- **FRR apply preflight ordering**: transactional apply now builds and validates management operations before preparing VRRP Linux interfaces, and both FRR apply backends reject invalid VRRP groups before host-side VRRP preparation
- **FRR validation preflight**: the FRR southbound plugin now generates FRR artifacts and validates transactional management operations during commit validation, while preserving file-backend fallback for unsupported mgmtd paths
- **Route policy validation**: legacy and canonical config validation reject invalid IPv4/IPv6 prefix-list entries, unknown policy-statement prefix-list references, invalid route-policy protocols, neighbors, AS-path regexes, and community values before apply
- **Policy generation validation**: FRR generation rejects invalid or duplicate prefix-list and route-map objects, unknown route-map prefix-list references, and invalid route-map peer matches before file or transactional apply emits policy configuration
- **AS-path generation validation**: FRR generation rejects invalid or duplicate AS-path access-list objects before file backend emits BGP policy configuration
- **Generated policy reference validation**: FRR config generation rejects BGP/VRF route-map references and route-map AS-path matches that point to missing generated policy objects before file backend emits configuration
- **BGP generation validation**: FRR generation rejects invalid BGP router IDs, duplicate neighbors, and neighbor address-family mismatches before file or transactional apply emits BGP configuration
- **Transactional policy object validation**: direct FRR management operations reject invalid prefix-list and route-map names, sequence numbers, actions, prefixes, and address-family mismatches before building the candidate
- **BGP policy reference validation**: BGP group import/export policies are validated against configured policy-statements before FRR generation
- **Transactional BGP validation**: direct FRR management operations reject invalid BGP ASN, router-id, neighbor IP, remote-as, and address-family mismatches before building the candidate
- **OSPF generation validation**: FRR generation rejects duplicate OSPF networks/interfaces, OSPFv2 IPv6 networks, and unsupported OSPFv3 network statements before file or transactional apply emits OSPF configuration
- **Transactional OSPF validation**: direct FRR management operations reject invalid OSPF router-id, network, area-id, interface, metric, and priority state before building the candidate
- **Route policy prefix-list aggregation**: FRR generation aggregates same-family prefix-list matches per route-map entry so IPv4 and IPv6 policy matches render deterministically through both file and transactional backends
- **Route-map backend selection**: route-map source-protocol, peer, and AS-path matches fall back to the FRR file backend instead of being silently dropped by transactional apply
- **Transactional route-map reference validation**: direct FRR management operations reject BGP and VRF route-map references that are not included in the generated route-map set
- **BFD peer backend selection**: interface-less single-hop and source-less multihop BFD peers fall back to the FRR file backend because FRR mgmtd requires those fields as transactional session keys
- **Transactional VRF VPN validation**: direct FRR management operations reject invalid VRF VPN state such as missing ASN, missing route distinguisher, invalid route-targets, and route-map import/export without matching targets

## v0.6.x - Advanced Features (previous)

- **Advanced configuration model**: parser, serializer, validation, clone, conversion, and diff support for clustering, MPLS, VRRP, routing instances, class of service, and Web UI service settings
- **Candidate command replacement**: v0.6 scalar settings replace existing candidate lines instead of accumulating duplicates
- **Set-command idempotence**: repeated list-style set commands for interfaces, MPLS, routing-instances, cluster endpoints, and prefix-lists are deduplicated during parsing
- **Interface reference validation**: MPLS, VRRP, routing-instance, OSPF, and class-of-service interface references must point to configured interfaces before commit
- **L3VPN safety validation**: routing-instance VPN import/export settings fail commit validation before southbound apply when required route-targets, route distinguishers, or local AS settings are missing
- **Routing-instance policy hooks**: `vrf-import` and `vrf-export` reference configured policy statements in the v0.6 L3VPN service model
- **Directional VRF targets**: routing instances support shared `vrf-target` and directional `vrf-target import` / `vrf-target export` extended-community targets
- **NETCONF v0.6 XML model**: NETCONF get-config/edit-config and the embedded YANG model cover v0.6 system services, clustering, MPLS/VRRP, routing-instances, class-of-service, and non-sensitive security settings
- **NETCONF YANG capability**: server hello advertises the arca-router YANG module capability once the embedded model matches the implemented v0.6 XML schema
- **etcd datastore selection**: `arca-routerd` and embedded NETCONF can use the existing etcd-backed candidate/running datastore for clustered deployments
- **Cluster sync guard**: `chassis cluster sync etcd` commits must match the daemon's active etcd datastore backend and endpoints
- **Cluster observability**: `/api/status`, the Web UI, and Prometheus metrics expose datastore and cluster sync state
- **VPP LCP reconciliation observability**: VPP LCP cache reconciliation state is exposed through `/api/status`, the Web UI, Prometheus metrics, and SNMP OIDs
- **Class-of-service observability**: `/api/status`, the Web UI, Prometheus metrics, and SNMP OIDs expose CoS configured state, forwarding-class/profile counts, interface binding count, and intent-only enforcement state
- **Grafana class-of-service panels**: the packaged Grafana dashboard includes CoS configured, enforcement, forwarding-class, traffic-control profile, and interface binding panels
- **NETCONF listen configuration**: `security netconf ssh port` provides the default embedded NETCONF listen port when `--netconf-listen` is omitted
- **NETCONF interface operational state**: NETCONF `<get>` exposes live managed VPP interface status, MAC addresses, and counters when arca-routerd can collect them
- **gRPC managed interface state**: the internal gRPC API and `arca show interfaces` use the daemon's managed VPP state collector, including configured interface names such as `ge-0/0/0`
- **VPP queue placement telemetry**: managed interface operational state in gRPC, `arca show interfaces`, and NETCONF includes VPP RX/TX queue-to-worker placement when available
- **VPP QoS profile state**: managed interface operational state in gRPC, `arca show interfaces`, and NETCONF includes the bound class-of-service profile intent when available
- **FRR VRRP generation**: `--frr-apply-mode=file` can render `protocols vrrp` groups into FRR integrated interface configuration
- **Transactional FRR VRRP apply**: the default transactional backend renders `protocols vrrp` into FRR `frr-vrrpd` management candidate operations
- **VRRP Linux interface preparation**: FRR apply reconciles arca-owned macvlan interfaces with virtual MACs and host-prefix VIPs before applying VRRP configuration
- **FRR VRRP group visibility**: `/api/status` and the Web UI include per-group FRR VRRP state such as Master, Backup, missing, or inactive
- **VRRP CLI status**: `arca show vrrp` exposes FRR VRRP operational output through the daemon gRPC API
- **VPP LCP CLI status**: `arca show lcp` exposes cached VPP LCP reconciliation state through the daemon gRPC API
- **HA CLI status**: `arca show ha` exposes the control-plane HA convergence summary through the daemon gRPC API
- **Class-of-service CLI status**: `arca show class-of-service` exposes running CoS intent and intent-only scheduler/policer enforcement state through the daemon gRPC API
- **Standard FRR VRRP daemon**: `vrrpd` is part of the documented required FRR daemon set for appliance-router HA deployments
- **VPP MPLS interface forwarding**: `protocols mpls interface` enables or disables MPLS forwarding on managed VPP interfaces with rollback coverage
- **VPP L3VPN table plumbing**: routing-instance interfaces are bound to deterministic VPP IPv4/IPv6 FIB tables derived from route distinguishers
- **VPP interface counters**: operational interface state reads VPP stats socket counters for packet, byte, error, and drop visibility
- **FRR L3VPN import/export**: routing instances render FRR VRF and BGP VPN import/export configuration, including route targets and ordered policy-chain route-maps
- **VPP QoS profile binding**: class-of-service interface bindings apply output traffic-control profile intent to managed VPP interfaces with rollback coverage
- **Prometheus service configuration**: `system services prometheus` can enable the Prometheus and health endpoint from running configuration
- **SNMP service configuration**: `system services snmp` can enable the read-only SNMPv2c endpoint and set listen address, port, and community from running configuration
- **Read-only Web UI**: optional `--web-listen` HTTP dashboard and `/api/status` JSON endpoint backed by daemon observability state
- **Read-only config API**: Web UI exposes `/api/config` and a running configuration preview in set-command format
- **Web UI authentication**: password-backed `security users` enable HTTP Basic authentication and read-only RBAC for the dashboard APIs
- **Web configuration API**: `/api/config/validate` and `/api/config/commit` use the internal gRPC candidate workflow for authenticated operator/admin configuration changes
- **Browser configuration editor**: the Web UI can edit running config text, validate changes, show diffs, and commit through the Web configuration API
- **Web commit history**: `/api/config/history` and the dashboard expose recent configuration commits from the internal gRPC history API, and the browser panel refreshes after successful Web commits
- **Web UI configuration**: `system services web-ui` can enable the dashboard without a command-line flag

## v0.5.x – Production Hardening (previous)

- **Generated gRPC API**: `api/v1/router.proto` is compiled into typed Go stubs
- **Typed daemon/CLI RPC wiring**: `arca-routerd` and `arca` use generated gRPC clients and servers
- **CLI command rename**: the user-facing CLI command is now `arca`; packages no longer ship `arca-cli`
- **Transactional FRR apply**: `arca-routerd` defaults to `--frr-apply-mode=transactional`, using FRR management commit check/apply
- **FRR file backend retained**: `--frr-apply-mode=file` keeps the legacy full-file reload backend for recovery and compatibility
- **Prometheus metrics endpoint**: optional `--metrics-listen` HTTP endpoint exposes daemon, config, and NETCONF metrics
- **Health endpoint**: optional metrics server also exposes `/healthz`
- **SNMP observability endpoint**: optional `--snmp-listen` read-only SNMPv2c endpoint exposes daemon, config, and NETCONF metrics
- **Grafana dashboard**: dashboard JSON is included for the Prometheus metrics endpoint
- **Unified test coverage**: engine, diff, plugins, gRPC server/client, and daemon tests cover the hardened path
- **Legacy build removal**: old standalone daemon, CLI, and NETCONF command entrypoints have been removed
- **No migration tooling**: automatic migration tooling is intentionally not planned

## v0.4.x – Unified Architecture (previous)

- **Unified daemon** (`arca-routerd`): single process managing VPP, FRR, NETCONF, and CLI API
- **Struct-first configuration model** (`internal/model`): Go structs as the canonical config representation
- **Diff-based apply engine** (`internal/engine`): computes minimal changeset between old and new config
- **Plugin southbound** (`internal/southbound`): VPP and FRR drivers implement a common `Plugin` interface
- **gRPC internal API** (`internal/northbound/grpc`): typed RPC between daemon and CLI
- **Thin CLI client** (`arca`): stateless gRPC client replacing direct SQLite access
- **2-phase commit**: validate-then-apply with automatic rollback on failure

## v0.3.x – NETCONF Management & Security (previous)

- NETCONF/SSH subsystem for remote management (RFC 6241)
- Interactive CLI with commit/rollback
- Advanced policy options (prefix-lists, policy-statements)
- Security enhancements: password/SSH auth, RBAC (admin/operator/read-only), rate limiting, audit logging
- Configuration datastore with candidate/running config and commit history
- CI/CD pipeline for automated build, test, and release

## v0.2.x – Production VPP Integration (previous)

- Real VPP integration via govpp (VPP 24.10)
- FRR integration for dynamic routing protocols (BGP, OSPF, static routes)
- LCP (Linux Control Plane) exposing VPP interfaces to the Linux kernel
- Junos-like configuration syntax (`set` commands)
- arca for operational commands (`show interfaces`, `show route`, etc.)
- Static hardware definition via `hardware.yaml`
- systemd integration with VPP/FRR dependencies
- DEB/RPM distribution for Debian 12 / RHEL 9
