---
name: repo-maintenance
description: >-
  quampscale リポジトリの管理手順。Alpine Linux cloud image の更新検知 (nvchecker) と、
  ベースイメージのバージョン・URL・SHA-512 の更新、関連するドキュメントの追従に使う。
  トリガー: "ベースイメージ更新", "Alpine 更新", "nvchecker", "cloud image", "repo maintenance".
---

# repo-maintenance

quampscale リポジトリの管理手順をまとめる。現在は Alpine Linux cloud image の更新を扱う。

## Alpine cloud image の更新

### 更新の検知

ベースイメージの更新は `nvchecker.toml` で追跡する。

```sh
nvchecker -c nvchecker.toml
```

新しいバージョンやリビジョンが検出されたら、次の手順で更新する。

### ベースイメージの差し替え

1. Alpine の公式 cloud image を取得し、公式の SHA-512 を確認する。
2. `internal/image/image.go` の `Version`、`Filename`、`URL`、`SHA512` を新しい値に更新する。
3. `README.md` と `docs/design.md` のバージョン表記も合わせる。`docs/decisions.md` は判断当時の記録なので、必要なら追記する。
4. `make test`、`make vet`、`make build` を実行して確認する。
5. 変更をコミットする。

`nvchecker.toml` の URL や正規表現は、`latest-stable` の cloud image 一覧の形式が変わったときだけ見直す。
