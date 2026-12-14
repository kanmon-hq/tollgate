# Contributing to Tollgate

**English** | [日本語](CONTRIBUTING.ja.md)

Thank you for considering contributing to **Tollgate**!  
Bug reports, feature proposals, documentation improvements, and pull requests are all welcome.

This guide outlines the workflow, setup steps, and engineering standards for contributing to the project.

---

## Table of Contents

1. [Code of Conduct](#code-of-conduct)
2. [Development Workflow](#development-workflow)
3. [Local Development Setup](#local-development-setup)
4. [Architecture & Design Principles](#architecture--design-principles)
5. [Coding Standards](#coding-standards)
6. [Testing Guidelines](#testing-guidelines)
7. [Pull Request Checklist](#pull-request-checklist)

---

## Code of Conduct

Please help maintain an open, welcoming, and respectful community for all participants. Provide constructive feedback and communicate respectfully in all discussions and reviews. See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) for details.

---

## Development Workflow

### 1. Open an Issue

- Before reporting a bug or proposing a new feature, please open a [GitHub Issue](https://github.com/kanmon-hq/tollgate/issues).
- Check existing issues and pull requests first to avoid duplicates.

### 2. Branching Strategy

- Create a working branch from `main`.
- Use one of the following branch prefixes:
  - `feature/<name>`: New features
  - `fix/<description>`: Bug fixes
  - `docs/<topic>`: Documentation updates
  - `refactor/<topic>`: Code refactoring without behavioral changes

```bash
git checkout -b feature/dynamic-route-reload
```

### 3. Commit Message Convention

We follow [Conventional Commits](https://www.conventionalcommits.org/):

Format: `<type>(<scope>): <description>`

| Type | Description | Example |
| :--- | :--- | :--- |
| `feat` | New feature | `feat(proxy): add support for custom header rules` |
| `fix` | Bug fix | `fix(dynamodb): omit empty tenant_id to prevent gsi validation error` |
| `docs` | Documentation changes | `docs(readme): update health check endpoints to livez/readyz` |
| `test` | Adding or updating tests | `test(ratelimit): add concurrent request benchmark` |
| `refactor` | Code refactoring | `refactor(usecase): streamline key verification logic` |
| `chore` | Build config, CI, or dependency updates | `chore(deps): update aws-sdk-go-v2` |

---

## Local Development Setup

### Prerequisites

- **Go**: `1.27+`
- **Docker** or **nerdctl** (optional; only required for DynamoDB / Redis / Valkey / E2E tests)
- **Git**

### Quick Local Setup (SQLite — Zero External Containers)

```bash
# 1. Clone the repository
git clone https://github.com/kanmon-hq/tollgate.git
cd tollgate

# 2. Download dependencies
go mod download

# 3. Run locally with embedded pure-Go SQLite
export API_KEY_HASH_SECRET="local-dev-hash-secret"
export ADMIN_API_KEY="admin-secret-key-for-local-dev"
export STORAGE_BACKEND="sqlite"
go run ./cmd/server/main.go
```

### Local Setup with DynamoDB Local

```bash
# 1. Prepare environment file
cp .env.example .env

# 2. Start DynamoDB Local and Admin UI
docker compose --profile dynamodb --profile dynamodb-admin up -d dynamodb dynamodb-init dynamodb-admin
# (Or with nerdctl: nerdctl compose --profile dynamodb --profile dynamodb-admin up -d dynamodb dynamodb-init dynamodb-admin)

# 3. Start the server (or use `mise exec -- go run ./cmd/server/main.go` to load .env automatically)
go run ./cmd/server/main.go
```

Verify health probes in another terminal:

```bash
curl -i http://localhost:8000/livez
curl -i http://localhost:8000/readyz
```

---

## Architecture & Design Principles

Tollgate follows a Clean Architecture-inspired layered structure. Dependencies must always point inward toward `domain`:

```text
internal/
├── config/            # Environment variable & JSON route configuration loader
├── domain/            # Business entities & repository interfaces (zero external dependencies)
├── usecase/           # Application use cases (key lifecycle, verification, quota/rate checks)
├── infrastructure/    # Storage (SQLite, DynamoDB, Cosmos DB, Firestore), rate limiters, cache, Prometheus
└── delivery/http/     # HTTP handlers, Huma v2 router, multi-target reverse proxy
```

### Core Security & Design Invariants

All contributions must uphold the following invariants:

1. **Fail-Fast Header Conflict Rejection**:
   - During tenant/service resolution in the reverse proxy, if client-supplied `X-Tenant-ID` or `X-Service-ID` conflicts with the API key's bound attributes, **never silently overwrite it**. Reject immediately with `403 Forbidden` to prevent spoofing and surface misconfigurations early.
2. **No Hardcoded Secret Fallbacks**:
   - Never hardcode default fallback values for `API_KEY_HASH_SECRET`, `ADMIN_API_KEY`, or other credentials in code. Missing secrets must fail fast at startup or explicitly deny authentication.
3. **DynamoDB Sparse Index Compliance**:
   - DynamoDB GSI key attributes cannot store empty strings (`""`). Optional key attributes (such as `tenant_id` on service keys) must use `dynamodbav:",omitempty"` so empty attributes are omitted.
4. **Never Persist or Log Plaintext API Keys**:
   - Only HMAC-SHA256 digests (`KEY#<hash>`) are stored in the database. Plaintext keys (`tlge-live-...`) must only be returned once upon creation or rotation and never written to logs or storage.
5. **Cloud-Native Health Probes**:
   - Use `/livez` for process liveness (no external dependency checks), `/readyz` for storage connectivity readiness, and `/healthz` for combined status.

---

## Coding Standards

- **Formatting**: Format all Go code with `gofmt` (or `goimports`).
- **Static Analysis**: Run `go vet ./...` before committing and ensure zero warnings.
- **Error Handling**:
  - Do not ignore errors; wrap errors with context (`fmt.Errorf("...: %w", err)`).
  - Never log sensitive values (plaintext API keys, admin tokens, or hash secrets).
- **Context Propagation**: Pass `context.Context` as the first parameter to all I/O functions and respect cancellation/timeouts.

---

## Testing Guidelines

Every new feature or bug fix must include corresponding unit or contract tests.

```bash
# Run all tests (unit + in-memory contract tests)
go test -v ./...

# Run without test cache
go test -v -count=1 ./...

# Run with race detector
go test -race ./...

# Run microbenchmarks
go test -bench=. -benchmem -run=^$ ./internal/usecase ./internal/infrastructure/ratelimit
```

- Use repository interfaces (`repository.KeyRepository`, `repository.RateLimiter`) or in-memory SQLite (`:memory:`) so unit and contract tests run fast without external databases.
- Cover edge cases thoroughly: boundary values, empty inputs, invalid/expired/revoked keys, header conflicts, and rate-limit/quota exhaustion.

---

## Pull Request Checklist

Before opening a pull request, verify the following:

- [ ] Rebased on or merged with the latest `main` branch
- [ ] All tests pass (`go test -v ./...`)
- [ ] Race detector passes (`go test -race ./...`)
- [ ] `go vet ./...` reports no errors or warnings
- [ ] All Go files are formatted with `gofmt`
- [ ] Tests are included for new functionality or bug fixes
- [ ] Commit messages follow Conventional Commits
- [ ] Documentation (`README.md`, `README.ja.md`, `AGENTS.md`, `docs/`) is updated if behavior or configuration changed

Once opened, maintainers will review your PR. We look forward to collaborating with you!
