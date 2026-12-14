# v1.0 の検証結果

[English](readiness.md) | 日本語

**未完了：24 時間のリソース検証。** 開発版の
[4 時間の設定変更試験](maintenance.ja.md#four-hour-configuration-churn)
では、各 OS で 2,880 回コミットし、ICMP は各 720,100/720,100 応答でした。
別々の試験時間を合算して連続 24 時間の安定性を判定することはできません。

## 経路数と復旧時間

`5bdc578`、VPP 26.10、仮想 AF_PACKET リンクでの実測です。時間の単位は ms です。

| 測定項目 | Debian 12 | Debian 13 | AlmaLinux 10.3 |
| --- | ---: | ---: | ---: |
| FRR | 8.4.4 | 10.3 | 10.6.1 |
| 10,000 経路・隣接固定：追加 / 撤回 | 9,969 / 3,946 | 14,228 / 4,666 | 13,115 / 4,782 |
| 10,000 経路・動的 ARP：追加 / 撤回 | 9,655 / 3,456 | 13,479 / 4,604 | 14,713 / 4,801 |
| 再起動後の準備完了：routerd / FRR / VPP | 523 / 79 / 1,281 | 339 / 178 / 1,181 | 232 / 176 / 1,307 |
| VPP 再起動：ICMP 最大応答間隔 / 欠損数 | 1,263.96 / 52 | 1,220.00 / 50 | 1,277.94 / 60 |
| HA：転送復旧 / 新主系の同期正常 | 2,805 / 3,013 | 3,120 / 3,519 | 2,999 / 3,523 |
| HA：UDP 受信数 / 切替時の欠損数 | 24,041 / 55 | 24,055 / 62 | 24,076 / 59 |

- [静的経路](maintenance.ja.md#test-static-route-scale)：試験した最大の一括変更は単一ネクストホップの IPv4 `/32` 10,000 件です。zebra・VPP で全件を照合し、3 宛先への 9 件は収束後に全件応答、撤回後は応答ゼロでした。動的 ARP では各 OS で初期学習時に 2 件、Debian 12 では再学習時にも 2 件欠損しました。固定時の記録は変更後の隣接表のみです。
- [個別再起動](maintenance.ja.md#measure-recovery)：各プロセスの準備完了は 5 秒以内が条件です。routerd・FRR は条件どおり欠損ゼロでした。VPP は最大応答間隔を 5 秒以内とします。直結網での試験であり、ルーティングプロトコルの再収束は別に測定します。
- [IPv4 VRRP](maintenance.ja.md#test-ipv4-gateway-failover)：転送復旧は 5 秒以内、新主系の同期正常は 15 秒以内が条件です。主系停止中・再参加後の各 10 分間に切替時以外の欠損、逆転、重複はありませんでした。etcd 1 台、片方向 UDP での試験で、定足数喪失・分断・戻り通信は対象外です。

## 負荷試験中の管理操作

`7696e49` のパッケージを展開し、`--seconds 5400` で各 90 分間試験しました。
`--min-seconds 5400`、`--evidence-dir`、`--package-dir` で再検証し、各 OS で CLI・デーモンの SHA256、1,080 回のコミット、全 1,080 回の設定バージョン一致、ICMP 270,100/270,100 応答を確認しました。
設定バージョンの照合対象はコミット応答、テレメトリー、Web、NMS、Prometheus です。NETCONF 応答も検査しましたが、コミット別の説明を記録する前の試験です（`verified_netconf_cycles: 0`）。

| OS | RTT 平均 / 最大 (ms) | コミット / 管理操作 p99 (ms) | 最大測定間隔 (秒) | RSS (KiB) | 生存ヒープ (バイト) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Debian 12 | 17.237 / 24.864 | 7.838 / 161.512 | 5.061 | 68,300 → 68,544 | 2,978,288 → 2,993,520 |
| Debian 13 | 17.883 / 24.527 | 6.956 / 165.363 | 5.073 | 61,992 → 64,296 | 3,022,184 → 3,016,712 |
| AlmaLinux 10.3 | 4.121 / 6.411 | 5.485 / 153.522 | 5.057 | 63,364 → 64,064 | 3,039,872 → 3,039,424 |

矢印は 22.5 分ずつに分けた第 2 区間と最終区間の中央値を示します。生存ヒープには GC 回数が増えた測定値だけを使いました。ファイル記述子数、ソケット数、goroutine 数の中央値は両区間とも順に 20、5、46 でした。
RSS 中央値の増加が最大だった Debian 13（2,304 KiB 増）では、生存ヒープの中央値は 5,472 バイト減少しました。24 時間試験でも両者を分けて追跡します。

## 更新の判断

[互換性ポリシー](../compatibility.md#compatibility-guarantees)
では v1.x 内で文書化された `set` 構文と NETCONF 設定 XML の互換性を維持します。
更新先の CLI で `arca check upgrade` を実行し、旧パッケージと対応するデータベースのバックアップを保管してください。
[パッケージ復元試験](maintenance.ja.md#test-debian-package-scripts-and-systemd)
の更新元は上記 3 OS とも v0.20.0 です。Ubuntu 24.04 と EL9 にもパッケージを配布しますが、この表の検証対象外です。

EL10 の IPv6 出力 ACL には[検証済みのプラグイン構成](../compatibility.md#ethernet-lab-v0140-candidate)を使います。
IPFIX 輻輳とネイティブのトラフィック管理は[物理 NIC チェックリスト](../physical-nic-lab.md)を参照してください。

残る 24 時間試験では、同じ候補ビルドを使い、
[隔離ラボ](maintenance.ja.md#rehearse-a-binary-upgrade-under-traffic)
で `--seconds 86400` を指定してコンソールと証跡ディレクトリを保存します。
別途パッケージを検証し、Python 3.11 以降で照合します。

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/dev" --seconds 86400 \
  --evidence-dir "$lab/run-01" >"$lab/churn.log" 2>&1
sudo python3 scripts/churn-report.py "$lab/churn.log" --min-seconds 86400 \
  --evidence-dir "$lab/run-01" --package-dir "$lab/dev" --require-netconf
```

起動直後を除き、RSS、GC 後の生存ヒープ、ファイル記述子数、ソケット数、goroutine 数の中央値を比較します。
増加が続く場合や GC の測定値がない場合は承認前に原因を調べます。照合成功は測定範囲と記録の整合性を示し、リークの有無は別途判断します。
