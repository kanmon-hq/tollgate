# Tollgate — Lightweight API Key Management & Rate Limiting Gateway

**English** | [日本語](README.ja.md)

[![Go](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://golang.org/)
[![Huma v2](https://img.shields.io/badge/Huma-v2.39+-8A2BE2.svg)](https://huma.rocks/)
[![DynamoDB](https://img.shields.io/badge/Storage-DynamoDB%20%7C%20CosmosDB%20%7C%20Firestore%20%7C%20SQLite-4053D6.svg)](https://aws.amazon.com/dynamodb/)
[![Redis / Valkey](https://img.shields.io/badge/RateLimit-Memory%20%7C%20Redis%20%7C%20Valkey%20%7C%20Two--Tier-DC382D.svg)](https://valkey.io/)
[![Prometheus](https://img.shields.io/badge/Prometheus-Metrics-E6522C.svg?logo=prometheus)](https://prometheus.io/)
[![OpenAPI](https://img.shields.io/badge/OpenAPI-3.1-6BA539.svg?logo=openapiinitiative)](https://spec.openapis.org/oas/v3.1.0)
[![License](https://img.shields.io/badge/license-MPL--2.0-blue.svg)](LICENSE)

**Tollgate** is a high-performance, lightweight API key management and rate-limiting reverse proxy gateway designed for multi-tenant SaaS and microservices architectures.  
It provides end-to-end API key lifecycle management, sliding-window RPM rate limiting, monthly quotas, and dynamic multi-target reverse proxy forwarding within a single Go binary and container.

Positioned in front of microservices and public APIs, Tollgate centralizes client authentication, multi-tenant isolation, and traffic shaping.

---

## Key Features

- **Multi-Storage & Zero-Dependency Modes**:
  - **Amazon DynamoDB**: Fully managed on AWS with sparse GSI indexing.
  - **Azure Cosmos DB**: Fully managed NoSQL on Azure, optimized for 1 RU Point Reads.
  - **Google Cloud Firestore**: GCP native NoSQL with atomic transactions.
  - **SQLite**: Pure Go (CGO-free). Runs immediately as a standalone single binary with zero external containers (ideal for local development, PoC, and edge deployments).
- **Flexible Rate Limiting Engines**:
  - **In-Memory**: Ultra-low-latency sliding window counters (automatically selected in SQLite mode).
  - **Two-Tier (Hybrid)**: L1 local in-memory gatekeeping + L2 distributed Redis/Valkey synchronization.
  - **Redis / Valkey**: Distributed shared sliding window for horizontal scale-out.
  - **DynamoDB**: Managed atomic counters on AWS.
- **Dynamic Multi-Target Reverse Proxy**:
  - Forwards requests to target microservices based on prefix matching (`PROXY_ROUTES` JSON or `ROUTES_CONFIG_FILE`).
  - Verifies key validity, checks scopes (e.g. `billing:*`), consumes rate limits, and strips/injects required headers.
- **Strict Multi-Tenant Security & Context Preservation**:
  - Automatically injects validated `X-Tenant-ID`, `X-Service-ID`, `X-Key-ID`, and `X-Key-Prefix` into downstream requests.
  - Rejects header conflicts (client-supplied `X-Tenant-Id` mismatch with key metadata) with `403 Forbidden` (Fail-Fast).
  - Preserves user context (`X-User-Id`, etc.) for internal service keys while stripping them for external tenant keys to prevent spoofing.
  - Preserves incoming `X-Request-Id` or generates a UUID automatically if missing.
- **Zero-Downtime Key Rotation**:
  - Built-in dual-validity grace periods allow seamless rotation with zero service disruption.
- **Instant Tenant Revocation**:
  - Idempotent administrative API (`POST /v1/admin/tenants/{tenant_id}/revoke`) invalidates all keys belonging to an offboarded tenant in a single operation.
- **High Performance & Observability**:
  - Built on [Huma v2](https://huma.rocks/) (OpenAPI 3.1 & interactive Scalar UI auto-generation).
  - Low GC overhead, connection pooling (`MaxIdleConns: 1024`), and native Prometheus `/metrics`.
  - Kubernetes & ECS readiness (`/readyz`) and liveness (`/livez`) probes.

---

## Architecture

```text
[ Client / Web Browser / Mobile App / External Service ]
                      │
                      │  Authorization: Bearer tlge-live-...
                      ▼
┌─────────────────────────────────────────────────────────────┐
│                      Tollgate (Gateway)                     │
│                                                             │
│   1. API Key Verification & In-Memory Cache (TTL: 10s)      │
│   2. Scope Authorization (e.g., billing:read)               │
│   3. Sliding Window Rate Limiting (RPM Check)               │
│   4. Monthly Quota Check & Atomic Increment                 │
│   5. Security Context Injection (X-Tenant-ID, etc.)         │
│   6. User Context Filtering & X-Request-Id Tracing          │
└──────────────┬──────────────────────────────┬───────────────┘
               │                              │
     Path: /users/*                 Path: /billing/*
               ▼                              ▼
  ┌─────────────────────────┐    ┌─────────────────────────┐
  │      users-service      │    │     billing-service     │
  │     (:8000/v1/users)    │    │    (:8000/v1/invoices)  │
  └─────────────────────────┘    └─────────────────────────┘
```

---

## API Reference

### 1. Key Management API (`/v1/admin/keys`)  

Requires master administrative secret in `Authorization: Bearer <ADMIN_API_KEY>` or `X-Admin-Key`.

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `POST` | `/v1/admin/keys` | Create a new API key (returns plain-text key once) |
| `GET` | `/v1/admin/keys` | List API keys (supports `tenant_id` and `service_id` filters) |
| `GET` | `/v1/admin/keys/{key_id}` | Retrieve key metadata |
| `PATCH` | `/v1/admin/keys/{key_id}` | Update key properties (`name`, `scopes`, `rate_limit_rpm`, `monthly_quota`, `allow_self_rotate`, `expires_in`, `expires_at`) |
| `POST` | `/v1/admin/keys/{key_id}/suspend` | Suspend API key (temporary deactivation) |
| `POST` | `/v1/admin/keys/{key_id}/resume` | Resume suspended API key |
| `POST` | `/v1/admin/keys/{key_id}/rotate` | Zero-downtime key rotation (refreshes TTL by default, or set `expires_in`) |
| `DELETE` | `/v1/admin/keys/{key_id}` | Permanently delete and invalidate key |
| `POST` | `/v1/admin/tenants/{tenant_id}/revoke` | Bulk revoke all keys for a tenant (idempotent offboarding) |

### 2. Self-Service Key API (`/v1/keys/self`)  

Allows a calling service to inspect, rotate, or revoke its own API key (`Authorization: Bearer <RAW_KEY>`) without holding `ADMIN_API_KEY`.

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `GET` | `/v1/keys/self` | Inspect metadata (`status`, `expires_at`, `scopes`, usage) for the authenticated API key |
| `POST` | `/v1/keys/self/rotate` | Issue a new key for the active key and mark the old key as `rotating` (`allow_self_rotate: true` required; grace period 1–168h, default 24h; refreshes TTL automatically) |
| `POST` | `/v1/keys/self/revoke` | Immediately revoke an old `rotating` key before grace period expiration |

### 3. Key Verification API (`/v1/admin/verify`)  

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `POST` | `/v1/admin/verify` | Direct verification and quota consumption endpoint for backend services |

### 4. Reverse Proxy (`/*`)  

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `ANY` | `/*` | Transparent proxy forwarding to routes defined in `PROXY_ROUTES` |

### 5. Operations & Observability  

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `GET` | `/livez` | **Liveness probe** (instant 200 OK process health) |
| `GET` | `/readyz` | **Readiness probe** (database connectivity health) |
| `GET` | `/healthz` | Overall health status |
| `GET` | `/metrics` | Prometheus metrics endpoint |
| `GET` | `OPENAPI_PATH` | OpenAPI 3.1 specification JSON (e.g. `/openapi.json`) |
| `GET` | `DOCS_PATH` | Interactive Scalar API documentation UI (e.g. `/docs`) |

---

## Configuration

Key environment variables (see [`.env.example`](.env.example) for details):

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| `ADMIN_API_KEY` | *(empty)* | Recommended | Master secret protecting `/v1/admin/*` (supports comma-separated multiple keys). Rejects with 401 if unset (Fail-Fast) |
| `ADMIN_API_KEY_PREVIOUS` | *(empty)* | Optional | Previous master secret accepted during zero-downtime key rotation (supports comma-separated multiple keys) |
| `API_KEY_HASH_SECRET` | *(empty)* | Required | Secret used for HMAC-SHA256 hashing of API keys. Server fails to start if unset (Fail-Fast) |
| `CORS_ALLOWED_ORIGINS` | *(empty)* | Optional | Comma-separated allowed CORS origins (or `*` to allow all). CORS is disabled when unset |
| `DB_BACKEND` | `dynamodb` | Optional | Storage engine: `dynamodb`, `sqlite`, `cosmosdb`, `firestore` |
| `AWS_REGION` | `ap-northeast-1` | Optional | AWS region for DynamoDB |
| `DYNAMODB_TABLE_NAME` | `TollgateAPIKeys` | Optional | DynamoDB table name |
| `DYNAMODB_ENDPOINT` | *(AWS default)* | Optional | Custom DynamoDB endpoint URL (falls back to `AWS_ENDPOINT_URL_DYNAMODB`, `AWS_ENDPOINT_URL`) |
| `DYNAMODB_TLS_SERVER_NAME` | *(empty)* | Optional | TLS ServerName override for custom HTTPS endpoints (e.g. `localhost` when connecting to `https://aws-emulator:9297` with `AWS_CA_BUNDLE`) |
| `SQLITE_PATH` | `./tollgate.db` | Optional | SQLite database file path (when `DB_BACKEND=sqlite`) |
| `RATE_LIMIT_BACKEND` | `memory` | Optional | Rate limit engine: `memory`, `redis` / `valkey`, `two-tier`, `dynamodb` |
| `REDIS_ADDR` | `redis:6379` | Optional | Redis / Valkey host & port |
| `VALKEY_URL` | *(empty)* | Optional | Full Redis / Valkey URL connection string |
| `PORT` | `8000` | Optional | HTTP listen port |
| `PROXY_ROUTES` | *(empty)* | Optional | Dynamic routing rules JSON array string (supports per-route `"require_tenant_id"`) |
| `ROUTES_CONFIG_FILE` | *(empty)* | Optional | Path to routing configuration file |
| `REQUIRE_TENANT_ID` | `true` | Optional | Require `X-Tenant-ID` header for service keys without a bound tenant (`false` makes it optional; overridable per route via `require_tenant_id`) |
| `KEY_CACHE_TTL` | `10` | Optional | In-memory key verification cache TTL in seconds (`0` to disable) |
| `OPENAPI_PATH` | *(empty)* | Optional | Path to expose OpenAPI 3.1 schema (e.g. `/openapi.json`) |
| `DOCS_PATH` | *(empty)* | Optional | Path to expose Scalar documentation UI (e.g. `/docs`) |

---

## Recommended Deployment & Network Architecture

Tollgate is primarily designed for **service-to-service integration** (issuing and validating API keys across multiple services you operate). Do **not** expose administrative endpoints (`/v1/admin/*`) directly to the public internet.

### Endpoint Exposure Boundaries

| Endpoint | Authentication | Recommended Exposure | Notes |
| :--- | :--- | :--- | :--- |
| `/*` (Reverse Proxy) | API Key (`Bearer tlge-live-...`) | Internal VPC / Upstream Services (or behind public API gateway if needed) | Enforces scopes, RPM rate limits, monthly quotas, and tenant/service header injection |
| `/v1/keys/self`, `POST /v1/keys/self/rotate`, `POST /v1/keys/self/revoke` | API Key (`Bearer tlge-live-...`) | Internal VPC / Calling Services | Self-inspection, opt-in self-rotation (`allow_self_rotate: true`), and post-rotation revocation |
| `/v1/admin/*` (Management API) | `ADMIN_API_KEY` (`Bearer`) | **Private network / behind BFF or Auth Proxy only** | Place behind internal VPC/ALB, BFF, or an auth proxy (e.g., Cloudflare Access, OAuth2 Proxy) |
| `/livez`, `/readyz`, `/healthz` | None | Load balancer / orchestrator only | Health probes for Kubernetes / ECS |
| `/metrics`, `OPENAPI_PATH`, `DOCS_PATH` | None | Monitoring / dev network only | Leave `OPENAPI_PATH` and `DOCS_PATH` unset in production if schema/docs exposure is unnecessary |

### Typical Topology

```text
[ Calling Services / Partner Clients ]
   │  API Key: Bearer tlge-live-...
   ▼
[ Private Network / Gateway ] ──► Tollgate (/*) ──► Downstream Services

[ Operators / Tollgate UI / BFF ]
   │  Session / OIDC / Auth Proxy
   ▼
[ Authenticated BFF or Auth Proxy ]
   │  Bearer <ADMIN_API_KEY> (same-origin proxy or VPC-internal)
   ▼
Tollgate (/v1/admin/*)
```

### Secret & CORS Operational Guidelines

- **`CORS_ALLOWED_ORIGINS`**: Defaults to empty (CORS headers disabled). Prefer serving the management UI behind a same-origin BFF/reverse proxy; only specify an explicit origin allowlist (avoid `*` in production) when browser cross-origin access is required.
- **`ADMIN_API_KEY`**: Used solely for verifying `/v1/admin/*` requests (not used for data encryption). If lost, update the environment variable and restart the container. For zero-downtime secret rotation procedures, see [Shared Secret & Master Key Rotation Guide](docs/secret_rotation_guide.md).
- **`API_KEY_HASH_SECRET`**: Used as the HMAC-SHA256 key for stored API key digests. Rotating or losing this secret invalidates all existing issued API keys, so persist it in a secret manager (e.g., AWS Secrets Manager / GCP Secret Manager).

---

## Quick Start

### 1. Run with SQLite (Zero External Dependencies)

```bash
# Set admin key, hash secret, and use embedded SQLite
export ADMIN_API_KEY="dev-secret-key"
export API_KEY_HASH_SECRET="dev-hash-secret"
export DB_BACKEND="sqlite"
export RATE_LIMIT_BACKEND="memory"

go run ./cmd/server/main.go
```

> If you use a `.env` file locally, run via `mise` (`mise exec -- go run ./cmd/server/main.go`, which loads `.env` via `mise.toml`) or export the variables in your shell.

### 2. Run with Docker Compose (DynamoDB + Mock Upstream)

```bash
# Start all containers
docker compose --profile dynamodb up -d --build tollgate mock-server dynamodb dynamodb-init
# (Or using nerdctl: nerdctl compose --profile dynamodb up -d --build tollgate mock-server dynamodb dynamodb-init)
```

### 3. Run with AWS Emulator (Official Local AWS API Emulator)

#### Standalone AWS Emulator (`compose.aws-emulator.yaml`)

```bash
# Build and start AWS Emulator on https://127.0.0.1:9297
docker compose -f compose.aws-emulator.yaml up -d --build

# Point local AWS CLI / SDKs / local Tollgate to the emulator
export AWS_ENDPOINT_URL=https://127.0.0.1:9297
export AWS_SHARED_CREDENTIALS_FILE=./.aws-emulator/9297/emulator_credentials
export AWS_CA_BUNDLE=./.aws-emulator/9297/ca.pem
export AWS_EC2_METADATA_DISABLED=true
```

#### Tollgate + AWS Emulator (`compose.yaml` `--profile aws-emulator`)

```bash
DYNAMODB_ENDPOINT=https://aws-emulator:9297 \
AWS_SHARED_CREDENTIALS_FILE=/aws-emulator/9297/emulator_credentials \
AWS_CA_BUNDLE=/aws-emulator/9297/ca.pem \
DYNAMODB_TLS_SERVER_NAME=localhost \
docker compose --profile aws-emulator up -d --build tollgate mock-server aws-emulator aws-emulator-init
```

### 4. Issue API Key & Send Traffic

```bash
# 1. Create an API key
curl -X POST http://localhost:8080/v1/admin/keys \
  -H "Authorization: Bearer admin-secret-key-for-local-dev" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Billing Client Key",
    "tenant_id": "tenant-corp-01",
    "service_id": "billing-service",
    "scopes": ["billing:*"],
    "rate_limit_rpm": 600
  }'

# 2. Call upstream service through Tollgate
curl -X GET http://localhost:8080/billing/test \
  -H "Authorization: Bearer <RAW_KEY>"
```

---

## Testing & Benchmarks

### Unit, Integration, & Contract Tests

```bash
# Run all tests (unit tests + in-memory contract tests)
go test -v ./...

# Run without cache
go test -v -count=1 ./...

# Run with race detector
go test -race ./...

# Run in-memory contract test suite
go test -v -run TestContract_SecurityAndMultiTenant ./tests

# Run black-box E2E contract tests against live container
E2E_BASE_URL="http://localhost:8080" go test -v -run TestE2E_ContractVerification ./tests
```

### High-Load Benchmarking (`cmd/bench`)

Tollgate includes an embedded benchmark tool capable of running 1,000,000+ requests:

```bash
# In-process benchmark (SQLite memory + in-memory limiter)
go run ./cmd/bench/main.go -n 1000000 -c 50

# Benchmark live instance
go run ./cmd/bench/main.go -url http://localhost:8080/billing/test -key <RAW_KEY> -n 100000 -c 100

# Go microbenchmarks
go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit
```

#### Reference Benchmark Results

Measured on `Go 1.27.1` / `Windows amd64` / `AMD Ryzen 9 7950X (16-Core)` in default in-process mode (`SQLite :memory:` + `InMemoryRateLimiter` + `httptest.NewServer`).

**1,000,000 Requests Load Test (`go run ./cmd/bench`, `-n 1000000 -c 200`):**

| Metric | Result |
| :--- | :--- |
| Total Requests | `1,000,000` |
| Concurrency | `200 workers` |
| Total Time | `58.403s` |
| Throughput (RPS) | `17,122.24 req/sec` |
| Success Rate (HTTP 200) | `1,000,000 (100.00%)` (`0` failures) |
| Latency (Min / p50 / p90) | `0s` / `8.45ms` / `27.30ms` |
| Latency (p99 / Max) | `55.12ms` / `96.75ms` |
| Memory Alloc (Before → After) | `1.88 MB` → `34.21 MB` |
| Goroutines (Before → After) | `15` → `891` |

**Go Microbenchmarks (`-bench=. -benchmem`):**

| Benchmark | Iterations | Time/op | Memory/op | Allocs/op |
| :--- | :---: | :---: | :---: | :---: |
| `BenchmarkMatchScope_Hit-32` | `166,805,554` | `6.822 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkMatchScope_Miss-32` | `152,360,767` | `8.206 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkCleanupContention-32` | `26,907,457` | `49.41 ns/op` | `90 B/op` | `2 allocs/op` |

---

## Documentation & Guides

- [Backend Integration Specification (docs/backend_integration.md)](docs/backend_integration.md) ([日本語版](docs/ja/backend_integration.md))
- [Contract Testing & CI Guide (docs/contract_testing_and_ci.md)](docs/contract_testing_and_ci.md) ([日本語版](docs/ja/contract_testing_and_ci.md))
- [AWS ECS Fargate Deployment Guide (docs/fargate_deployment_guide.md)](docs/fargate_deployment_guide.md) ([日本語版](docs/ja/fargate_deployment_guide.md))
- [Versioning & Compatibility Policy (docs/versioning_and_compatibility.md)](docs/versioning_and_compatibility.md) ([日本語版](docs/ja/versioning_and_compatibility.md))
- [Shared Secret Rotation Guide (docs/secret_rotation_guide.md)](docs/secret_rotation_guide.md) ([日本語版](docs/ja/secret_rotation_guide.md))
- [Storage & Rate Limiting Architecture (docs/storage_and_ratelimit_architecture.md)](docs/storage_and_ratelimit_architecture.md) ([日本語版](docs/ja/storage_and_ratelimit_architecture.md))
- [Contribution Guidelines (CONTRIBUTING.md)](CONTRIBUTING.md)
- [Security Policy (SECURITY.md)](SECURITY.md)

---

## License

This project is licensed under the [Mozilla Public License 2.0 (MPL-2.0)](LICENSE).
