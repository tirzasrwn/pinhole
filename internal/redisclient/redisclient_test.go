package redisclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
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

func TestLimitedConnStopsAtBudget(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	budget := &replyBudget{}
	budget.reset(16)
	conn := &limitedConn{Conn: client, budget: budget}

	payload := make([]byte, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = server.Write(payload)
	}()

	got, err := io.ReadAll(conn)
	if !errors.Is(err, errReplyTooLarge) {
		t.Fatalf("err = %v, want errReplyTooLarge", err)
	}
	if len(got) > 16 {
		t.Fatalf("read %d bytes, want at most 16", len(got))
	}
	_ = server.Close()
	<-done
}

func TestOversizedWireReplyRejected(t *testing.T) {
	payloadSize := 2*defaultMaxReplySize + replyFramingSlack + 1<<20 // over the wire budget
	ln, done := serveOneReply(t, func(conn net.Conn) error {
		if _, err := fmt.Fprintf(conn, "$%d\r\n", payloadSize); err != nil {
			return err
		}
		chunk := make([]byte, 64<<10)
		for left := payloadSize; left > 0; {
			size := len(chunk)
			if left < size {
				size = left
			}
			n, err := conn.Write(chunk[:size])
			left -= n
			if err != nil {
				return err
			}
		}
		_, err := io.WriteString(conn, "\r\n")
		return err
	})

	c, err := New("redis://" + ln.Addr().String() + "?protocol=2&disable_identity=true")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	_, err = c.Do(context.Background(), "GET", "k")
	if err == nil {
		t.Fatal("want reply cap error")
	}
	if !strings.Contains(err.Error(), "reply exceeds") {
		t.Fatalf("error = %v, want reply exceeds", err)
	}
	if remaining := c.budget.remaining.Load(); remaining > 0 {
		t.Fatalf("read budget not exhausted (remaining %d); reply was likely materialized first", remaining)
	}
	_ = ln.Close()
	<-done
}

// TestSmallJSONReplyWithWorstCaseFramingSucceeds pins the read cap to the JSON
// cap: an array of empty strings is 6*N wire bytes but only 3*N JSON bytes, so
// 64 KiB of slack would falsely reject a reply that json.Marshal accepts.
func TestSmallJSONReplyWithWorstCaseFramingSucceeds(t *testing.T) {
	n := (defaultMaxReplySize - 1) / 3 // JSON is 3*n+1 bytes, just under the cap
	ln, done := serveOneReply(t, func(conn net.Conn) error {
		w := bufio.NewWriterSize(conn, 64<<10)
		if _, err := fmt.Fprintf(w, "*%d\r\n", n); err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			if _, err := io.WriteString(w, "$0\r\n\r\n"); err != nil {
				return err
			}
		}
		return w.Flush()
	})

	c, err := New("redis://" + ln.Addr().String() + "?protocol=2&disable_identity=true")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	res, err := c.Do(context.Background(), "LRANGE", "k", "0", "-1")
	if err != nil {
		t.Fatalf("valid reply rejected: %v", err)
	}
	list, ok := res.Reply.([]any)
	if !ok || len(list) != n {
		t.Fatalf("reply = %T len %d, want []any len %d", res.Reply, len(list), n)
	}
	<-done
}

// serveOneReply runs a tiny Redis-shaped server that answers the handshake and
// then calls reply for the first data command.
func serveOneReply(t *testing.T, reply func(net.Conn) error) (net.Listener, <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		for {
			cmd, err := readRESPCommand(br)
			if err != nil {
				return
			}
			if len(cmd) == 0 {
				continue
			}
			switch {
			case strings.EqualFold(cmd[0], "HELLO"):
				// Force the RESP2 handshake path; no features needed here.
				_, _ = io.WriteString(conn, "-ERR unknown command 'HELLO'\r\n")
			case strings.EqualFold(cmd[0], "CLIENT"), strings.EqualFold(cmd[0], "SELECT"):
				_, _ = io.WriteString(conn, "+OK\r\n")
			default:
				_ = reply(conn)
				return
			}
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln, done
}

// readRESPCommand reads one RESP or inline command from r.
func readRESPCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		header = strings.TrimRight(header, "\r\n")
		if !strings.HasPrefix(header, "$") {
			return nil, fmt.Errorf("unexpected RESP header %q", header)
		}
		size, err := strconv.Atoi(header[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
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
