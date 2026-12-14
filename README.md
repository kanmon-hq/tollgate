# Tollgate — Lightweight API Key Management & Rate Limiting Reverse Proxy

**English** | [日本語](README.ja.md)

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CI](https://github.com/kanmon-hq/tollgate/actions/workflows/test.yml/badge.svg)](https://github.com/kanmon-hq/tollgate/actions/workflows/test.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/kanmon-hq/tollgate)](https://goreportcard.com/report/github.com/kanmon-hq/tollgate)
[![License: MPL-2.0](https://img.shields.io/badge/License-MPL--2.0-blue.svg)](LICENSE)
[![OpenAPI 3.1](https://img.shields.io/badge/OpenAPI-3.1-6BA539.svg?logo=openapiinitiative)](https://spec.openapis.org/oas/v3.1.0)
[![Storage](https://img.shields.io/badge/Storage-SQLite%20%7C%20DynamoDB%20%7C%20CosmosDB%20%7C%20Firestore-4053D6.svg)](#storage-backends)

**Tollgate** is a general-purpose **API key management and distributed rate-limiting reverse proxy** written in pure Go as a single CGO-free binary with zero required external dependencies.  
It is a lightweight, self-hosted alternative to **Kong Gateway**, **Apache APISIX**, **AWS API Gateway**, and **Unkey** for teams that want fast API key authentication, scope enforcement, and traffic control without heavyweight control planes.  
Built for efficiency, Tollgate uses roughly **34 MB of memory** under load and sustains **17,000+ req/sec** even in worst-case cache-disabled, pure-Go SQLite direct-access mode (`0` errors across 1,000,000 requests).

---

## Quick Start (Under 2 Minutes)

### Option 1: Docker One-Liner (Zero External Dependencies)

Run Tollgate with embedded pure-Go SQLite and in-memory sliding-window rate limiting:

```bash
docker run --rm -p 8000:8000 \
  -e API_KEY_HASH_SECRET="dev-hash-secret-change-me" \
  -e ADMIN_API_KEY="dev-admin-secret" \
  -e STORAGE_BACKEND="sqlite" \
  -e SQLITE_PATH="/tmp/tollgate.db" \
  -e PROXY_ROUTES='[{"prefix":"/httpbin","target":"https://httpbin.org","scope":"demo:read","strip_prefix":true}]' \
  ghcr.io/kanmon-hq/tollgate:latest
```

### Option 2: `go install` or Build from Source

```bash
# Install directly via Go 1.27+
go install github.com/kanmon-hq/tollgate/cmd/server@latest

# Or build a standalone static binary from source
git clone https://github.com/kanmon-hq/tollgate.git
cd tollgate
CGO_ENABLED=0 go build -ldflags="-s -w" -o tollgate ./cmd/server
```

Create a minimal JSON routing config (`routes.json`):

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
        "description": "Create invoice"
      }
    ]
  }
]
```

Start Tollgate:

```bash
export API_KEY_HASH_SECRET="dev-hash-secret-change-me"
export ADMIN_API_KEY="dev-admin-secret"
export STORAGE_BACKEND="sqlite"
export ROUTES_CONFIG_FILE="./routes.json"
./tollgate
```

### Verify Authentication & Rate Limiting with `curl`

```bash
# 1. Issue an API key (rate limit: 5 requests/minute)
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
# Copy the returned "raw_key" (format: tlge-live-<32 hex chars>). It is shown only once.

# 2. Send an authenticated request through the reverse proxy
curl -i http://localhost:8000/httpbin/get \
  -H "Authorization: Bearer <RAW_KEY>"
# Response includes:
#   X-Request-Id: <uuid>
#   X-RateLimit-Limit-RPM: 5
#   X-RateLimit-Remaining-RPM: 4
#   X-Quota-Limit: 10000
#   X-Quota-Remaining: 9999

# 3. Trigger rate limiting (6th request within 1 minute returns 429 Too Many Requests + Retry-After: 60)
for i in {1..6}; do
  curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8000/httpbin/get \
    -H "Authorization: Bearer <RAW_KEY>"
done
```

---

## Why Tollgate? Comparison

Tollgate is intentionally focused on **pure API key management, wildcard scope authorization, RPM rate limiting, and monthly quotas**. It does **not** perform JWT/OIDC verification or act as a full plugin marketplace—keeping the binary small, memory footprint low, and operational model simple.

| Dimension | **Tollgate** | **Kong OSS** | **Apache APISIX** | **AWS API Gateway** |
| :--- | :--- | :--- | :--- | :--- |
| **Language / Runtime** | **Pure Go** (`CGO_ENABLED=0`) | Lua / OpenResty (NGINX) | Lua / OpenResty (NGINX) | AWS Managed Service |
| **Single Binary** | **Yes** | No | No | N/A (Cloud-only) |
| **External Dependencies Required** | **None** (SQLite + Memory mode) | PostgreSQL (or DB-less declarative YAML) | etcd (required for standard mode) | AWS Account / IAM / CloudFormation |
| **Memory Footprint** | **~34 MB** (under 1M-req load) | ~200–500 MB+ | ~150–400 MB+ | Managed (no self-host) |
| **Storage Backends** | SQLite, DynamoDB, Azure Cosmos DB, Google Cloud Firestore | PostgreSQL / DB-less | etcd | AWS-internal |
| **Rate Limit Backends** | In-Memory (64-shard), Redis/Valkey (Lua ZSET), Two-Tier (L1+L2), DynamoDB | Local / Redis / Cluster | Local / Redis | AWS-managed throttling |
| **Auth Focus** | **Pure API Key** (HMAC-SHA256, scopes, rotation, tenant isolation; **no JWT verification**) | General-purpose (API Key, JWT, OAuth2, OIDC via plugins) | General-purpose (API Key, JWT, OAuth2, OIDC via plugins) | IAM, Cognito, Lambda Authorizers, API Keys |
| **Multi-Tenant Header Isolation** | **Built-in** (Fail-Fast `403` on tenant/service conflict, user header stripping) | Custom plugins | Custom plugins | Custom authorizers / mapping |
| **License / Edition Split** | **MPL-2.0** (all features in OSS) | Apache 2.0 (Enterprise split) | Apache 2.0 | Proprietary (usage-based pricing) |

---

## When to Use Tollgate Instead of Kong / AWS API Gateway

Choose **Tollgate** when you want an ultra-lightweight API key gatekeeper rather than a full enterprise API platform:

- **Early-to-growth-stage B2B SaaS APIs**: You need multi-tenant API keys (`tlge-live-...`), per-key RPM limits, monthly quotas, and instant tenant offboarding (`POST /v1/admin/tenants/{tenant_id}/revoke`) without paying per-million-request API Gateway fees or operating PostgreSQL/etcd clusters.
- **Internal API platforms & service-to-service traffic**: You want strict separation between **Tenant Keys** (bound to a fixed `tenant_id`, automatically stripping spoofable `X-User-*` headers) and **Service Keys** (dynamic `X-Tenant-ID` forwarding for trusted BFFs and internal services).
- **Front-end gatekeeper in front of specialized gateways**: Place Tollgate in front of domain-specific gateways (such as **Kura**, **Portico**, MCP gateways, or LLM proxies) to centralize API key lifecycle, scope checks, and quota accounting while keeping downstream services stateless.
- **Serverless, container, or edge deployments (ECS Fargate, Cloud Run, Fly.io, Kubernetes)**: Single static binary (`~34 MB` RAM) with native `/livez`, `/readyz`, `/healthz` probes and native cloud NoSQL backends (DynamoDB, Cosmos DB, Firestore).
- **Zero-dependency local dev, CI, and single-node deployments**: Start immediately with `STORAGE_BACKEND=sqlite` and zero external containers.

**When NOT to use Tollgate**: If you need end-user JWT/OIDC token validation, GraphQL federation, Lua/Wasm request-body transformation plugins, or a full developer portal UI out of the box, pair Tollgate with an auth proxy/IdP or use Kong/APISIX.

---

## Features & Storage Backends

### Core Capabilities

- **Zero-Allocation Scope Authorization**: Evaluates hierarchical wildcard scopes (`*`, `billing:*`, `users:read:*`) at **`6.822 ns/op`, `0 B/op`, `0 allocs/op`**. Supports both route-level scopes and fine-grained per-path / per-HTTP-method `path_rules` (`exact`, `/*`, `/**`, and `path.Match` globs).
- **Multi-Mode Rate Limiting & Monthly Quotas**:
  - **In-Memory (`memory`)**: 64-shard mutex-partitioned sliding window with background GC every 5 minutes.
  - **Redis / Valkey (`redis` / `valkey`)**: Atomic millisecond-precision sliding window using Redis Sorted Sets (`ZSET`) + Lua script (no fixed-window boundary burst). Fail-Open on Redis outage to preserve availability.
  - **Two-Tier (`two-tier`)**: L1 local in-memory gatekeeper + L2 distributed Redis/Valkey atomic check; sheds abusive local traffic before hitting Redis and falls back to L1 on L2 failure.
  - **DynamoDB (`dynamodb`)**: Single-table atomic `ADD` fixed-window counter (`PK: RATE#<keyID>#<YYYY-MM-DDTHH:MM>`) with 2-minute TTL and Fail-Open behavior.
  - **Monthly Quotas**: Atomic per-key monthly counters (`YYYY-MM`) persisted directly in the storage backend (`0` = unlimited).
- **Fail-Fast Multi-Tenant Security**:
  - Keys are never stored in plaintext—only HMAC-SHA256 digests (`API_KEY_HASH_SECRET` required at startup).
  - **Tenant Keys** (`tenant_id` set): Automatically inject `X-Tenant-ID`, `X-Service-ID`, `X-Key-ID`, `X-Key-Prefix`. Reject client-supplied `X-Tenant-ID` or `X-Service-ID` mismatches with **`403 Forbidden`** (Fail-Fast) and strip user-context headers (`X-User-Id`, `X-User-Role`, `X-Signature`, etc.) to prevent spoofing.
  - **Service Keys** (`tenant_id` omitted): Require `X-Tenant-ID` (`400 Bad Request` if missing, configurable globally via `REQUIRE_TENANT_ID` or per route via `require_tenant_id`) and preserve user-context headers for trusted BFFs.
  - Propagates or generates `X-Request-Id` on every proxied request and response.
- **Zero-Downtime Key Rotation & Self-Service API**:
  - Admin rotation (`POST /v1/admin/keys/{key_id}/rotate`) and opt-in self-rotation (`POST /v1/keys/self/rotate` when `allow_self_rotate: true`, grace period 1–168h, default 24h) keep the old key valid in `rotating` status until grace period expiry or explicit self-revocation (`POST /v1/keys/self/revoke`).
  - Idempotent tenant offboarding (`POST /v1/admin/tenants/{tenant_id}/revoke`) revokes all keys for a tenant in one call.
- **Observability & OpenAPI 3.1**:
  - Built on [Huma v2](https://huma.rocks/) with optional OpenAPI 3.1 schema (`OPENAPI_PATH`) and interactive Scalar UI (`DOCS_PATH`).
  - Prometheus `/metrics` (`tollgate_api_keys_verifications_total`, `tollgate_api_keys_rate_limit_exceeded_total`, `tollgate_api_keys_verification_duration_seconds`).
  - Kubernetes/ECS health probes: `/livez`, `/readyz`, `/healthz`.
  - Streaming-friendly proxy (`FlushInterval: -1`, no read/write timeout, `ReadHeaderTimeout: 10s`) for SSE and WebSockets.

### Storage Backends

| Backend | `STORAGE_BACKEND` | External Deps | Key Cache (`KEY_CACHE_TTL`) | Compatible Rate Limiters | Best For |
| :--- | :--- | :---: | :---: | :--- | :--- |
| **SQLite** (`modernc.org/sqlite`) | `sqlite` | **0** | Disabled (direct access) | `memory` *(forced)* | Local dev, CI, PoC, single-node / edge |
| **Amazon DynamoDB** | `dynamodb` *(default)* | AWS / Local | Enabled (default 10s) | `memory`, `redis`/`valkey`, `two-tier`, `dynamodb` | AWS serverless / ECS Fargate |
| **Azure Cosmos DB** (NoSQL) | `cosmosdb` | Azure | Enabled (default 10s) | `memory`, `redis`/`valkey`, `two-tier` | Azure global / 1 RU Point Read |
| **Google Cloud Firestore** | `firestore` | GCP | Enabled (default 10s) | `memory`, `redis`/`valkey`, `two-tier` | GCP Cloud Run / GKE |

### HTTP API Endpoints

| Group | Method & Path | Auth | Purpose |
| :--- | :--- | :--- | :--- |
| **Admin Keys** | `POST /v1/admin/keys` | `Bearer <ADMIN_API_KEY>` | Create API key (returns `raw_key` once) |
| | `GET /v1/admin/keys` | `Bearer <ADMIN_API_KEY>` | List keys (`tenant_id`, `service_id`, `limit`, `cursor`) |
| | `GET /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | Get key metadata |
| | `PATCH /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | Update `name`, `scopes`, `rate_limit_rpm`, `monthly_quota`, `allow_self_rotate`, `expires_in`, `expires_at` |
| | `POST /v1/admin/keys/{key_id}/suspend` | `Bearer <ADMIN_API_KEY>` | Temporarily suspend key |
| | `POST /v1/admin/keys/{key_id}/resume` | `Bearer <ADMIN_API_KEY>` | Resume suspended key |
| | `POST /v1/admin/keys/{key_id}/rotate` | `Bearer <ADMIN_API_KEY>` | Zero-downtime key rotation with grace period |
| | `DELETE /v1/admin/keys/{key_id}` | `Bearer <ADMIN_API_KEY>` | Permanently delete key |
| | `POST /v1/admin/tenants/{tenant_id}/revoke` | `Bearer <ADMIN_API_KEY>` | Idempotently revoke all keys for a tenant |
| | `GET /v1/admin/stats` | `Bearer <ADMIN_API_KEY>` | Key counts and monthly usage summary |
| | `GET /v1/admin/scopes` | `Bearer <ADMIN_API_KEY>` | List scopes configured in routes and `path_rules` |
| **Verify API** | `POST /v1/admin/verify` | `Bearer <ADMIN_API_KEY>` | Direct key verification & quota consumption without proxying |
| **Self-Service** | `GET /v1/keys/self` | `Bearer <RAW_KEY>` | Inspect own key metadata |
| | `POST /v1/keys/self/rotate` | `Bearer <RAW_KEY>` | Self-rotate active key (`allow_self_rotate: true` required) |
| | `POST /v1/keys/self/revoke` | `Bearer <RAW_KEY>` | Immediately revoke own `rotating` key |
| **Proxy** | `ANY /*` | `X-API-Key` or `Bearer <RAW_KEY>` | Reverse proxy matched against `PROXY_ROUTES` / `ROUTES_CONFIG_FILE` / `FORWARD_TARGET_URL` |
| **System** | `GET /livez`, `/readyz`, `/healthz`, `/metrics` | None | Probes and Prometheus metrics |

> [!WARNING]
> Never expose `/v1/admin/*` directly to the public internet. Place administrative endpoints behind a private VPC, authenticated BFF, or identity-aware proxy.

---

## Configuration & Environment Variables

### Routing Configuration File (`ROUTES_CONFIG_FILE` / `PROXY_ROUTES`)

Tollgate loads routing rules as a **JSON array** from `ROUTES_CONFIG_FILE` and/or the `PROXY_ROUTES` environment variable (routes from both sources are combined; longest matching prefix wins).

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
        "description": "Create or modify invoices"
      },
      {
        "path": "/admin/**",
        "method": "",
        "scope": "billing:admin",
        "description": "Billing administration endpoints (all methods)"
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

### Complete Environment Variables Reference

All server settings are configured via environment variables (`cmd/server` takes no CLI flags).

#### Core & Security

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `API_KEY_HASH_SECRET` | *(empty)* | **Yes** | Secret key for HMAC-SHA256 hashing of API keys. Server refuses to start if unset (Fail-Fast). Rotating invalidates existing keys. |
| `ADMIN_API_KEY` | *(empty)* | Recommended | Master Bearer token(s) protecting `/v1/admin/*` (comma-separated for multiple keys). All `/v1/admin/*` requests return `401` if unset. |
| `ADMIN_API_KEY_PREVIOUS` | *(empty)* | No | Previous comma-separated admin key(s) accepted during zero-downtime secret rotation. |
| `PORT` | `8000` | No | HTTP listen port. |
| `KEY_CACHE_TTL` | `10` | No | In-memory key metadata cache TTL in seconds (`0` disables cache). Always disabled when `STORAGE_BACKEND=sqlite`. |
| `CORS_ALLOWED_ORIGINS` | *(empty)* | No | Comma-separated allowed CORS origins (or `*`). CORS headers are disabled when unset. |
| `OPENAPI_PATH` | *(empty)* | No | Path to expose OpenAPI 3.1 JSON schema (e.g. `/openapi.json`). Disabled when unset. |
| `DOCS_PATH` | *(empty)* | No | Path to expose interactive Scalar documentation UI (e.g. `/docs`). Disabled when unset. |

#### Proxy & Multi-Tenant Routing

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `PROXY_ROUTES` | *(empty)* | No | JSON array of `RouteConfig` objects for prefix-based reverse proxying. |
| `ROUTES_CONFIG_FILE` | *(empty)* | No | Path to a JSON file containing an array of `RouteConfig` objects. |
| `FORWARD_TARGET_URL` | *(empty)* | No | Fallback upstream URL when no route prefix matches (`404` if unset). |
| `REQUIRE_TENANT_ID` | `true` | No | Require `X-Tenant-ID` header for service keys without a bound `tenant_id` (`true`/`false`; overridable per route via `require_tenant_id`). |
| `USER_CONTEXT_HEADERS` | `X-User-Id,X-User-ID,X-User-Role,X-User-Email,X-User-Context,X-Signature,X-End-User-Id` | No | Comma-separated headers stripped for tenant keys (anti-spoofing) and forwarded for service keys. |

#### Storage Backends

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `STORAGE_BACKEND` | `dynamodb` | No | Storage engine: `dynamodb`, `sqlite`, `cosmosdb`, `firestore` (fallback alias: `DB_BACKEND`). |
| `SQLITE_PATH` | `./tollgate.db` | No | SQLite file path (or `:memory:`) when `STORAGE_BACKEND=sqlite`. |
| `AWS_REGION` | `ap-northeast-1` | No | AWS region for DynamoDB. |
| `DYNAMODB_TABLE_NAME` | `TollgateAPIKeys` | No | DynamoDB table name. |
| `DYNAMODB_ENDPOINT` | *(AWS default)* | No | Custom DynamoDB endpoint URL (falls back to `AWS_ENDPOINT_URL_DYNAMODB`, then `AWS_ENDPOINT_URL`). |
| `DYNAMODB_TLS_SERVER_NAME` | *(empty)* | No | TLS SNI `ServerName` override for custom HTTPS DynamoDB endpoints (e.g. `localhost` with AWS Emulator + `AWS_CA_BUNDLE`). |
| `COSMOSDB_ENDPOINT` | *(empty)* | Conditional | Azure Cosmos DB endpoint URL (required when `STORAGE_BACKEND=cosmosdb`). |
| `COSMOSDB_KEY` | *(empty)* | Conditional | Azure Cosmos DB primary/secondary key (required when `STORAGE_BACKEND=cosmosdb`). |
| `COSMOSDB_DATABASE` | `tollgate` | No | Azure Cosmos DB database name. |
| `COSMOSDB_CONTAINER` | `api_keys` | No | Azure Cosmos DB container name. |
| `FIRESTORE_PROJECT_ID` | *(empty)* | Conditional | Google Cloud project ID (required when `STORAGE_BACKEND=firestore`). |
| `FIRESTORE_DATABASE_ID` | `(default)` | No | Firestore database ID. |
| `FIRESTORE_COLLECTION` | `api_keys` | No | Firestore collection name. |

#### Rate Limiting Backends

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `RATE_LIMIT_BACKEND` | `memory` | No | Rate limiter: `memory`, `redis`, `valkey`, `two-tier` (`two_tier`/`tiered`), `dynamodb`. Forced to `memory` when `STORAGE_BACKEND=sqlite`. |
| `VALKEY_URL` | *(empty)* | No | Full Redis/Valkey connection URL (fallback alias: `REDIS_URL`; overrides `REDIS_ADDR`, `REDIS_PASSWORD`, `REDIS_DB`). |
| `REDIS_ADDR` | `redis:6379` | No | Redis/Valkey `host:port` when using `redis`, `valkey`, or `two-tier`. |
| `REDIS_PASSWORD` | *(empty)* | No | Redis/Valkey password. |
| `REDIS_DB` | `0` | No | Redis/Valkey database index (`0`–`15`). |

---

## Performance & Benchmarks

Tollgate ships with an integrated load generator (`cmd/bench`) and Go microbenchmarks.

### Reference Results

**Environment**: `Go 1.27.1` / `Windows amd64` / `AMD Ryzen 9 7950X (16-Core)`  
**Configuration**: Worst-case direct-DB in-process mode — **cache disabled**, pure-Go `modernc.org/sqlite` (`:memory:`), `InMemoryRateLimiter`, full HTTP reverse proxy (`httptest.NewServer`).

#### 1,000,000-Request Load Test (`-n 1000000 -c 200`)

| Metric | Result |
| :--- | :--- |
| Total Requests | `1,000,000` |
| Concurrency | `200 workers` |
| Total Elapsed Time | `58.403s` |
| Throughput (RPS) | **`17,122.24 req/sec`** |
| Success Rate (HTTP 200) | **`1,000,000 / 1,000,000 (100.00%)`** (`0` errors) |
| Latency (Min / p50 / p90) | `0s` / `8.45ms` / `27.30ms` |
| Latency (p99 / Max) | `55.12ms` / `96.75ms` |
| Memory Alloc (Before → After) | `1.88 MB` → **`34.21 MB`** |
| Goroutines (Before → After) | `15` → `891` |

#### Go Microbenchmarks (`-bench=. -benchmem`)

| Benchmark | Iterations | Time/op | Memory/op | Allocs/op |
| :--- | :---: | :---: | :---: | :---: |
| `BenchmarkMatchScope_Hit-32` | `166,805,554` | **`6.822 ns/op`** | **`0 B/op`** | **`0 allocs/op`** |
| `BenchmarkMatchScope_Miss-32` | `152,360,767` | **`8.206 ns/op`** | **`0 B/op`** | **`0 allocs/op`** |
| `BenchmarkCleanupContention-32` | `26,907,457` | `49.41 ns/op` | `90 B/op` | `2 allocs/op` |

### Reproduce Locally

```bash
# 1. Run 1,000,000-request in-process load test (SQLite :memory: + InMemoryRateLimiter, cache disabled)
go run ./cmd/bench/main.go -n 1000000 -c 200

# 2. Run in-process with key cache enabled and custom rate limiter (memory | redis | valkey | two-tier | dynamodb)
go run ./cmd/bench/main.go -cache -limiter=memory -warmup=1000 -n 100000 -c 200
go run ./cmd/bench/main.go -cache -limiter=valkey -redis=redis://localhost:6379/0 -warmup=1000 -n 100000 -c 200

# 3. Benchmark an external running Tollgate instance
go run ./cmd/bench/main.go -url http://localhost:8000/billing/test -key <RAW_KEY> -n 100000 -c 100

# 4. Run Go microbenchmarks (scope matching & rate-limiter cleanup contention)
go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit
```

---

## Documentation & AI Agent References

- [AGENTS.md](AGENTS.md) — Concise technical reference for coding agents (architecture, request pipeline, schemas, backend behaviors)
- [llms.txt](llms.txt) — `llmstxt.org`-compliant project index for LLMs
- [Backend Integration Specification](docs/backend_integration.md) ([日本語](docs/ja/backend_integration.md))
- [Storage & Rate Limiting Architecture](docs/storage_and_ratelimit_architecture.md) ([日本語](docs/ja/storage_and_ratelimit_architecture.md))
- [Shared Secret & Master Key Rotation Guide](docs/secret_rotation_guide.md) ([日本語](docs/ja/secret_rotation_guide.md))
- [AWS ECS Fargate Deployment Guide](docs/fargate_deployment_guide.md) ([日本語](docs/ja/fargate_deployment_guide.md))
- [Contract Testing & CI Guide](docs/contract_testing_and_ci.md) ([日本語](docs/ja/contract_testing_and_ci.md))
- [Versioning & Compatibility Policy](docs/versioning_and_compatibility.md) ([日本語](docs/ja/versioning_and_compatibility.md))
- [Contributing](CONTRIBUTING.md) · [Security Policy](SECURITY.md)

---

## License

Licensed under the [Mozilla Public License 2.0 (MPL-2.0)](LICENSE).
