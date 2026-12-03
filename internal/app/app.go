// Package app opens stored connections and runs the read-only operations the
// CLI and the credential UI share. Every operation is audited to the given
// logger; the DSN never reaches the log.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Conn is one open, verified read-only connection.
type Conn struct {
	Name   string
	Role   string
	Runner *db.Runner
	Log    *slog.Logger

	pool *pgxpool.Pool
}

// Open reads a stored DSN, connects, verifies the role cannot write, and
// returns a runner. The pool is closed on every failure path.
func Open(ctx context.Context, dir, name string, log *slog.Logger) (*Conn, error) {
	dsn, err := store.New(dir).Read(name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	red := db.NewRedactor(dsn)
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	role, err := db.VerifyReadOnly(ctx, pool, red)
	if err != nil {
		pool.Close()
		return nil, red.Sanitize(err)
	}
	if log == nil {
		log = slog.Default()
	}
	return &Conn{Name: name, Role: role, Runner: db.NewRunner(pool, red), Log: log, pool: pool}, nil
}

// Close releases the pool.
func (c *Conn) Close() {
	if c.pool != nil {
		c.pool.Close()
	}
}

// Query runs one read-only statement.
func (c *Conn) Query(ctx context.Context, sql string, limit int) (*db.Result, error) {
	start := time.Now()
	res, err := c.Runner.Query(ctx, sql, limit)
	audit(c.Log, c.Name, "query", sql, start, res, err)
	return res, err
}

// Tables lists relations.
func (c *Conn) Tables(ctx context.Context, schema string, limit int) (*db.Result, error) {
	start := time.Now()
	res, err := c.Runner.ListTables(ctx, schema, limit)
	audit(c.Log, c.Name, "tables", db.ListTablesSQL, start, res, err)
	return res, err
}

// Describe returns columns, constraints and indexes for one relation.
func (c *Conn) Describe(ctx context.Context, schema, table string) (*db.TableDescription, error) {
	start := time.Now()
	desc, err := c.Runner.DescribeTable(ctx, schema, table)
	var rows *db.Result
	if desc != nil {
		rows = &db.Result{RowCount: len(desc.Columns)}
	}
	sql := db.DescribeColumnsSQL + "\n" + db.DescribeConstraintsSQL + "\n" + db.DescribeIndexesSQL
	audit(c.Log, c.Name, "describe", sql, start, rows, err)
	return desc, err
}

// Explain returns a JSON query plan.
func (c *Conn) Explain(ctx context.Context, sql string) (*db.Result, error) {
	start := time.Now()
	res, err := c.Runner.Explain(ctx, sql)
	audit(c.Log, c.Name, "explain", sql, start, res, err)
	return res, err
}

// Test proves the stored connection connects and the role is read-only.
func (c *Conn) Test(ctx context.Context) error {
	start := time.Now()
	res, err := c.Runner.Query(ctx, "SELECT 1", 1)
	audit(c.Log, c.Name, "test", "SELECT 1", start, res, err)
	return err
}

func audit(log *slog.Logger, connection, op, sql string, start time.Time, res *db.Result, err error) {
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
		"op", op,
		"sql", sql,
		"duration_ms", time.Since(start).Milliseconds(),
		"rows", rows,
		"truncated", truncated,
		"error", errText,
	)
}
