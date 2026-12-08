---
name: pinhole
description: Read-only inspection through the ph CLI for PostgreSQL, Redis and Elasticsearch. Use for questions about schemas, tables, keys, indices, mappings, query plans or data. Never use psql, redis-cli, curl to Elasticsearch, pg_dump, .env or connection files.
---

# pinhole

`ph` is a read-only CLI for AI agents. The human configures credentials with
`ph ui`; you call the CLI by connection name and never touch the DSN, URL or API
key.

## Safety: shared and production servers

This skill is routinely pointed at shared databases on dev, staging, and even
production servers. Treat every connection as production unless the human
explicitly says otherwise. The read-only role limits the damage, but a careless
query can still load, lock, or exhaust a shared server.

- **Smallest query first.** Start with `tables`/`describe`, then a narrow
  `SELECT` with a `LIMIT` and indexed filters. Never `SELECT *` on a wide or
  large table, and never scan a table just to see what is in it.
- **Bound every read.** Keep `LIMIT`/`size`/`COUNT`/ranges small. Prefer keyset
  pagination (`WHERE id > $last ...`) over large `OFFSET`. Stop when the output
  reports `truncated`.
- **Explain before anything heavy.** Run `ph explain` on a join, sort,
  aggregation, or uncertain predicate before executing it. `EXPLAIN` here never
  uses `ANALYZE`, so it does not execute the query.
- **Avoid wide payloads.** Do not select `text`, `bytea`, JSON blobs, or large
  arrays unless the answer needs them; the 5 MiB response cap aborts late.
- **Redis:** prefer `SCAN` with a small `COUNT`; avoid `HGETALL`, `SMEMBERS`, and
  wide `LRANGE`/`ZRANGE` on large keys; do not deep-dive `INFO`.
- **Elasticsearch:** always send a small `size`, use filters, and avoid
  aggregations over unbounded indices or date ranges.
- **One command at a time.** Do not fan out concurrent `ph` calls against the
  same shared server. The 15s statement timeout is a ceiling, not a target.
- **Timeouts and errors mean stop**, not retry harder. Narrow the query, lower
  the limit, or ask the human. Never retry a heavy query to see if it passes.
- **Ask before a production-risky read.** If you cannot bound a query, or the
  target may be production, ask the human first. Prefer an existing read-replica
  connection when one is available.
- Connection names are only labels. Confirm with the human which connection is
  production; never assume a friendly name is a dev database.
- The role, not the filter, is the boundary: never rely on the guard to make an
  unsafe query safe, and never attempt writes or transaction control even on dev.

## Rules

1. **Use `ph` for all data inspection.** Never run `psql`, `redis-cli`,
   `pg_dump`, `pg_restore`, `curl` against Elasticsearch, database drivers, or
   read `.env`, `.pgpass`, `connections/`, or application config. Never run
   `ph decrypt`; it prints credentials and is for the human only.
2. **Writes are impossible by design.** PostgreSQL runs in a rolled-back
   read-only transaction under a `SELECT`-only role. Redis uses an allowlisted
   read client and a read-only ACL. Elasticsearch receives `GET` requests only.
   Do not attempt `INSERT`/`UPDATE`/`DELETE`/`DROP`/`ALTER`/`TRUNCATE`,
   `SET`/`DEL`/`FLUSHALL`, `POST`/`PUT`/`DELETE`, or transaction control.
3. **Do not try to bypass the guard.** Multi-statement SQL, CTE-DML, dangerous
   functions and Redis admin commands are rejected on purpose.
4. If no connection exists, ask the human to run `ph ui` and add one (the UI
   accepts a URL/DSN or host/port/user/password fields). Do not create or edit
   files in `connections/` yourself. Files are encrypted at rest; the key lives
   in `~/.config/ph/key` (or `PH_KEY_FILE`). Never read the key either.
5. **Disabled connections are off**: they are omitted from `--list` and every
   engine command refuses them (`connection "x" is disabled`). The human
   re-enables them in `ph ui`.

## Workflow

```bash
ph --list                         # names and types
```

### PostgreSQL

```bash
ph tables <conn> [--schema S]
ph describe <conn> [schema.]table
ph query <conn> "SELECT ..." [--limit N]
ph explain <conn> "SELECT ..."
```

1. `tables` to find relations.
2. `describe` for columns, types, keys and indexes.
3. `query` with the smallest useful statement.
4. `explain` before a heavy or uncertain query.

### Redis

```bash
ph redis <conn> SCAN 0 MATCH 'user:*' COUNT 100
ph redis <conn> TYPE user:1
ph redis <conn> GET user:1
ph redis <conn> HGETALL user:1
ph redis <conn> LRANGE queue 0 49
ph redis <conn> INFO
```

Allowed reads only: `GET`, `MGET`, `STRLEN`, `GETRANGE`, `EXISTS`, `TYPE`,
`TTL`, `PTTL`, `SCAN`, `RANDOMKEY`, `HGET`, `HMGET`, `HGETALL`, `HKEYS`,
`HVALS`, `HLEN`, `HEXISTS`, `LRANGE`, `LLEN`, `LINDEX`, `SMEMBERS`, `SCARD`,
`SISMEMBER`, `ZRANGE`, `ZRANGEBYSCORE`, `ZCARD`, `ZSCORE`, `ZRANK`, `INFO`,
`DBSIZE`, `PING`. Prefer `SCAN` over `KEYS`.

### Elasticsearch

```bash
ph es <conn> indices
ph es <conn> mapping <index>
ph es <conn> count <index>
ph es <conn> get <index> <id>
ph es <conn> search <index> '{"query":{"match_all":{}},"size":20}'
```

All requests are `GET`. Keep `size` small and use filters; the response is
capped.

## Query rules

- **Always bound the result.** PostgreSQL `LIMIT` (default 200, hard cap 1000);
  Elasticsearch `size`; Redis `SCAN COUNT` and small ranges.
- Select only needed columns / fields.
- Filter on indexed columns (PostgreSQL) or query fields with mappings
  (Elasticsearch).
- Prefer keyset pagination over large offsets.
- Results are capped at 5 MiB. Narrow the query when it truncates or errors as
  too large.
- Queries over 15s are cancelled.
- Output is JSON by default; add `--table` for a human table (PostgreSQL).

## Schema notes and naming conventions

<!-- Fill this section in for your database. The agent should read it before
     writing queries. Keep credentials out of this file. -->

- Connections and what they point at:
  - `api` — postgres
  - `cache` — redis
  - `search` — elasticsearch
- PostgreSQL schemas:
  - `public` —
- Core tables:
- Redis key conventions:
  - `user:<id>` —
  - `queue:<name>` —
- Elasticsearch indices:
  - `...` — purpose / time field:
- Naming conventions:
  - tables:
  - columns:
  - primary keys:
  - timestamps:
  - soft deletes:
- Enum/status values:
- Important indexes:
- Known large tables/indices — avoid full scans:
- Business rules the SQL/query must respect:
- Preferred reporting views:

## Output expectations

Show the command you ran, the fields/rows that matter, and note truncation. For
schema/write changes, output reviewed SQL or commands for the human; never try
to execute them.
