# quampscale

Alpine Linux の cloud image を QEMU/KVM で起動し、Tailscale に参加する使い捨ての「キャンプ」VM を作るツールです。`quampscale conf.yml` だけで起動でき、シリアルコンソールに起動ログと各サービスのログが流れます。

## 特徴

- ベースイメージは Alpine 3.25.1 cloudinit (x86_64)。公式 URL から取得し、SHA-512 を固定値と照合します。
- VM 内の作業ユーザーは `agent` (uid/gid 1000)。SSH の公開鍵ログインだけを受け付け、sudo/doas は与えません。
- `agent` の IPv4/IPv6 出力は nftables で原則すべて落とします。bearer プロキシを設定したときだけ guest loopback のプロキシ入口 (`127.0.0.1:18080`) を許可し、ホストとは vsock で通信します。LAN、WAN、tailnet、その他の loopback へは出られません。
- ホストのディレクトリを 9p でマウントできます（rw / ro）。
- `init_scripts` は初回起動時に `agent` として実行されます。`~/README.md` の作成などに使えます。
- `ts_tags` で Tailscale のタグを指定できます。`ts_authkey` があれば自動で Tailscale に参加します。なければコンソールに認証 URL が出るので、ブラウザで承認します。
- 書き込みは実行ごとの overlay にだけ入り、終了時に破棄されます。更新はベースイメージのピン留めを上げて作り直します（unattended-upgrades は入れません）。
- `agent` のログインシェルと `init_scripts` には seccomp フィルタを適用します。`socket(AF_VSOCK)` と不要な危険 syscall を拒否し、子プロセスにも継承されます。Landlock は使いません。理由は [docs/decisions.md](docs/decisions.md) にあります。

## 必要なもの

- x86_64 Linux と KVM (`/dev/kvm`)
- `qemu-system-x86_64`、`qemu-img`、`xorriso`
- ビルドには Go 1.27 以降
- 初回はベースイメージ取得のため HTTPS 通信（約 165 MiB）

## ビルド

```sh
make build
```

`bin/quampscale` ができます。必要なら `~/.local/bin` などへコピーしてください。

## 使い方

設定ファイルを用意して起動します。

```sh
bin/quampscale /path/to/conf.yml
```

| オプション | 内容 |
| --- | --- |
| `-image PATH` | ベースの qcow2 を指定する。環境変数 `QUAMPSCALE_IMAGE` でも指定可。省略時は `~/.cache/quampscale/` の検証済みイメージを使い、なければ取得する |
| `-keep` | 終了後も実行ディレクトリ（seed ISO、overlay）を残す |

終了は Ctrl-C です。QEMU に SIGTERM を送り、実行ディレクトリを片付けます。

## conf.yml

```yaml
# agent ユーザーに登録する SSH 公開鍵（必須）。文字列 1 つでもリストでもよい。
agent_authorized_keys:
  - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI... agent@example

# Tailscale のノード名（既定: quampscale）
hostname: camp

# 任意: Tailscale ノードに付けるタグ。
ts_tags:
  - tag:example

# 任意: Tailscale auth key。あれば自動参加し、成功後にゲストから削除する。
ts_authkey: tskey-auth-...

# 任意: リソース（既定値）
cpus: 2
memory_mib: 2048
disk_gib: 10

# 任意: 9p マウント。マップ形式と "source:target[:ro|:rw]" の短縮記法がある。
mounts:
  - source: ~/share/camp
    target: /home/agent/share
  - ~/readonly-data:/home/agent/readonly-data:ro

# 任意: 初回起動時に agent として実行する bash の断片のリスト。
init_scripts:
  - |
    cat > "$HOME/README.md" <<'EOF'
    # camp
    EOF
```

完全な例は [conf.example.yml](conf.example.yml) にもあります。未知のフィールドはエラーになります。

### agent_authorized_keys

`agent` に SSH させる公開鍵です。1 つ以上必要です。形式は `ssh-ed25519 ...` などの OpenSSH 公開鍵 1 行です。改行や制御文字は拒否します。

### hostname

DNS ラベルの形式（英小文字・数字・ハイフン、63 文字まで）で書きます。大文字は小文字に正規化します。Tailscale のノード名にも使います。

### ts_tags

Tailscale でノードに付けるタグのリストです（例: `tag:example`）。起動時の `tailscale up` に `--advertise-tags=<カンマ区切り>` として渡します。tailnet の ACL でそのタグを付けられる権限が必要です。省略すると `--advertise-tags` を付けません。

### ts_authkey

`tskey-` で始まる Tailscale auth key です。設定すると起動時に次を実行します。

```text
tailscale up --hostname=<hostname> --accept-dns=true [--advertise-tags=<ts_tags>] --auth-key=file:/etc/quampscale/tailscale-authkey
```

成功後はゲスト内の authkey ファイルを削除します。設定しない場合、コンソールに `tailscale up` の認証 URL が出るので、ブラウザでログインしてください。

### mounts

ホストのディレクトリを 9p (`virtio-9p-pci`) でゲストにマウントします。

- `source` はホスト側ディレクトリ。`~/...` と、`conf.yml` からの相対パスを解決します。存在しないとエラーです。
- `target` はゲスト側の絶対パス。`/` と重複は拒否します。親ディレクトリは自動作成します。
- `read_only: true`（短縮記法では `:ro`）は QEMU 側の `readonly=on` とゲスト側の `ro` マウントの両方を適用します。
- `security_model=mapped-xattr` を使います。ゲストの `agent` は uid/gid 1000 なので、ホスト側のファイル所有者が uid 1000 の環境ではそのまま読み書きできます。
- 書き込みはホストのディレクトリに残ります。マウントは起動時に `init_scripts` より先に設定されます。

### init_scripts

初回起動時に `agent` として実行する bash の断片です。各項目は 1 つのスクリプトにまとめ、`/etc/quampscale/init-agent.sh`（root 所有 0755）として配置します。実行時の環境は `HOME=/home/agent`、カレントディレクトリ `/home/agent`、`set -euo pipefail` です。失敗するとプロビジョニングも失敗し、ログの末尾をコンソールに出します。

## 起動後

- コンソールは QEMU のシリアル (`ttyS0`) に接続されます。Alpine には `journald` がないため、`quampscale-logs` が `/var/log/messages`、`/var/log/cloud-init-output.log`、`/var/log/tailscaled.log`、`/var/log/tailscale-up.log`、`/var/log/quampscale-provision.log` を `ttyS0` に流します。
- SSH ログイン時の `/etc/motd` に、ビルドした quampscale のリビジョンとリポジトリの URL を表示します。
- cloud-getty と `/etc/inittab` の `ttyS0` / `tty1` getty を無効にするので、シリアルにログインプロンプトは出ません。
- SSH は `agent` のみ、公開鍵のみ、`tailscale0` 経由のみです。tailnet 内から `ssh agent@<hostname>` で入れます。
- VM は起動ごとに新しい overlay で、終了時に破棄されます。ベースイメージだけが `~/.cache/quampscale/` に残ります。

## テスト

```sh
make test
make vet
```

QEMU や xorriso がない環境では、それらを使うテストはスキップされます。設計と脅威モデルは [docs/design.md](docs/design.md)、技術選定の記録は [docs/decisions.md](docs/decisions.md) を参照してください。

## ベースイメージの更新検知

Alpine cloud image の更新は `nvchecker.toml` で追跡できます。

```sh
nvchecker -c nvchecker.toml
```

新しいバージョンやリビジョンを検知したら、`internal/image/image.go` の `Version` / `Filename` / `URL` / `SHA512` を更新してイメージを作り直します。

## Bearer プロキシ

実 bearer をゲストへ渡さずに、許可したサイト向けの認証をゲスト（Muse）から使えます。
実 bearer はホスト側の `quampscale` プロセスだけが保持し、ゲストとホストの通信は vsock を使います。ホストの TCP ポートは開きません。
`bearer` を省略すると、認証なしで使える固定ターゲットのプロキシとして動作します。

```yaml
bearer_proxies:
  - name: example
    target: https://api.example.com
    bearer: "実際のトークン"
  - name: public
    target: https://public.example.com
```

bearer を設定したサイトには、ゲストから `http://127.0.0.1:18080/<name>/...` に `Authorization: Bearer REPLACE_HERE` を付けて HTTP リクエストを送ります。

```text
GET http://127.0.0.1:18080/example/v1/items?q=1
Authorization: Bearer REPLACE_HERE
```

ホスト側プロキシが `/example/v1/items?q=1` を `target` 配下（例: `https://api.example.com/v1/items?q=1`）へ転送し、`Authorization` を実 bearer に差し替えます。`target` のパスが `/base` なら `https://api.example.com/base/v1/items?q=1` になります。

- 転送先は `conf.yml` の `bearer_proxies` に書いた `target` だけです。未知の `name` や、`target` 以外のホスト・絶対 URL は受け付けません。実運用では `https://` の `target` を推奨します。
- bearer を設定したサイトでは、`Authorization` が `Bearer REPLACE_HERE` でないリクエストは 401 になります。
- bearer を省略したサイトでは `Authorization` ヘッダは不要です。ゲストから送られた `Authorization` / `Proxy-Authorization` は上流へ転送せずに除去します。
- ゲスト内では root の `socat` が `127.0.0.1:18080` で待ち受け、vsock でホストへ中継します。agent は nftables でこの loopback ポートだけ許可されます。
- 実 bearer は cloud-init の user-data やゲストのファイルには含まれません。ホスト側プロキシのログにも出力しません。
- 応答はストリーミングされ、`text/event-stream` の Server-Sent Events (SSE) も上流のイベントごとに即時転送されます。
- プロキシは上流の応答本文を書き換えません。MCP の SSE endpoint が `/messages/?session_id=...` のような絶対パスを返す場合は、クライアント側で `/<name>` を付けて `http://127.0.0.1:18080/<name>/messages/?session_id=...` にしてください。
