# ph multi-engine: Redis and Elasticsearch

Date: 2026-12-03
Status: approved in conversation ("kerjakan pararel")

## Intent

Extend `ph` beyond PostgreSQL: the same CLI and credential UI support
PostgreSQL, Redis and Elasticsearch connections. The AI still sees only the
connection name and read-only commands; the DSN/URL/API key stays in the local
store.

## Security model (important difference)

PostgreSQL keeps its read-only transaction. Redis and Elasticsearch have no
equivalent transaction, so the real boundary is a read-only credential:

- Redis: ACL user limited to `+@read -@write` (and no admin commands).
- Elasticsearch: API key/role with read privileges only.

The command/endpoint allowlist is a convenience layer, never the boundary.

## Store

`connections/<name>.json`:

```json
{"type":"postgres","url":"postgres://user:pass@host:5432/db"}
{"type":"redis","url":"redis://user:pass@host:6379/0"}
{"type":"elasticsearch","url":"https://host:9200","api_key":"..."}
```

- `type` is `postgres`, `redis` or `elasticsearch`.
- Legacy `<name>.dsn` is still read as a PostgreSQL connection.
- New writes use `.json`; a successful write removes the legacy `.dsn`.
- `0600` files, `0700` directory, atomic writes, same gitignore helper.
- Files are encrypted with AES-256-GCM when the local key exists. Key path:
  `$XDG_CONFIG_HOME/ph/key` (fallback `~/.config/ph/key`), `0600`, override
  `PH_KEY_FILE`. `ph ui` creates it on first run. Plaintext legacy files are
  read normally and encrypted on the next save.
- `Target` shows `user@host:port/db` without secrets.

## CLI

```text
ph --list                                  # name + type

ph query <pg> <sql>
ph tables <pg> ...
ph describe <pg> ...
ph explain <pg> ...

ph redis <r> <COMMAND> [args...]
ph redis <r> SCAN 0 MATCH 'user:*' COUNT 100

ph es <e> indices
ph es <e> mapping <index>
ph es <e> count <index>
ph es <e> search <index> '<json>'
ph es <e> get <index> <id>
```

## Redis read-only allowlist

Allowed: `GET`, `MGET`, `STRLEN`, `GETRANGE`, `EXISTS`, `TYPE`, `TTL`, `PTTL`,
`SCAN`, `RANDOMKEY`, `HGET`, `HMGET`, `HGETALL`, `HKEYS`, `HVALS`, `HLEN`,
`HEXISTS`, `LRANGE`, `LLEN`, `LINDEX`, `SMEMBERS`, `SCARD`, `SISMEMBER`,
`ZRANGE`, `ZRANGEBYSCORE`, `ZCARD`, `ZSCORE`, `ZRANK`, `INFO`, `DBSIZE`, `PING`.

Everything else rejected, especially `SET`, `DEL`, `FLUSH*`, `EVAL`, `CONFIG`,
`MONITOR`, `SUBSCRIBE`, `MULTI`, `EXEC`.

## Elasticsearch read-only

- HTTP `GET` only. No `POST`/`PUT`/`DELETE`/`PATCH`.
- Paths are relative to the configured base URL; absolute URLs rejected.
- Reject redirects to another host so the API key cannot leak.
- 15s timeout, 5 MiB response cap.

## Code layout

```text
internal/store       JSON Connection + legacy .dsn migration
internal/redisclient allowlisted Redis client (go-redis)
internal/elastic     GET-only Elasticsearch client (net/http)
internal/app         dispatch by connection type; audit
internal/ui          type-aware editor + test endpoint
cmd/pinhole          CLI commands
```

## Testing

- Store: JSON round-trip, legacy `.dsn` read, `.json` wins, write removes
  `.dsn`, permissions, validation per type, target redaction.
- Redis: allowlist rejects writes/admin, allowed commands run against
  miniredis, reply JSON-safe, oversized response rejected.
- Elastic: GET-only, API key header, path building, redirect rejection,
  non-2xx errors, response cap.
- Integration: existing PostgreSQL suite stays green; UI test endpoint covers
  each type where a live server is available.
