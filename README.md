# pinhole

`ph` is a read-only PostgreSQL bridge for AI agents. It replaces the original
MCP server: the agent calls a small CLI, and credentials are configured once
through a loopback-only web UI. The agent never sees the DSN.

Binary: **`ph`** (source in `cmd/pinhole`).

## Quick start

```bash
make build

./bin/ph ui
# open the printed http://127.0.0.1:<port>/?t=<token> URL,
# add a connection named "api" with a read-only PostgreSQL DSN

./bin/ph --list
./bin/ph query api "SELECT id, email FROM users ORDER BY id LIMIT 20"
```

Output is JSON by default, so an agent can parse it. Add `--table` for a human
table.

## Commands

```text
ph --list
ph query <connection> <sql> [--limit N] [--table]
ph tables <connection> [--schema S] [--limit N] [--table]
ph describe <connection> [schema.]table [--schema S] [--table]
ph explain <connection> <sql> [--table]
ph ui [--addr 127.0.0.1:0] [--no-open]
```

- `query` runs exactly one `SELECT`/`WITH`/`VALUES`.
- `tables` lists tables/views with `pg_class` row estimates.
- `describe` returns columns, types, nullability, constraints and indexes.
- `explain` runs `EXPLAIN (FORMAT JSON)`, never `ANALYZE`.
- Exit codes: `0` success, `1` runtime/database error, `2` usage error.
- Every database call writes one JSON audit record to stderr.

## Credentials

Connections live in `./connections/<name>.dsn` (override with
`PH_CONNECTIONS_DIR`). Each file is a raw PostgreSQL DSN:

```text
postgres://ai_readonly:...@db.example:5432/app?sslmode=require
```

`ph ui` opens a loopback-only editor. It can add, edit, test and delete
connections. The directory is created `0700`, files are written atomically with
`0600`, and the UI warns when the directory is not gitignored, with a button to
add `connections/` to the top-level `.gitignore`.

Credentials are plaintext, like `portlog`'s stored curls. Anyone who can read
the file can connect. Use disk encryption, a dedicated OS account, or a secret
manager if that is not enough for your machine.

## Database role

Connect `ph` as a role that only has `SELECT`: no superuser, no `CREATEDB`,
`CREATEROLE`, `BYPASSRLS` or `REPLICATION`, no table/sequence write privilege,
and no schema or database `CREATE`. `ph` verifies this on every command and
refuses to run otherwise. Revoke `EXECUTE` from `PUBLIC` on dangerous functions
where possible (`pg_terminate_backend`, `pg_read_file`, `lo_import`, `dblink`,
`nextval`, ...).


## Defense in depth

1. **Role grants (primary).** A `SELECT`-only database role. Even a guard
   bypass cannot write.
2. **Read-only transaction.** `AccessMode: pgx.ReadOnly`, always rolled back,
   with `SET LOCAL statement_timeout = '15s'` and `lock_timeout = '2s'`.
3. **Statement filter (convenience only).** Rejects multiple statements and
   obvious writes/DDL/`COPY`/`DO`/`CALL`, plus dangerous functions
   (`nextval`, `pg_terminate_backend`, `pg_sleep`, `dblink`, `lo_*`,
   `pg_read_file`, ...). The code says explicitly that this is **not** the
   security boundary.

On every `ph` database command, startup verification refuses a superuser or a
role with table/sequence write privileges, schema/database `CREATE`, or
membership in a write/admin group.

Limits: 200 rows by default, 1000 hard cap, 5 MiB response cap, 15s statement
timeout, 2s lock timeout. Truncation is reported in the JSON (`truncated`,
`truncation_reason`).

## Threat model

**Assets:** application data, schema, database credentials, availability.

**Adversary:** an AI agent (or a prompt-injected agent) issuing arbitrary CLI
calls, and anyone who can read `connections/`, the audit log, or the UI URL.

**Mitigated:**

- Writes, DDL, CTE-DML, multi-statement, `nextval` and dangerous functions are
  rejected by the filter, the read-only transaction, and the role grants
  independently.
- The agent is told (by `SKILL.md`) never to read `connections/`, `.env`, or
  config files; the CLI gives it only the connection name.
- DSN and password never appear in command output, audit logs, UI test
  responses, or database errors.
- The UI binds loopback only, requires a random per-run token, sets an
  HttpOnly cookie, and rejects cross-origin mutations.
- Runaway queries are bounded by timeouts and row/response caps.
- Misconfigured connection roles are refused before any query runs.

**Residual risk:**

- `connections/` is plaintext. File mode and OS account separation are the
  protection; this is the same trust level as `portlog`'s `curls/`.
- The UI token protects against other local web pages, not against a local user
  who can read the process output or connect to loopback themselves.
- The role sees every row the database grants it. Use views, column grants or
  RLS if some data must stay hidden.
- SQL text is logged for audit and may contain data snippets. It never contains
  the DSN.
- `TEMP` remains available to `PUBLIC` on most databases; it is not useful in a
  read-only transaction, but role grants remain the boundary.

## Tests

```bash
make test              # unit tests, no Docker
make test-integration  # testcontainers (needs Docker)
make lint
make build
```

Integration tests prove:

- read-only role accepted; superuser and writer roles refused at startup
- `INSERT`/`UPDATE`/`DELETE`/`DROP`/`TRUNCATE` rejected
- CTE `DELETE ... RETURNING` rejected
- `nextval` and `pg_terminate_backend` rejected
- multi-statement input rejected
- row limit, hard cap, response cap and statement timeout enforced
- tables/describe/explain work through the same app path
- the DSN and password never appear in errors or audit logs

Override the image with `PINHOLE_TEST_POSTGRES_IMAGE=postgres:17-alpine`.


## Layout

```text
cmd/pinhole/main.go       CLI entrypoint and output formatting
internal/store            connection files, validation, gitignore helper
internal/db               pool, read-only runner, limits, startup verification, redaction
internal/guard            statement filter (convenience layer)
internal/app              open/test/query/tables/describe/explain + audit
internal/ui               embedded credential editor
```
