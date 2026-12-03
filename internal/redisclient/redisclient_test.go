package redisclient

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func newTestClient(t *testing.T) (*Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c, err := New("redis://" + mr.Addr())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}

func TestAllowedCommandsRun(t *testing.T) {
	c, mr := newTestClient(t)
	mr.Set("greeting", "hello")
	mr.HSet("user", "name", "ada")
	mr.HSet("user", "role", "dev")

	res, err := c.Do(context.Background(), "get", "greeting")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	if res.Command != "GET" {
		t.Fatalf("Command = %q, want GET", res.Command)
	}
	if res.Reply != "hello" {
		t.Fatalf("Reply = %#v, want hello", res.Reply)
	}

	res, err = c.Do(context.Background(), "HGETALL", "user")
	if err != nil {
		t.Fatalf("HGETALL: %v", err)
	}
	hash, ok := res.Reply.(map[string]any)
	if !ok {
		t.Fatalf("HGETALL Reply = %#v, want map[string]any", res.Reply)
	}
	if hash["name"] != "ada" || hash["role"] != "dev" {
		t.Fatalf("HGETALL reply = %#v", hash)
	}

	res, err = c.Do(context.Background(), "SCAN", "0")
	if err != nil {
		t.Fatalf("SCAN: %v", err)
	}
	scan, ok := res.Reply.([]any)
	if !ok || len(scan) != 2 {
		t.Fatalf("SCAN reply = %#v, want [cursor keys]", res.Reply)
	}
	keys, ok := scan[1].([]any)
	if !ok || len(keys) == 0 {
		t.Fatalf("SCAN keys = %#v, want non-empty", scan[1])
	}
}

func TestRejectedWritesNeverReachServer(t *testing.T) {
	c, mr := newTestClient(t)
	mr.Set("k", "orig")

	cases := []struct {
		command string
		args    []string
	}{
		{"SET", []string{"k", "new"}},
		{"DEL", []string{"k"}},
		{"FLUSHALL", nil},
		{"EVAL", []string{"redis.call('set','k','hacked')", "0"}},
		{"CONFIG", []string{"SET", "maxmemory", "0"}},
	}

	for _, tc := range cases {
		if Allowed(tc.command) {
			t.Fatalf("%s should not be allowed", tc.command)
		}
		if _, err := c.Do(context.Background(), tc.command, tc.args...); err == nil {
			t.Fatalf("%s: want error, got nil", tc.command)
		}
	}

	got, err := mr.Get("k")
	if err != nil {
		t.Fatalf("fixture key gone: %v", err)
	}
	if got != "orig" {
		t.Fatalf("key mutated to %q", got)
	}
	if keys := mr.Keys(); len(keys) != 1 {
		t.Fatalf("keys = %v, want only k", keys)
	}
}

func TestUnknownCommandRejected(t *testing.T) {
	c, _ := newTestClient(t)
	if Allowed("NOPE") {
		t.Fatal("NOPE should not be allowed")
	}
	_, err := c.Do(context.Background(), "NOPE", "x")
	if err == nil {
		t.Fatal("want error for unknown command")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("error = %v, want not allowed", err)
	}
}

func TestEmptyCommandRejected(t *testing.T) {
	c, _ := newTestClient(t)
	if _, err := c.Do(context.Background(), "   "); err == nil {
		t.Fatal("want error for empty command")
	}
}

func TestRepliesAreJSONMarshalable(t *testing.T) {
	c, mr := newTestClient(t)
	mr.HSet("user", "name", "ada")
	mr.SAdd("tags", "a", "b")

	for _, tc := range []struct {
		command string
		args    []string
	}{
		{"HGETALL", []string{"user"}},
		{"SMEMBERS", []string{"tags"}},
	} {
		res, err := c.Do(context.Background(), tc.command, tc.args...)
		if err != nil {
			t.Fatalf("%s: %v", tc.command, err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("%s marshal: %v", tc.command, err)
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s unmarshal: %v", tc.command, err)
		}
	}
}

func TestReplyCapEnforced(t *testing.T) {
	c, mr := newTestClient(t)
	mr.Set("k", "orig")
	c.maxReplyBytes = 8

	_, err := c.Do(context.Background(), "MGET", "k", "k")
	if err == nil {
		t.Fatal("want reply cap error")
	}
	if !strings.Contains(err.Error(), "reply exceeds") {
		t.Fatalf("error = %v, want reply exceeds", err)
	}
}

func TestNewConfiguresTimeoutsWithoutConnecting(t *testing.T) {
	c, err := New("redis://127.0.0.1:1")
	if err != nil {
		t.Fatalf("New should not connect eagerly: %v", err)
	}
	defer c.Close()

	opts := c.rdb.Options()
	if opts.DialTimeout != 15*time.Second || opts.ReadTimeout != 15*time.Second || opts.WriteTimeout != 15*time.Second {
		t.Fatalf("timeouts = %v/%v/%v, want 15s each", opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout)
	}
}

func TestNewRejectsInvalidURLWithoutEchoingPassword(t *testing.T) {
	_, err := New("redis://:super%zzsecret@127.0.0.1:6379/0")
	if err == nil {
		t.Fatal("want error for invalid URL")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "super") {
		t.Fatalf("error leaks credentials: %v", err)
	}
}
