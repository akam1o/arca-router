# Linux ホスト 2 台の間でパケットを転送する

[English](quick-start.md) | 日本語

[インストール](install.ja.md)直後の running 設定がない環境で始めます。両端のホストを別々の仮想ネットワークに接続します。直結経路だけで確認できます。

```mermaid
flowchart LR
  A["A: 192.0.2.2/30"] ---|ge-0/0/0| R["arca-router"]
  R ---|ge-0/0/1| B["B: 198.51.100.2/30"]
```

## 1. ポートを識別する

```bash
ip -br link
lspci -D | grep -i ethernet
readlink -f /sys/class/net/*/device
```

VM の NIC を MAC と PCI アドレスで照合します。`af_packet` はホスト側の ARP と IPv6 アドレス自動生成を無効化するので、**管理用 NIC は指定しないでください**。転送用 NIC は DHCP と IP アドレスを設定せずリンクを上げます。`/etc/arca-router/hardware.yaml` に以下を記載し、PCI アドレス 2 件を実機の値に置き換えます。

```yaml
interfaces:
  - name: ge-0/0/0
    pci: "0000:03:00.0"
    driver: af_packet
  - name: ge-0/0/1
    pci: "0000:04:00.0"
    driver: af_packet
```

## 2. ルータの初期設定

`/etc/arca-router/arca-router.conf` に次の行を保存します。両ファイルとも `arca-router` ユーザーが読めるようにします。running 設定が保存された後の変更には [CLI](../operations/maintenance.ja.md) を使います。

```text
set system host-name lab-r1
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/30
```

```bash
sudo systemctl enable --now arca-routerd
arca show configuration
arca show interfaces
arca show lcp
arca show routes
```

両アドレスと各ポートの Linux Control Plane（LCP）ペアを確認します。不足があればホストを設定する前に[割り当てを確認](../operations/troubleshooting.ja.md)します。

## 3. 両端のホストを設定する

各ホストの `eth1` を検証用インターフェース名に置き換えます。再起動で消える一時設定です。

**Host A**

```bash
sudo ip link set eth1 up
sudo ip addr add 192.0.2.2/30 dev eth1
sudo ip route add 198.51.100.0/30 via 192.0.2.1
ping -c 3 192.0.2.1
```

**Host B**

```bash
sudo ip link set eth1 up
sudo ip addr add 198.51.100.2/30 dev eth1
sudo ip route add 192.0.2.0/30 via 198.51.100.1
ping -c 3 198.51.100.1
```

## 4. A から転送を確認する

```bash
ping -c 3 198.51.100.2
```

B から 3 回応答があれば往復の転送を確認できました。ゲートウェイにだけ届く場合は B の戻り経路と ICMP の許可設定を確認します。次は[ルーティング設定](../configuration/routing.ja.md)に進みます。
