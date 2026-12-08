package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/developer/pinhole/internal/store"
)

func TestOpenDoesNotLeakDSN(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	secret := "leak-me-password-42"
	if err := store.New(dir).Write("bad", store.Connection{
		Type: store.TypePostgres,
		URL:  "postgres://nobody:" + secret + "@127.0.0.1:1/app",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), store.New(dir), "bad", slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("bad DSN opened")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("error leaked credentials: %v", err)
	}
}

func TestOpenMissingConnection(t *testing.T) {
	_, err := Open(context.Background(), store.New(filepath.Join(t.TempDir(), "connections")), "missing", slog.Default())
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error = %v, want missing connection", err)
	}
}

func TestOpenRefusesDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	st := store.New(dir)
	if err := st.Write("off", store.Connection{Type: store.TypeRedis, URL: "redis://127.0.0.1:1/0", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), st, "off", slog.Default())
	if err == nil || !strings.Contains(err.Error(), `connection "off" is disabled`) {
		t.Fatalf("error = %v, want disabled refusal", err)
	}
}

func TestAuditShape(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	audit(log, "api", "postgres", "query", "SELECT 1", time.Now(), nil, errString("boom"))
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("audit is not JSON: %v (%s)", err, buf.String())
	}
	for _, key := range []string{"connection", "engine", "op", "sql", "duration_ms", "rows", "truncated", "error"} {
		if _, ok := got[key]; !ok {
			t.Errorf("audit missing %q: %s", key, buf.String())
		}
	}
	if got["error"] != "boom" || got["op"] != "query" || got["engine"] != "postgres" {
		t.Fatalf("audit = %v", got)
	}
}

func TestStoreValidationFeedsOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := store.New(dir).Write("api", store.Connection{
		Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), store.New(dir), "api", slog.Default()); err == nil {
		t.Fatal("unreachable database opened")
	}
}

func TestOpenRedisAndElastic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	st := store.New(dir)
	if err := st.Write("cache", store.Connection{Type: store.TypeRedis, URL: "redis://127.0.0.1:6379/0"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("search", store.Connection{
		Type: store.TypeElasticsearch, URL: "http://127.0.0.1:9200", APIKey: "key",
	}); err != nil {
		t.Fatal(err)
	}
	rc, err := Open(context.Background(), store.New(dir), "cache", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if rc.Type != store.TypeRedis || rc.Redis == nil {
		t.Fatalf("redis conn = %+v", rc)
	}
	if _, err := rc.Query(context.Background(), "SELECT 1", 1); err == nil {
		t.Fatal("redis accepted SQL")
	}
	ec, err := Open(context.Background(), store.New(dir), "search", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ec.Close()
	if ec.Type != store.TypeElasticsearch || ec.Elastic == nil {
		t.Fatalf("elastic conn = %+v", ec)
	}
}

func TestRedisEndToEnd(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.Set("user:1", "alice")
	host, portText, err := net.SplitHostPort(mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	dir := filepath.Join(t.TempDir(), "connections")
	if err := store.New(dir).Write("cache", store.Connection{
		Type: store.TypeRedis, Mode: store.ModeFields, Host: host, Port: port, Database: "0",
	}); err != nil {
		t.Fatal(err)
	}
	c, err := Open(context.Background(), store.New(dir), "cache", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Test(context.Background()); err != nil {
		t.Fatalf("test: %v", err)
	}
	res, err := c.RedisDo(context.Background(), "GET", "user:1")
	if err != nil || res.Reply != "alice" {
		t.Fatalf("GET = %+v, %v", res, err)
	}
	if _, err := c.RedisDo(context.Background(), "SET", "user:1", "bob"); err == nil {
		t.Fatal("SET accepted")
	}
}

func TestElasticEndToEnd(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "connections")
	if err := store.New(dir).Write("search", store.Connection{
		Type: store.TypeElasticsearch, URL: srv.URL, APIKey: "key", Insecure: true,
	}); err != nil {
		t.Fatal(err)
	}
	c, err := Open(context.Background(), store.New(dir), "search", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Test(context.Background()); err != nil {
		t.Fatalf("test: %v", err)
	}
	res, err := c.ElasticIndices(context.Background())
	if err != nil || !strings.Contains(string(res.Body), `"ok":true`) {
		t.Fatalf("indices = %+v, %v", res, err)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
