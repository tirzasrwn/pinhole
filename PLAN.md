# pinhole plan

Read-only PostgreSQL MCP server (Go, stdio).

## Structure
- `cmd/pinhole/main.go` — env DSN, startup role verification, MCP server wiring, slog JSON to stderr.
- `internal/db` — pgxpool connect, read-only tx runner, row cap, size cap, statement timeouts.
- `internal/guard` — statement classifier (single statement, read-only verbs, banned functions) + startup privilege check. Convenience layer only.
- `internal/tools` — `query`, `list_tables`, `describe_table`, `explain`; audit logging.
- `sql/readonly-role.sql` — Layer 1 role setup.
- `tests/` integration (testcontainers postgres) proving all required cases.
- `README.md`, `SKILL.md`, `Dockerfile`, `Makefile`.

## Steps
1. Scaffold module, fetch go-sdk + pgx + testcontainers.
2. Guard: tests first (TDD) then implementation.
3. DB runner: read-only tx, timeouts, limits, redaction.
4. Tools + MCP registration + audit log.
5. Integration tests on testcontainers (write rejections, limits, timeout, startup refusal, DSN leak).
6. Docs + Dockerfile + Makefile, run gate.
