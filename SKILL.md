---
name: pinhole
description: Read-only PostgreSQL inspection through the ph CLI. Use for any question about a database schema, table, column, index, query plan, or data. Never use psql, pg_dump, .env or connection files.
---

# pinhole

`ph` is a read-only PostgreSQL CLI for AI agents. The human configures
credentials with `ph ui`; you call the CLI by connection name and never touch
the DSN.

## Rules

1. **Use `ph` for all database inspection.** Never run `psql`, `pg_dump`,
   `pg_restore`, database drivers, or read `.env`, `.pgpass`,
   `connections/`, or application config. The agent must
   never see or handle database credentials.
2. **Writes are impossible by design.** Every call runs in a read-only,
   rolled-back transaction under a `SELECT`-only role. Do not attempt
   `INSERT`/`UPDATE`/`DELETE`/`DROP`/`ALTER`/`TRUNCATE`/`COPY`/`CALL`/`DO`,
   `nextval`, or transaction control. If a change is needed, write the SQL and
   give it to the human to review and run.
3. **Do not try to bypass the guard.** Multiple statements, CTE-DML
   (`WITH x AS (DELETE ...)`), and dangerous functions are rejected on purpose.
4. If no connection exists, ask the human to run `ph ui` and add one. Do not
   create or edit files in `connections/` yourself.

## Workflow

1. `ph --list` to see available connection names.
2. `ph tables <connection>` to find tables/views. Add `--schema` to narrow.
3. `ph describe <connection> [schema.]table` for columns, types, keys and
   indexes.
4. `ph query <connection> "SELECT ..."` with the smallest useful statement.
5. `ph explain <connection> "SELECT ..."` before a heavy or uncertain query;
   check that an index is used.

All commands print JSON by default. Add `--table` only when a human will read
the output. `--limit N` changes the row cap per query.

## Query rules

- **Always `LIMIT`.** Default 200 rows, hard cap 1000. If `truncated` is true,
  narrow the query instead of asking for more rows blindly.
- **Select only needed columns.** Avoid `SELECT *` on wide tables.
- **Filter on indexed columns** (see `describe` indexes).
- **Prefer keyset pagination** (`WHERE id > :last ORDER BY id LIMIT n`) over
  large offsets.
- `estimated_rows` from `ph tables` is a rough `pg_class.reltuples` hint, not
  an exact count.
- Results are capped at 5 MiB. If `truncation_reason` is `response_size`,
  select fewer/narrower columns.
- A query over 15s is cancelled. Simplify it or use `ph explain` first.
- Quote SQL as one shell argument; avoid interpolating untrusted text.

## Schema notes and naming conventions

<!-- Fill this section in for your database. The agent should read it before
     writing queries. Keep credentials out of this file. -->

- Connections and what they point at:
  - `api` —
- Schemas in use:
  - `public` —
- Core tables:
  - `...` — purpose:
- Naming conventions:
  - tables:
  - columns:
  - primary keys:
  - timestamps:
  - soft deletes:
- Enum/status values:
- Important indexes:
- Known large tables / avoid full scans:
- Business rules the SQL must respect:
- Preferred reporting schema/views:

## Output expectations

Show the command you ran, the columns/rows that matter, and note when a result
was truncated. For schema changes, output reviewed SQL for the human; never try
to execute it.
