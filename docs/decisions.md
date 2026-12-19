# 技術選定の記録

日付: 2026-12-19

## 言語と配布物

- **採用: Go (CGO_ENABLED=0 の静的バイナリ、単一コマンド `quampscale`)**。quagent と同じ言語・ビルド規約に揃える。HTTP 取得、YAML、QEMU 起動、seed ISO 作成を 1 バイナリで扱える。
- **却下: Rust / C**。この規模ではビルド環境と依存管理の手間が増える。C は YAML と HTTP の扱いが重くなる。
- **却下: コンテナイメージ (distroless 等)**。ホストの `/dev/kvm`、`qemu-system-x86_64`、`qemu-img`、`xorriso` と対話的なシリアル標準入出力が必要で、コンテナ化しても隔離上の利点がない。バイナリ自体は静的リンクで配布する。
- 依存は `gopkg.in/yaml.v3` のみ。設定ファイルの未知フィールドを拒否するために `KnownFields` を使う。

## ベースディストリ

比較した x86_64 cloud image のサイズ（2026-12 時点の配布物）:

| 候補 | サイズ | 特徴 |
| --- | --- | --- |
| Alpine 3.25.1 tiny cloud | 101 MiB | 最小。tiny-cloud ベースで、標準の cloud-init `#cloud-config` との互換範囲を別途確認する必要がある |
| Alpine 3.25.1 cloudinit cloud | 164 MiB | 標準の cloud-init 26.2.1 入り。Alpine の virt カーネル、`tailscale` / `tailscale-openrc` パッケージあり。OpenRC、musl |
| Debian 13 genericcloud | 326 MiB | systemd + journald + cloud-init。Tailscale は Debian 標準リポジトリにないため別途導入が必要 |
| Arch Linux cloudimg | 543 MiB | systemd + cloud-init。rolling 更新。quagent と同じだが大きい |

- **採用: Alpine 3.25.1 cloudinit cloudimage (x86_64)**。最小級のサイズで、cloud-init の `#cloud-config` をそのまま使え、Tailscale と OpenRC サービスが Alpine のリポジトリから入る。Landlock は採用しない。seccomp は `setpriv` で適用できる。
- **却下: tiny cloud 版**。101 MiB と小さいが、bootstrap が tiny-cloud で、今回使う `bootcmd` / `users` / `write_files` / `runcmd` の互換確認が追加で必要になる。
- **却下: Debian 13 / Arch**。systemd と journalctl は便利だが、イメージが 2〜3 倍以上大きい。journald がなくてもログはシリアルへ流せるので、サイズを優先した。
- 更新は unattended-upgrades を入れず、ベースイメージの URL・ファイル名・SHA-512 のピン留めを上げて作り直す。固定 SHA-512 は `internal/image/image.go` に置く。
- **採用: ベースイメージの更新検知に nvchecker (`nvchecker.toml`) を使う**。`latest-stable/releases/cloud/` の一覧を regex source で読み、x86_64 cloudinit 版の `MAJOR.MINOR.PATCH` と `rN` を `MAJOR.MINOR.PATCH.postN` に変換して比較する。Alpine のマイナー系列が上がっても URL を書き換えずに追跡できる。

## ネットワーク制限

- **採用: ゲスト内 nftables の uid マッチ (`meta skuid`) で agent の IPv4/IPv6 出力を原則すべて drop**。agent は直接 tailnet / LAN / WAN へ出ず、bearer プロキシ設定時だけ guest loopback の `127.0.0.1:18080` を許可する。ホスト側プロキシとの実通信は vsock で、nftables の IP フィルタを通らない。SSH は非 `tailscale0` からの 22 番を入力側で落とす。
- **採用: `/run/tailscale` を 0700、`tailscaled.sock` を 0600 にして root 専用にする**。Tailscale の LocalAPI は `dial` / `ping` / `status` などを非 root のローカル接続にも開放しており、`dial` は Tailscale ルート宛ての接続を root の `tailscaled` から張る。agent は tailscale CLI を使わないため、ソケットを閉じて nftables 全 drop の抜け道を無くす。
- **却下: Landlock のネットワーク制限**。TCP の bind/connect をポート番号で絞るだけで、インターフェースや宛先 IP を指定できず、UDP/ICMP も対象外。
- **却下: seccomp だけでインターフェース制限**。syscall 番号と引数の値しか見られず、`sockaddr` の中身や出力インターフェースを判定できない。
- **却下: ネットワーク名前空間 + veth + tailscale の再配置**。この用途では veth と DNS の受け渡しが複雑になり、nftables の uid マッチで十分な水準の制限が得られる。
- root の `tailscaled` と `sshd` は制限しない。`agent` は root 権限を持たない前提で、root 権限を奪われた場合は制限を回避される脅威モデルとする。
- **採用: ベースイメージと追加パッケージの setuid/setgid ビットをプロビジョニング時に全て落とす**。Alpine cloud image には `doas` / `mount` / `su` / `traceroute`（`bbsuid` 経由）などの setuid-root バイナリが含まれ、setuid プロセスが作るソケットは `meta skuid 1000` に一致しないため nftables の通信制限を迂回できる。root は setuid なしで操作でき、agent には不要なので一括で無効化する。

## Landlock / seccomp

- **採用: seccomp を agent のログインシェルと `init_scripts` に適用する**。agent のシェルを root 所有の `/usr/local/bin/quampscale-agent-shell` にし、`setpriv --no-new-privs --seccomp-filter /etc/quampscale/agent-seccomp.bpf -- /bin/bash` を exec する。SSH セッションと `init_scripts` を含む全子孫にフィルタと `no_new_privs` が継承される。フィルタは x86_64 以外の ABI を kill、`socket(AF_VSOCK)` と下記の危険 syscall を EPERM、それ以外を許可する拒否リスト。
- vsock デバイスを付ける構成では、nftables は AF_VSOCK のソケット通信をフィルタできない。ホスト側の他の vsock サービスや vsock リスナへの直接接続を塞ぐため、agent には `socket(AF_VSOCK)` を作らせない。ゲスト内 root の `socat` ブリッジは seccomp の対象外で、引き続き vsock を使う。
- seccomp の危険 syscall 拒否は非 root では元から権限がないものも多いが、`mount` / カーネルモジュール / `kexec` / `bpf` / `perf_event_open` / `userfaultfd` / `keyctl` / `unshare` / 新しい mount API / `io_uring` を EPERM にして、非 root でも広がるカーネルの攻撃面を減らす。syscall 名の denylist がツールを壊さないよう、対象はこの範囲にとどめる。
- **採用: 使わない (Landlock)**。隔離の主体は VM 境界、非特権ユーザー、nftables、seccomp、Tailscale ACL に置く。Landlock の書き込み制限は、非 root の DAC とホームディレクトリの権限でほぼ同じことが成り立つ。書き込み先を増やすたびにゲスト内の設定ファイルを増やし、ツールの互換性を下げる。
- **却下: seccomp だけでインターフェース制限**。syscall 番号と引数の値しか見られず、`sockaddr` の中身や出力インターフェースを判定できない。引き続き nftables の uid マッチを主なネットワーク制限に使う。
- 将来、VM 内の untrusted code を強く想定するなら、Landlock の書き込み先限定も追加する余地はある。

## ユーザーと 9p

- **採用: イメージの `alpine` (uid 1000) を cloud-init `bootcmd` で削除し、`agent` を uid/gid 1000 で作る**。ホスト側ユーザー (uid 1000) と 9p 上のファイル所有者を揃え、Docker の bind mount に近い感覚で読み書きできる。
- **採用: `security_model=mapped-xattr`**。QEMU を非特権ユーザーで動かしたまま 9p を提供する。`passthrough` は QEMU にホストファイルの chown 権限が必要になる。
- **採用: `read_only: true` は QEMU の `readonly=on` とゲストの `ro` マウントの二重**。どちらか一方の設定漏れで読み取り専用の意図が破れないようにする。
- **却下: ホストディレクトリを 9p で常時公開**。`conf.yml` の `mounts` に書いたディレクトリだけを公開する。

## ログとシリアルコンソール

- Alpine は systemd/journald を持たないため、**cloud-getty を止めて `/etc/inittab` の `ttyS0`/`tty1` getty を無効化し、`quampscale-logs` がログファイルを `ttyS0` に `tail -F` する**。コンソールには kernel / OpenRC の起動ログ、cloud-init 出力、tailscaled、tailscale up の認証 URL、プロビジョニングログが流れる。
- **却下: Debian systemd の journalctl をそのまま使う**。イメージサイズが倍以上になり、Tailscale も別リポジトリから入れる必要がある。
- **採用: quampscale の標準出力を QEMU のシリアル (`-serial stdio`) に直結**。ホスト側にログファイルを残さず、端末でそのまま読める。残したい場合はシェルのリダイレクトで保存する。
- **採用: シリアルへ流すログから C0 制御文字 (ESC/CR/BEL など) を除去**。guest の `agent` は syslog へ任意の文字列を書けるため、端末制御シーケンスをそのままホストの端末へ流すとログ偽装やクリップボード操作に悪用される。タブと改行以外の制御文字を `tr` で落としてから `ttyS0` へ出力する。
- **採用: SSH ログイン時の案内は `/etc/motd` に置く**。内容はビルドした quampscale の VCS リビジョンとリポジトリの URL だけにし、運用上の注意点は README に置く。agent が motd を読むことは前提にしない。

## 初期化スクリプトと tailscale

- **採用: `init_scripts` を 1 つの bash スクリプトにまとめ、root 所有 0755 で置き、`su` で `agent` になって実行**。`HOME=/home/agent`、`/home/agent` をカレントにし、`set -euo pipefail` を付ける。
- **採用: `ts_authkey` はゲストの 0600 ファイル経由で `tailscale up --auth-key=file:...` に渡し、成功後に削除**。コマンドライン引数や環境変数に載せない。未設定なら認証 URL をコンソールに出す。
- **採用: Tailscale は `--accept-dns=true` とし、タグは `conf.yml` の `ts_tags` で指定する**。DNS は `openresolv` で設定する。ACL で指定したタグを付与できる権限が必要。

## Bearer プロキシ

- **採用: 実 bearer はホスト側に置き、ゲストには `Bearer REPLACE_HERE` を送らせる**。ゲスト（Muse）に秘密を見せずに、設定したサイトの認証を使えるようにするため。
- **採用: ホスト側プロキシとゲストの通信に vsock を使う**。ホストの TCP ポートを開くとホスト上の他プロセスや他 VM から到達でき、Tailscale ACL の外側の穴になる。vhost-vsock-pci を追加し、ホスト側は AF_VSOCK の空きポート、ゲスト側は `socat` で `127.0.0.1:18080` から `VMADDR_CID_HOST:2` へ中継する。リスナは QEMU に割り当てた guest CID 以外からの接続を拒否する。
- **却下: ホストの 127.0.0.1 TCP を QEMU user networking (`10.0.2.2`) で見せる**。ホスト loopback は他プロセスからも到達でき、ポートを隠すためにトークンが必要になる。vsock ならその VM のゲストからだけ到達できる。
- **採用: ゲストの loopback 入口 `127.0.0.1:18080` だけを nftables で許可**。HTTP クライアント（Muse）は vsock を直接扱えないため、ゲスト root の `socat` が loopback TCP を vsock に中継する。loopback はゲスト外から到達できない。agent の出力はそれ以外すべて drop される。
- **採用: 転送先は `conf.yml` の `bearer_proxies[].target` のホワイトリストのみ**。ホスト側プロキシは `/name/...` の先頭セグメントで設定済みサイトを選び、その `target` に固定して転送する。`Host` や絶対 URL では行き先を変えられず、上流の Tailscale ACL の影響下でも意図したサイト以外への中継を許さない。
- **却下: 透過的なフォワードプロキシや HTTPS MITM**。CA をゲストに配布する必要があり、TLS ランタイムごとの trust store 差分と実装の攻撃面が増える。リバースプロキシなら上流 HTTPS の検証をホスト側プロキシが普通に行える。
- **採用: `bearer_proxies` の `bearer` は任意とし、省略したサイトは認証なしの固定ターゲットプロキシとして使う**。ゲストはそのサイトへ `Authorization` なしでリクエストを送れる。ゲストから届いた `Authorization` / `Proxy-Authorization` は上流へ転送せず除去し、bearer 付きサイトでは従来どおり `Bearer REPLACE_HERE` を要求する。
- **採用: 応答は `text/event-stream` を含めてストリーミングする**。Go の `ReverseProxy` は SSE (`text/event-stream`) と content-length なしの応答を即時 flush し、ホスト側サーバにも書き込みタイムアウトを置かない。ゲストの `socat` と vsock もバイトストリームを中継する。
