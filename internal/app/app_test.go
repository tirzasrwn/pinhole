package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/developer/pinhole/internal/store"
)

func TestOpenDoesNotLeakDSN(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := "leak-me-password-42"
	dsn := "postgres://nobody:" + secret + "@127.0.0.1:1/app"
	if err := os.WriteFile(filepath.Join(dir, "bad.dsn"), []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), dir, "bad", slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("bad DSN opened")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), dsn) {
		t.Fatalf("error leaked credentials: %v", err)
	}
}

func TestOpenMissingConnection(t *testing.T) {
	_, err := Open(context.Background(), filepath.Join(t.TempDir(), "connections"), "missing", slog.Default())
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error = %v, want missing connection", err)
	}
}

func TestAuditShape(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	audit(log, "api", "query", "SELECT 1", time.Now(), nil, errString("boom"))
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("audit is not JSON: %v (%s)", err, buf.String())
	}
	for _, key := range []string{"connection", "op", "sql", "duration_ms", "rows", "truncated", "error"} {
		if _, ok := got[key]; !ok {
			t.Errorf("audit missing %q: %s", key, buf.String())
		}
	}
	if got["error"] != "boom" || got["op"] != "query" {
		t.Fatalf("audit = %v", got)
	}
}

func TestStoreValidationFeedsOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := store.New(dir).Write("api", "postgres://u:p@127.0.0.1:1/db"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), dir, "api", slog.Default()); err == nil {
		t.Fatal("unreachable database opened")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
