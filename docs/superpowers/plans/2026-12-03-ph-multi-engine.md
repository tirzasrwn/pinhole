# ph Multi-Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add Redis and Elasticsearch to the existing `ph` CLI and credential UI while keeping PostgreSQL behavior.

**Architecture:** Connections become typed JSON records. Three disjoint packages are built in parallel: `internal/store` (typed store), `internal/redisclient` (allowlisted go-redis), `internal/elastic` (GET-only net/http). The lead then wires `internal/app`, `internal/ui` and `cmd/pinhole`, and updates tests/docs.

**Tech Stack:** Go 1.27, pgx/v5, go-redis/v9, miniredis/v2 (tests), net/http, embedded HTML, testcontainers-go.

**Spec:** `docs/superpowers/specs/2026-12-03-ph-multi-engine-design.md`

## Global Constraints

- PostgreSQL keeps read-only transactions; Redis/ES rely on read-only ACL/API key.
- Redis commands outside the documented allowlist must be rejected.
- Elasticsearch must send HTTP GET only.
- Store files `0600`, directory `0700`, atomic writes; legacy `.dsn` reads as PostgreSQL.
- DSN/URL/API key never appear in errors, audit logs, stdout or UI test JSON.
- No worker edits `go.mod`, `go.sum`, `cmd/pinhole/main.go`, `internal/app`, `internal/ui`; the lead owns integration.

## Review Focus

- A legacy `.dsn` and a newer `.json` with the same name must resolve deterministically.
- Every Redis write/admin command must be rejected before reaching the server.
- Elasticsearch redirects must not forward the API key to another host.
- UI test responses and audit logs must never include URLs with passwords or API keys.
- Type validation must reject unknown types and mismatched fields.

---

### Task 1: Typed JSON store

**Files:**
- Modify: `internal/store/store.go`
- Modify: `internal/store/store_test.go`

**Interfaces:**
- `type Type string` with `TypePostgres`, `TypeRedis`, `TypeElasticsearch`.
- `type Connection struct { Type Type; URL string; APIKey string }` with JSON tags `type`, `url`, `api_key`.
- `func (s *Store) Read(name string) (Connection, error)` (`.json`, else legacy `.dsn` as postgres).
- `func (s *Store) Write(name string, c Connection) error` (writes `.json`, removes legacy `.dsn`).
- `func (s *Store) Delete(name string) error` (removes both).
- `func (s *Store) Path(name string) (string, error)` returns the `.json` path.
- `func Validate(c Connection) error`.
- `func Target(c Connection) string` (never includes password/API key).

- [ ] Write tests for JSON round-trip, legacy fallback, `.json` precedence, `.dsn` removal on write, validation for each type, and redacted targets.
- [ ] Run `go test ./internal/store/`, watch failure.
- [ ] Implement.
- [ ] Run `go test ./internal/store/` until green.
- [ ] Commit `feat(store): add typed connections with legacy migration`.

### Task 2: Redis client

**Files:**
- Create: `internal/redisclient/redisclient.go`
- Test: `internal/redisclient/redisclient_test.go`

**Interfaces:**
- `func New(rawURL string) (*Client, error)`
- `func (c *Client) Close() error`
- `func (c *Client) Do(ctx context.Context, command string, args ...string) (*Result, error)`
- `type Result struct { Command string; Reply any }` (JSON tags `command`, `reply`).
- `func Allowed(command string) bool`.

- [ ] Write tests with miniredis: allowed `GET`/`HGETALL`/`SCAN`, rejected `SET`/`DEL`/`FLUSHALL`/`EVAL`/`CONFIG`, unknown command rejected, reply is JSON-marshalable, oversized reply rejected.
- [ ] Run `go test ./internal/redisclient/`, watch failure.
- [ ] Implement with `github.com/redis/go-redis/v9`, 15s timeouts, 5 MiB response cap, recursive normalization of `map[any]any`/`[]any`.
- [ ] Run tests until green.
- [ ] Commit `feat(redis): add allowlisted read-only client`.

### Task 3: Elasticsearch client

**Files:**
- Create: `internal/elastic/elastic.go`
- Test: `internal/elastic/elastic_test.go`

**Interfaces:**
- `func New(rawURL, apiKey string) (*Client, error)`
- `func (c *Client) Ping(ctx context.Context) error`
- `func (c *Client) Indices(ctx context.Context) (*Response, error)`
- `func (c *Client) Mapping(ctx context.Context, index string) (*Response, error)`
- `func (c *Client) Count(ctx context.Context, index string) (*Response, error)`
- `func (c *Client) Search(ctx context.Context, index string, body []byte) (*Response, error)`
- `func (c *Client) GetDoc(ctx context.Context, index, id string) (*Response, error)`
- `type Response struct { Status int; Body json.RawMessage }`.

- [ ] Write tests with httptest: methods/paths, `Authorization: ApiKey ...`, GET search with body, non-2xx error, absolute path rejection, redirect to another host rejected, oversized response rejected.
- [ ] Run `go test ./internal/elastic/`, watch failure.
- [ ] Implement with `net/http`, 15s timeout, 5 MiB cap, GET only.
- [ ] Run tests until green.
- [ ] Commit `feat(elastic): add GET-only Elasticsearch client`.

### Task 4: Lead integration

**Files:**
- Modify: `internal/app/app.go`, `internal/app/app_test.go`
- Modify: `internal/ui/ui.go`, `internal/ui/ui.html`, `internal/ui/ui_test.go`
- Modify: `cmd/pinhole/main.go`, `cmd/pinhole/main_test.go`
- Modify: `README.md`, `SKILL.md`
- Modify: `internal/app/integration_test.go`

- [ ] Wire typed store into `app.Open`; dispatch `query/tables/describe/explain` to Postgres, `Redis` to `redisclient`, `Elastic` to `elastic`.
- [ ] UI: type select, URL field, API-key field, per-type test.
- [ ] CLI: `ph redis`, `ph es`.
- [ ] Add audit fields for engine/op; keep secrets out.
- [ ] Update PostgreSQL integration tests for the new store API; add Redis integration via testcontainers redis and ES via httptest or testcontainers where practical.
- [ ] Update README/SKILL with read-only ACL/API-key guidance.
- [ ] Run `make lint && make build && make test && make test-integration`.
- [ ] Commit.
