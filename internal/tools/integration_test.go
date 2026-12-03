//go:build integration

// Integration tests need Docker. Run with: make test-integration
package tools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	adminPassword    = "admin-SUPER-secret-42"
	readonlyPassword = "readonly-secret-42"
	writerPassword   = "writer-secret-42"
	testImage        = "postgres:16-alpine"
)

type testEnv struct {
	adminDSN    string
	readonlyDSN string
	writerDSN   string
}

var env *testEnv

func TestMain(m *testing.M) {
	ctx := context.Background()
	image := os.Getenv("PINHOLE_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = testImage
	}
	e, cleanup, err := startEnv(ctx, image)
	if err != nil {
		fmt.Fprintln(os.Stderr, "test setup:", err)
		os.Exit(1)
	}
	env = e
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func startEnv(ctx context.Context, image string) (*testEnv, func(), error) {
	ct, err := tcpostgres.Run(ctx, image,
		tcpostgres.WithDatabase("app"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword(adminPassword),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = ct.Terminate(context.Background()) }

	adminDSN, err := ct.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	defer conn.Close(ctx)

	for _, stmt := range []string{
		`CREATE ROLE ai_readonly LOGIN PASSWORD '` + readonlyPassword + `'`,
		`CREATE ROLE ai_writer LOGIN PASSWORD '` + writerPassword + `'`,
		`CREATE TABLE teams (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			name text NOT NULL
		)`,
		`CREATE TABLE users (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			email text NOT NULL UNIQUE,
			team_id bigint REFERENCES teams(id),
			created_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX users_team_id_idx ON users(team_id)`,
		`INSERT INTO teams(name) VALUES ('alpha'), ('beta')`,
		`INSERT INTO users(email, team_id)
		 SELECT 'user' || g || '@example.test', 1 + (g % 2) FROM generate_series(1, 10) g`,
		`GRANT CONNECT ON DATABASE app TO ai_readonly, ai_writer`,
		`GRANT USAGE ON SCHEMA public TO ai_readonly, ai_writer`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA public TO ai_readonly, ai_writer`,
		`GRANT INSERT ON users TO ai_writer`,
		`GRANT USAGE ON SEQUENCE users_id_seq TO ai_writer`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public
		 GRANT SELECT ON TABLES TO ai_readonly`,
		`REVOKE CREATE ON SCHEMA public FROM PUBLIC`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("%s: %w", firstLine(stmt), err)
		}
	}

	u, err := url.Parse(adminDSN)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	swap := func(user, pass string) string {
		v := *u
		v.User = url.UserPassword(user, pass)
		return v.String()
	}
	return &testEnv{
		adminDSN:    adminDSN,
		readonlyDSN: swap("ai_readonly", readonlyPassword),
		writerDSN:   swap("ai_writer", writerPassword),
	}, cleanup, nil
}

func swapUser(t *testing.T, dsn, user, pass string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func open(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func runner(t *testing.T) *db.Runner {
	t.Helper()
	return db.NewRunner(open(t, env.readonlyDSN), db.NewRedactor(env.readonlyDSN))
}

func TestReadonlyRoleSetupScript(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("../../sql/readonly-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	const scriptPassword = "script-secret-42"
	script := string(raw)
	script = strings.ReplaceAll(script, "ai_readonly", "ai_script")
	script = strings.ReplaceAll(script, "yourdb", "app")
	script = strings.ReplaceAll(script, "app_owner", "postgres")
	script = strings.ReplaceAll(script, "use-a-secret-manager-generated-password", scriptPassword)

	admin, err := pgx.Connect(ctx, env.adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	// No arguments => pgx uses the simple protocol, so the whole script runs.
	if _, err := admin.Exec(ctx, script); err != nil {
		t.Fatalf("readonly-role.sql failed: %v", err)
	}

	dsn := swapUser(t, env.adminDSN, "ai_script", scriptPassword)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var canSelect, canInsert, canSeq bool
	err = conn.QueryRow(ctx, `
		SELECT has_table_privilege('public.users', 'SELECT'),
		       has_table_privilege('public.users', 'INSERT'),
		       has_sequence_privilege('public.users_id_seq', 'USAGE')`).
		Scan(&canSelect, &canInsert, &canSeq)
	if err != nil {
		t.Fatal(err)
	}
	if !canSelect || canInsert || canSeq {
		t.Fatalf("select=%v insert=%v seq=%v, want true/false/false", canSelect, canInsert, canSeq)
	}

	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := db.VerifyReadOnly(ctx, pool, db.NewRedactor(dsn)); err != nil {
		t.Fatalf("script role rejected by startup check: %v", err)
	}
}

func TestReadonlyRoleGetsSELECT(t *testing.T) {
	name, err := db.VerifyReadOnly(context.Background(), open(t, env.readonlyDSN), db.NewRedactor(env.readonlyDSN))
	if err != nil {
		t.Fatalf("readonly role rejected: %v", err)
	}
	if name != "ai_readonly" {
		t.Fatalf("role = %q", name)
	}
}

func TestStartupRefusesSuperuser(t *testing.T) {
	pool := open(t, env.adminDSN)
	if _, err := db.VerifyReadOnly(context.Background(), pool, db.NewRedactor(env.adminDSN)); err == nil {
		t.Fatal("superuser accepted, want refusal")
	} else if !strings.Contains(err.Error(), "superuser") {
		t.Fatalf("error = %v, want superuser refusal", err)
	}
}

func TestStartupRefusesWritePrivilege(t *testing.T) {
	pool := open(t, env.writerDSN)
	_, err := db.VerifyReadOnly(context.Background(), pool, db.NewRedactor(env.writerDSN))
	if err == nil {
		t.Fatal("writer role accepted, want refusal")
	}
	if !strings.Contains(err.Error(), "write privilege") {
		t.Fatalf("error = %v, want write privilege refusal", err)
	}
}

func TestWritesRejectedByGuard(t *testing.T) {
	r := runner(t)
	for name, sql := range map[string]string{
		"insert":      `INSERT INTO users(email) VALUES ('x@example.test')`,
		"update":      `UPDATE users SET email = 'x@example.test'`,
		"delete":      `DELETE FROM users`,
		"drop":        `DROP TABLE users`,
		"truncate":    `TRUNCATE users`,
		"cte delete":  `WITH x AS (DELETE FROM users RETURNING *) SELECT * FROM x`,
		"nextval":     `SELECT nextval('users_id_seq')`,
		"terminate":   `SELECT pg_terminate_backend(123)`,
		"multi":       `SELECT 1; DELETE FROM users`,
		"explain dml": `EXPLAIN ANALYZE SELECT * FROM users`,
	} {
		if _, err := r.Query(context.Background(), sql, 0); err == nil {
			t.Errorf("%s: accepted, want rejection", name)
		}
	}
}

func TestRoleCannotWriteDirectly(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, env.readonlyDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO users(email) VALUES ('direct@example.test')`); err == nil {
		t.Fatal("readonly role wrote directly")
	}
	if _, err := conn.Exec(ctx, `SELECT nextval('users_id_seq')`); err == nil {
		t.Fatal("readonly role can advance a sequence directly")
	}

	// Layer 2: even a role with INSERT fails inside a read-only transaction.
	writer := open(t, env.writerDSN)
	tx, err := writer.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO users(email) VALUES ('tx@example.test')`); err == nil {
		t.Fatal("write succeeded in a read-only transaction")
	} else if !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("error = %v, want read-only transaction error", err)
	}
}

func TestRowLimit(t *testing.T) {
	r := runner(t)
	res, err := r.Query(context.Background(), `SELECT g FROM generate_series(1, 10) AS g`, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(res.Rows))
	}
	if !res.Truncated || res.TruncationReason != "row_limit" {
		t.Fatalf("truncated=%v reason=%q, want row_limit", res.Truncated, res.TruncationReason)
	}
	if res.RowLimit != 3 {
		t.Fatalf("row_limit = %d", res.RowLimit)
	}
}

func TestHardRowCap(t *testing.T) {
	r := runner(t)
	res, err := r.Query(context.Background(), `SELECT g FROM generate_series(1, 2000) AS g`, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowLimit != db.HardMaxRows {
		t.Fatalf("row_limit = %d, want %d", res.RowLimit, db.HardMaxRows)
	}
	if len(res.Rows) != db.HardMaxRows || !res.Truncated {
		t.Fatalf("rows=%d truncated=%v, want %d true", len(res.Rows), res.Truncated, db.HardMaxRows)
	}
}

func TestResponseSizeCap(t *testing.T) {
	r := runner(t)
	r.MaxResponseBytes = 1500
	res, err := r.Query(context.Background(), `SELECT repeat('x', 1000) AS s FROM generate_series(1, 10)`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.TruncationReason != "response_size" {
		t.Fatalf("truncated=%v reason=%q, want response_size", res.Truncated, res.TruncationReason)
	}
	if len(res.Rows) == 0 {
		t.Fatal("no rows kept")
	}
}

func TestStatementTimeout(t *testing.T) {
	r := runner(t)
	r.StatementTimeout = 200 * time.Millisecond
	start := time.Now()
	_, err := r.Query(context.Background(),
		`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c`, 0)
	if err == nil {
		t.Fatal("infinite query completed, want timeout")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Fatalf("error = %v, want statement timeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("timeout took %s", d)
	}
}

func TestListTables(t *testing.T) {
	r := runner(t)
	res, err := r.ListTables(context.Background(), "public", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, row := range res.Rows {
		found[row[1].(string)] = true
	}
	for _, want := range []string{"users", "teams"} {
		if !found[want] {
			t.Fatalf("list_tables missing %q: %+v", want, res.Rows)
		}
	}
}

func TestDescribeTable(t *testing.T) {
	r := runner(t)
	d, err := r.DescribeTable(context.Background(), "public", "users")
	if err != nil {
		t.Fatal(err)
	}
	cols := map[string]db.Column{}
	for _, c := range d.Columns {
		cols[c.Name] = c
	}
	if _, ok := cols["email"]; !ok {
		t.Fatalf("columns = %+v", d.Columns)
	}
	if cols["id"].Nullable {
		t.Fatal("id should be NOT NULL")
	}
	if !cols["team_id"].Nullable {
		t.Fatal("team_id should be nullable")
	}
	var pk, fk bool
	for _, c := range d.Constraints {
		switch c.Type {
		case "primary_key":
			pk = true
		case "foreign_key":
			fk = true
		}
	}
	if !pk || !fk {
		t.Fatalf("constraints = %+v, want pk and fk", d.Constraints)
	}
	if len(d.Indexes) == 0 {
		t.Fatal("no indexes")
	}
}

func TestExplain(t *testing.T) {
	r := runner(t)
	res, err := r.Explain(context.Background(), `SELECT * FROM users WHERE email = 'a@example.test'`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Rows)
	if !strings.Contains(string(b), "Plan") {
		t.Fatalf("explain rows = %s", b)
	}
	if _, err := r.Explain(context.Background(), `EXPLAIN ANALYZE SELECT 1`); err == nil {
		t.Fatal("EXPLAIN ANALYZE accepted")
	}
}

func TestDSNNeverLeaks(t *testing.T) {
	ctx := context.Background()
	secret := "leak-me-password-42"
	badDSN := "postgres://nobody:" + secret + "@127.0.0.1:1/app?sslmode=disable"
	_, err := db.Open(ctx, badDSN)
	if err == nil {
		t.Fatal("bad DSN connected")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), badDSN) {
		t.Fatalf("connection error leaked credentials: %v", err)
	}

	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	r := db.NewRunner(open(t, env.readonlyDSN), db.NewRedactor(env.readonlyDSN))
	cs := newClient(t, r, log)

	text, isErr := call(t, cs, "query", map[string]any{"sql": "SELECT * FROM definitely_missing_table"})
	if !isErr {
		t.Fatalf("missing table call succeeded: %s", text)
	}
	for _, secret := range []string{readonlyPassword, adminPassword, env.readonlyDSN, "postgres://"} {
		if strings.Contains(text, secret) {
			t.Fatalf("tool error leaked %q: %s", secret, text)
		}
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("audit log leaked %q: %s", secret, buf.String())
		}
	}
	if !strings.Contains(buf.String(), "definitely_missing_table") {
		t.Fatalf("audit log missing sql: %s", buf.String())
	}
	for _, field := range []string{`"tool":"query"`, `"duration_ms"`, `"rows"`, `"truncated"`, `"error"`} {
		if !strings.Contains(buf.String(), field) {
			t.Fatalf("audit log missing %s: %s", field, buf.String())
		}
	}
}

func TestToolsThroughMCP(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	r := db.NewRunner(open(t, env.readonlyDSN), db.NewRedactor(env.readonlyDSN))
	cs := newClient(t, r, log)

	text, isErr := call(t, cs, "query", map[string]any{"sql": "SELECT id, email FROM users ORDER BY id", "limit": 2})
	if isErr {
		t.Fatalf("query failed: %s", text)
	}
	var res db.Result
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("query output is not JSON: %v (%s)", err, text)
	}
	if len(res.Rows) != 2 || len(res.Columns) != 2 {
		t.Fatalf("result = %+v", res)
	}

	text, isErr = call(t, cs, "list_tables", map[string]any{"schema": "public"})
	if isErr || !strings.Contains(text, `"users"`) {
		t.Fatalf("list_tables = %s (err=%v)", text, isErr)
	}
	text, isErr = call(t, cs, "describe_table", map[string]any{"table": "users"})
	if isErr || !strings.Contains(text, `"foreign_key"`) {
		t.Fatalf("describe_table = %s (err=%v)", text, isErr)
	}
	text, isErr = call(t, cs, "explain", map[string]any{"sql": "SELECT * FROM users"})
	if isErr || !strings.Contains(text, "Plan") {
		t.Fatalf("explain = %s (err=%v)", text, isErr)
	}
}

func newClient(t *testing.T, r *db.Runner, log *slog.Logger) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "pinhole-test", Version: "test"}, &mcp.ServerOptions{Logger: log})
	tools.NewService(r, log).Register(srv)

	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s call: %v", name, err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("%s returned no content", name)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s content type %T", name, res.Content[0])
	}
	return tc.Text, res.IsError
}
