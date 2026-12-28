# 2〜3 台の VM で VXLAN と EVPN を検証する

[English](vxlan-lab.md) | 日本語

FRR が学習した VTEP と MAC を VPP に反映し、実際に転送できるかを検証します。プラグインと定期同期処理を直接起動するため、インストール済みデーモンの入れ替えや設定のコミットは不要です。

1. **VNI 10010（VPP）**：arca-router の VPP プラグインで両端に静的ユニキャストトンネルとブリッジドメインを作成します。各ブリッジに一時 TAP 経由で隔離した Linux ホストを接続します。両端から DF 付き ping（ICMP ペイロード 56 / 1422 バイト）を送信し、VPP の L2 FIB でアクセス側とトンネル側の MAC 学習を確認します。
2. **VNI 10020（FRR、`--evpn` 指定時）**：各ホストで既存 FRR とは別のパス空間に zebra と bgpd を起動します。arca-router が生成した設定で `192.0.2.0/29` 上に iBGP（AS 65000）をフルメッシュで確立します。3 台の場合、制御通信用の静的 VXLAN は A を中心とするスター型、動的 VXLAN はフルメッシュです。
3. **VNI 10020（VPP）**：テナント用の別の TAP で `198.51.100.0/29` の通信を発生させます。VPP が学習したローカル MAC を同期処理が Linux ブリッジのダミーポートに登録し、FRR が広告します。対向 MAC は VPP の転送表に登録され、ローカル MAC として再広告されないことを確認します。

## 検証結果

Debian 13（FRR 10.3）と Debian 12（FRR 8.4.4）で、両側に VPP `26.10.0-27~g69027bb09` と `af_packet` を使用しました。静的 VXLAN では計 12 回すべての ping に応答があり、両側の VPP がブリッジの各ポートで MAC を学習しました。

AlmaLinux 10.3（FRR 10.6.1、VPP `26.10.0-28~gfc97036`）を加えた 3 台では、各ルータが対向 VTEP を 2 台ずつ発見し、IP MTU 1450 の DF 付き ping が全 6 方向で計 18/18 成功しました。A のアクセスポートを停止すると Type 2 のみが撤回され、次に Linux VXLAN デバイスを停止すると Type 3（IMET）が撤回されました。B と C では A 宛ての動的トンネルが削除され、B・C 間の通信は 6/6 成功しました。

A の動的 VNI をプラグイン経由で削除・再適用すると、3 台のトンネルが復旧し、B と C に A の MAC が再登録されました。復旧後の DF 付き ping は 9/9 成功しました。

### BUM・スプリットホライズン・MAC 移動

`--third` を使う場合は 3 台すべてに Python 3 を導入します。各 VPP ブリッジの VXLAN ポート 2 本がスプリットホライズングループ 1 に属することを確認し、識別用の Ethernet フレームを全台のテナント TAP で計測します。A からブロードキャスト、未知ユニキャスト、マルチキャストを各 1 回送ると、B と C に各 1 回ずつ届き、A への戻りは 0 件でした。重複や折り返しがあれば失敗と判定します。

A の VPP 転送表から `02:00:00:00:20:ab` を削除し、Type 2 の撤回後に B で同じ送信元 MAC のフレームを送ると、C からのユニキャストは B だけに届きました。逆方向は B の広告を残したまま、A で同じ送信元 MAC のテナントフレームを 1 枚送信しました。試験からの FDB 操作や zebra への通知は行いません。C では対向 VTEP が A に変わり、リモートシーケンスは 1 になりました。次のユニキャストは A だけに届きました。測定対象は収束後の到達先で、移動中のパケット損失は測定していません。

`access-interface` がある場合、対向 MAC は VPP API で登録しますが、送信元ポートを固定する静的フラグは付けません。登録中はエージングせず、VXLAN ポートの学習は無効です。アクセスポートで同じ送信元を学習すると、そのポートに MAC が移り、通常のエージングが始まります。同期処理は対向経路の反映前にアクセス側の学習結果を読み、Linux FDB を更新して zebra に移動を通知します。すでにローカル広告済みの MAC については、その後 zebra が選択した対向経路を優先します。対向情報の取り込み専用 VNI は静的登録を維持します。

## 動的 EVPN

`arca-routerd` は VNI ごとに同期の要否を判定します。`remote-vtep` と `multicast-group` を両方省略すると動的 VNI になり、IPv4 の `source-address` が必須です。旧開発版の起動コマンドからは廃止された `--evpn-sync` を削除してください。以下は BGP ピアを設定済みで、`ge-0/0/1` に `10.0.13.1` がある場合の例です。

```text
set interfaces ge-0/0/2 description tenant
set protocols evpn vni 10020 type l2
set protocols evpn vni 10020 bridge-domain br20
set protocols evpn vni 10020 source-interface ge-0/0/1
set protocols evpn vni 10020 source-address 10.0.13.1
set protocols evpn vni 10020 access-interface ge-0/0/2
```

`remote-vtep` と `multicast-group` は省略します。アクセスポートには論理ユニットのないポートを使います。`vlan-id` を省略するとタグなしの専用ポートになります。デーモンには `ip`、`bridge`、ネットワーク管理権限、`vtysh` での zebra へのアクセス権が必要です。`arb10020`（ブリッジ）、`arv10020`（VXLAN）、`ara10020`（ダミー）を自動作成し、データストアからの復旧時に照合できた場合を除き、同名のデバイスがある場合はエラーになります。`access-interface` を省略した場合は Linux 側の VNI を別途用意し、対向情報の取り込みのみ行います。VPP のブリッジ ID 10020 はこの VNI 専用にします。

3 秒ごとに `vtysh` で zebra の VNI と MAC の JSON を取得し、発見済みのユニキャスト VTEP に対応する重複のないリモート MAC を登録します。読み取り失敗時や不完全な応答では直前の状態を保持し、正常な空テーブルを受け取れば削除します。反映結果は `vppctl show vxlan tunnel` と `vppctl show l2fib bd_id 10020` で確認します。

VPP のローカル MAC のエージング時間は 5 分です。正常に取得した転送表から MAC が消えると広告を撤回します。

### 2 リーフのマルチホーミング

Python 3.13、iproute2、ethtool、iputils、util-linux、FRR 10.3、VPP 26.10 を用意した検証用 Linux ホストで実行します。`mh.test` はホストと同じアーキテクチャ向けにビルドし、Python スクリプトと同じディレクトリに置きます。2 モードは順番に実行します。

```bash
CGO_ENABLED=0 go test -c -o scripts/mh.test ./internal/southbound/vpp
sudo unshare -n -m --propagation private -p -f --kill-child --mount-proc python3 -u scripts/evpn-mh-lab.py
sudo env ARCA_MH_MODE=single-active unshare -n -m --propagation private -p -f --kill-child --mount-proc python3 -u scripts/evpn-mh-lab.py
```

3 台の隔離リーフで FRR と VPP を起動します。リーフ 1・2 は VNI 10100 とタイプ 3 ESI を共有し、リーフ 3 に遠端ホストを接続します。BGP と VXLAN は同じ VTEP アドレスを使い、別々の veth 網で通信します。アクセス回線は VPP の AF_PACKET ポートです。Linux の `arb10100`、`arv10100`、`ara10100`（ダミーメンバー `arm10100`）は接続状態と MAC を zebra に通知します。内部 PVID 100 は各ブリッジ内だけで使い、顧客フレームにはタグを付けません。

転送中のリーフと遠端の同期ワーカーを再起動した後、CE 回線を切断・復旧します。次に CE・BGP・VXLAN の 3 回線を切ってリーフを隔離し、復旧します。`TRANSITION` は DF と遠端トンネル数が期待値になり、双方向の ping が成功するまでの時間です。別途 50 ms 間隔で連番付きブロードキャストを送り、欠損・重複・折り返しを数えます。切り替えごとに有効な各 PE の Type 1 経路 2 種類、フラッド通信の一重配送、既知ユニキャストの転送を確認します。最後に CE の両回線を切断し、遠端 VPP から MAC が消えることを確認します。

### タグ付きアクセス（v0.14）

上の例に VLAN 20 を追加し、同じポートに外側 802.1ad タグ 300、内側 802.1Q タグ 20 の QinQ 回線を収容します。

```text
set protocols evpn vni 10020 vlan-id 20
set protocols evpn vni 11020 type l2
set protocols evpn vni 11020 bridge-domain br11020
set protocols evpn vni 11020 source-interface ge-0/0/1
set protocols evpn vni 11020 source-address 10.0.13.1
set protocols evpn vni 11020 access-interface ge-0/0/2
set protocols evpn vni 11020 vlan-id 300
set protocols evpn vni 11020 inner-vlan-id 20
```

VPP はタグの組み合わせが完全一致したフレームだけを収容し、受信時にタグを除去、送信時に復元します。各 ID は 1～4094 です。同一ポートでタグの組み合わせを重複させたり、タグなし VNI と混在させたり、VTEP 送信元と兼用したりすることはできません。アクセス回線ではタグごとに 4 バイトの余裕を確保してください。`arca show evpn` の VLAN 欄には `20`、`300/20` と表示されます。

### 連続移動と Symmetric IRB

L2 試験では 3 台構成の `--evpn` コマンドに `--mobility` を追加します。IRB 試験は **Linux 検証機 1 台に使い捨てルーター 3 台**を構築します。VPP、FRR、`unshare`、iproute2、ping、Python 3、FRR 10.x では `mgmtd` が必要です。プロセス、ソケット、ネットワーク、FRR 設定を隔離します。VPP を 3 プロセス起動するため、4 CPU 以上と空きメモリ 4 GiB 以上を推奨します。

```sh
CGO_ENABLED=0 go test -c -tags integration -o vxlan.test ./internal/southbound/vpp
sudo python3 scripts/irb-lab.py ./vxlan.test --mobility --stability
```

スクリプトと試験バイナリは、隔離する `/tmp`、`/var/tmp`、`/run` の外に置きます。`--cycles 30` で C の Type 5 経路撤回と再広告を 30 回繰り返します。各回で A・B の IPv4/IPv6 経路と A の残存 ECMP パスを確認し、復旧後は C から各アドレスファミリーで 2 件ずつ TTL またはホップ制限 62 の応答を確認します。測定時間にはポーリングと 3 リーフ間の同期を含みます。既定は 1 回です。

Debian 13・FRR 10.3・VPP 26.10 で 30 回繰り返し、復旧後は 240/240 応答でした。各回のリーフ間の最大値を集計すると、撤回は 2,197～2,810 ms（中央値 2,496 ms）、復旧は 2,790～3,144 ms（中央値 3,105.5 ms）でした。

`--trunk` を追加すると、1 本の TAP で VLAN 20（ブリッジ）と QinQ 300/20（ルーティング）を扱います。タグの一致・不一致に応じて、2 つの MAC テーブルで学習結果を確認します。

Debian 13 上の隔離した 3 台で、各ブリッジは一致する試験フレームだけを学習しました。タグなし、VLAN 21、QinQ 300/21、QinQ 301/20、802.1Q の二重タグはどちらの表にも登録されませんでした。親ポート停止時の MAC 広告撤回と VNI 再作成後の復旧も確認しました。

`access-interface` があると、BGP EVPN アドレスファミリー全体に重複検出（180 秒間に 5 回の移動）と 30 秒間の抑制を設定します。zebra が重複と判定した MAC だけ、解除まで新規ローカル広告と対向 FDB への登録を抑えます。送信元の全通信を遮断する機能ではありません。試験では A・B 間で送信元を交互に移動し、抑制中は両方から送信します。C のシーケンスと転送先、無関係な端末の疎通、解除後に A だけに届くことを確認します。

C で観測したシーケンスは 2 → 3 → 4 と増え、競合中は 4 のまま転送先も B で安定しました。

両 VNI に同一の IPv4 VTEP と VRF を指定します。BGP ピア、上位回線、専用アクセスポートは設定済みとします。

```text
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:20010
set protocols evpn vni 11001 type l2
set protocols evpn vni 11001 bridge-domain tenant
set protocols evpn vni 11001 access-interface ge-0/0/2
set protocols evpn vni 11001 routing-instance BLUE
set protocols evpn vni 11001 source-interface ge-0/0/1
set protocols evpn vni 11001 source-address 10.0.13.1
set protocols evpn vni 11001 gateway-address 172.23.1.1/24
set protocols evpn vni 11001 gateway-address-v6 2001:db8:1::1/64
set protocols evpn vni 20010 type l3
set protocols evpn vni 20010 routing-instance BLUE
set protocols evpn vni 20010 source-interface ge-0/0/1
set protocols evpn vni 20010 source-address 10.0.13.1
```

`gateway-address` を指定すると Linux VXLAN・ブリッジ、アクセス側 BVI、VRF の BGP `network` 広告を自動構成します。IPv4 のみの場合は `gateway-address-v6` を省略します。ゲートウェイと組み合わせない場合は Linux L3 VNI を別途用意します。`show evpn vni 20010 json`、`show evpn rmac vni 20010 json`、`show ip route vrf BLUE json` で照合できます。元の経路種別を直接判定せず、SVI を通る導入済み BGP 経路と対向ルーター MAC を突き合わせ、VPP のテナントテーブルに等コスト経路を反映します。IPv6 では IPv4 射影アドレスをネクストホップに使います。試験では B・C から同じ `/32` を広告し、`maximum-paths ibgp 2` を設定します。BGP 側のマルチパス有効化は別途必要です。

管理対象 L3 VNI の削除前に、対向からの経路を広告元で撤回してください。経路が残った状態でブリッジを削除すると、試験中に FRR 10.3 の zebra が異常終了しました。同期済み経路が残る L3 VNI の変更は拒否し、正常終了時もそのテナントを保持します。永続設定からの起動時にはブリッジタグ、Linux リンク、BVI アドレス、テーブル、隣接情報を照合して引き継ぎます。3 リーフの IRB 試験は同期キャッシュの破棄・再構築後に経路撤回を確認します。次の単一ルーターの試験ではデーモンを実際に強制終了します。

`172.23.1.0/24`～`172.23.3.0/24` と `2001:db8:1::/64`～`2001:db8:3::/64` を別々のアクセスブリッジに収容し、全 6 方向で IPv4、IPv6 とも 18/18 成功しました（1,450 バイト、応答 TTL・ホップリミット 62）。C の Type 5 広告を撤回すると、A・B 間の経路を維持したまま C 宛てだけが消え、再広告後に疎通が復旧しました。A の共有 `/32` は 2 経路 → 1 経路 → 2 経路と変化しました。`vppctl show ip fib table 20010` とテーブル 0 を比較してください。

開発中に、IPv6 BVI の削除時に共有 VPP 26.10 が異常終了しました。現在は BVI 削除前に IPv6 リンクの参照を解放します。IRB 試験には上記の隔離環境を使用してください。

### VRF 間でアドレスが重複する場合のデーモン障害試験

[保守ラボの前提条件](../operations/maintenance.ja.md)に従い、開発版を展開します。実際の FRR、VPP、arca-routerd と隔離した端末 4 台を使います。アンダーレイはダミーポートで、対向 VTEP はありません。

```sh
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/managed-irb-lab.py "$lab/dev"
```

BLUE と RED でアクセス側の IPv4・IPv6 アドレスと転送先プレフィックスを重複させ、ゲートウェイ MAC と転送先のホスト番号を分けます。デーモンの `SIGKILL` 前、停止中、再起動後の各段階で端末の隣接情報を消去し、ARP・ND、両 VRF と既定テーブルの経路、自テナント内の転送と他テナントへの隔離を確認します。

Debian 13・FRR 10.3・VPP 26.10 で、転送試験は 36 件すべてが TTL またはホップ制限 63 で応答し、他テナント宛ては 12 件すべて応答なしでした。Linux ブリッジと VXLAN のインターフェース番号を維持し、再起動開始から 421 ms で設定を読み取れました。復旧後のコミットも成功しました。

停止を伴う更新試験には `--upgrade-from /path/to/old-frr /path/to/old-vpp` を追加します。`/run` と `/tmp` の外に amd64 Debian 用の展開先を 2 つ用意し、前者に `frr`、`frr-pythontools`、`libyang.so.2`、後者に `vpp`、`vpp-plugin-core`、`libvppinfra` を展開します。専用のマウント名前空間で旧版のツール・デーモン・モデル・プラグインを bind マウントし、識別用の設定をコミットして全プロセスを停止します。その後、同じ SQLite データベースとホストのバージョンで再起動します。パッケージのインストールスクリプトは実行しません。

FRR 8.4.4・VPP `26.10.0-26~g367623861` から FRR 10.3・VPP `26.10.0-27~g69027bb09` に切り替えました。旧版・更新後・デーモン停止中・再起動後の合計で転送は 48/48 応答、他テナント宛ては 16/16 件を隔離できました。416 ms は更新後のデーモン再起動から設定読み取りまでの時間です。更新作業中の通信停止時間は測定していません。

### デーモン異常終了からの復旧

VPP、FRR、Python 3、`unshare` を導入した検証専用の Debian 13 で、SQLite 対応の Linux バイナリを使用します。

```sh
go build -o ./arca-routerd ./cmd/arca-routerd
sudo python3 scripts/evpn-crash-lab.py ./arca-routerd
```

VLAN 20 で検証する場合は `sudo env ARCA_EVPN_TRUNK=1 python3 scripts/evpn-crash-lab.py ./arca-routerd` を実行します。VPP サブインターフェースの所有タグが異なる場合の引き継ぎ拒否と、正常終了時の撤去も確認します。

マウント・PID・ネットワーク名前空間、VPP、SQLite を隔離し、名前空間内の `vtysh` は試験用の応答を返し、FRR の再読み込みは模擬します。検証用デーモンを 2 回 `SIGKILL` し、起動設定ファイルなしで再起動します。Unix ソケットの接続、トンネル・MAC の引き継ぎ、Linux リンク番号の維持、停止中の経路撤回の反映、再登録、正常終了時の撤去を確認します。サービスマネージャーの再起動待ち時間は含みません。

Debian 13 では、1 回目は再起動から 0.16 秒で Unix ソケットに接続でき、2 回目は 0.15 秒で古いトンネルと MAC の削除を確認しました。どちらもトンネル 1 本と MAC 1 件を引き継ぎました。FRR の応答を模擬した実測例で、本番環境の収束時間を示すものではありません。

データストアから起動した場合に限り、管理下の動的 VNI を引き継ぎます。VPP のブリッジタグ・所属ポート・トンネル終端、管理対象の Linux デバイスの別名・種類・VXLAN 設定を照合し、対向 MAC とダミーポートの広告を読み戻します。ログは `Resumed EVPN forwarding state` です。識別情報のない既存リソースや設定の不一致はエラーになります。対象は収束後のデーモン異常終了で、VPP と Linux 側の状態が残っている場合です。構成途中の異常終了やホスト全体の同時障害は対象外です。アクセス付き VNI の対向 MAC を静的登録していた旧ビルドから更新する場合は、先に旧デーモンを正常終了して互換性のないエントリを撤去してください。

所有権が一致しない場合は、VPP ブリッジのタグと Linux 各リンクの `ifalias` を比較し、VNI、ローカル IP、所属ポートを保存済み設定と照合します。異常終了試験ではダミーポートの別名を意図的に変更し、リンクやトンネルを削除せずに起動を拒否することを確認した後、元の別名に戻して再起動します。

```sh
vppctl show bridge-domain 10020 detail
ip -j -d link show dev arb10020
ip -j -d link show master arb10020
bridge -j fdb show dev ara10020
```

MAC 移動後は `ara10020` の静的エントリに `extern_learn` が残る場合があります。MAC の所在は現在のブリッジポートで判断してください。

## 実行手順

検証専用の Linux amd64 ホスト 2〜3 台に VPP 26.10、`ip`、`bridge`、`ping` を用意します。SSH 鍵認証と対話なしの sudo が必要です。`--evpn` を使う場合は全台に FRR を導入します。操作端末には Python 3、SSH、リポジトリ指定の Go を用意します。テスト用 Linux バイナリを各 VM に一時転送して root で実行するため、信頼できるソースを使ってください。

IPv4 で疎通できる MTU 1500 のリンクを使います。テスト中はほかの設定変更を行わないでください。開始時に両側の VPP にブリッジドメインや VXLAN トンネルがないことが条件です。以下の SSH 接続先、**VPP 上のインターフェース名**、アンダーレイの自 IP アドレスを環境に合わせて置き換えます。

```bash
python3 scripts/vxlan-lab.py --evpn \
  debian@router-a host-ens20 10.0.13.1 \
  debian@router-b host-ens20 10.0.13.2 \
  --third alma@router-c host-eth1 10.0.14.2
```

2 台の場合は `--third` とその引数を省略します。さらに `--evpn` を省くと静的 VXLAN の転送テストのみ実行します。全台で `PASS` を確認してください。通常終了時には検証用のリソースを削除し、VPP にブリッジドメインとトンネルが残っていないことを検査します。中断時は全台で `ip netns list`、`vppctl show tap`、`vppctl show vxlan tunnel`、`vppctl show bridge-domain` を確認してください。検証用の名前空間は `arca-vxlan-lab` と `arca-vxlan-tenant`、FRR の作業ディレクトリは `/run/frr/arca-lab-*` です。

## 安定性の検証

3 台構成のコマンドに `--stability` を追加します。各検証用 zebra の VTY ソケットを一時的に移動し、読み取りが 2 回失敗した後も通信できることを確認して元に戻します。続いて A の検証用 bgpd を再起動し、Linux VXLAN リンクの停止・起動を 3 回繰り返します。その間 B・C 間では 100 ms 間隔で双方向に IP 長 1450 バイトの DF 付き ping を送信します。`STABILITY` 行にある収束時間にはポーリングと操作端末との同期時間が含まれます。

各方向 400 回送信し、最後の応答を待ちます。応答が 1 件でも欠けた場合や障害試験が測定期間に収まらなかった場合は失敗と判定します。

MAC 移動の検証後に実施した固定回数の試験では、約 40.3 秒間に各方向 400/400、合計 800/800 の応答を確認しました。

以前の可変長試験では、B・C 間で約 32.8 秒間に各方向 326/326 の応答がありました。A の bgpd 再起動とリンクの停止・起動 3 回において、撤回に 2.29〜3.09 秒、再参加から再収束までに 2.74〜3.18 秒かかりました。これらは別々に測定した時間です。連続測定の対象は B・C 間であり、障害対象 A との無停止通信を示すものではありません。

VPP の再起動は、`unshare`、`vpp`、`vppctl`、Go を用意した検証専用の Linux ホストで別途試験します。

```bash
go test -c -tags integration -o restart.test ./internal/southbound/vpp
sudo env ARCA_EVPN_RESTART_LAB=1 ./restart.test -test.v -test.run '^TestEVPNRestartLab$'
```

専用のネットワーク名前空間と API ソケット、PCI タグ付きループバック、固定の FRR スナップショットを使います。プラグインの正常再起動と同一 VPP への API 再接続を確認した後、検証用 VPP のみを 2 回強制終了して再起動します。2 回目は 4 秒間停止し、毎回インターフェース番号を変えます。各回の起動準備完了後 20 秒以内に、送信元 IP、アクセスポートのブリッジ接続、トンネル 1 本、リモート MAC 1 件が自動復旧することが合格条件です。停止中のパケット損失や systemd 配下の `arca-routerd` 自体の再起動はこの試験の対象外です。

Debian 13 と VPP `26.10.0-27~g69027bb09` では、アクセスポート番号が 2 → 3 → 4 と変わり、各回の VPP と検証用ポートの準備完了から 1.04 秒、0.22 秒で復旧を確認しました。停止時間を除いた実測例で、3 秒周期の同期処理が次に動くタイミングによって変動します。

EVPN の設定にかかわらず、`arca-routerd` は VPP API の control ping が返すプロセス ID を監視します。同じプロセスへの再接続なら転送表を維持します。PID が変わった場合はポートを再検出し、コミット済みの設定を VPP に再適用します。復元処理はコミットと同時に実行せず、失敗時は再試行します。試験では 3 回目の VPP 再起動で、EVPN 未設定時のインターフェースと IP アドレスの復元も確認します。

管理対象のアクセス VNI では、Linux 側の制御用デバイスを維持し、新しい番号で VPP のアクセスポートを接続します。動的 VNI だけが zebra を再度読み取り、トンネルと MAC を復元します。ログの `VPP configuration restored` は対向経路を取り込む前に出るため、トンネルと L2 FIB も確認してください。同期処理と Linux VNI が VPP 停止中も残っていることが前提です。
