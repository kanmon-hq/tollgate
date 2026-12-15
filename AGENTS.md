# AGENTS.md — Tollgate Technical Reference

Concise architectural and operational reference for coding agents working with or integrating **Tollgate** (`github.com/kanmon-hq/tollgate`).

## 1. System Overview

- **Purpose**: General-purpose API key management, scope authorization, RPM rate limiting, monthly quota accounting, and dynamic multi-target HTTP reverse proxy.
- **Runtime**: Pure Go (`go 1.27.1`, `CGO_ENABLED=0`), single static binary, MPL-2.0 license.
- **Non-Goals**: Does **not** verify JWT/OAuth2/OIDC tokens. Pure API key authentication (`tlge-live-<32 hex chars>`, HMAC-SHA256 hashed at rest).
- **HTTP Framework**: `net/http` (`ServeMux`) + Huma v2 (`v2.41.0`) for OpenAPI 3.1 & Scalar UI.
- **CLI Flags**: `cmd/server` accepts **no CLI flags** (100% environment-variable + JSON config driven). `cmd/bench` accepts `-n`, `-c`, `-warmup`, `-url`, `-key`, `-cache`, `-limiter` (`memory|redis|valkey|two-tier|dynamodb`), `-redis`, `-redis-db`, `-dynamodb`, `-dynamodb-table`.

## 2. Repository Layout

```text
cmd/
  server/main.go          # Wiring: config -> storage -> cache -> rate limiter -> proxy -> Huma router -> graceful shutdown
  bench/main.go           # 1M-request load generator (in-process SQLite :memory: or external URL)
  mock_server/main.go     # Local mock upstream for Docker Compose / E2E tests
internal/
  config/config.go        # Env var loader & JSON route loader (RouteConfig, PathRule)
  domain/
    entity/key.go         # APIKey, KeyStatus, CreateKeyInput, VerifyKeyInput/Output, errors
    repository/           # KeyRepository & RateLimiter interfaces
  usecase/
    key_usecase.go        # Key CRUD, HMAC-SHA256 hashing, rotation, self-service, tenant revoke
    verify_usecase.go     # VerifyKey pipeline, zero-alloc matchScope, async LastUsedAt worker pool
  delivery/http/
    api.go                # Huma v2 router, constant-time /v1/admin/* Bearer auth, CORS middleware
    proxy_handler.go      # MultiTargetProxy: routing, scope resolution, header conflict checks, forwarding
    key_handler.go        # /v1/admin/keys*, /v1/admin/stats, /v1/admin/tenants/{id}/revoke, /v1/keys/self*
    verify_handler.go     # POST /v1/admin/verify
    scope_handler.go      # GET /v1/admin/scopes
    health_handler.go     # GET /livez, /readyz, /healthz
    metrics_handler.go    # GET /metrics (Prometheus)
  infrastructure/
    cache/key_cache.go    # RWMutex TTL decorator around KeyRepository.GetKeyByHash
    sqlrepo/              # Pure-Go SQLite (modernc.org/sqlite, WAL, MaxOpenConns=1, auto-migrate)
    dynamodb/             # AWS SDK v2 DynamoDB repo & TLS/endpoint config
    cosmosdb/             # Azure Cosmos DB for NoSQL repo (1 RU Point Read)
    firestore/            # Google Cloud Firestore repo
    ratelimit/            # InMemory (64-shard), Redis/Valkey (Lua ZSET), TwoTier (L1+L2), DynamoDB (Fixed Window)
    metrics/prometheus.go # Prometheus counters and histogram
tests/
  contract_test.go        # In-memory multi-tenant & security contract tests
  e2e_contract_test.go    # Live-container E2E contract tests
```

## 3. Request Processing Flows

### A. Reverse Proxy Flow (`ANY /*` via `MultiTargetProxy.ServeHTTP`)

1. **Request Tracing**: Preserve incoming `X-Request-Id` or generate UUIDv4; set on both upstream request and client response.
2. **Route Match**: Longest prefix match (`path == prefix` or `strings.HasPrefix(path, prefix+"/")`) against `PROXY_ROUTES` / `ROUTES_CONFIG_FILE`. Falls back to `FORWARD_TARGET_URL`; returns `404` if neither matches.
3. **Key Extraction**: Reads `X-API-Key` first, then `Authorization: Bearer <key>`. Missing key → `401` (`missing_api_key`).
4. **Scope Resolution**: Checks `route.PathRules` in order (matching optional case-insensitive `method` and `path` against both stripped sub-path and full path); falls back to `route.Scope`.
5. **Key Verification (`VerifyUsecase.VerifyKey`)**:
   1. Compute `HMAC-SHA256(rawKey, API_KEY_HASH_SECRET)` → `repo.GetKeyByHash`. Not found → `401` (`invalid_key`).
   2. TTL check: `expires_at < now` → `403` (`expired`).
   3. Rotation grace check: `status == "rotating" && now > rotation_meta.grace_period_expires_at` → `403` (`rotation_expired`).
   4. Active status check: `!is_active || status in ("suspended", "revoked")` → `403`.
   5. Scope check (`matchScope`): zero-alloc match (`*`, exact string, or `prefix:*` matching `prefix` or `prefix:...`). Mismatch → `403` (`scope_mismatch`).
   6. RPM Rate Limit (`limiter.Allow(ctx, key.KeyID, key.RateLimitRPM)`): `limitRPM <= 0` is unlimited; exceeded → `429` (`rate_limit_exceeded`) + `Retry-After: 60`. Backend errors are **Fail-Open**.
   7. Monthly Quota (`key.MonthlyQuota > 0`): check `current_month == YYYY-MM && current_month_usage >= monthly_quota` → `429` (`quota_exceeded`), else atomic `IncrementMonthlyUsage`.
   8. Async `UpdateLastUsedAt`: throttled to max 1 write/min/key via 10 background workers and a 4096-slot non-blocking channel.
6. **Response Rate Headers**: Sets `X-RateLimit-Limit-RPM`, `X-RateLimit-Remaining-RPM`, and (when `monthly_quota > 0`) `X-Quota-Limit`, `X-Quota-Remaining`.
7. **Multi-Tenant & Context Header Injection (Fail-Fast)**:
   - Captures client `X-Tenant-ID` and `X-Service-ID`, then deletes `X-Tenant-ID`, `X-Key-ID`, `X-Key-Prefix`, `X-Service-ID` to prevent spoofing.
   - **ServiceID conflict**: If `key.ServiceID != ""` and client sent a different `X-Service-ID` → `403` (`service_conflict`).
   - **Tenant Key (`key.TenantID != ""`)**:
     - If client sent a different `X-Tenant-ID` → `403` (`tenant_conflict`).
     - Strips all headers in `USER_CONTEXT_HEADERS` (default: `X-User-Id`, `X-User-ID`, `X-User-Role`, `X-User-Email`, `X-User-Context`, `X-Signature`, `X-End-User-Id`).
   - **Service Key (`key.TenantID == ""`)**:
     - If client omitted `X-Tenant-ID` and `require_tenant_id` is `true` → `400` (`tenant_required`).
     - Preserves `USER_CONTEXT_HEADERS` for trusted BFFs / internal services.
   - Injects resolved `X-Tenant-ID` (if non-empty), `X-Key-ID`, `X-Key-Prefix`, and `X-Service-ID` (if non-empty).
8. **Upstream Forwarding**: Applies `strip_prefix`, rewrites `req.Host`, streams with `FlushInterval: -1` (SSE/WebSocket safe; HTTP server `ReadTimeout=0`, `WriteTimeout=0`, `ReadHeaderTimeout=10s`, `IdleTimeout=120s`), connection pool `MaxIdleConns: 1024`, `MaxIdleConnsPerHost: 100`. Upstream failure → `502` (`bad_gateway`).

### B. Admin & Self-Service APIs

- `/v1/admin/*`: Requires `Authorization: Bearer <token>` matching any comma-separated value in `ADMIN_API_KEY` or `ADMIN_API_KEY_PREVIOUS` via `subtle.ConstantTimeCompare`. If unset, returns `401` (Fail-Fast).
- `/v1/keys/self`, `POST /v1/keys/self/rotate`, `POST /v1/keys/self/revoke`: Requires `Authorization: Bearer <RAW_KEY>`. Self-rotate requires `status == "active"` and `allow_self_rotate == true` (grace period `1..168` hours, default `24`; cannot extend TTL beyond original TTL). Self-revoke is permitted only while `status == "rotating"`.

## 4. Configuration Schema (JSON Only)

`ROUTES_CONFIG_FILE` and `PROXY_ROUTES` both parse a JSON array of `RouteConfig` (YAML is **not** supported). If both are set, `PROXY_ROUTES` is appended after `ROUTES_CONFIG_FILE`.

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
        "description": "Create invoice"
      }
    ]
  }
]
```

`PathRule.path` matching rules: `""` / `"*"` / `"/*"` (match all), exact match, `prefix/**` (prefix match), `prefix/*` (prefix match), or Go `path.Match` glob.

## 5. Complete Environment Variables

| Variable | Default | Required | Notes |
| :--- | :--- | :---: | :--- |
| `API_KEY_HASH_SECRET` | *(empty)* | **Yes** | HMAC-SHA256 secret; fatal on startup if empty |
| `ADMIN_API_KEY` | *(empty)* | Recommended | Comma-separated Bearer keys for `/v1/admin/*`; `401` if empty |
| `ADMIN_API_KEY_PREVIOUS` | *(empty)* | No | Comma-separated previous admin keys for rotation |
| `PORT` | `8000` | No | HTTP listen port |
| `KEY_CACHE_TTL` | `10` | No | Seconds; `0` disables cache; ignored in `sqlite` mode |
| `CORS_ALLOWED_ORIGINS` | *(empty)* | No | Comma-separated origins or `*`; disabled when empty |
| `OPENAPI_PATH` | *(empty)* | No | e.g. `/openapi.json`; disabled when empty |
| `DOCS_PATH` | *(empty)* | No | e.g. `/docs` (Scalar UI); disabled when empty |
| `PROXY_ROUTES` | *(empty)* | No | JSON array of `RouteConfig` |
| `ROUTES_CONFIG_FILE` | *(empty)* | No | Path to JSON file of `RouteConfig` array |
| `FORWARD_TARGET_URL` | *(empty)* | No | Fallback upstream URL (`404` when empty) |
| `REQUIRE_TENANT_ID` | `true` | No | Bool; default for service keys; overridable per route |
| `USER_CONTEXT_HEADERS` | 7 default headers | No | Comma-separated headers stripped for tenant keys |
| `STORAGE_BACKEND` / `DB_BACKEND` | `dynamodb` | No | `dynamodb`, `sqlite`, `cosmosdb`, `firestore` (`STORAGE_BACKEND` wins) |
| `SQLITE_PATH` | `./tollgate.db` | No | File path or `:memory:` |
| `AWS_REGION` | `ap-northeast-1` | No | DynamoDB region |
| `DYNAMODB_TABLE_NAME` | `TollgateAPIKeys` | No | DynamoDB table name |
| `DYNAMODB_ENDPOINT` | *(AWS default)* | No | Fallbacks: `AWS_ENDPOINT_URL_DYNAMODB`, `AWS_ENDPOINT_URL` |
| `DYNAMODB_TLS_SERVER_NAME` | *(empty)* | No | TLS SNI override for custom HTTPS endpoints |
| `COSMOSDB_CONNECTION_STRING` | *(empty)* | If `cosmosdb`* | Azure Cosmos DB connection string (alternative to endpoint + key) |
| `COSMOSDB_ENDPOINT` | *(empty)* | If `cosmosdb`* | Azure Cosmos DB endpoint URL |
| `COSMOSDB_KEY` | *(empty)* | If `cosmosdb`* | Azure Cosmos DB key |
| `COSMOSDB_DATABASE` | `tollgate` | No | Cosmos DB database |
| `COSMOSDB_CONTAINER` | `api_keys` | No | Cosmos DB container |
| `FIRESTORE_PROJECT_ID` | *(empty)* | If `firestore` | GCP project ID |
| `FIRESTORE_DATABASE_ID` | `(default)` | No | Firestore database ID (alias: `FIRESTORE_DATABASE`) |
| `FIRESTORE_COLLECTION` | `api_keys` | No | Firestore collection |
| `RATE_LIMIT_BACKEND` | `memory` | No | `memory`, `redis`, `valkey`, `two-tier` (`two_tier`/`tiered`), `dynamodb` |
| `VALKEY_URL` / `REDIS_URL` | *(empty)* | No | Full Redis URL; overrides `REDIS_ADDR`/`PASSWORD`/`DB` |
| `REDIS_ADDR` | `redis:6379` | No | Redis/Valkey host:port |
| `REDIS_PASSWORD` | *(empty)* | No | Redis/Valkey password |
| `REDIS_DB` | `0` | No | Redis/Valkey DB index |

## 6. Storage & Rate Limiter Behavioral Differences

### Storage Backends (`KeyRepository`)

| Backend | Key Cache (`CachedKeyRepository`) | Rate Limiter Override | Key Storage / Indexing Details |
| :--- | :--- | :--- | :--- |
| `sqlite` | **Always disabled** (direct DB) | Forces `RATE_LIMIT_BACKEND=memory` | Pure Go `modernc.org/sqlite`, WAL mode (`_journal=WAL&_timeout=5000&_foreign_keys=on`), `MaxOpenConns=1`, auto-migrates schema on boot. Single-node only. |
| `dynamodb` | Enabled if `KEY_CACHE_TTL > 0` | None | PK: `KEY#<hmac>`, sparse GSIs: `GSI_TenantKeys` (`tenant_id`/`created_at`), `GSI_ServiceKeys` (`service_id`/`created_at`), `GSI_AllKeys` (`item_type`/`created_at`). Custom endpoint without AWS creds falls back to static `dummy/dummy`. |
| `cosmosdb` | Enabled if `KEY_CACHE_TTL > 0` | None | Document `id` and partition key `pk` both equal `KEY#<hmac>` for 1 RU Point Reads. |
| `firestore` | Enabled if `KEY_CACHE_TTL > 0` | None | Collection `api_keys` (configurable), atomic transactions for quota increments and rotation. |

### Rate Limiters (`RateLimiter`)

| Backend | Algorithm | Distributed | Startup Check | Failure Mode |
| :--- | :--- | :---: | :--- | :--- |
| `memory` | 64-shard FNV-32a mutex sliding window (5m GC) | No | None | In-process (no network errors) |
| `redis` / `valkey` | Atomic Lua script on ZSET (`rate:<keyID>`, `PEXPIRE window+1s`) | Yes | `PING` Fail-Fast | **Fail-Open** (`allowed=true`, logs/metrics error) |
| `two-tier` | L1 `InMemoryRateLimiter` → L2 `RedisRateLimiter` | Yes | Redis `PING` Fail-Fast | L1 rejects local excess without hitting Redis; L2 error falls back to L1 |
| `dynamodb` | Fixed 1-min window (`PK: RATE#<keyID>#YYYY-MM-DDTHH:MM`, atomic `ADD`, 2m `ttl`) | Yes | None | **Fail-Open** (`allowed=true`) |

## 7. Security Invariants & Verification Commands

- **Fail-Fast Secrets**: Never add hardcoded fallback values for `API_KEY_HASH_SECRET` or `ADMIN_API_KEY`.
- **Fail-Fast Header Conflicts**: Never silently overwrite conflicting client `X-Tenant-ID` or `X-Service-ID` headers; always return `403 Forbidden`.
- **Verify Changes**:
  - Unit & contract tests: `go test -race ./...`
  - Benchmarks: `go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit`
  - Load test: `go run ./cmd/bench/main.go -n 1000000 -c 200`
