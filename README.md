# pinhole

Read-only PostgreSQL MCP server in Go. Gives an AI agent a narrow pinhole into a
database: it can list tables, describe them, run one `SELECT` and read a query
plan. It cannot write, and it never sees the database DSN.

Binary name: **`ph`** (source lives in the required `cmd/pinhole` path).

## Guarantees

- **No writes by design.** Every statement runs in a transaction started with
  `pgx.TxOptions{AccessMode: pgx.ReadOnly}` and is always rolled back, never
  committed.
- **No credentials in output.** The DSN is read only from
  `PINHOLE_DATABASE_URL`; connection errors are collapsed to a generic message
  and every returned/logged error is scrubbed of the DSN and password.
- **Startup refuses unsafe roles.** If the connected role is a superuser, has
  `CREATEDB`/`CREATEROLE`/`BYPASSRLS`/`REPLICATION`, is a member of a
  write/admin group, or has any table/sequence write privilege or schema/
  database `CREATE`, pinhole exits instead of serving.
- **Bounded work.** 15s statement timeout, 2s lock timeout, 200-row default /
  1000-row hard cap, 5 MiB response cap.

## Build

```bash
make build          # -> bin/ph
make test           # unit tests (no Docker)
make test-integration  # testcontainers + Docker
make lint
```

Requires Go 1.27+ and, for integration tests, Docker.

```bash
PINHOLE_DATABASE_URL='postgres://ai_readonly:...@db.example:5432/app?sslmode=require' ./bin/ph
```

stdio only: MCP JSON-RPC on stdout, structured audit log (JSON) on stderr.
Nothing else is printed to stdout.

## Database setup (Layer 1, the real boundary)

Create a role that only has `SELECT`. The complete script is
[`sql/readonly-role.sql`](sql/readonly-role.sql); the important part:

```sql
CREATE ROLE ai_readonly LOGIN PASSWORD '...' NOSUPERUSER NOCREATEDB NOCREATEROLE;
REVOKE ALL ON DATABASE yourdb FROM PUBLIC;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT CONNECT ON DATABASE yourdb TO ai_readonly;
GRANT USAGE ON SCHEMA public TO ai_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO ai_readonly;
ALTER DEFAULT PRIVILEGES FOR ROLE app_owner IN SCHEMA public
  GRANT SELECT ON TABLES TO ai_readonly;
REVOKE CREATE ON SCHEMA public FROM ai_readonly;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ai_readonly;
```

Also revoke `EXECUTE` from `PUBLIC` on dangerous functions where possible
(`pg_terminate_backend`, `pg_read_file`, `lo_import`, `dblink`, `nextval`, ...).
See the full file. Some revokes may fail on functions that are already
superuser-only; that is fine.

Never reuse an application role and never grant this role write access "just in
case": pinhole will refuse to start, which is the intended behaviour.

## MCP client configuration

The credential goes in the client's environment, **not** in a file committed to
this repository. Use a secret manager or your shell to populate it.

Claude Desktop / Claude Code style (`mcpServers`):

```json
{
  "mcpServers": {
    "pinhole": {
      "command": "/absolute/path/to/bin/ph",
      "env": {
        "PINHOLE_DATABASE_URL": "postgres://ai_readonly:REPLACE_ME@localhost:5432/app?sslmode=disable"
      }
    }
  }
}
```

OpenCode (`opencode.json` / `~/.config/opencode/opencode.json`):

```json
{
  "mcp": {
    "pinhole": {
      "type": "local",
      "command": ["/absolute/path/to/bin/ph"],
      "enabled": true,
      "environment": {
        "PINHOLE_DATABASE_URL": "postgres://ai_readonly:REPLACE_ME@localhost:5432/app?sslmode=disable"
      }
    }
  }
}
```

Keep that client config outside the repo (or gitignored). This repository never
contains a `.env` or a DSN, and pinhole does not read one.

## Tools

| Tool | Input | Behaviour |
|---|---|---|
| `query` | `sql`, optional `limit` | One `SELECT`/`WITH`/`VALUES`; returns `columns`, `rows`, `row_count`, `row_limit`, `truncated`. |
| `list_tables` | optional `schema` | Tables/views from `pg_class` with `estimated_rows` (from `reltuples`, not exact). |
| `describe_table` | `schema` (default `public`), `table` | Columns/types/nullability/defaults, constraints (PK/FK/unique/check), indexes. |
| `explain` | `sql` | `EXPLAIN (FORMAT JSON)`, never `ANALYZE`. |

Recommended agent workflow: `list_tables` → `describe_table` → `query`, using
`explain` before heavy queries.

## Defense in depth

1. **Role grants (primary).** A `SELECT`-only database role. Even a guard
   bypass cannot write.
2. **Read-only transaction.** `AccessMode: pgx.ReadOnly`, always rolled back.
   `SET LOCAL statement_timeout = '15s'` and `lock_timeout = '2s'`.
3. **Statement filter (convenience only).** Rejects multiple statements and
   obvious writes/DDL/`COPY`/`DO`/`CALL`, plus dangerous functions
   (`nextval`, `pg_terminate_backend`, `pg_sleep`, `dblink`, `lo_*`,
   `pg_read_file`, dynamic-SQL helpers, ...). The code says explicitly that this
   is **not** the security boundary.

On startup pinhole verifies layers 1 and refuses to serve if the role can write.

## Threat model

**Assets:** application data, schema, database credentials, availability.

**Adversary:** an AI agent (or a prompt-injected agent) issuing arbitrary tool
calls, and anyone who can read pinhole's stdout/stderr or client config.

**In scope and mitigated:**

- Agent attempts `INSERT`/`UPDATE`/`DELETE`/`DROP`/`TRUNCATE`/`COPY`/`CALL`/
  multi-statement/CTE-DML: rejected by the filter, the read-only transaction,
  and the role grants independently.
- Agent attempts `nextval`/`setval`/`pg_terminate_backend`/file access/dynamic
  SQL helper functions: rejected by the filter and by revoked grants.
- Credential disclosure through tool output, error text or audit logs: DSN and
  password are redacted; connection failures are generic.
- Runaway queries: statement timeout, lock timeout, row cap and response cap.
- Misconfigured connection role: startup refusal.

**Out of scope / residual risk:**

- Anyone with the DSN can still connect directly; protect the client env and use
  `sslmode=require`/`verify-full`.
- The role sees every row the database grants it; use views/RLS/column grants if
  some data must stay hidden from the agent.
- SQL text is logged for audit and may itself contain data snippets. It never
  contains the DSN.
- `EXPLAIN` without `ANALYZE` does not execute the query, but planning can still
  take CPU; it is bounded by the same timeouts.
- `TEMP` remains available to `PUBLIC` on most databases. It is not useful in a
  read-only transaction, but it is not the boundary; the role grants are.
- pinhole cannot stop a reader from copying data it is allowed to read.

## Observability

One JSON audit record per tool call on stderr:

```json
{"time":"...","level":"INFO","msg":"tool_call","tool":"query","sql":"SELECT ...","duration_ms":3,"rows":20,"truncated":false}
```

Never logged: the DSN or password. Query errors are redacted before they are
returned or logged.

## Tests

Unit tests (guard, no Docker):

```bash
make test
```

Integration tests (testcontainers, Docker required) prove:

- `INSERT`/`UPDATE`/`DELETE`/`DROP`/`TRUNCATE` rejected
- `WITH x AS (DELETE ... RETURNING *) SELECT ...` rejected
- `nextval` and `pg_terminate_backend` rejected
- multi-statement input rejected
- row limit (default, hard cap) and response size cap enforced
- statement timeout enforced
- startup fails for a superuser or a role with write privileges
- the read-only transaction rejects a write even for a role with `INSERT`
- the DSN/password never appear in tool errors or audit logs

```bash
make test-integration
# override the container image if needed:
PINHOLE_TEST_POSTGRES_IMAGE=postgres:17-alpine make test-integration
```

## Docker

```bash
docker build -t pinhole:dev .
docker run --rm -i -e PINHOLE_DATABASE_URL='postgres://ai_readonly:...@host:5432/app' pinhole:dev
```

The image is static, runs as a non-root user, and contains only `/ph`.

## Layout

```
cmd/pinhole/main.go     stdio MCP server, env, startup checks
internal/db              pool, read-only runner, limits, startup verification, redaction
internal/guard           statement filter (convenience layer)
internal/tools           MCP tool definitions + audit logging
sql/readonly-role.sql    Layer 1 role setup
internal/tools/integration_test.go   testcontainers proof suite
```
