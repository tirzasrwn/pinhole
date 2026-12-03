package db

import "testing"

func TestRedactorReplacesShortSecret(t *testing.T) {
	r := NewRedactor("postgres://u:q7@localhost:5432/app")
	got := r.Redact("connection failed for q7")
	if got != "connection failed for [REDACTED]" {
		t.Fatalf("short secret leaked: %q", got)
	}
}

func TestRedactorReplacesWholeDSN(t *testing.T) {
	dsn := "postgres://u:q7@localhost:5432/app"
	r := NewRedactor(dsn)
	got := r.Redact("dial " + dsn + " failed")
	if got != "dial [REDACTED] failed" {
		t.Fatalf("dsn leaked: %q", got)
	}
}

func TestRedactorIgnoresEmptySecret(t *testing.T) {
	r := NewRedactor("")
	got := r.Redact("nothing to redact")
	if got != "nothing to redact" {
		t.Fatalf("empty secret altered text: %q", got)
	}
}

func TestValueTooLarge(t *testing.T) {
	const max = 8
	cases := []struct {
		name string
		vals []any
		want bool
	}{
		{"short string", []any{"abc"}, false},
		{"exact string boundary", []any{"abcdefgh"}, false},
		{"long string", []any{"abcdefghi"}, true},
		{"short bytes", []any{[]byte("abc")}, false},
		{"exact bytes boundary", []any{[]byte("abcdefgh")}, false},
		{"long bytes", []any{[]byte("abcdefghi")}, true},
		{"other type", []any{123456789}, false},
		{"nil value", []any{nil}, false},
		{"mixed", []any{1, "ok", []byte("abcdefghi")}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := valueTooLarge(tc.vals, max); got != tc.want {
				t.Fatalf("valueTooLarge(%v, %d) = %v, want %v", tc.vals, max, got, tc.want)
			}
		})
	}
}
