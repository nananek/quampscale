# 設計と脅威モデル

quampscale は、エージェントが自分の Tailscale 認証情報で作業するための使い捨て Alpine Linux VM（キャンプ）を、ホスト上の単一バイナリで起動する。

## 構成

```text
host
  quampscale conf.yml
    ├─ ベースイメージ: Alpine 3.25.1 cloudinit qcow2 (SHA-512 検証、キャッシュ)
    ├─ overlay.qcow2: ベースイメージを backing にした差分ディスク (disk_gib に拡張)
    ├─ seed.iso: NoCloud の user-data / meta-data
    ├─ 任意の bearer プロキシ: ホスト側 vsock リスナ (実 bearer を保持)
    └─ qemu-system-x86_64
         ├─ serial stdio <-> 端末 (kernel / OpenRC / サービスログ)
         ├─ virtio-net (QEMU user networking)
         ├─ 任意の vhost-vsock-pci (guest CID)
         └─ 任意の virtio-9p-pci (ホストディレクトリ)

guest (Alpine Linux)
  cloud-init
    ├─ bootcmd: イメージ同梱の alpine ユーザー (uid 1000) を削除
    ├─ users: agent (uid/gid 1000、/bin/bash、公開鍵ログイン)
    ├─ write_files: quampscale-provision.sh / tailscale-authkey / mounts / init-agent / vsock-port
    └─ runcmd: quampscale-provision.sh
         ├─ パッケージ導入 (bash, git, curl, nftables, openresolv, openssh, socat, tailscale)
         ├─ sshd 設定 (agent のみ、公開鍵のみ、非 tailscale0 からの 22 番を nftables で拒否)
         ├─ tailscaled 起動 -> nftables 読み込み (agent uid の出力制限)
         ├─ 任意の vsock ブリッジ: 127.0.0.1:18080 -> ホスト vsock プロキシ
         ├─ 9p マウント -> init_scripts (agent として実行)
         ├─ quampscale-logs 起動 -> tailscale up (認証 URL をコンソールへ)
         └─ tailscaled の常駐と OpenRC サービス有効化
```

## ネットワーク制限

主たる境界は VM とホスト側の nftables にある。ゲスト内 root ではなく、ホスト側の QEMU と VM 境界が隔離の主体になる。

ゲスト内の nftables (`inet quampscale`) は `agent` の uid (`id -u agent` = 1000) のパケットだけを対象にする。

```nft
table inet quampscale {
  chain output {
    type filter hook output priority filter; policy accept;
    # 任意: bearer プロキシを設定したときだけ足される
    meta skuid 1000 ip daddr 127.0.0.1 tcp dport 18080 accept
    meta skuid 1000 counter drop
  }
  chain input {
    type filter hook input priority filter; policy accept;
    iifname != "tailscale0" tcp dport 22 counter drop
  }
}
```

- `agent` が作ったソケットの IPv4/IPv6 出力はすべて落とす。bearer プロキシ設定時だけ、guest loopback のプロキシ入口 (`127.0.0.1:18080`) への TCP を許可する。
- agent は tailnet の他ノードや LAN、WAN、loopback の他ポートへ直接出られない。ホスト側プロキシとの通信は vsock を使い、nftables の IP フィルタの対象外になる。ゲスト内の root プロセス (`socat` ブリッジ) が loopback TCP から vsock へ中継する。
- Tailscale は SSH の入力経路として使う。sshd への非 `tailscale0` 入力は落とす。`--accept-routes` は使わない。
- 入力側は `tailscale0` 以外から SSH (22) を落とす。`eth0` で張られた SSH セッションを `agent` が引き継いでも、シリアルや LAN 経由で外部へ出る経路にはならない。
- root で動く `tailscaled` と `sshd` は制限対象外。`tailscaled` は参加と WireGuard/DERP のために `eth0` を使う。`/run/tailscale` と `tailscaled.sock` は root 専用 (0700/0600) にし、agent が非 root でも使える LocalAPI (`dial` / `ping` / `status` 等) を塞ぐ。
- ベースイメージやパッケージに含まれる setuid/setgid バイナリはプロビジョニング時に権限を落とす。setuid-root で動く `traceroute` などは、作成するソケットの UID が 0 になり `meta skuid 1000` に一致しないため、そのままだと通信制限を迂回する。
- ローカルの UNIX ドメインソケットや、root サービスがすでに持っているファイル記述子はこのルールでは扱わない。VM 内の root 権限を奪われた場合は境界が破れる前提で、ホスト側の QEMU サンドボックスと 9p の公開範囲で影響を抑える。
- `agent` のログインシェルは root 所有の `/usr/local/bin/quampscale-agent-shell` にし、`setpriv --no-new-privs --seccomp-filter /etc/quampscale/agent-seccomp.bpf -- /bin/bash` で bash を起動する。SSH セッションと `init_scripts` の全子孫に `no_new_privs` と seccomp フィルタが継承される。フィルタは x86_64 以外の ABI を kill し、`socket(AF_VSOCK)` と `mount` / カーネルモジュール / `bpf` / `userfaultfd` / `keyctl` / `unshare` / `io_uring` などを EPERM にする。
- nftables は `AF_VSOCK` をフィルタできないため、vsock デバイスを付ける構成でも agent が vsock ソケットを直接作れないようにする。ゲスト内 root の `socat` ブリッジだけが vsock を使う。

## Bearer プロキシと vsock

ホスト側に実 bearer を置き、ゲストには `Authorization: Bearer REPLACE_HERE` だけを送らせる。ホストの TCP ポートは公開せず、ゲストとの通信用に vhost-vsock-pci を追加する。ホスト側プロキシは AF_VSOCK の空きポートで待ち受け、割り当てたポート番号だけを cloud-init の `/etc/quampscale/vsock-port` に書く。リスナは QEMU に割り当てた guest CID 以外からの接続を拒否する。

ゲスト内（root）では `socat` が `127.0.0.1:18080` で待ち受け、vsock (`VMADDR_CID_HOST=2`) でホストへ中継する。agent の nftables には `127.0.0.1:18080` への TCP だけを許可するルールを追加する。ゲストの loopback は外部に公開されず、ホスト側も TCP ポートを開かない。

プロキシのルーティングは `http://127.0.0.1:18080/<name>/...` の `<name>` を `conf.yml` の `bearer_proxies` と完全一致で探し、そのエントリの `target` にだけ転送する。`Host` ヘッダや絶対 URL では転送先を変えられず、未知の `<name>`、`.` / `..` を含むパス、`CONNECT` は拒否する。実 bearer はホスト側プロセスのメモリにだけ置き、user-data・ゲストのファイル・ログには出さない。`bearer` を省略したサイトは認証なしで転送し、ゲストから届いた `Authorization` / `Proxy-Authorization` は除去する。応答はバッファせずにストリーミングし、`text/event-stream` の SSE もイベントごとに転送する。

ホスト側プロキシが上流へ接続する経路はホストのネットワーク（Tailscale を含む）なので、上流の到達可否はホストの Tailscale ACL などの影響を受ける。そのうえで `conf.yml` に書いた `target` 以外へは転送しない許可リストとして機能する。

## ユーザーとファイルシステム

- イメージ同梱の `alpine` ユーザー (uid 1000) を cloud-init の `bootcmd` で削除し、`agent` を uid/gid 1000 で作る。ホスト側の一般的なユーザー (uid 1000) と 9p マウントの所有者を揃えるため。
- `agent` は wheel などの管理グループに入れず、sudo/doas の権限も与えない。`sshd` は `AllowUsers agent`、`PermitRootLogin no`、`PasswordAuthentication no`、`KbdInteractiveAuthentication no` で設定する。`agent` のシェルは seccomp を適用するラッパーで、`init_scripts` も同じラッパー経由で実行する。
- 9p は `security_model=mapped-xattr` で QEMU 非特権実行のまま使う。`read_only: true` のときは QEMU の `readonly=on` とゲストの `ro` マウントを両方付ける。
- ゲストのルートファイルシステムは overlay にだけ書かれ、終了時にディスクごと消える。ホストに残るのは明示的に `mounts` で公開したディレクトリへの書き込みだけ。

## 認証とログ

- プロビジョニングで `/etc/motd` を生成し、`sshd` に `PrintMotd yes` を設定する。内容はビルドした quampscale のリビジョンとリポジトリの URL だけにする。

- ベースイメージは `https://cdn.alpinelinux.org/v3.25/releases/cloud/alpine-3.25.1-x86_64-cloudinit-r0.qcow2` を取得し、SHA-512 をコード内の固定値と照合する。取得物は `~/.cache/quampscale/` に置く。
- `ts_authkey` は cloud-init の `write_files` で `/etc/quampscale/tailscale-authkey` (0600, root) に置き、`tailscale up --auth-key=file:...` で使う。成功後に削除する。指定しない場合は `tailscale up` が標準出力に認証 URL を出すので、`quampscale-logs` 経由でコンソールに表示される。
- Tailscale ノードには `ts_tags` を `--advertise-tags` として渡し、`--accept-dns=true` で MagicDNS を使う。tailnet の ACL 側でそのタグを付けられること、およびタグ付きノードから目的のノードへ許可されていることが前提。
- Alpine には systemd/journald がないため、`serial-getty` 相当の cloud-getty を止めたうえで、`quampscale-logs` がログファイル群を `ttyS0` へ `tail -F` する。kernel と OpenRC の起動ログはそのままシリアルに出る。agent が書き込めるログは端末制御文字 (C0 制御文字) を除いてからシリアルへ出す。
- 初回の `apk` より前に IPv4 の default route が付くのを待つ。Alpine cloud image の dhcpcd は QEMU user networking で数秒かかることがあるため。

## 初期化スクリプト

`init_scripts` の各断片は 1 つの bash スクリプト (`/etc/quampscale/init-agent.sh`) にまとめ、プロビジョニング中に `su -s /bin/bash -c 'export HOME=/home/agent; cd /home/agent; exec /etc/quampscale/init-agent.sh' agent` で実行する。スクリプトは root 所有 0755 で、`set -euo pipefail` が先頭に付く。9p マウントの後、tailscale up の前に実行される。

## 既知の制限

- 起動ごとに使い捨てで、状態は永続化しない。永続化が必要ならホスト側の 9p マウントを使う。
- ベースイメージの更新は手動。Alpine のリリースや cloud image のリビジョンを上げるときは、`internal/image/image.go` の URL・ファイル名・SHA-512 を更新して作り直す。更新の検知には `nvchecker.toml` を使う。
- シリアルコンソールにログインプロンプトは出さない。ログインは tailnet 経由の SSH のみで、トラブル時はコンソールログを読む。
- SSH ログイン時の `/etc/motd` に、ビルドした quampscale のリビジョンとリポジトリの URL を表示する。
- ホスト側ユーザーが uid 1000 でない場合、9p 上の所有者とゲストの `agent` (1000) がずれる。その場合はホスト側の所有権・権限で調整する。
