# AGENTS.md

このリポジトリを変更するエージェント向けの説明です。人間向けの使い方と設定は [README.md](README.md)、設計と脅威モデルは [docs/design.md](docs/design.md)、技術選定の理由は [docs/decisions.md](docs/decisions.md) にあります。

## 構成

- `cmd/quampscale`: CLI。設定読み込み、ベースイメージ取得、bearer プロキシ起動、QEMU 起動を行う。
- `internal/config`: `conf.yml` の読み込みと検証。
- `internal/image`: ベースイメージの URL・SHA-512・キャッシュ。
- `internal/vm`: overlay・cloud-init seed ISO・QEMU 引数。
- `internal/provision`: cloud-init user-data とプロビジョニングスクリプトの生成。
- `internal/bearerproxy`: ホスト側 vsock HTTP プロキシ。
- `docs/design.md`, `docs/decisions.md`: 設計・脅威モデル・技術選定の記録。
- `skills/repo-maintenance`: ベースイメージの更新など、リポジトリ管理の手順。

## ビルドと検証

- ビルド: `make build`（Go 1.27 以降、`CGO_ENABLED=0` の静的バイナリ）
- テスト: `make test`
- 静的検査: `make vet`
- QEMU や `xorriso` がない環境では、それらを使うテストはスキップされる。
- CI は `gofmt -l .` と `go mod tidy -diff` も検査する。

## 変更時に守る制約

- ユーザー向けの説明は README に、開発・エージェント向けの手順はこのファイルに置く。設計の理由は `docs/decisions.md` に追記する。
- guest の `agent` は非 root、sudo/doas なし。ログインシェルと `init_scripts` は `quampscale-agent-shell` 経由で seccomp を継承する。
- agent の通信制限は nftables の uid マッチで行う。vsock の `AF_VSOCK` は seccomp で塞ぐ。ホスト側 bearer の実値は user-data、ゲストのファイル、ログへ出さない。
- プロキシの転送先は `conf.yml` の `bearer_proxies[].target` のみ。`bearer` は任意で、省略したサイトでは `Authorization` を上流へ転送しない。
- 書き込みは実行ごとの overlay で、終了時に破棄される。永続化は `mounts` の 9p だけ。SSH ホスト鍵は再構築ごとに変わる。
- SSH ログイン時の `/etc/motd` は、ビルド時の VCS リビジョンとリポジトリ URL だけにする。
