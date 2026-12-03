# ph: CLI bridge + credential UI

Date: 2026-12-03
Status: approved in conversation

## Intent

Replace the MCP server with a local command-line tool, `ph`, that an AI agent
calls directly. Credentials are configured once through a loopback-only web UI,
stored per connection, and never handed to the AI. This mirrors `portlog`:
one Go binary, embedded HTML, credential files under a local directory, and a
token-protected editor.

## Goals

- `ph <command>` queries PostgreSQL without the agent ever seeing a DSN.
- `ph ui` edits stored connections on loopback only.
- Keep the read-only guarantees: SELECT-only role, startup role verification,
  rolled-back read-only transactions, timeouts, row caps, statement filter.
- Machine-readable JSON by default, so an AI can consume it.
- Credential files are private (`0600`), atomic, and easy to gitignore.

## Non-goals

- No MCP server and no `go-sdk` dependency.
- No writes, DDL, or transaction control.
- No remote or multi-user UI; loopback only.
- No encrypted credential store. Files are plaintext with `0600`, like
  `portlog`'s `curls/`; the UI warns about this.
- No persisted query history or saved snippets.

## Approaches considered

1. **Raw DSN file per connection + embedded HTML UI (chosen).**
   Matches `portlog`, supports every pgx DSN form, small surface.
2. Structured fields (host/port/user/password/sslmode). Friendlier form, but
   loses arbitrary DSN options and adds composition/escaping code.
3. Keep MCP and add a UI wrapper. Contradicts the request and leaves credentials
   in client config.

## Store

- Directory: `./connections` by default, overridable with
  `PH_CONNECTIONS_DIR`.
- One file per connection: `connections/<name>.dsn`, raw PostgreSQL URL or
  key=value DSN.
- Name rule: `[a-z0-9][a-z0-9._-]{0,63}` (same shape as portlog services).
- Directory `0700`, file `0600`, atomic write via temp file, fsync and rename.
- Save validates the DSN with `pgxpool.ParseConfig` without connecting.
- If the directory is inside a git repo and not ignored, the UI warns and offers
  a button that appends `connections/` to the top-level `.gitignore`.

## CLI

```text
ph --list
ph query <name> <sql> [--limit N] [--table]
ph tables <name> [--schema S] [--limit N] [--table]
ph describe <name> <table> [--schema S] [--table]
ph explain <name> <sql> [--table]
ph ui [--addr 127.0.0.1:0] [--no-open]
```

- JSON is the default output. `--table` renders a human table.
- Exit codes: `0` success, `1` runtime/database error, `2` usage error.
- Errors go to stderr; stdout stays parseable.
- Each DB command opens the connection, calls `db.VerifyReadOnly`, runs the
  operation, writes one JSON audit record to stderr, then closes.
- The connection name is the only credential reference in output.

## UI

- `ph ui` binds to a loopback address, prints `http://127.0.0.1:<port>/?t=<token>`,
  optionally opens a browser, and refuses non-loopback addresses.
- Token cookie + same-origin check for mutations, copied from `portlog`.
- One row per connection: name, parsed target (host/database, never password),
  updated time, raw DSN textarea, test/save/delete actions.
- "Test" opens the DSN, verifies the role is read-only, runs `SELECT 1`, and
  returns `{ok, role, error}`. The DSN is never returned or logged.
- Warning that files hold live credentials, plus the gitignore button.

## Security model

- The AI sees only the CLI surface; credentials live in files it is told never
  to read (skill rule), and the UI is the intended editor.
- The OS file mode and gitignore protection are the same trust level as
  `portlog`'s stored curls; anyone who can read the file can connect.
- Query execution still goes through `internal/guard` and the read-only,
  rolled-back transaction. Startup refuses superusers and roles with write
  privileges.
- DSN and password are redacted from every error and audit record.
- The UI token prevents other local web pages from driving the editor; it is
  not user authentication.

## Code layout

```text
cmd/pinhole/main.go       CLI entrypoint, dispatch, help
internal/store            connection files, validation, gitignore helper
internal/db               pool, runner, limits, startup verification, redaction
internal/guard            statement filter
internal/app              query/tables/describe/explain operations + audit
internal/ui               embedded HTML editor, token/same-origin, test endpoint
```

`internal/tools` (MCP registration) is removed, as is the `go-sdk` dependency.
The binary stays `ph`.

## Testing

- Unit: name validation, 0600/0700 permissions, atomic overwrite, traversal
  rejection, list/delete, gitignore append; UI token, cookie, same-origin,
  save validation, test endpoint, DSN never in output.
- Integration (testcontainers): query/tables/describe/explain through the app,
  write/DDL/CTE-DML/multi-statement rejection, row and timeout limits, startup
  refusal for write roles, password never in errors or audit logs.
- `make lint`, `make test`, `make test-integration`, `make build`, Docker build.
