---
name: pinhole
description: Read-only PostgreSQL inspection through the pinhole MCP server. Use for any question about a database schema, table, column, index, query plan, or data. Never use psql, pg_dump, .env or config files to inspect the database.
---

# pinhole

`pinhole` is a read-only PostgreSQL MCP server. It exposes four tools:

| Tool | Use it for |
|---|---|
| `list_tables` | Find tables/views and rough row counts. Optional `schema`. |
| `describe_table` | Columns, types, nullability, primary/foreign keys, constraints, indexes. |
| `query` | One `SELECT`/`WITH`/`VALUES`, returns columns + rows. Optional `limit`. |
| `explain` | `EXPLAIN (FORMAT JSON)` for one SELECT. Never `ANALYZE`. |

## Rules

1. **Use pinhole tools for all database inspection.** Do not try `psql`,
   `pg_dump`, `pg_restore`, database drivers, or reading `.env`, `.pgpass`,
   `docker-compose.yml`, application config, or any file that might contain a
   DSN. The agent must never handle database credentials.
2. **Writes are impossible by design.** Every call runs in a read-only,
   rolled-back transaction under a `SELECT`-only role. Do not attempt
   `INSERT`/`UPDATE`/`DELETE`/`DROP`/`ALTER`/`TRUNCATE`/`COPY`/`CALL`/`DO`,
   `nextval`, or transaction control. If a change is needed, write the SQL and
   give it to the human to review and run; never try to execute it.
3. **Do not try to bypass the guard.** Multiple statements, CTE-DML
   (`WITH x AS (DELETE ...)`), and dangerous functions are rejected on purpose.
   A rejection is a design boundary, not a puzzle to solve.

## Workflow

1. `list_tables` (filter by schema when you know it).
2. `describe_table` for every table you plan to touch. Read the columns, types,
   keys and indexes before writing SQL.
3. `query` with the smallest useful statement.
4. `explain` before a heavy/uncertain query; check that an index is used.

## Query rules

- **Always `LIMIT`.** Default is 200 rows; hard cap is 1000. If `truncated` is
  true, narrow the query instead of asking for more rows blindly.
- **Select only needed columns.** Avoid `SELECT *` on wide tables.
- **Filter on indexed columns** where possible (see `describe_table.indexes`).
- **Prefer keyset pagination** (`WHERE id > $last ORDER BY id LIMIT n`) over
  large offsets.
- Use `estimated_rows` from `list_tables` only as a rough size hint; it is from
  `pg_class.reltuples`, not an exact count.
- Quote identifiers only when needed; pass schema/table names as tool
  parameters, not string-concatenated SQL, for `describe_table`.
- Results are capped at 5 MiB. If `truncation_reason` is `response_size`, select
  fewer/narrower columns.
- A query that exceeds 15s is cancelled. Simplify it or use `explain` first.

## Schema notes and naming conventions

<!-- Fill this section in for your database. The agent should read it before
     writing queries. Keep credentials out of this file. -->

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

When answering, show the SQL you ran, the columns/rows that matter, and note
when a result was truncated. For schema changes, output a reviewed SQL snippet
for the human; do not attempt to run it.
