# Tollgate コントリビューションガイド

[English](CONTRIBUTING.md) | **日本語**

Tollgate への貢献をご検討いただきありがとうございます。  
バグ報告、機能提案、ドキュメントの改善、プルリクエストなど、あらゆるコントリビューションを歓迎します。

本ガイドラインでは、Tollgate プロジェクトへの参加および開発をスムーズに進めるための手順とルールを定めています。

---

## 目次

1. [行動規範 (Code of Conduct)](#行動規範-code-of-conduct)
2. [開発ワークフロー](#開発ワークフロー)
3. [ローカル開発環境のセットアップ](#ローカル開発環境のセットアップ)
4. [アーキテクチャと設計原則](#アーキテクチャと設計原則)
5. [コーディング規約](#コーディング規約)
6. [テスト規約](#テスト規約)
7. [プルリクエスト (PR) チェックリスト](#プルリクエスト-pr-チェックリスト)

---

## 行動規範 (Code of Conduct)

すべての参加者が安全かつ敬意を持ってコラボレーションできるよう、オープンで歓迎されるコミュニティの維持に努めてください。相手を尊重した建設的なフィードバックと対話を心がけてください。詳細は [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) を参照してください。

---

## 開発ワークフロー

### 1. Issue の作成

- バグの報告や新機能の提案を行う場合は、まず [GitHub Issues](https://github.com/kanmon-hq/tollgate/issues) を作成してください。
- 既存の Issue や PR で類似の議論がないか事前に確認してください。

### 2. ブランチ戦略

- `main` ブランチから作業用ブランチを作成してください。
- ブランチ名は以下のプレフィックスを使用してください：
  - `feature/<機能名>`: 新機能の追加
  - `fix/<バグ内容>`: バグ修正
  - `docs/<ドキュメント名>`: ドキュメント修正
  - `refactor/<リファクタ内容>`: 振る舞いを変えないコード整理

```bash
git checkout -b feature/dynamic-route-reload
```

### 3. コミットメッセージ規約

コミットメッセージには [Conventional Commits](https://www.conventionalcommits.org/) 形式を採用しています。

形式: `<type>(<scope>): <description>`

| Type | 説明 | 例 |
| :--- | :--- | :--- |
| `feat` | 新機能の追加 | `feat(proxy): add support for custom header rules` |
| `fix` | バグ修正 | `fix(dynamodb): omit empty tenant_id to prevent gsi validation error` |
| `docs` | ドキュメントの変更 | `docs(readme): update health check endpoints to livez/readyz` |
| `test` | テストの追加・修正 | `test(ratelimit): add concurrent request benchmark` |
| `refactor` | リファクタリング | `refactor(usecase): streamline key verification logic` |
| `chore` | ビルド設定や補助ツールの変更 | `chore(deps): update aws-sdk-go-v2` |

---

## ローカル開発環境のセットアップ

### 前提ツール

- **Go**: `1.27+`
- **Docker** または **nerdctl**（任意。DynamoDB / Redis / Valkey / E2E テスト実行時に必要）
- **Git**

### 最速セットアップ（SQLite・外部コンテナ不要）

```bash
# 1. リポジトリのクローン
git clone https://github.com/kanmon-hq/tollgate.git
cd tollgate

# 2. 依存関係のダウンロード
go mod download

# 3. 組み込み Pure Go SQLite で起動
export API_KEY_HASH_SECRET="local-dev-hash-secret"
export ADMIN_API_KEY="admin-secret-key-for-local-dev"
export STORAGE_BACKEND="sqlite"
go run ./cmd/server/main.go
```

### DynamoDB Local を使う場合

```bash
# 1. 環境変数ファイルの準備
cp .env.example .env

# 2. 開発用 DynamoDB Local & Admin UI の起動
docker compose --profile dynamodb --profile dynamodb-admin up -d dynamodb dynamodb-init dynamodb-admin
# (nerdctl の場合: nerdctl compose --profile dynamodb --profile dynamodb-admin up -d dynamodb dynamodb-init dynamodb-admin)

# 3. ローカルサーバー起動（.env 自動読み込みには `mise exec -- go run ./cmd/server/main.go` も利用可）
go run ./cmd/server/main.go
```

サーバー起動後、別ターミナルでヘルスチェックを確認します：

```bash
curl -i http://localhost:8000/livez
curl -i http://localhost:8000/readyz
```

---

## アーキテクチャと設計原則

Tollgate は Clean Architecture に着想を得たレイヤード構造を採用しています。依存関係は常に内側（`domain`）に向かって単一方向に保ってください。

```text
internal/
├── config/            # 環境変数・JSON ルート設定ローダー
├── domain/            # ビジネスルール・エンティティ・リポジトリ IF (外部依存なし)
├── usecase/           # アプリケーションユースケース (キー管理・検証・クォータ/レート判定)
├── infrastructure/    # ストレージ (SQLite, DynamoDB, Cosmos DB, Firestore), レートリミッター, キャッシュ, Prometheus
└── delivery/http/     # HTTP ハンドラー, Huma v2 ルーティング, リバースプロキシ
```

### コア設計・セキュリティ方針

開発時は以下のセキュリティおよび設計方針を厳守してください：

1. **Fail-Fast 原則（コンフリクト即時遮断）**:
   - リバースプロキシでのテナント・サービス解決において、クライアント指定の `X-Tenant-ID` / `X-Service-ID` と API キー属性に不一致（コンフリクト）がある場合、**暗黙的に上書きしてはならない**。なりすまし防止および設定ミスの即時検知のため、`403 Forbidden` で即座にリクエストを拒絶すること。
2. **ハードコードされたシークレットの排除**:
   - `API_KEY_HASH_SECRET` や `ADMIN_API_KEY` 等の認証情報について、コード内にデフォルト値をフォールバックとしてハードコードしてはならない。環境変数未設定時は明示的な認証無効化または起動時エラー（Fail-Fast）とすること。
3. **DynamoDB スパースインデックスの遵守**:
   - DynamoDB の GSI キー属性には空文字列（`""`）を格納できない。サービスキーの `tenant_id` のようにオプショナルなキー属性は、構造体タグに `dynamodbav:",omitempty"` を指定し属性そのものを省略すること。
4. **平文 API キーの非保持・非ログ出力**:
   - データベースには HMAC-SHA256 ダイジェスト（`KEY#<hash>`）のみを保存する。平文キー（`tlge-live-...`）は発行時・ローテーション時のレスポンス以外で永続化・ログ出力してはならない。
5. **クラウドネイティブ・プローブ体系**:
   - プロセスの死活監視には `/livez`（外部依存チェックなし）、ストレージ疎通を含めた準備状態監視には `/readyz`、総合確認には `/healthz` を使用すること。

---

## コーディング規約

- **フォーマット**: すべての Go コードは `gofmt`（または `goimports`）でフォーマットしてください。
- **静的解析**: コミット前に `go vet ./...` を実行し、警告がないことを確認してください。
- **エラーハンドリング**:
  - エラーを無視せず、呼び出し元にコンテキスト付きでラップして返却してください（`fmt.Errorf("...: %w", err)`）。
  - ログ出力時に機密情報（平文 API キー、管理トークン、ハッシュシークレット等）を出力しないこと。
- **コンテキスト**: I/O 操作を伴う関数には第 1 引数に `context.Context` を渡し、タイムアウトやキャンセルを適切に処理してください。

---

## テスト規約

機能追加・バグ修正には必ず対応する単体テストまたは契約テストを同梱してください。

```bash
# 全テスト実行（単体テスト + インメモリ契約テスト）
go test -v ./...

# キャッシュを無視して全テスト実行
go test -v -count=1 ./...

# データ競合 (Race Condition) の検出
go test -race ./...

# Go マイクロベンチマーク
go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit
```

- リポジトリインターフェース（`repository.KeyRepository`, `repository.RateLimiter`）やインメモリ SQLite（`:memory:`）を活用し、外部 DB なしで高速にテストを実行できるように設計してください。
- エッジケース（境界値、空文字、無効・期限切れ・失効キー、ヘッダーコンフリクト、レート制限／クォータ超過等）を網羅してください。

---

## プルリクエスト (PR) チェックリスト

PR を提出する前に、以下の項目を確認してください：

- [ ] 最新の `main` ブランチを取り込んでいるか（`git rebase main` または `git merge main`）
- [ ] すべてのテストが成功するか（`go test -v ./...`）
- [ ] レースコンディション検出を通過するか（`go test -race ./...`）
- [ ] `go vet ./...` でエラーや警告が出ないか
- [ ] `gofmt` でコードがフォーマットされているか
- [ ] 新機能・修正内容に対するテストコードが含まれているか
- [ ] コミットメッセージが Conventional Commits 規約に準拠しているか
- [ ] 仕様や設定の変更に伴い、`README.md` / `README.ja.md` / `AGENTS.md` / `docs/` を更新しているか

PR が作成されるとメンテナーによるレビューが行われます。建設的なディスカッションを通じて、より良いコードに仕上げていきましょう。
