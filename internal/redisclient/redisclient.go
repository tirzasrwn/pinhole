// Package redisclient is a read-only, allowlisted Redis client.
//
// SECURITY NOTE: the allowlist here is a convenience layer, not the security
// boundary. Point the client at a Redis user whose ACL grants read-only
// commands only, so a bug in this filter still cannot write.
package redisclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	dialTimeout         = 15 * time.Second
	defaultMaxReplySize = 5 << 20
	// replyFramingSlack covers the RESP array header and other small framing
	// that sits outside the per-element worst case.
	replyFramingSlack = 64 << 10
)

// errReplyTooLarge is returned by limitedConn once a reply's wire bytes exceed
// the current budget. Do rewrites it to the same error shape as the JSON cap.
var errReplyTooLarge = errors.New("redisclient: reply exceeds read budget")

// allowed is the exact, uppercase set of commands Do will execute.
var allowed = map[string]bool{
	"GET": true, "MGET": true, "STRLEN": true, "GETRANGE": true,
	"EXISTS": true, "TYPE": true, "TTL": true, "PTTL": true,
	"SCAN": true, "RANDOMKEY": true,
	"HGET": true, "HMGET": true, "HGETALL": true, "HKEYS": true,
	"HVALS": true, "HLEN": true, "HEXISTS": true,
	"LRANGE": true, "LLEN": true, "LINDEX": true,
	"SMEMBERS": true, "SCARD": true, "SISMEMBER": true,
	"ZRANGE": true, "ZRANGEBYSCORE": true, "ZCARD": true,
	"ZSCORE": true, "ZRANK": true,
	"INFO": true, "DBSIZE": true, "PING": true,
}

// Client is a read-only Redis client.
type Client struct {
	rdb           *redis.Client
	maxReplyBytes int
	budget        *replyBudget
	mu            sync.Mutex
}

// replyBudget is the remaining wire bytes allowed for the current command.
// One budget is shared by the client's pooled connections; Do holds mu, so
// only one command can consume it at a time.
type replyBudget struct {
	remaining atomic.Int64
}

func (b *replyBudget) reset(n int64) {
	b.remaining.Store(n)
}

// limitedConn refuses to read more than the current budget from the server.
type limitedConn struct {
	net.Conn
	budget *replyBudget
}

func (c *limitedConn) Read(p []byte) (int, error) {
	remaining := c.budget.remaining.Load()
	if remaining <= 0 {
		return 0, errReplyTooLarge
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.budget.remaining.Add(-int64(n))
	}
	return n, err
}

// replyCapHook resets the read budget before each command.
type replyCapHook struct {
	client *Client
}

func (h *replyCapHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

func (h *replyCapHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.client.budget.reset(h.client.replyReadLimit())
		return next(ctx, cmd)
	}
}

func (h *replyCapHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.client.budget.reset(h.client.replyReadLimit())
		return next(ctx, cmds)
	}
}

// Result is the outcome of a single command.
type Result struct {
	Command string `json:"command"`
	Reply   any    `json:"reply"`
}

// New parses rawURL and returns a client. It does not connect until first use.
func New(rawURL string) (*Client, error) {
	opts, err := redis.ParseURL(rawURL)
	if err != nil {
		// Deliberately generic: url.Parse errors can echo the raw URL,
		// including the password.
		return nil, errors.New("redisclient: invalid redis URL")
	}
	opts.DialTimeout = dialTimeout
	opts.ReadTimeout = dialTimeout
	opts.WriteTimeout = dialTimeout

	budget := &replyBudget{}
	baseDialer := redis.NewDialer(opts)
	opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := baseDialer(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &limitedConn{Conn: conn, budget: budget}, nil
	}

	c := &Client{rdb: redis.NewClient(opts), maxReplyBytes: defaultMaxReplySize, budget: budget}
	budget.reset(c.replyReadLimit())
	c.rdb.AddHook(&replyCapHook{client: c})
	return c, nil
}

// replyReadLimit is the wire-byte budget for one reply. Worst-case RESP
// framing for small elements doubles the JSON size (an array of N empty
// strings is 6*N wire bytes but 3*N JSON bytes), so the budget is 2x the JSON
// cap plus a small header allowance. A non-positive maxReplyBytes (only
// reachable from tests) is treated as a zero-byte cap.
func (c *Client) replyReadLimit() int64 {
	maxBytes := int64(c.maxReplyBytes)
	if maxBytes < 0 {
		maxBytes = 0
	}
	return 2*maxBytes + replyFramingSlack
}

// Close releases the client's connections.
func (c *Client) Close() error {
	return c.rdb.Close()
}

// Do runs an allowlisted read-only command. Rejected commands never reach the
// server. Errors name only the command, never the URL or credentials.
func (c *Client) Do(ctx context.Context, command string, args ...string) (*Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	command = strings.ToUpper(strings.TrimSpace(command))
	if command == "" {
		return nil, errors.New("redisclient: empty command")
	}
	if !Allowed(command) {
		return nil, fmt.Errorf("redisclient: command not allowed: %s", command)
	}

	call := make([]any, 0, len(args)+1)
	call = append(call, command)
	for _, arg := range args {
		call = append(call, arg)
	}

	reply, err := c.rdb.Do(ctx, call...).Result()
	if err != nil {
		if errors.Is(err, errReplyTooLarge) {
			return nil, fmt.Errorf("redisclient: %s: reply exceeds %d bytes", command, c.maxReplyBytes)
		}
		return nil, fmt.Errorf("redisclient: %s: %w", command, err)
	}

	normalized := normalize(reply)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("redisclient: %s: encode reply: %w", command, err)
	}
	if len(encoded) > c.maxReplyBytes {
		return nil, fmt.Errorf("redisclient: %s: reply exceeds %d bytes", command, c.maxReplyBytes)
	}
	return &Result{Command: command, Reply: normalized}, nil
}

// Allowed reports whether command (exact uppercase) may be executed.
func Allowed(command string) bool {
	return allowed[command]
}

// normalize converts driver reply types into JSON-friendly values.
func normalize(v any) any {
	switch x := v.(type) {
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = normalize(val)
		}
		return m
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[k] = normalize(val)
		}
		return m
	case []any:
		s := make([]any, len(x))
		for i, val := range x {
			s[i] = normalize(val)
		}
		return s
	default:
		return v
	}
}
