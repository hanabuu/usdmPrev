# usdm-preview

YAML 形式で記述した **USDM（Universal Specification Describing Manner）** 要求仕様を、ブラウザ上でリアルタイムプレビューする Go 製 CLI ツールです。  
WSL2 上で実行し、Windows 側ブラウザ等から `http://localhost:<port>` で閲覧できます。

## 主な機能

- **USDM 構造ビュー**: カテゴリ、要求グループ、要求（ID・本文・理由・説明）、再帰的な分割要求（`children` / `split_by`）、仕様グループ、仕様（ID・prefix・本文・説明・参照画像）を一覧表示します。
- **決定論的な ID 自動採番**: YAML に ID を記述する必要はなく、出現順に `REQ-001`, `REQ-001-1`, `SPEC-001` のように自動採番します（YAML 内に `id` キーが存在する場合は無視し警告を表示します）。
- **構文エラー時のフォールバックと警告表示**: YAML 構文エラー時も直前の有効なプレビューを維持したまま画面上部にエラーを表示します。`reason` 未記載やローカル画像未存在などは警告一覧で確認できます。
- **検索・折りたたみ**: 自動採番 ID（`REQ-001`, `SPEC-002` 等）やキーワードによる絞り込み、要求単位の展開／折りたたみが可能です。
- **ファイル監視とライブリロード**: `fsnotify`（150ms デバウンス、原子的保存対応）+ SSE（`/events`）により、YAML および参照中のローカル画像の変更を自動反映します（キャッシュバスティング付き）。
- **パストラバーサル対策**: ローカル画像配信（`/assets`）は YAML 基準ディレクトリ配下の許可された画像拡張子（`.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.svg`）のみに制限しています。

## ディレクトリ構成

```text
usdmPrev/
├── cmd/
│   └── usdm-preview/
│       ├── main.go
│       └── main_test.go
├── internal/
│   ├── model/
│   │   └── usdm.go
│   ├── parser/
│   │   ├── yaml.go
│   │   ├── yaml_test.go
│   │   └── validate.go
│   ├── watcher/
│   │   ├── watcher.go
│   │   └── watcher_test.go
│   ├── render/
│   │   ├── usdm_html.go
│   │   └── usdm_html_test.go
│   └── server/
│       ├── http.go
│       ├── http_test.go
│       └── templates/
│           └── index.html
├── examples/
│   ├── sample.yaml
│   └── assets/
│       └── login_flow.svg
├── go.mod
└── README.md
```

## 使い方

```bash
# 基本的な起動（デフォルトポート 8080、使用中なら空きポートを自動割当）
./usdm-preview ./examples/sample.yaml

# ファイル・ポート指定・ブラウザ自動起動の抑止
./usdm-preview -f ./examples/sample.yaml -p 8080 --no-open
```

`go run` で直接起動する場合:

```bash
go run ./cmd/usdm-preview -f ./examples/sample.yaml -p 8080 --no-open
```

起動後、ログに表示される URL（例: `http://localhost:8080`）をブラウザで開いてください。

## テスト・ビルド

### ローカルに Go がある場合

```bash
go test ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o usdm-preview ./cmd/usdm-preview
```

### Docker コンテナを使う場合（ホストに Go がない環境向け）

```bash
# 開発コンテナを起動してテスト・静的バイナリをビルド
docker compose up -d --build
docker compose exec go-dev bash -c "go vet ./... && go test ./..."
docker compose exec go-dev bash -c "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o usdm-preview ./cmd/usdm-preview"

# 単発でテスト・ビルドだけ実行する場合
docker compose run --rm go-dev bash -c "go vet ./... && go test ./..."

# コンテナ停止
docker compose down
```

### GitHub Codespaces で使う場合

[.devcontainer/devcontainer.json](.devcontainer/devcontainer.json) を同梱しているため、GitHub Codespaces を起動すると Go 1.23 環境に加えて **Antigravity CLI (`agy`)** が自動でセットアップされます（`~/.local/bin/agy` に導入され、`PATH` も設定済みです）。

1. **プレビューサーバーの起動**（ポート `8080` が自動でポートフォワードされます）:
   ```bash
   go run ./cmd/usdm-preview -f ./examples/sample.yaml -p 8080 --no-open
   ```
   起動後、Codespaces の「PORTS」タブまたは自動表示されるプレビュー URL からブラウザで確認できます。

2. **Antigravity CLI (`agy`) の起動**:
   ```bash
   agy
   ```
   Codespaces などのリモート環境ではターミナルに認証用 URL が表示されるため、その URL を手元のブラウザで開いて Google アカウントでログインしてください。
