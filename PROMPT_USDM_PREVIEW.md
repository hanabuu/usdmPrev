# USDM YAML リアルタイムプレビューツール（Go / WSL2）実装指示

## 1. 概要とゴール
YAML形式で記述された USDM（Universal Specification Describing Manner）要求仕様を読み込み、ブラウザ上で USDM 構造ビューとしてリアルタイムプレビューする CLI ツールを **Go** で実装してください。
WSL2 環境での実行を前提とし、Markdown プレビューツールと同様に YAML ファイルや参照画像の保存・更新を検知してブラウザへ自動反映（ライブリロード）させます。

## 2. 技術スタック・実行環境
- **言語**: Go（`go.mod` を初期化し、標準ライブラリ＋必要最小限の外部ライブラリで構成）
- **想定ライブラリ**:
  - YAML パース: `gopkg.in/yaml.v3`
  - ファイル監視: `github.com/fsnotify/fsnotify`
  - リアルタイム通知: Server-Sent Events（SSE、標準 `net/http` で実装可能）
  - テンプレート／アセット埋め込み: 標準 `embed`
- **実行環境**: WSL2（Linux 上で実行し、Windows 側ブラウザ等から `http://localhost:<port>` で閲覧できること）

## 3. ディレクトリ構成
以下の構成を目安に実装してください。必要に応じて内部パッケージの分割を調整して構いません。

```text
usdm-preview/
├── cmd/
│   └── usdm-preview/
│       └── main.go
├── internal/
│   ├── model/
│   │   └── usdm.go
│   ├── parser/
│   │   ├── yaml.go
│   │   └── validate.go
│   ├── watcher/
│   │   └── watcher.go
│   ├── render/
│   │   └── usdm_html.go
│   └── server/
│       ├── http.go
│       └── templates/
├── examples/
│   └── sample.yaml
├── go.mod
└── README.md
```

## 4. YAML スキーマ仕様・ID自動採番
要求および仕様の ID は YAML ファイル内には記載せず、**プレビュー生成時にツール側で自動採番**してください。YAML 内に `id` が書かれていないことを前提としたスキーマとし、万が一 `id` キーが存在する場合は無視するか警告を出してください。

```yaml
category: テンプレート カテゴリ名
groups:
  - name: 要求グループ名
    requirements:
      - statement: "〜のとき、〜して、〜する"        # 実現したいこと（抽象的）
        reason: "〜なので"                            # 理由（要求とセットで記載する根拠）
        description: "実装されなくてもよい補足メモ"      # 説明（任意）
        split_by: ""                                  # 分割方法（時系列・構成・状態・共通など、任意）
        children:                                     # 分割された要求（再帰的なネストに対応）
          - split_by: 構成
            statement: "〜する"
            reason: "〜なので"
            description: ""
        spec_groups:
          - name: 仕様グループ名
            specs:
              - prefix: "□□□"                     # 記号・種別ラベル（任意）
                statement: "〜を〜する"               # 動詞＋目的語（具体的）
                description: "補足説明"               # 任意
                images:
                  - path: "./assets/sample.png"       # YAMLファイル基準の相対パス（または http(s) URL）
                    alt: "代替テキスト"               # 省略時は caption または statement から補完
                    caption: "図のキャプション"         # 任意
                    width: "360px"                  # CSS幅指定（任意: "360px", "100%" など）
```

### 自動採番ルールとバリデーション
- **決定論的な自動採番**:
  - 要求（`requirements`）は出現順に `REQ-001`, `REQ-002`...、分割要求（`children`）は親IDに続けて `REQ-001-1`, `REQ-001-2`... のように階層・出現順で一意の ID を付与してください（採番フォーマットは `internal/render` または `internal/model` で変更しやすい構造にすること）。
  - 仕様（`specs`）は出現順に `SPEC-001`, `SPEC-002`... のように一意の ID を付与してください。
  - YAML を編集して順序が変わった場合も、同じ入力 YAML からは常に同じ ID が生成されるようにしてください。
- **構文エラー／ドメイン警告の分離**:
  - YAML 構文エラーや型不正が発生してもサーバーやプレビュー画面全体を落とさず、**直前の有効な USDM 表示を維持しつつ、画面上部にエラー内容を表示**してください。
  - 要求の `reason` 未記載、ローカル画像パスの存在未確認などは「警告（Warning）」として収集し、プレビュー画面上で確認できるようにしてください。

## 5. プレビュー表示（USDM ビュー＆仕様セル画像）の要件
- **USDM 構造と自動採番 ID の表示**:
  - カテゴリ名、要求グループ、要求（自動採番された ID・本文・理由・説明）、分割要求（階層インデントまたはツリー表現と自動採番 ID）、仕様グループ、仕様（自動採番された ID・prefix・本文・説明・画像）の対応関係が一目でわかるレイアウトにしてください。
  - 自動採番された ID でも検索・フィルタリングや表示上の識別ができるようにしてください。
  - 要求の折りたたみ／展開や、キーワード／ID での簡易フィルタリングがあると望ましいです。

## 6. ファイル監視・ライブリロード・セキュリティ要件
- **監視対象とデバウンス**:
  - 対象 YAML ファイルに加えて、現在読み込まれているモデル内で参照されているローカル画像ファイルも監視対象に含めてください（YAML 更新時に監視対象リストを再同期すること）。
  - WSL2 上でのエディタ保存（一時ファイル置換・連続イベント）に備え、100〜200ms 程度のデバウンスを入れてください。
  - 更新時は SSE（例: `GET /events`）でブラウザに通知し、画像もキャッシュバスティング（クエリパラメータ付与等）で最新化してください。
- **パストラバーサル対策**:
  - ローカル画像を配信する HTTP エンドポイントは、対象 YAML の基準ディレクトリ配下に正規化パスが収まることを検証し、`../` 等による外部ファイル読み出しを遮断してください。許可する拡張子（`.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.svg` 等）も制限してください。

## 7. CLI インターフェース要件
- 起動例:
  - `usdm-preview ./examples/sample.yaml`
  - `usdm-preview -f ./examples/sample.yaml -p 8080 --no-open`
- フラグ:
  - 対象 YAML ファイルパス（位置引数または `-f` / `--file`）
  - リッスンポート（`-p` / `--port`、デフォルト `8080` または空きポート）
  - ブラウザ自動起動の抑止フラグ（`--no-open`）

## 8. 完了条件・進め方
1. まず `go.mod`、ドメインモデル（`internal/model/usdm.go`）、パーサ・バリデータ（`internal/parser/`）、サンプル YAML（`examples/sample.yaml`）を作成してください。
2. 続いてレンダラ（`internal/render/`）、ファイルウォッチャ（`internal/watcher/`）、HTTP/SSE サーバー（`internal/server/`）、CLI エントリポイント（`cmd/usdm-preview/main.go`）を実装してください。
3. 実装後、`go test ./...` と `go build ./...` を実行してビルド・テストが通ることを確認し、実行方法と確認ポイントを報告してください。

## 9. 参考
- 技術スタックの参考として `/home/hanabusa/markPrev` に同様の構成のMarkdownプレビューツールを作成してます。そちらを参考としてください。
