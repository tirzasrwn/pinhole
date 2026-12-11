# pinhole

`ph` is a read-only data bridge for AI agents: PostgreSQL, Redis and
Elasticsearch. It replaces the original MCP server: the agent calls a small CLI,
and credentials are configured once through a loopback-only web UI. The agent
never sees the DSN, URL or API key.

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

In the UI, each row has a **clone** button (duplicates the connection,
including credentials, under a new name) and an **ai off** checkbox: a checked
(disabled) connection is omitted from `--list` and every command refuses it,
so agents cannot use it until you uncheck it and save.

## Commands

```text
ph --list
ph query <connection> <sql> [--limit N] [--table]
ph tables <connection> [--schema S] [--limit N] [--table]
ph describe <connection> [schema.]table [--schema S] [--table]
ph explain <connection> <sql> [--table]
ph decrypt <connection>

ph redis <connection> <COMMAND> [args...]
ph es <connection> indices
ph es <connection> mapping <index>
ph es <connection> count <index>
ph es <connection> search <index> '<json>'
ph es <connection> get <index> <id>

ph ui [--addr 127.0.0.1:0] [--no-open]
```

- `query` runs exactly one `SELECT`/`WITH`/`VALUES`.
- `tables` lists tables/views with `pg_class` row estimates.
- `describe` returns columns, types, nullability, constraints and indexes.
- `explain` runs `EXPLAIN (FORMAT JSON)`, never `ANALYZE`.
- `redis` runs one allowlisted read command (`GET`, `SCAN`, `HGETALL`, ...).
- `es` runs read-only Elasticsearch calls; every request is `GET`.
- `decrypt` prints one stored connection's plaintext JSON/DSN. It is for the
  human, not the agent; stdout holds credentials and stderr carries a warning.
- Exit codes: `0` success, `1` runtime/database error, `2` usage error.
- Every database call writes one JSON audit record to stderr.

## Credentials

Connections live in `./connections/<name>.json` (override with
`PH_CONNECTIONS_DIR`):

Each file can hold a URL/DSN or individual fields:

```json
{"type":"postgres","url":"postgres://ai_readonly:...@db.example:5432/app?sslmode=require"}
{"type":"redis","url":"redis://ai_readonly:...@redis.example:6379/0"}
{"type":"elasticsearch","url":"https://elastic.example:9200","api_key":"..."}

{"type":"postgres","mode":"fields","host":"db.example","port":5432,"user":"ai_readonly","password":"...","database":"app","sslmode":"require"}
{"type":"redis","mode":"fields","host":"redis.example","port":6379,"password":"...","database":"0","tls":false}
{"type":"elasticsearch","mode":"fields","scheme":"https","host":"elastic.example","port":9200","user":"elastic","password":"...","api_key":"..."}
```

`mode` may be `url` or `fields`; when omitted, a non-empty `url` means URL mode
(backward compatible). A legacy `connections/<name>.dsn` is still read as a
PostgreSQL connection; the UI writes JSON and removes the legacy file.

On disk those JSON documents are encrypted with AES-256-GCM. The key is a
32-byte random value at `$XDG_CONFIG_HOME/ph/key` (fallback
`~/.config/ph/key`), mode `0600`; override with `PH_KEY_FILE`. `ph ui` creates
it on first run. Back the key up: without it the saved connections cannot be
read. Plaintext connection files from older versions are read normally and are
encrypted on the next save.

`ph ui` is a loopback-only editor. Each connection has a type selector and an
input-mode switch: **URL / DSN** (one textarea) or **fields** (host, port, user,
password, database, sslmode; Redis database/TLS; Elasticsearch scheme/API key).
It can add, edit, test and delete connections. The directory is created `0700`,
files are written atomically with `0600`, and the UI warns when the directory is
not gitignored, with a button to add `connections/` to the top-level
`.gitignore`.

The key lives next to your other local config, not in the repository. This
protects against accidentally committing or syncing `connections/`, but it does
not protect against someone who can read your OS account: they can read the key
too. Use disk encryption or a dedicated OS account if that matters.

## Read-only credentials

The database/server credential is the real boundary, not the CLI filter.

**PostgreSQL:** connect as a role that only has `SELECT`: no superuser, no
`CREATEDB`, `CREATEROLE`, `BYPASSRLS` or `REPLICATION`, no table/sequence write
privilege, and no schema or database `CREATE`. `ph` verifies this on every
command and refuses to run otherwise. Revoke `EXECUTE` from `PUBLIC` on
dangerous functions where possible.

For local development only, the UI has an **allow unsafe role** checkbox
(`"allow_unsafe": true` in JSON). It skips the startup role check so a
`postgres` superuser connection works. The read-only transaction and statement
filter still apply, but the database role itself can write, so this is **not**
the same guarantee. Do not use it against production or shared data.

**Redis:** use an ACL user limited to reads, for example
`ACL SETUSER ai_readonly on >password ~* +@read -@write -@admin -@dangerous`.
The CLI allowlist rejects `SET`, `DEL`, `FLUSH*`, `EVAL`, `CONFIG`, `MONITOR`
and friends before contacting the server, but the ACL is what protects you.

**Elasticsearch:** use an API key/role with read privileges only (index
`read`/`view_index_metadata`, no write or manage). `ph` only sends `GET`, but the
role is the boundary.

If the ES certificate is self-signed or only valid for `127.0.0.1`, prefer
connecting to `127.0.0.1` or installing the CA. For local/dev only, the UI has
a **skip TLS verify** checkbox (`"tls_skip_verify": true`) that disables
certificate verification for that connection.


## Defense in depth

1. **Role grants (primary).** A `SELECT`-only database role. Even a guard
   bypass cannot write.
2. **PostgreSQL read-only transaction.** `AccessMode: pgx.ReadOnly`, always
   rolled back, with `SET LOCAL statement_timeout = '15s'` and
   `lock_timeout = '2s'`. Redis/Elasticsearch have no transaction equivalent;
   their server-side read-only ACL/API key is the boundary.
3. **Statement/command filter (convenience only).** Rejects multiple statements and
   obvious writes/DDL/`COPY`/`DO`/`CALL`, plus dangerous functions
   (`nextval`, `pg_terminate_backend`, `pg_sleep`, `dblink`, `lo_*`,
   `pg_read_file`, ...). Redis uses a read-command allowlist and Elasticsearch
   sends `GET` only. The code says explicitly that these are **not** the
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

- PostgreSQL writes, DDL, CTE-DML, multi-statement, `nextval` and dangerous
  functions are rejected by the filter, the read-only transaction, and the
  role grants independently.
- Redis write/admin commands are rejected by the allowlist and by the ACL.
- Elasticsearch only receives `GET`; redirects are not followed, so the API key
  cannot move to another host.
- The agent is told (by `SKILL.md`) never to read `connections/`, `.env`, or
  config files; the CLI gives it only the connection name.
- DSN and password never appear in command output, audit logs, UI test
  responses, or database errors.
- The UI binds loopback only, requires a random per-run token, sets an
  HttpOnly cookie, and rejects cross-origin mutations.
- Runaway queries are bounded by timeouts and row/response caps.
- Misconfigured connection roles are refused before any query runs.

**Residual risk:**

- The connection files are encrypted, but the key is local. File mode and OS
  account separation remain the real protection against a local attacker.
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
- Redis allowed commands work and `SET`/`DEL`/`FLUSHALL` are rejected
- Elasticsearch uses `GET` only and does not follow cross-host redirects
- URLs, API keys and passwords never appear in errors or audit logs

Override the image with `PINHOLE_TEST_POSTGRES_IMAGE=postgres:17-alpine`.


## Layout

```text
cmd/pinhole/main.go       CLI entrypoint and output formatting
internal/store            typed JSON connections + legacy .dsn, gitignore helper
internal/db               PostgreSQL pool, read-only runner, limits, redaction
internal/guard            SQL statement filter (convenience layer)
internal/redisclient      allowlisted Redis read client
internal/elastic          GET-only Elasticsearch client
internal/app              open/test/dispatch + audit
internal/ui               embedded credential editor
```

## License

GPL-2.0-only. See [LICENSE](LICENSE).
