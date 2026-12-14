# Tollgate — 軽量 API キー管理 & レート制限リバースプロキシ

[English](README.md) | **日本語**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CI](https://github.com/kanmon-hq/tollgate/actions/workflows/test.yml/badge.svg)](https://github.com/kanmon-hq/tollgate/actions/workflows/test.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/kanmon-hq/tollgate)](https://goreportcard.com/report/github.com/kanmon-hq/tollgate)
[![License: MPL-2.0](https://img.shields.io/badge/License-MPL--2.0-blue.svg)](LICENSE)
[![OpenAPI 3.1](https://img.shields.io/badge/OpenAPI-3.1-6BA539.svg?logo=openapiinitiative)](https://spec.openapis.org/oas/v3.1.0)
[![Storage](https://img.shields.io/badge/Storage-SQLite%20%7C%20DynamoDB%20%7C%20CosmosDB%20%7C%20Firestore-4053D6.svg)](#ストレージバックエンド)

**Tollgate** は、Pure Go 製・単一バイナリ（CGO 不要・外部依存なし）で動作する汎用 **API キー管理 ＆ 分散リクエストレート制限リバースプロキシ** です。  
重量級なコントロールプレーンを持たずに高速な API キー認証・スコープ認可・流量制御を実現したいチーム向けの、**Kong Gateway**・**Apache APISIX**・**AWS API Gateway**・**Unkey** の軽量セルフホスト代替として設計されています。  
高負荷時でもベースメモリ **約 34 MB** に収まり、キャッシュ無効・純 Go 製 SQLite 直叩きのワーストケース環境でも **17,000+ req/sec**（100 万リクエストでエラー `0` 件）を処理できます。

---

## クイックスタート（2 分以内に起動）

### 方法 1: Docker ワンライナー（外部依存ゼロ）

組み込み Pure Go SQLite とインメモリ・スライディングウィンドウレート制限で即座に起動します。

```bash
docker run --rm -p 8000:8000 \
  -e API_KEY_HASH_SECRET="dev-hash-secret-change-me" \
  -e ADMIN_API_KEY="dev-admin-secret" \
  -e STORAGE_BACKEND="sqlite" \
  -e SQLITE_PATH="/tmp/tollgate.db" \
  -e PROXY_ROUTES='[{"prefix":"/httpbin","target":"https://httpbin.org","scope":"demo:read","strip_prefix":true}]' \
  ghcr.io/kanmon-hq/tollgate:latest
```

### 方法 2: `go install` またはソースから単一バイナリをビルド

```bash
# Go 1.27+ で直接インストール
go install github.com/kanmon-hq/tollgate/cmd/server@latest

# またはソースから静的バイナリをビルド
git clone https://github.com/kanmon-hq/tollgate.git
cd tollgate
CGO_ENABLED=0 go build -ldflags="-s -w" -o tollgate ./cmd/server
```

最小の JSON ルーティング設定ファイル（`routes.json`）を作成します。

```json
[
  {
    "prefix": "/billing",
    "target": "http://localhost:9000",
    "scope": "billing:read",
    "strip_prefix": true,
    "path_rules": [
      {
        "path": "/invoices/*",
        "method": "POST",
        "scope": "billing:write",
        "description": "請求書作成"
      }
    ]
  }
]
```

Tollgate を起動します。

```bash
export API_KEY_HASH_SECRET="dev-hash-secret-change-me"
export ADMIN_API_KEY="dev-admin-secret"
export STORAGE_BACKEND="sqlite"
export ROUTES_CONFIG_FILE="./routes.json"
./tollgate
```

### `curl` で API キー認証とレート制限の動作を確認

```bash
# 1. API キーを発行（1 分あたり上限 5 リクエスト）
curl -s -X POST http://localhost:8000/v1/admin/keys \
  -H "Authorization: Bearer dev-admin-secret" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Demo Client",
    "tenant_id": "tenant-acme",
    "service_id": "billing-service",
    "scopes": ["billing:*", "demo:read"],
    "rate_limit_rpm": 5,
    "monthly_quota": 10000
  }'
# 返却される "raw_key"（形式: tlge-live-<32文字hex>）を控える（表示は発行時の 1 回のみ）

# 2. リバースプロキシ経由で認証付きリクエストを送信
curl -i http://localhost:8000/httpbin/get \
  -H "Authorization: Bearer <RAW_KEY>"
# レスポンスヘッダー例:
#   X-Request-Id: <uuid>
#   X-RateLimit-Limit-RPM: 5
#   X-RateLimit-Remaining-RPM: 4
#   X-Quota-Limit: 10000
#   X-Quota-Remaining: 9999

# 3. レート制限の動作確認（1 分以内の 6 回目は 429 Too Many Requests + Retry-After: 60）
for i in {1..6}; do
  curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8000/httpbin/get \
    -H "Authorization: Bearer <RAW_KEY>"
done
```

---

## Why Tollgate? 主要ゲートウェイとの比較

Tollgate は意図的に **汎用 API キー管理・ワイルドカードスコープ認可・RPM レート制限・月間クォータ制御** に特化しています。JWT / OIDC トークン検証や汎用プラグインエコシステムは持たないことで、バイナリサイズ・メモリ消費・運用負荷を最小化しています。

| 比較項目 | **Tollgate** | **Kong OSS** | **Apache APISIX** | **AWS API Gateway** |
| :--- | :--- | :--- | :--- | :--- |
| **実装言語 / ランタイム** | **Pure Go** (`CGO_ENABLED=0`) | Lua / OpenResty (NGINX) | Lua / OpenResty (NGINX) | AWS マネージドサービス |
| **単一バイナリ実行** | **対応** | 非対応 | 非対応 | 非対応（クラウド専用） |
| **必須の外部依存** | **なし**（SQLite + Memory モード） | PostgreSQL（または DB-less 宣言的 YAML） | etcd（標準モードで必須） | AWS アカウント / IAM / IaC |
| **メモリフットプリント** | **約 34 MB**（100 万リクエスト負荷時） | 約 200〜500 MB 以上 | 約 150〜400 MB 以上 | マネージド（セルフホスト不可） |
| **ストレージバックエンド** | SQLite, DynamoDB, Azure Cosmos DB, Google Cloud Firestore | PostgreSQL / DB-less | etcd | AWS 内部管理 |
| **レート制限バックエンド** | In-Memory (64シャード), Redis/Valkey (Lua ZSET), Two-Tier (L1+L2), DynamoDB | Local / Redis / Cluster | Local / Redis | AWS マネージドスロットリング |
| **認証のフォーカス** | **Pure API Key 特化**（HMAC-SHA256, スコープ, ローテーション, テナント分離 / **JWT 検証なし**） | 汎用（プラグインで API Key, JWT, OAuth2, OIDC 対応） | 汎用（プラグインで API Key, JWT, OAuth2, OIDC 対応） | IAM, Cognito, Lambda Authorizer, API Key |
| **マルチテナントヘッダー分離** | **標準内蔵**（テナント/サービス不一致時は `403` Fail-Fast、ユーザーヘッダー強制除去） | カスタムプラグイン | カスタムプラグイン | カスタム Authorizer / マッピング |
| **ライセンス / エディション分割** | **MPL-2.0**（全機能を OSS 単一で提供） | Apache 2.0（Enterprise 分割あり） | Apache 2.0 | プロプライエタリ（従量課金） |

---

## When to Use Tollgate Instead of Kong / AWS API Gateway

フル機能のエンタープライズ API プラットフォームではなく、超軽量な API キー関門が必要な場合に **Tollgate** を選択してください。

- **立ち上げ期〜成長期の B2B SaaS API**: PostgreSQL や etcd クラスタの運用負荷、あるいは API Gateway のリクエスト従量課金を避けつつ、マルチテナント API キー（`tlge-live-...`）、キー単位の RPM 制限、月間クォータ、解約時の即時一括失効（`POST /v1/admin/tenants/{tenant_id}/revoke`）をすぐ導入したい。
- **社内 API 基盤・マイクロサービス間連携**: 固定テナントに紐づきスプーフィング可能な `X-User-*` ヘッダーを自動除去する **テナントキー** と、信頼済み BFF / 内部サービス向けに動的 `X-Tenant-ID` とユーザーコンテキストを透過転送する **サービスキー** を厳格に分離したい。
- **専用ゲートウェイの前段関門**: **Kura** や **Portico**、MCP ゲートウェイ、LLM プロキシといったドメイン特化ゲートウェイの手前に配置し、API キーライフサイクル・スコープ判定・クォータ管理を一元化しつつ下流サービスをステートレスに保ちたい。
- **サーバーレス・コンテナ・エッジ環境（ECS Fargate, Cloud Run, Fly.io, Kubernetes）**: 約 34 MB の単一静的バイナリで起動し、`/livez`・`/readyz`・`/healthz` プローブとクラウドネイティブ NoSQL（DynamoDB, Cosmos DB, Firestore）にそのまま接続したい。
- **外部コンテナ不要のローカル開発・CI・シングルノード運用**: `STORAGE_BACKEND=sqlite` を指定するだけで外部依存ゼロで即起動したい。

**Tollgate が向かないケース**: エンドユーザーの JWT / OIDC トークン検証、GraphQL Federation、Lua/Wasm によるリクエストボディ変換プラグイン、開発者ポータル UI を単体で完結させたい場合は、認証プロキシ / IdP と併用するか Kong / APISIX を検討してください。

---

## 主な機能とストレージバックエンド

### コア機能

- **ゼロアロケーション・スコープ認可**: 階層ワイルドカードスコープ（`*`, `billing:*`, `users:read:*`）を **`6.822 ns/op` / `0 B/op` / `0 allocs/op`** で判定。ルート全体のスコープに加え、パス・HTTP メソッド単位の `path_rules`（完全一致, `/*`, `/**`, `path.Match` glob）をサポート。
- **マルチモード・レート制限 & 月間クォータ**:
  - **In-Memory (`memory`)**: 64 シャード Mutex 分散スライディングウィンドウ（5 分間隔のバックグラウンド GC 付き）。
  - **Redis / Valkey (`redis` / `valkey`)**: Sorted Set (`ZSET`) + Lua スクリプトによるミリ秒精度の分散スライディングウィンドウ（固定ウィンドウの境界バーストを防止）。障害時は可用性優先で Fail-Open。
  - **Two-Tier (`two-tier`)**: L1 ローカルインメモリ + L2 分散 Redis/Valkey の 2 段構成。ノード単体で上限超過したトラフィックを Redis 到達前に遮断し、L2 障害時は L1 へ Fail-Open。
  - **DynamoDB (`dynamodb`)**: 既存テーブル相乗り（`PK: RATE#<keyID>#<YYYY-MM-DDTHH:MM>`）のアトミック `ADD` 固定ウィンドウ（TTL 2 分、障害時 Fail-Open）。
  - **月間クォータ**: ストレージ層でのアトミック加算によるキー単位の月間（`YYYY-MM`）上限管理（`0` は無制限）。
- **Fail-Fast マルチテナントセキュリティ**:
  - 平文 API キーは一切保存せず、HMAC-SHA256 ダイジェストのみを永続化（起動時に `API_KEY_HASH_SECRET` 必須）。
  - **テナントキー**（`tenant_id` 指定あり）: `X-Tenant-ID`, `X-Service-ID`, `X-Key-ID`, `X-Key-Prefix` を自動注入。クライアント指定の `X-Tenant-ID` や `X-Service-ID` がキー属性と不一致の場合は **`403 Forbidden`** で即座に拒絶（Fail-Fast）し、ユーザーコンテキストヘッダー（`X-User-Id`, `X-User-Role`, `X-Signature` 等）を強制除去。
  - **サービスキー**（`tenant_id` 省略）: `X-Tenant-ID` を必須チェック（未指定時は `400 Bad Request`、`REQUIRE_TENANT_ID` またはルート単位 `require_tenant_id` で変更可）し、信頼済み BFF 向けにユーザーコンテキストヘッダーを透過転送。
  - すべてのプロキシリクエスト・レスポンスで `X-Request-Id` を保持または自動採番。
- **ゼロダウンタイム・キーローテーション & セルフサービス API**:
  - 管理者ローテーション（`POST /v1/admin/keys/{key_id}/rotate`）およびオプトイン式セルフ・ローテーション（`allow_self_rotate: true` 時に `POST /v1/keys/self/rotate`、猶予期間 1〜168 時間、デフォルト 24 時間）により、旧キーを `rotating` 状態で猶予期間満了または自己失効（`POST /v1/keys/self/revoke`）まで有効維持。
  - テナント解約時の冪等な一括失効（`POST /v1/admin/tenants/{tenant_id}/revoke`）を標準装備。
- **オブザーバビリティ & OpenAPI 3.1**:
  - [Huma v2](https://huma.rocks/) ベースで OpenAPI 3.1 スキーマ（`OPENAPI_PATH`）および Scalar UI（`DOCS_PATH`）を任意公開可能。
  - Prometheus `/metrics`（`tollgate_api_keys_verifications_total`, `tollgate_api_keys_rate_limit_exceeded_total`, `tollgate_api_keys_verification_duration_seconds`）。
  - Kubernetes / ECS 向け `/livez`, `/readyz`, `/healthz` プローブ。
  - SSE / WebSocket 対応のストリーミングプロキシ（`FlushInterval: -1`、Read/WriteTimeout 無制限、`ReadHeaderTimeout: 10s`）。

### ストレージバックエンド

| バックエンド | `STORAGE_BACKEND` | 外部依存 | キーキャッシュ (`KEY_CACHE_TTL`) | 組み合わせ可能なレートリミッター | 推奨用途 |
| :--- | :--- | :---: | :---: | :--- | :--- |
| **SQLite** (`modernc.org/sqlite`) | `sqlite` | **0 個** | 無効（ダイレクトアクセス） | `memory` *（自動固定）* | ローカル開発・CI・PoC・シングルノード / エッジ |
| **Amazon DynamoDB** | `dynamodb` *（デフォルト）* | AWS / Local | 有効（デフォルト 10 秒） | `memory`, `redis`/`valkey`, `two-tier`, `dynamodb` | AWS サーバーレス / ECS Fargate |
| **Azure Cosmos DB** (NoSQL) | `cosmosdb` | Azure | 有効（デフォルト 10 秒） | `memory`, `redis`/`valkey`, `two-tier` | Azure グローバル分散 / 1 RU Point Read |
| **Google Cloud Firestore** | `firestore` | GCP | 有効（デフォルト 10 秒） | `memory`, `redis`/`valkey`, `two-tier` | GCP Cloud Run / GKE |

### HTTP API エンドポイント一覧

| グループ | メソッド & パス | 認証 | 概要 |
| :--- | :--- | :--- | :--- |
| **管理 API** | `POST /v1/admin/keys` | `Bearer <ADMIN_API_KEY>` | API キー新規発行（`raw_key` は 1 度のみ返却） |
| | `GET /v1/admin/keys` | `Bearer <ADMIN_API_KEY>` | キー一覧取得（`tenant_id`, `service_id`, `limit`, `cursor` 対応） |
| | `GET /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | キーメタデータ取得 |
| | `PATCH /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | `name`, `scopes`, `rate_limit_rpm`, `monthly_quota`, `allow_self_rotate`, `expires_in`, `expires_at` 更新 |
| | `POST /v1/admin/keys/{key_id}/suspend` | `Bearer <ADMIN_API_KEY>` | キーの一時停止 |
| | `POST /v1/admin/keys/{key_id}/resume` | `Bearer <ADMIN_API_KEY>` | 一時停止中キーの再開 |
| | `POST /v1/admin/keys/{key_id}/rotate` | `Bearer <ADMIN_API_KEY>` | 猶予期間付きゼロダウンタイム・キーローテーション |
| | `DELETE /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | キーの物理削除 |
| | `POST /v1/admin/tenants/{tenant_id}/revoke` | `Bearer <ADMIN_API_KEY>` | 指定テナントの全キーを冪等に一括失効 |
| | `GET /v1/admin/stats` | `Bearer <ADMIN_API_KEY>` | キー数および当月利用量の統計サマリー取得 |
| | `GET /v1/admin/scopes` | `Bearer <ADMIN_API_KEY>` | ルート・`path_rules` に定義された設定可能スコープ一覧取得 |
| **検証 API** | `POST /v1/admin/verify` | `Bearer <ADMIN_API_KEY>` | プロキシを介さない直接キー検証 & クォータ消費 |
| **セルフサービス** | `GET /v1/keys/self` | `Bearer <RAW_KEY>` | 自身のキーメタデータ取得 |
| | `POST /v1/keys/self/rotate` | `Bearer <RAW_KEY>` | `active` キー自身のローテーション（`allow_self_rotate: true` 必須） |
| | `POST /v1/keys/self/revoke` | `Bearer <RAW_KEY>` | 移行中の `rotating` 旧キーを即時失効 |
| **リバースプロキシ** | `ANY /*` | `X-API-Key` または `Bearer <RAW_KEY>` | `PROXY_ROUTES` / `ROUTES_CONFIG_FILE` / `FORWARD_TARGET_URL` へ転送 |
| **システム** | `GET /livez`, `/readyz`, `/healthz`, `/metrics` | なし | ヘルスプローブおよび Prometheus メトリクス |

> [!WARNING]
> `/v1/admin/*` はインターネットへ直接公開しないでください。プライベート VPC、認証済み BFF、または認証プロキシの背後に配置してください。

---

## 設定ファイル & 環境変数一覧

### ルーティング設定ファイル（`ROUTES_CONFIG_FILE` / `PROXY_ROUTES`）

ルーティングルールは **JSON 配列** として `ROUTES_CONFIG_FILE` および／または `PROXY_ROUTES` 環境変数から読み込みます（両方指定時は結合され、最長プレフィックス一致で評価）。

```json
[
  {
    "prefix": "/billing",
    "target": "http://billing-service:8000",
    "scope": "billing:read",
    "strip_prefix": true,
    "require_tenant_id": true,
    "path_rules": [
      {
        "path": "/invoices/*",
        "method": "POST",
        "scope": "billing:write",
        "description": "請求書の作成・変更"
      },
      {
        "path": "/admin/**",
        "method": "",
        "scope": "billing:admin",
        "description": "課金管理エンドポイント（全メソッド）"
      }
    ]
  },
  {
    "prefix": "/internal-health",
    "target": "http://ops-service:8000",
    "scope": "ops:read",
    "strip_prefix": false,
    "require_tenant_id": false
  }
]
```

### 全環境変数リファレンス

サーバー（`cmd/server`）に CLI フラグはなく、すべて環境変数および JSON 設定ファイルで制御します。

#### コア & セキュリティ

| 変数名 | デフォルト値 | 必須 | 説明 |
| :--- | :--- | :---: | :--- |
| `API_KEY_HASH_SECRET` | *(空)* | **必須** | API キーの HMAC-SHA256 ハッシュ化シークレット。未設定時は起動エラー（Fail-Fast）。変更すると既存キーが検証不能になる。 |
| `ADMIN_API_KEY` | *(空)* | 推奨 | `/v1/admin/*` を保護するマスター Bearer キー（カンマ区切りで複数指定可）。未設定時は全管理 API が `401` を返却。 |
| `ADMIN_API_KEY_PREVIOUS` | *(空)* | 任意 | 無停止シークレットローテーション時に併用許可する旧マスターキー（カンマ区切り可）。 |
| `PORT` | `8000` | 任意 | HTTP リッスンポート。 |
| `KEY_CACHE_TTL` | `10` | 任意 | キー検証メタデータのインメモリキャッシュ保持秒数（`0` で無効化）。`STORAGE_BACKEND=sqlite` 時は常に無効。 |
| `CORS_ALLOWED_ORIGINS` | *(空)* | 任意 | 許可する CORS オリジンのカンマ区切りリスト（または `*`）。未指定時は CORS ヘッダー無効。 |
| `OPENAPI_PATH` | *(空)* | 任意 | OpenAPI 3.1 JSON スキーマ公開パス（例: `/openapi.json`）。未指定時は無効。 |
| `DOCS_PATH` | *(空)* | 任意 | Scalar ドキュメント UI 公開パス（例: `/docs`）。未指定時は無効。 |

#### プロキシ & マルチテナントルーティング

| 変数名 | デフォルト値 | 必須 | 説明 |
| :--- | :--- | :---: | :--- |
| `PROXY_ROUTES` | *(空)* | 任意 | `RouteConfig` オブジェクト配列の JSON 文字列。 |
| `ROUTES_CONFIG_FILE` | *(空)* | 任意 | `RouteConfig` JSON 配列ファイルのパス。 |
| `FORWARD_TARGET_URL` | *(空)* | 任意 | どのプレフィックスにも一致しない場合のフォールバック先 URL（未指定時は `404`）。 |
| `REQUIRE_TENANT_ID` | `true` | 任意 | `tenant_id` 未設定のサービスキー利用時に `X-Tenant-ID` ヘッダーを必須とするか（`true`/`false`、ルート単位 `require_tenant_id` で上書き可）。 |
| `USER_CONTEXT_HEADERS` | `X-User-Id,X-User-ID,X-User-Role,X-User-Email,X-User-Context,X-Signature,X-End-User-Id` | 任意 | テナントキー利用時に強制除去し、サービスキー利用時に透過転送するヘッダーのカンマ区切りリスト。 |

#### ストレージバックエンド

| 変数名 | デフォルト値 | 必須 | 説明 |
| :--- | :--- | :---: | :--- |
| `STORAGE_BACKEND` | `dynamodb` | 任意 | ストレージエンジン：`dynamodb`, `sqlite`, `cosmosdb`, `firestore`（エイリアス: `DB_BACKEND`）。 |
| `SQLITE_PATH` | `./tollgate.db` | 任意 | `STORAGE_BACKEND=sqlite` 時の DB ファイルパス（または `:memory:`）。 |
| `AWS_REGION` | `ap-northeast-1` | 任意 | DynamoDB リージョン。 |
| `DYNAMODB_TABLE_NAME` | `TollgateAPIKeys` | 任意 | DynamoDB テーブル名。 |
| `DYNAMODB_ENDPOINT` | *(AWS デフォルト)* | 任意 | カスタム DynamoDB エンドポイント URL（`AWS_ENDPOINT_URL_DYNAMODB`, `AWS_ENDPOINT_URL` へフォールバック）。 |
| `DYNAMODB_TLS_SERVER_NAME` | *(空)* | 任意 | カスタム HTTPS エンドポイント接続時の TLS SNI `ServerName` 上書き（AWS Emulator + `AWS_CA_BUNDLE` 併用時など）。 |
| `COSMOSDB_ENDPOINT` | *(空)* | 条件付必須 | Azure Cosmos DB エンドポイント URL（`cosmosdb` 利用時必須）。 |
| `COSMOSDB_KEY` | *(空)* | 条件付必須 | Azure Cosmos DB プライマリ／セカンダリキー（`cosmosdb` 利用時必須）。 |
| `COSMOSDB_DATABASE` | `tollgate` | 任意 | Azure Cosmos DB データベース名。 |
| `COSMOSDB_CONTAINER` | `api_keys` | 任意 | Azure Cosmos DB コンテナ名。 |
| `FIRESTORE_PROJECT_ID` | *(空)* | 条件付必須 | Google Cloud プロジェクト ID（`firestore` 利用時必須）。 |
| `FIRESTORE_DATABASE_ID` | `(default)` | 任意 | Firestore データベース ID。 |
| `FIRESTORE_COLLECTION` | `api_keys` | 任意 | Firestore コレクション名。 |

#### レート制限バックエンド

| 変数名 | デフォルト値 | 必須 | 説明 |
| :--- | :--- | :---: | :--- |
| `RATE_LIMIT_BACKEND` | `memory` | 任意 | レートリミッター：`memory`, `redis`, `valkey`, `two-tier`（`two_tier`/`tiered`）, `dynamodb`。`STORAGE_BACKEND=sqlite` 時は `memory` に強制。 |
| `VALKEY_URL` | *(空)* | 任意 | Redis/Valkey 接続 URL（エイリアス: `REDIS_URL`、`REDIS_ADDR`/`REDIS_PASSWORD`/`REDIS_DB` より優先）。 |
| `REDIS_ADDR` | `redis:6379` | 任意 | Redis/Valkey の `host:port`。 |
| `REDIS_PASSWORD` | *(空)* | 任意 | Redis/Valkey パスワード。 |
| `REDIS_DB` | `0` | 任意 | Redis/Valkey DB 番号（`0`〜`15`）。 |

---

## パフォーマンス & ベンチマーク

Tollgate には 100 万リクエスト規模の組み込み負荷試験ツール（`cmd/bench`）と Go マイクロベンチマークが含まれています。

### 参考実測結果

**計測環境**: `Go 1.27.1` / `Windows amd64` / `AMD Ryzen 9 7950X (16-Core)`  
**計測条件**: キャッシュ無効の純 Go SQLite 直叩きワーストケース（`modernc.org/sqlite` `:memory:` + `InMemoryRateLimiter` + フル HTTP リバースプロキシ `httptest.NewServer`）

#### 100 万リクエスト高負荷ロードテスト（`-n 1000000 -c 200`）

| 指標 | 計測結果 |
| :--- | :--- |
| Total Requests | `1,000,000` |
| Concurrency | `200 workers` |
| Total Elapsed Time | `58.403s` |
| Throughput (RPS) | **`17,122.24 req/sec`** |
| Success Rate (HTTP 200) | **`1,000,000 / 1,000,000 (100.00%)`**（エラー `0` 件） |
| Latency (Min / p50 / p90) | `0s` / `8.45ms` / `27.30ms` |
| Latency (p99 / Max) | `55.12ms` / `96.75ms` |
| Memory Alloc (Before → After) | `1.88 MB` → **`34.21 MB`** |
| Goroutines (Before → After) | `15` → `891` |

#### Go マイクロベンチマーク（`-bench=. -benchmem`）

| ベンチマーク | 実行回数 | 処理時間/op | メモリ/op | アロケーション/op |
| :--- | :---: | :---: | :---: | :---: |
| `BenchmarkMatchScope_Hit-32` | `166,805,554` | **`6.822 ns/op`** | **`0 B/op`** | **`0 allocs/op`** |
| `BenchmarkMatchScope_Miss-32` | `152,360,767` | **`8.206 ns/op`** | **`0 B/op`** | **`0 allocs/op`** |
| `BenchmarkCleanupContention-32` | `26,907,457` | `49.41 ns/op` | `90 B/op` | `2 allocs/op` |

### ローカルでの再現コマンド

```bash
# 1. 100 万リクエスト・インプロセス負荷試験（キャッシュ無効・SQLite :memory: + InMemoryRateLimiter）
go run ./cmd/bench/main.go -n 1000000 -c 200

# 2. インプロセス最速構成（キーキャッシュ有効・レートリミッター切替: memory | redis | valkey | two-tier | dynamodb）
go run ./cmd/bench/main.go -cache -limiter=memory -warmup=1000 -n 100000 -c 200
go run ./cmd/bench/main.go -cache -limiter=valkey -redis=redis://localhost:6379/0 -warmup=1000 -n 100000 -c 200

# 3. 起動中の外部 Tollgate インスタンスに対する負荷試験
go run ./cmd/bench/main.go -url http://localhost:8000/billing/test -key <RAW_KEY> -n 100000 -c 100

# 4. Go マイクロベンチマーク（スコープ判定 & レートリミッターGC競合）
go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit
```

---

## 詳細ドキュメント & AI エージェント向けリファレンス

- [AGENTS.md](AGENTS.md) — コーディングエージェント向け技術リファレンス（アーキテクチャ、リクエスト処理フロー、JSON スキーマ、バックエンド挙動差）
- [llms.txt](llms.txt) — `llmstxt.org` 準拠の LLM 向けプロジェクトインデックス
- [下流サービス連携・テナント解決・セキュリティ仕様](docs/ja/backend_integration.md) ([English](docs/backend_integration.md))
- [ストレージ & レート制限アーキテクチャ選定方針](docs/ja/storage_and_ratelimit_architecture.md) ([English](docs/storage_and_ratelimit_architecture.md))
- [共有シークレット・マスターキー ローテーション手順書](docs/ja/secret_rotation_guide.md) ([English](docs/secret_rotation_guide.md))
- [AWS ECS Fargate デプロイメントガイド](docs/ja/fargate_deployment_guide.md) ([English](docs/fargate_deployment_guide.md))
- [契約テスト & CI 自動化ガイド](docs/ja/contract_testing_and_ci.md) ([English](docs/contract_testing_and_ci.md))
- [バージョン固定 & 互換性規約](docs/ja/versioning_and_compatibility.md) ([English](docs/versioning_and_compatibility.md))
- [コントリビューションガイド](CONTRIBUTING.ja.md) ([English](CONTRIBUTING.md)) · [セキュリティポリシー](SECURITY.md)

---

## ライセンス

本プロジェクトは [Mozilla Public License 2.0 (MPL-2.0)](LICENSE) の下で公開されています。
