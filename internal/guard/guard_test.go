package guard

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckQueryAllows(t *testing.T) {
	ok := []string{
		`SELECT 1`,
		`select * from users where name = 'delete ; drop table x'`,
		`WITH x AS (SELECT 1 AS n) SELECT n FROM x`,
		`VALUES (1, 'a'), (2, 'b')`,
		`SELECT 1;`,
		`SELECT 1; -- trailing comment`,
		`SELECT $$insert into t values (1)$$ AS body`,
		`SELECT "weird;name" FROM t`,
		`SELECT * FROM t WHERE id = $1`,
		`SELECT 1 /* ; drop table x */`,
		// Ordinary column names must not trip the convenience filter.
		`SELECT comment, label, lock, start, load, lo_count FROM posts`,
	}
	for _, q := range ok {
		if _, err := CheckQuery(q); err != nil {
			t.Errorf("CheckQuery(%q) = %v, want ok", q, err)
		}
	}
}

func TestCheckQueryCleans(t *testing.T) {
	got, err := CheckQuery("SELECT 1 ; -- hi\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != "SELECT 1" {
		t.Fatalf("cleaned = %q, want %q", got, "SELECT 1")
	}
}

func TestCheckQueryRejects(t *testing.T) {
	bad := map[string]string{
		"insert":           `INSERT INTO t VALUES (1)`,
		"update":           `UPDATE t SET x = 1`,
		"delete":           `DELETE FROM t`,
		"drop":             `DROP TABLE t`,
		"truncate":         `TRUNCATE t`,
		"copy":             `COPY t TO '/tmp/x'`,
		"do":               `DO $$ BEGIN PERFORM 1; END $$`,
		"call":             `CALL p()`,
		"cte delete":       `WITH x AS (DELETE FROM t RETURNING *) SELECT * FROM x`,
		"cte insert":       `WITH x AS (INSERT INTO t VALUES (1) RETURNING *) SELECT * FROM x`,
		"nextval":          `SELECT nextval('s')`,
		"pg_terminate":     `SELECT pg_terminate_backend(123)`,
		"pg_sleep":         `SELECT pg_sleep(1)`,
		"dblink":           `SELECT * FROM dblink('x','select 1') AS t(a int)`,
		"quoted func":      `SELECT "pg_sleep"(1)`,
		"multi":            `SELECT 1; SELECT 2`,
		"multi write":      `SELECT 1; DROP TABLE t`,
		"select into":      `SELECT * INTO newtable FROM t`,
		"for update":       `SELECT * FROM t FOR UPDATE`,
		"empty":            `   `,
		"lo":               `SELECT lo_import('/etc/passwd')`,
		"set_config":       `SELECT set_config('x','y',false)`,
		"read server file": `SELECT pg_read_file('/etc/passwd')`,
		"ls waldir":        `SELECT pg_ls_waldir()`,
		"ls logdir":        `SELECT pg_ls_logdir()`,
		"ls tmpdir":        `SELECT pg_ls_tmpdir()`,
		"unterminated":     `SELECT 'x`,
	}
	for name, q := range bad {
		if _, err := CheckQuery(q); err == nil {
			t.Errorf("%s: CheckQuery(%q) = nil error, want rejection", name, q)
		} else if !errors.Is(err, ErrRejected) {
			t.Errorf("%s: error %v does not wrap ErrRejected", name, err)
		}
	}
}

func TestCheckExplain(t *testing.T) {
	if _, err := CheckExplain(`SELECT * FROM t`); err != nil {
		t.Fatalf("explain select rejected: %v", err)
	}
	if _, err := CheckExplain(`WITH x AS (SELECT 1) SELECT * FROM x`); err != nil {
		t.Fatalf("explain with rejected: %v", err)
	}
	for _, q := range []string{
		`EXPLAIN ANALYZE SELECT 1`,
		`SELECT * FROM t; SELECT 1`,
		`DELETE FROM t`,
		`WITH x AS (DELETE FROM t RETURNING *) SELECT 1`,
	} {
		if _, err := CheckExplain(q); err == nil {
			t.Errorf("CheckExplain(%q) = nil, want rejection", q)
		}
	}
	if _, err := CheckExplain(`SELECT * FROM t WHERE note = 'analyze'`); err != nil {
		t.Fatalf("analyze inside string rejected: %v", err)
	}
}

// TestStandardConformingStrings pins the scanner to PostgreSQL's default
// standard_conforming_strings=on: a backslash is literal in ordinary '...'
// strings, so the quote after it closes the string; only E'...' strings use
// backslash escapes.
func TestStandardConformingStrings(t *testing.T) {
	ok := []string{
		`SELECT 'a;b'`,
		`SELECT 'a\'`,                     // ordinary string: backslash is literal, quote closes
		`SELECT E'\'; DELETE FROM t; --'`, // escape string: the whole tail is one string
		`SELECT e'\'; DELETE FROM t; --'`, // lowercase prefix is an escape string too
	}
	for _, q := range ok {
		if _, err := CheckQuery(q); err != nil {
			t.Errorf("CheckQuery(%q) = %v, want ok", q, err)
		}
	}
	bad := []struct {
		name  string
		query string
	}{
		// With standard_conforming_strings, '\' is the string "\" and the
		// semicolon opens a second statement; backslash must not hide it.
		{"backslash does not hide terminator", `SELECT '\'; DELETE FROM t; --'`},
		// Only an E directly before the quote starts an escape string.
		{"identifier adjacency is ordinary", `SELECT aE'\'; DELETE FROM t; --'`},
	}
	for _, tc := range bad {
		_, err := CheckQuery(tc.query)
		if err == nil {
			t.Errorf("%s: CheckQuery(%q) = nil, want rejection", tc.name, tc.query)
			continue
		}
		if !errors.Is(err, ErrRejected) {
			t.Errorf("%s: error %v does not wrap ErrRejected", tc.name, err)
		}
		if !strings.Contains(err.Error(), "multiple statements") {
			t.Errorf("%s: error %v does not report multiple statements", tc.name, err)
		}
	}
}

func TestNoFalsePositiveOnStrings(t *testing.T) {
	q := `SELECT 'DROP TABLE users; DELETE FROM x' AS scary`
	if _, err := CheckQuery(q); err != nil {
		t.Fatalf("string content rejected: %v", err)
	}
	if strings.Contains(q, "DROP") == false {
		t.Fatal("test setup")
	}
}
