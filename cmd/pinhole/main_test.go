package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/store"
)

func testLog() *slog.Logger {
	return slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
}

func TestNoArgsShowsUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb, testLog()); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "Usage") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--help"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "ph query") {
		t.Fatalf("stdout = %q", out.String())
	}
	if strings.Contains(out.String(), ".dsn") {
		t.Fatalf("usage still mentions .dsn: %q", out.String())
	}
}

func TestList(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	st := store.New(dir)
	for _, name := range []string{"worker", "api"} {
		if err := st.Write(name, store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db"}); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--list"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if out.String() != "api\tpostgres\nworker\tpostgres\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestListSkipsDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	st := store.New(dir)
	if err := st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("off", store.Connection{Type: store.TypeRedis, URL: "redis://127.0.0.1:1/0", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--list"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if out.String() != "api\tpostgres\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestListEncryptedStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	key := filepath.Join(t.TempDir(), "config", "ph", "key")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	t.Setenv("PH_KEY_FILE", key)
	st := store.NewWithKey(dir, key)
	if err := st.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "api.json"))
	if strings.Contains(string(raw), "postgres://") {
		t.Fatal("connection file is not encrypted")
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--list"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if out.String() != "api\tpostgres\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestDecrypt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	key := filepath.Join(t.TempDir(), "config", "ph", "key")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	t.Setenv("PH_KEY_FILE", key)
	st := store.NewWithKey(dir, key)
	if err := st.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("api", store.Connection{
		Type: store.TypePostgres, Mode: store.ModeFields, Host: "db.example",
		Port: 5432, User: "alice", Password: "raw-secret-42", Database: "app",
	}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"decrypt", "api"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "raw-secret-42") || !strings.Contains(out.String(), "db.example") {
		t.Fatalf("stdout = %s", out.String())
	}
	if !strings.Contains(errb.String(), "warning") {
		t.Fatalf("stderr = %s", errb.String())
	}

	t.Setenv("PH_KEY_FILE", filepath.Join(t.TempDir(), "wrong-key"))
	out.Reset()
	errb.Reset()
	if code := run([]string{"decrypt", "api"}, &out, &errb, testLog()); code != 1 {
		t.Fatalf("wrong key exit = %d", code)
	}
	if out.Len() != 0 {
		t.Fatalf("wrong key printed credentials: %s", out.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"nope"}, &out, &errb, testLog()); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "unknown command") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestSplitFlags(t *testing.T) {
	bools := []string{"table"}
	values := []string{"schema", "limit"}
	cases := []struct {
		name string
		args []string
		flag []string
		rest []string
	}{
		{"flags after", []string{"foo", "--schema", "public"}, []string{"--schema", "public"}, []string{"foo"}},
		{"flags before", []string{"--schema", "public", "foo"}, []string{"--schema", "public"}, []string{"foo"}},
		{"mixed", []string{"--limit=5", "foo", "--table", "bar"}, []string{"--limit=5", "--table"}, []string{"foo", "bar"}},
		{"single dash", []string{"foo", "-schema", "public", "-table"}, []string{"-schema", "public", "-table"}, []string{"foo"}},
		{"unknown flag stays positional", []string{"foo", "--foo", "bar", "--table"}, []string{"--table"}, []string{"foo", "--foo", "bar"}},
		{"terminator protects flag-like SQL", []string{"missing", "SELECT", "*", "WHERE", "--", "--table"}, nil, []string{"missing", "SELECT", "*", "WHERE", "--table"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotFlag, gotRest := splitFlags(tc.args, bools, values)
			if strings.Join(gotFlag, "\x00") != strings.Join(tc.flag, "\x00") {
				t.Fatalf("flagArgs = %q, want %q", gotFlag, tc.flag)
			}
			if strings.Join(gotRest, "\x00") != strings.Join(tc.rest, "\x00") {
				t.Fatalf("positionals = %q, want %q", gotRest, tc.rest)
			}
		})
	}
}

func TestTrailingFlagsReachConnectionOpen(t *testing.T) {
	t.Setenv("PH_CONNECTIONS_DIR", filepath.Join(t.TempDir(), "connections"))
	cases := [][]string{
		{"tables", "missing", "--schema", "public"},
		{"describe", "missing", "t", "--table"},
		{"explain", "missing", "SELECT 1", "--table"},
		{"query", "missing", "SELECT 1", "--limit", "5"},
	}
	for _, args := range cases {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb, testLog()); code != 1 {
			t.Fatalf("%v exit = %d, want 1 (stderr %s)", args, code, errb.String())
		}
		if strings.Contains(errb.String(), "usage:") {
			t.Fatalf("%v printed usage: %s", args, errb.String())
		}
	}
}

func TestSubcommandHelp(t *testing.T) {
	for _, args := range [][]string{
		{"tables", "--help"},
		{"query", "--help"},
		{"describe", "-h"},
		{"explain", "--help"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb, testLog()); code != 0 {
			t.Fatalf("%v exit = %d, want 0 (stderr %s)", args, code, errb.String())
		}
	}
}

func TestQueryParsesFlagValue(t *testing.T) {
	t.Setenv("PH_CONNECTIONS_DIR", filepath.Join(t.TempDir(), "connections"))
	var out, errb bytes.Buffer
	if code := run([]string{"query", "missing", "SELECT 1", "--limit", "notanint"}, &out, &errb, testLog()); code != 2 {
		t.Fatalf("exit = %d, want 2 (stderr %s)", code, errb.String())
	}
}

func TestMissingFlagValue(t *testing.T) {
	t.Setenv("PH_CONNECTIONS_DIR", filepath.Join(t.TempDir(), "connections"))
	for _, args := range [][]string{
		{"tables", "missing", "--limit"},
		{"describe", "missing", "t", "--schema"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb, testLog()); code != 2 {
			t.Fatalf("%v exit = %d, want 2 (stderr %s)", args, code, errb.String())
		}
		if !strings.Contains(errb.String(), "needs an argument") {
			t.Fatalf("%v stderr = %q", args, errb.String())
		}
	}
}

func TestListWarnsOnUnreadableConnection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	st := store.New(dir)
	if err := st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--list"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "api\tpostgres") {
		t.Fatalf("stdout = %q", out.String())
	}
	if !strings.Contains(errb.String(), "broken") {
		t.Fatalf("stderr = %q, want warning about broken", errb.String())
	}
}

func TestQueryMissingConnectionDoesNotLeak(t *testing.T) {
	t.Setenv("PH_CONNECTIONS_DIR", filepath.Join(t.TempDir(), "connections"))
	var out, errb bytes.Buffer
	if code := run([]string{"query", "missing", "SELECT 1"}, &out, &errb, testLog()); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "missing") {
		t.Fatalf("stderr = %q", errb.String())
	}
	if strings.Contains(errb.String(), "postgres://") {
		t.Fatalf("stderr leaked a DSN: %q", errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
}

func TestRedisAndESMissingConnection(t *testing.T) {
	t.Setenv("PH_CONNECTIONS_DIR", filepath.Join(t.TempDir(), "connections"))
	for _, args := range [][]string{
		{"redis", "missing", "GET", "x"},
		{"es", "missing", "indices"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb, testLog()); code != 1 {
			t.Fatalf("%v exit = %d, want 1", args, code)
		}
		if strings.Contains(errb.String(), "postgres://") {
			t.Fatalf("%v leaked URL: %q", args, errb.String())
		}
	}
}

func TestPrintResult(t *testing.T) {
	res := &db.Result{
		Columns:  []string{"id", "email"},
		Rows:     [][]any{{int64(1), "a@example.test"}},
		RowCount: 1, RowLimit: 200,
	}
	var out bytes.Buffer
	if err := printResult(&out, res, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"columns":["id","email"]`) {
		t.Fatalf("json = %s", out.String())
	}
	out.Reset()
	if err := printResult(&out, res, true); err != nil {
		t.Fatal(err)
	}
	table := out.String()
	if !strings.Contains(table, "id") || !strings.Contains(table, "a@example.test") {
		t.Fatalf("table = %q", table)
	}
}

func TestPrintDescription(t *testing.T) {
	d := &db.TableDescription{
		Schema:  "public",
		Table:   "users",
		Columns: []db.Column{{Name: "id", DataType: "bigint", Nullable: false, Position: 1}},
		Indexes: []db.Index{{Name: "users_pkey", Definition: "CREATE UNIQUE INDEX users_pkey ON users(id)"}},
	}
	var out bytes.Buffer
	if err := printDescription(&out, d, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"users", "id", "bigint", "users_pkey"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("table output missing %q: %s", want, out.String())
		}
	}
}
