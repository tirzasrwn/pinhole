//go:build integration

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/developer/pinhole/internal/app"
	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/store"
	"github.com/jackc/pgx/v5"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	adminPassword    = "admin-SUPER-secret-42"
	readonlyPassword = "readonly-secret-42"
	writerPassword   = "writer-secret-42"
)

type testEnv struct {
	adminDSN    string
	readonlyDSN string
	writerDSN   string
	storeDir    string
}

var env *testEnv

func TestMain(m *testing.M) {
	ctx := context.Background()
	image := os.Getenv("PINHOLE_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = "postgres:16-alpine"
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
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("ph-connections-%d", time.Now().UnixNano()))
	cleanup := func() {
		_ = ct.Terminate(context.Background())
		_ = os.RemoveAll(dir)
	}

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
	st := store.New(dir)
	for name, dsn := range map[string]string{
		"ro":     swap("ai_readonly", readonlyPassword),
		"writer": swap("ai_writer", writerPassword),
		"admin":  adminDSN,
	} {
		if err := st.Write(name, store.Connection{Type: store.TypePostgres, URL: dsn}); err != nil {
			cleanup()
			return nil, nil, err
		}
	}
	if err := st.Write("admin_unsafe", store.Connection{
		Type: store.TypePostgres, URL: adminDSN, AllowUnsafe: true,
	}); err != nil {
		cleanup()
		return nil, nil, err
	}
	return &testEnv{
		adminDSN:    adminDSN,
		readonlyDSN: swap("ai_readonly", readonlyPassword),
		writerDSN:   swap("ai_writer", writerPassword),
		storeDir:    dir,
	}, cleanup, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func openApp(t *testing.T, name string, log *slog.Logger) *app.Conn {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	}
	c, err := app.Open(context.Background(), store.New(env.storeDir), name, log)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestReadonlyConnSucceeds(t *testing.T) {
	c := openApp(t, "ro", nil)
	if c.Role != "ai_readonly" {
		t.Fatalf("role = %q", c.Role)
	}
	if err := c.Test(context.Background()); err != nil {
		t.Fatalf("test: %v", err)
	}
}

func TestStartupRefusesSuperuser(t *testing.T) {
	_, err := app.Open(context.Background(), store.New(env.storeDir), "admin", nil)
	if err == nil || !strings.Contains(err.Error(), "superuser") {
		t.Fatalf("error = %v, want superuser refusal", err)
	}
}

func TestUnsafeSuperuserOptIn(t *testing.T) {
	c := openApp(t, "admin_unsafe", nil)
	if !c.Unsafe || c.Role != "postgres" {
		t.Fatalf("unsafe=%v role=%q", c.Unsafe, c.Role)
	}
	if err := c.Test(context.Background()); err != nil {
		t.Fatalf("test: %v", err)
	}
	if _, err := c.Query(context.Background(), `INSERT INTO users(email) VALUES ('x@example.test')`, 0); err == nil {
		t.Fatal("write accepted through the unsafe connection")
	}
}

func TestStartupRefusesWriter(t *testing.T) {
	_, err := app.Open(context.Background(), store.New(env.storeDir), "writer", nil)
	if err == nil || !strings.Contains(err.Error(), "write privilege") {
		t.Fatalf("error = %v, want write privilege refusal", err)
	}
}

func TestWritesRejected(t *testing.T) {
	c := openApp(t, "ro", nil)
	ctx := context.Background()
	for name, sql := range map[string]string{
		"insert":     `INSERT INTO users(email) VALUES ('x@example.test')`,
		"update":     `UPDATE users SET email = 'x@example.test'`,
		"delete":     `DELETE FROM users`,
		"drop":       `DROP TABLE users`,
		"truncate":   `TRUNCATE users`,
		"cte delete": `WITH x AS (DELETE FROM users RETURNING *) SELECT * FROM x`,
		"nextval":    `SELECT nextval('users_id_seq')`,
		"terminate":  `SELECT pg_terminate_backend(123)`,
		"multi":      `SELECT 1; DELETE FROM users`,
	} {
		if _, err := c.Query(ctx, sql, 0); err == nil {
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
		t.Fatal("readonly role advanced a sequence")
	}
}

func TestLimitsAndTimeout(t *testing.T) {
	ctx := context.Background()
	c := openApp(t, "ro", nil)

	res, err := c.Query(ctx, `SELECT g FROM generate_series(1, 10) AS g`, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 3 || !res.Truncated || res.TruncationReason != "row_limit" {
		t.Fatalf("rows=%d truncated=%v reason=%q", len(res.Rows), res.Truncated, res.TruncationReason)
	}

	res, err = c.Query(ctx, `SELECT g FROM generate_series(1, 2000) AS g`, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowLimit != db.HardMaxRows || len(res.Rows) != db.HardMaxRows {
		t.Fatalf("hard cap row_limit=%d rows=%d", res.RowLimit, len(res.Rows))
	}

	c.Runner.MaxResponseBytes = 1500
	res, err = c.Query(ctx, `SELECT repeat('x', 1000) AS s FROM generate_series(1, 10)`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.TruncationReason != "response_size" {
		t.Fatalf("truncated=%v reason=%q", res.Truncated, res.TruncationReason)
	}

	c.Runner.StatementTimeout = 200 * time.Millisecond
	start := time.Now()
	_, err = c.Query(ctx, `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c`, 0)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Fatalf("timeout error = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout took too long")
	}
}

func TestMetadataOps(t *testing.T) {
	ctx := context.Background()
	c := openApp(t, "ro", nil)

	res, err := c.Tables(ctx, "public", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, row := range res.Rows {
		names = append(names, fmt.Sprint(row[1]))
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "users") || !strings.Contains(joined, "teams") {
		t.Fatalf("tables = %v", names)
	}

	desc, err := c.Describe(ctx, "public", "users")
	if err != nil {
		t.Fatal(err)
	}
	var pk, fk bool
	for _, con := range desc.Constraints {
		if con.Type == "primary_key" {
			pk = true
		}
		if con.Type == "foreign_key" {
			fk = true
		}
	}
	if !pk || !fk || len(desc.Indexes) == 0 {
		t.Fatalf("describe = %+v", desc)
	}

	res, err = c.Explain(ctx, `SELECT * FROM users WHERE email = 'a@example.test'`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Rows)
	if !strings.Contains(string(b), "Plan") {
		t.Fatalf("explain = %s", b)
	}
}

func TestAuditAndNoLeaks(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	c := openApp(t, "ro", log)
	_, _ = c.Query(context.Background(), `SELECT * FROM definitely_missing_table`, 0)
	logs := buf.String()
	for _, want := range []string{`"connection":"ro"`, `"op":"query"`, `"duration_ms"`, `"rows"`, `"error"`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("audit missing %s: %s", want, logs)
		}
	}
	for _, secret := range []string{readonlyPassword, adminPassword, "postgres://"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("audit leaked %q: %s", secret, logs)
		}
	}
}

func TestBadDSNDoesNotLeak(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := "leak-me-password-42"
	if err := os.WriteFile(filepath.Join(dir, "bad.dsn"), []byte("postgres://nobody:"+secret+"@127.0.0.1:1/app"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := app.Open(context.Background(), store.New(dir), "bad", nil)
	if err == nil {
		t.Fatal("bad DSN opened")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked password: %v", err)
	}
}
