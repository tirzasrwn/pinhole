package db

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/developer/pinhole/internal/guard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Defaults for the query runner. Main uses these unchanged; tests lower the
// timeouts so they can prove enforcement quickly.
const (
	DefaultStatementTimeout = 15 * time.Second
	DefaultLockTimeout      = 2 * time.Second
	DefaultMaxRows          = 200
	HardMaxRows             = 1000
	DefaultMaxResponseBytes = 5 << 20 // 5 MiB
)

// ErrConnect hides all connection details on purpose.
var ErrConnect = errors.New("database connection failed (details redacted)")

// ListTablesSQL powers the list_tables tool.
const ListTablesSQL = `
SELECT n.nspname AS schema,
       c.relname AS name,
       CASE c.relkind
         WHEN 'r' THEN 'table'
         WHEN 'p' THEN 'partitioned_table'
         WHEN 'v' THEN 'view'
         WHEN 'm' THEN 'materialized_view'
         WHEN 'f' THEN 'foreign_table'
       END AS type,
       GREATEST(c.reltuples, 0)::bigint AS estimated_rows
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND ($1 = '' OR n.nspname = $1)
ORDER BY n.nspname, c.relname`

// DescribeColumnsSQL, DescribeConstraintsSQL and DescribeIndexesSQL power
// describe_table.
const DescribeColumnsSQL = `
SELECT a.attname AS name,
       format_type(a.atttypid, a.atttypmod) AS data_type,
       NOT a.attnotnull AS nullable,
       pg_get_expr(d.adbin, d.adrelid) AS default_value,
       a.attnum AS position
FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE n.nspname = $1 AND c.relname = $2
  AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`

const DescribeConstraintsSQL = `
SELECT con.conname AS name,
       CASE con.contype
         WHEN 'p' THEN 'primary_key'
         WHEN 'f' THEN 'foreign_key'
         WHEN 'u' THEN 'unique'
         WHEN 'c' THEN 'check'
         WHEN 'x' THEN 'exclusion'
         ELSE con.contype::text
       END AS type,
       pg_get_constraintdef(con.oid) AS definition
FROM pg_constraint con
JOIN pg_class c ON c.oid = con.conrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname = $2
ORDER BY type, name`

const DescribeIndexesSQL = `
SELECT indexname AS name, indexdef AS definition
FROM pg_indexes
WHERE schemaname = $1 AND tablename = $2
ORDER BY indexname`

// Redactor removes the DSN and its password from any string we might log or
// return. It is the last line of defence against credential leaks.
type Redactor struct {
	secrets []string
}

// NewRedactor extracts the DSN and password forms worth hiding.
func NewRedactor(dsn string) *Redactor {
	r := &Redactor{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			r.secrets = append(r.secrets, s)
		}
	}
	add(dsn)
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if p, ok := u.User.Password(); ok {
			add(p)
			add(url.QueryEscape(p))
			add(url.PathEscape(p))
		}
	}
	re := regexp.MustCompile(`(?i)password\s*=\s*('(?:[^']|'')*'|"([^"]|"")*"|\S+)`)
	for _, m := range re.FindAllStringSubmatch(dsn, -1) {
		add(strings.Trim(m[1], `'"`))
	}
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
	return r
}

// Redact replaces every known secret in s with [REDACTED].
func (r *Redactor) Redact(s string) string {
	for _, secret := range r.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}

// Sanitize returns a redacted error.
func (r *Redactor) Sanitize(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.Redact(err.Error()))
}

// Open creates a small pool and verifies it is reachable. Every failure is
// collapsed into ErrConnect so a bad DSN can never be echoed.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, ErrConnect
	}
	cfg.MaxConns = 4
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	cfg.ConnConfig.RuntimeParams["application_name"] = "pinhole"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, ErrConnect
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, ErrConnect
	}
	return pool, nil
}

// CurrentUser returns the connected PostgreSQL role name.
func CurrentUser(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var name string
	if err := pool.QueryRow(ctx, `SELECT current_user`).Scan(&name); err != nil {
		return "", err
	}
	return name, nil
}

// VerifyReadOnly refuses to start unless the connected role is read-only.
// This is a startup gate, not the runtime boundary: the read-only transaction
// remains the enforcement mechanism, and the role's grants are Layer 1.
func VerifyReadOnly(ctx context.Context, pool *pgxpool.Pool, red *Redactor) (string, error) {
	var (
		name        string
		super       bool
		createdb    bool
		createrole  bool
		bypassrls   bool
		replication bool
	)
	err := pool.QueryRow(ctx, `
		SELECT rolname, rolsuper, rolcreatedb, rolcreaterole, rolbypassrls, rolreplication
		FROM pg_roles WHERE rolname = current_user`).
		Scan(&name, &super, &createdb, &createrole, &bypassrls, &replication)
	if err != nil {
		return "", fmt.Errorf("startup verification failed: %s", red.Redact(err.Error()))
	}
	switch {
	case super:
		return "", fmt.Errorf("refusing to start: role %q is a superuser", name)
	case createdb:
		return "", fmt.Errorf("refusing to start: role %q has CREATEDB", name)
	case createrole:
		return "", fmt.Errorf("refusing to start: role %q has CREATEROLE", name)
	case bypassrls:
		return "", fmt.Errorf("refusing to start: role %q has BYPASSRLS", name)
	case replication:
		return "", fmt.Errorf("refusing to start: role %q has REPLICATION", name)
	}

	var member string
	err = pool.QueryRow(ctx, `
		SELECT r.rolname FROM pg_roles r
		WHERE pg_has_role(current_user, r.oid, 'member')
		  AND r.rolname IN ('pg_write_all_data', 'pg_write_server_files',
		                    'pg_execute_server_program', 'pg_signal_backend')
		LIMIT 1`).Scan(&member)
	if err == nil {
		return "", fmt.Errorf("refusing to start: role %q is a member of %q", name, member)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("startup verification failed: %s", red.Redact(err.Error()))
	}

	checks := []struct {
		what string
		sql  string
	}{
		{"table write privilege", `
			SELECT n.nspname || '.' || c.relname || ':' || p.priv
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			CROSS JOIN (VALUES ('INSERT'), ('UPDATE'), ('DELETE'),
			                   ('TRUNCATE'), ('REFERENCES'), ('TRIGGER')) p(priv)
			WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND has_table_privilege(c.oid, p.priv)
			LIMIT 1`},
		{"column write privilege", `
			SELECT n.nspname || '.' || c.relname || '.' || a.attname || ':' || p.priv
			FROM pg_attribute a
			JOIN pg_class c ON c.oid = a.attrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			CROSS JOIN (VALUES ('INSERT'), ('UPDATE'), ('REFERENCES')) p(priv)
			WHERE a.attnum > 0 AND NOT a.attisdropped
			  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND has_column_privilege(c.oid, a.attnum, p.priv)
			LIMIT 1`},
		{"sequence write privilege", `
			SELECT n.nspname || '.' || c.relname || ':' || p.priv
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			CROSS JOIN (VALUES ('USAGE'), ('UPDATE')) p(priv)
			WHERE c.relkind = 'S'
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND has_sequence_privilege(c.oid, p.priv)
			LIMIT 1`},
		{"schema CREATE privilege", `
			SELECT nspname FROM pg_namespace
			WHERE has_schema_privilege(oid, 'CREATE')
			  AND nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'
			LIMIT 1`},
		{"database CREATE privilege", `
			SELECT current_database() WHERE has_database_privilege(current_database(), 'CREATE')`},
	}
	for _, c := range checks {
		var offender string
		err := pool.QueryRow(ctx, c.sql).Scan(&offender)
		switch {
		case err == nil:
			return "", fmt.Errorf("refusing to start: role %q has %s (%s)", name, c.what, offender)
		case errors.Is(err, pgx.ErrNoRows):
			// good
		default:
			return "", fmt.Errorf("startup verification failed (%s): %s", c.what, red.Redact(err.Error()))
		}
	}
	return name, nil
}

// Result is what every tool returns: column names plus row values as JSON.
type Result struct {
	Columns          []string `json:"columns"`
	Rows             [][]any  `json:"rows"`
	RowCount         int      `json:"row_count"`
	RowLimit         int      `json:"row_limit"`
	Truncated        bool     `json:"truncated"`
	TruncationReason string   `json:"truncation_reason,omitempty"`
}

// Runner executes every statement in a rolled-back read-only transaction with
// local timeouts, row caps and a response-size cap.
type Runner struct {
	Pool             *pgxpool.Pool
	Redactor         *Redactor
	StatementTimeout time.Duration
	LockTimeout      time.Duration
	MaxRows          int
	MaxResponseBytes int
}

// NewRunner returns a Runner with production defaults.
func NewRunner(pool *pgxpool.Pool, red *Redactor) *Runner {
	return &Runner{
		Pool:             pool,
		Redactor:         red,
		StatementTimeout: DefaultStatementTimeout,
		LockTimeout:      DefaultLockTimeout,
		MaxRows:          DefaultMaxRows,
		MaxResponseBytes: DefaultMaxResponseBytes,
	}
}

// ClampLimit applies the default and the hard cap.
func (r *Runner) ClampLimit(n int) int {
	if n <= 0 {
		n = r.MaxRows
	}
	if n > HardMaxRows {
		n = HardMaxRows
	}
	return n
}

// Query runs exactly one user SELECT/WITH/VALUES statement.
func (r *Runner) Query(ctx context.Context, sql string, limit int) (*Result, error) {
	cleaned, err := guard.CheckQuery(sql)
	if err != nil {
		return nil, err
	}
	limit = r.ClampLimit(limit)
	wrapped := "SELECT * FROM (" + cleaned + ") AS pinhole_sub LIMIT " + strconv.Itoa(limit+1)
	return r.fetch(ctx, wrapped, nil, limit)
}

// Explain runs EXPLAIN (FORMAT JSON), never ANALYZE.
func (r *Runner) Explain(ctx context.Context, sql string) (*Result, error) {
	cleaned, err := guard.CheckExplain(sql)
	if err != nil {
		return nil, err
	}
	return r.fetch(ctx, "EXPLAIN (FORMAT JSON) "+cleaned, nil, 1)
}

// ListTables returns tables and views with pg_class row-count estimates.
func (r *Runner) ListTables(ctx context.Context, schema string, limit int) (*Result, error) {
	limit = r.ClampLimit(limit)
	return r.fetch(ctx, wrap(ListTablesSQL, limit), []any{schema}, limit)
}

// DescribeTable returns columns, constraints and indexes for one relation.
func (r *Runner) DescribeTable(ctx context.Context, schema, table string) (*TableDescription, error) {
	cols, err := r.fetch(ctx, wrap(DescribeColumnsSQL, HardMaxRows), []any{schema, table}, HardMaxRows)
	if err != nil {
		return nil, err
	}
	if len(cols.Rows) == 0 {
		return nil, fmt.Errorf("table not found: %s.%s", schema, table)
	}
	cons, err := r.fetch(ctx, wrap(DescribeConstraintsSQL, HardMaxRows), []any{schema, table}, HardMaxRows)
	if err != nil {
		return nil, err
	}
	idxs, err := r.fetch(ctx, wrap(DescribeIndexesSQL, HardMaxRows), []any{schema, table}, HardMaxRows)
	if err != nil {
		return nil, err
	}

	d := &TableDescription{Schema: schema, Table: table}
	for _, row := range cols.Rows {
		d.Columns = append(d.Columns, Column{
			Name:         asString(row[0]),
			DataType:     asString(row[1]),
			Nullable:     asBool(row[2]),
			DefaultValue: asString(row[3]),
			Position:     asInt(row[4]),
		})
	}
	for _, row := range cons.Rows {
		d.Constraints = append(d.Constraints, Constraint{
			Name:       asString(row[0]),
			Type:       asString(row[1]),
			Definition: asString(row[2]),
		})
	}
	for _, row := range idxs.Rows {
		d.Indexes = append(d.Indexes, Index{
			Name:       asString(row[0]),
			Definition: asString(row[1]),
		})
	}
	return d, nil
}

// TableDescription is the describe_table payload.
type TableDescription struct {
	Schema      string       `json:"schema"`
	Table       string       `json:"table"`
	Columns     []Column     `json:"columns"`
	Constraints []Constraint `json:"constraints"`
	Indexes     []Index      `json:"indexes"`
}

// Column is one describe_table column.
type Column struct {
	Name         string `json:"name"`
	DataType     string `json:"type"`
	Nullable     bool   `json:"nullable"`
	DefaultValue string `json:"default,omitempty"`
	Position     int    `json:"position"`
}

// Constraint is one primary key, foreign key, unique or check constraint.
type Constraint struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Definition string `json:"definition"`
}

// Index is one index on the relation.
type Index struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

func wrap(q string, limit int) string {
	return "SELECT * FROM (" + q + ") AS pinhole_sub LIMIT " + strconv.Itoa(limit+1)
}

// fetch executes one statement inside a read-only transaction that is always
// rolled back. sqlText is either an internal constant or already wrapped user
// SQL; callers must never pass raw user input here.
func (r *Runner) fetch(ctx context.Context, sqlText string, args []any, rowLimit int) (*Result, error) {
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, r.sanitize("start transaction", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", r.StatementTimeout.Milliseconds())); err != nil {
		return nil, r.sanitize("set statement_timeout", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", r.LockTimeout.Milliseconds())); err != nil {
		return nil, r.sanitize("set lock_timeout", err)
	}

	rows, err := tx.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, r.sanitize("query failed", err)
	}
	defer rows.Close()

	fds := rows.FieldDescriptions()
	res := &Result{Columns: make([]string, 0, len(fds)), Rows: [][]any{}, RowLimit: rowLimit}
	size := 0
	for _, fd := range fds {
		res.Columns = append(res.Columns, fd.Name)
		size += len(fd.Name) + 4
	}
	for rows.Next() {
		if len(res.Rows) >= rowLimit {
			res.Truncated = true
			res.TruncationReason = "row_limit"
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, r.sanitize("scan row", err)
		}
		for i := range vals {
			if i < len(fds) {
				vals[i] = normalizeValue(vals[i], fds[i].DataTypeOID)
			}
		}
		if valueTooLarge(vals, r.MaxResponseBytes) {
			res.Truncated = true
			res.TruncationReason = "response_size"
			break
		}
		rowJSON, err := json.Marshal(vals)
		if err != nil {
			return nil, r.sanitize("encode row", err)
		}
		if size+len(rowJSON) > r.MaxResponseBytes {
			res.Truncated = true
			res.TruncationReason = "response_size"
			break
		}
		size += len(rowJSON)
		res.Rows = append(res.Rows, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, r.sanitize("read rows", err)
	}
	res.RowCount = len(res.Rows)
	return res, nil
}

func (r *Runner) sanitize(prefix string, err error) error {
	return fmt.Errorf("%s: %s", prefix, r.Redactor.Redact(err.Error()))
}

// valueTooLarge reports whether any single string or byte value already exceeds
// max, so fetch can reject it before json.Marshal encodes the whole row.
func valueTooLarge(vals []any, max int) bool {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			if len(x) > max {
				return true
			}
		case []byte:
			if len(x) > max {
				return true
			}
		}
	}
	return false
}

// normalizeValue makes common pgx decoded values JSON-friendly.
func normalizeValue(v any, oid uint32) any {
	if v == nil {
		return nil
	}
	switch oid {
	case pgtype.JSONOID, pgtype.JSONBOID:
		if b, ok := v.([]byte); ok {
			var decoded any
			if json.Unmarshal(b, &decoded) == nil {
				return decoded
			}
			return string(b)
		}
		if s, ok := v.(string); ok {
			var decoded any
			if json.Unmarshal([]byte(s), &decoded) == nil {
				return decoded
			}
			return s
		}
	case pgtype.UUIDOID:
		switch u := v.(type) {
		case [16]byte:
			return uuidString(u)
		case pgtype.UUID:
			if u.Valid {
				return uuidString(u.Bytes)
			}
			return nil
		case string:
			return u
		}
	}
	if b, ok := v.([]byte); ok {
		return base64.StdEncoding.EncodeToString(b)
	}
	return v
}

func uuidString(b [16]byte) string {
	dst := make([]byte, 36)
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst)
}

func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asInt(v any) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int32:
		return int(x)
	case int:
		return x
	default:
		return 0
	}
}
