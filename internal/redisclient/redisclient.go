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
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	dialTimeout         = 15 * time.Second
	defaultMaxReplySize = 5 << 20
)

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
	return &Client{rdb: redis.NewClient(opts), maxReplyBytes: defaultMaxReplySize}, nil
}

// Close releases the client's connections.
func (c *Client) Close() error {
	return c.rdb.Close()
}

// Do runs an allowlisted read-only command. Rejected commands never reach the
// server. Errors name only the command, never the URL or credentials.
func (c *Client) Do(ctx context.Context, command string, args ...string) (*Result, error) {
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
