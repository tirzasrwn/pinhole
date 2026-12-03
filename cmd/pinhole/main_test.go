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
