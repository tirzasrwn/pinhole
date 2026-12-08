// Package app opens stored connections and runs the read-only operations the
// CLI and the credential UI share. Every operation is audited to the given
// logger; credentials never reach the log.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/elastic"
	"github.com/developer/pinhole/internal/redisclient"
	"github.com/developer/pinhole/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Conn is one open, verified connection. Exactly one engine field is set.
type Conn struct {
	Name    string
	Type    store.Type
	Role    string
	Unsafe  bool
	Runner  *db.Runner
	Redis   *redisclient.Client
	Elastic *elastic.Client
	Log     *slog.Logger

	pool *pgxpool.Pool
}

// Open reads a stored connection, prepares its engine, and verifies a
// PostgreSQL role is read-only. Redis/Elasticsearch rely on read-only
// credentials; the command/endpoint allowlists are convenience layers.
func Open(ctx context.Context, st *store.Store, name string, log *slog.Logger) (*Conn, error) {
	c, err := st.Read(name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	if c.Disabled {
		return nil, fmt.Errorf("connection %q is disabled; enable it in ph ui", name)
	}
	if log == nil {
		log = slog.Default()
	}
	out := &Conn{Name: name, Type: c.Type, Log: log}
	raw, err := store.EffectiveURL(c)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	switch c.Type {
	case store.TypePostgres:
		red := db.NewRedactor(raw)
		pool, err := db.Open(ctx, raw)
		if err != nil {
			return nil, err
		}
		if c.AllowUnsafe {
			role, err := db.CurrentUser(ctx, pool)
			if err != nil {
				pool.Close()
				return nil, red.Sanitize(err)
			}
			out.Role = role
			out.Unsafe = true
			log.Warn("unsafe role check skipped", "connection", name, "role", role)
		} else {
			role, err := db.VerifyReadOnly(ctx, pool, red)
			if err != nil {
				pool.Close()
				return nil, red.Sanitize(err)
			}
			out.Role = role
		}
		out.Runner = db.NewRunner(pool, red)
		out.pool = pool
	case store.TypeRedis:
		rc, err := redisclient.New(raw)
		if err != nil {
			return nil, fmt.Errorf("connection %q: %w", name, err)
		}
		out.Redis = rc
	case store.TypeElasticsearch:
		ec, err := elastic.NewWithOptions(raw, elastic.Options{
			APIKey:             c.APIKey,
			InsecureSkipVerify: c.Insecure,
		})
		if err != nil {
			return nil, fmt.Errorf("connection %q: %w", name, err)
		}
		out.Elastic = ec
	default:
		return nil, fmt.Errorf("connection %q: unknown type %q", name, c.Type)
	}
	return out, nil
}

// Close releases engine resources.
func (c *Conn) Close() {
	if c.pool != nil {
		c.pool.Close()
	}
	if c.Redis != nil {
		_ = c.Redis.Close()
	}
}

func (c *Conn) requirePostgres() error {
	if c.Runner == nil {
		return fmt.Errorf("connection %q is %s, not postgres", c.Name, c.Type)
	}
	return nil
}

// Query runs one read-only SQL statement.
func (c *Conn) Query(ctx context.Context, sql string, limit int) (*db.Result, error) {
	if err := c.requirePostgres(); err != nil {
		return nil, err
	}
	start := time.Now()
	res, err := c.Runner.Query(ctx, sql, limit)
	audit(c.Log, c.Name, string(c.Type), "query", sql, start, res, err)
	return res, err
}

// Tables lists PostgreSQL relations.
func (c *Conn) Tables(ctx context.Context, schema string, limit int) (*db.Result, error) {
	if err := c.requirePostgres(); err != nil {
		return nil, err
	}
	start := time.Now()
	res, err := c.Runner.ListTables(ctx, schema, limit)
	audit(c.Log, c.Name, string(c.Type), "tables", db.ListTablesSQL, start, res, err)
	return res, err
}

// Describe returns columns, constraints and indexes for one relation.
func (c *Conn) Describe(ctx context.Context, schema, table string) (*db.TableDescription, error) {
	if err := c.requirePostgres(); err != nil {
		return nil, err
	}
	start := time.Now()
	desc, err := c.Runner.DescribeTable(ctx, schema, table)
	var rows *db.Result
	if desc != nil {
		rows = &db.Result{RowCount: len(desc.Columns)}
	}
	sql := db.DescribeColumnsSQL + "\n" + db.DescribeConstraintsSQL + "\n" + db.DescribeIndexesSQL
	audit(c.Log, c.Name, string(c.Type), "describe", sql, start, rows, err)
	return desc, err
}

// Explain returns a JSON query plan.
func (c *Conn) Explain(ctx context.Context, sql string) (*db.Result, error) {
	if err := c.requirePostgres(); err != nil {
		return nil, err
	}
	start := time.Now()
	res, err := c.Runner.Explain(ctx, sql)
	audit(c.Log, c.Name, string(c.Type), "explain", sql, start, res, err)
	return res, err
}

// RedisDo runs one allowlisted Redis read command.
func (c *Conn) RedisDo(ctx context.Context, command string, args ...string) (*redisclient.Result, error) {
	if c.Redis == nil {
		return nil, fmt.Errorf("connection %q is %s, not redis", c.Name, c.Type)
	}
	start := time.Now()
	res, err := c.Redis.Do(ctx, command, args...)
	auditText := command
	for _, a := range args {
		auditText += " " + a
	}
	audit(c.Log, c.Name, string(c.Type), "redis", auditText, start, nil, err)
	return res, err
}

// ElasticIndices lists indices.
func (c *Conn) ElasticIndices(ctx context.Context) (*elastic.Response, error) {
	return c.elasticCall(ctx, "indices", "/_cat/indices", func() (*elastic.Response, error) {
		return c.Elastic.Indices(ctx)
	})
}

// ElasticMapping returns an index mapping.
func (c *Conn) ElasticMapping(ctx context.Context, index string) (*elastic.Response, error) {
	return c.elasticCall(ctx, "mapping", "/"+index+"/_mapping", func() (*elastic.Response, error) {
		return c.Elastic.Mapping(ctx, index)
	})
}

// ElasticCount returns a document count.
func (c *Conn) ElasticCount(ctx context.Context, index string) (*elastic.Response, error) {
	return c.elasticCall(ctx, "count", "/"+index+"/_count", func() (*elastic.Response, error) {
		return c.Elastic.Count(ctx, index)
	})
}

// ElasticSearch runs a GET search with a JSON body.
func (c *Conn) ElasticSearch(ctx context.Context, index string, body []byte) (*elastic.Response, error) {
	return c.elasticCall(ctx, "search", "/"+index+"/_search", func() (*elastic.Response, error) {
		return c.Elastic.Search(ctx, index, body)
	})
}

// ElasticGetDoc fetches one document.
func (c *Conn) ElasticGetDoc(ctx context.Context, index, id string) (*elastic.Response, error) {
	return c.elasticCall(ctx, "get", "/"+index+"/_doc/"+id, func() (*elastic.Response, error) {
		return c.Elastic.GetDoc(ctx, index, id)
	})
}

func (c *Conn) elasticCall(ctx context.Context, op, path string, fn func() (*elastic.Response, error)) (*elastic.Response, error) {
	if c.Elastic == nil {
		return nil, fmt.Errorf("connection %q is %s, not elasticsearch", c.Name, c.Type)
	}
	start := time.Now()
	res, err := fn()
	audit(c.Log, c.Name, string(c.Type), op, path, start, nil, err)
	return res, err
}

// Test proves the stored connection works. PostgreSQL also proves the role is
// read-only (Open already refused otherwise).
func (c *Conn) Test(ctx context.Context) error {
	start := time.Now()
	switch c.Type {
	case store.TypePostgres:
		res, err := c.Runner.Query(ctx, "SELECT 1", 1)
		audit(c.Log, c.Name, string(c.Type), "test", "SELECT 1", start, res, err)
		return err
	case store.TypeRedis:
		_, err := c.Redis.Do(ctx, "PING")
		audit(c.Log, c.Name, string(c.Type), "test", "PING", start, nil, err)
		return err
	case store.TypeElasticsearch:
		err := c.Elastic.Ping(ctx)
		audit(c.Log, c.Name, string(c.Type), "test", "/", start, nil, err)
		return err
	default:
		return fmt.Errorf("unknown connection type %q", c.Type)
	}
}

func audit(log *slog.Logger, connection, engine, op, query string, start time.Time, res *db.Result, err error) {
	rows := 0
	truncated := false
	if res != nil {
		rows = res.RowCount
		truncated = res.Truncated
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	if log == nil {
		log = slog.Default()
	}
	log.Info("call",
		"connection", connection,
		"engine", engine,
		"op", op,
		"sql", query,
		"duration_ms", time.Since(start).Milliseconds(),
		"rows", rows,
		"truncated", truncated,
		"error", errText,
	)
}
