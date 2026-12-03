// Package guard is a lightweight, best-effort statement filter.
//
// SECURITY NOTE: this package is a CONVENIENCE layer only, NOT the security
// boundary. The real boundary is the database role's SELECT-only grants plus
// the read-only transaction in internal/db. A clever query must never be able
// to write even if this filter is bypassed.
package guard

import (
	"errors"
	"fmt"
	"strings"
)

// ErrRejected is the sentinel wrapped by every guard rejection.
var ErrRejected = errors.New("statement rejected")

// allowedFirst are the only statement kinds accepted by Query.
var allowedFirst = map[string]bool{
	"select": true,
	"with":   true,
	"values": true,
}

// bannedWords cannot be read-only, even inside a CTE. Top-level DDL/COPY/DO/
// CALL/EXPLAIN are already rejected by allowedFirst, and CTE bodies can only be
// DML, so this list stays small to avoid rejecting ordinary column names like
// "comment", "label" or "lock".
var bannedWords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true,
	"into": true, "truncate": true,
}

// bannedFuncs are functions with writes, server-file access, DoS potential,
// dynamic SQL, or global side effects.
var bannedFuncs = map[string]bool{
	"nextval": true, "setval": true,
	"pg_terminate_backend": true, "pg_cancel_backend": true,
	"pg_sleep": true, "pg_sleep_for": true, "pg_sleep_until": true,
	"dblink": true, "dblink_exec": true, "dblink_connect": true,
	"dblink_connect_u": true, "dblink_disconnect": true,
	"lo_import": true, "lo_export": true, "lo_create": true,
	"lo_creat": true, "lo_unlink": true, "lo_open": true,
	"lo_write": true, "lo_from_bytea": true, "lo_put": true,
	"pg_read_file": true, "pg_read_binary_file": true,
	"pg_ls_dir": true, "pg_stat_file": true, "pg_execute_server_program": true,
	"pg_ls_waldir": true, "pg_ls_logdir": true, "pg_ls_tmpdir": true,
	"pg_reload_conf": true, "pg_rotate_logfile": true, "pg_switch_wal": true,
	"pg_create_restore_point": true, "pg_start_backup": true,
	"pg_stop_backup": true, "pg_promote": true,
	"pg_wal_replay_pause": true, "pg_wal_replay_resume": true,
	"pg_logical_emit_message": true, "pg_notify": true, "set_config": true,
	"pg_advisory_lock": true, "pg_advisory_lock_shared": true,
	"pg_try_advisory_lock": true, "pg_try_advisory_lock_shared": true,
	"pg_advisory_unlock": true, "pg_advisory_unlock_all": true,
	"pg_advisory_xact_lock": true, "pg_advisory_xact_lock_shared": true,
	"query_to_xml": true, "query_to_xmlschema": true,
	"query_to_xml_and_xmlschema": true,
	"pg_file_write":              true, "pg_file_rename": true, "pg_file_unlink": true,
	"pg_logdir_ls": true,
}

type scanResult struct {
	words      []string
	first      string
	semicolons int
	// contentAfterSemi is true when a meaningful token follows the (only)
	// top-level semicolon.
	contentAfterSemi bool
	// cleaned is the input cut at the last meaningful token: no trailing
	// semicolon and no trailing comment.
	cleaned string
}

// CheckQuery validates sql as exactly one read-only statement and returns the
// cleaned statement (trailing semicolon/comments removed) safe to wrap.
func CheckQuery(sql string) (string, error) {
	s, err := scan(sql)
	if err != nil {
		return "", err
	}
	if len(s.words) == 0 {
		return "", fmt.Errorf("%w: empty statement", ErrRejected)
	}
	if !allowedFirst[s.first] {
		return "", fmt.Errorf("%w: only SELECT/WITH/VALUES are allowed, got %q", ErrRejected, s.first)
	}
	if err := checkSingle(s); err != nil {
		return "", err
	}
	if err := checkWords(s); err != nil {
		return "", err
	}
	return s.cleaned, nil
}

// CheckExplain validates sql for the explain tool: one SELECT/WITH, no
// ANALYZE, no writes.
func CheckExplain(sql string) (string, error) {
	s, err := scan(sql)
	if err != nil {
		return "", err
	}
	if len(s.words) == 0 {
		return "", fmt.Errorf("%w: empty statement", ErrRejected)
	}
	if s.first != "select" && s.first != "with" {
		return "", fmt.Errorf("%w: explain only accepts SELECT/WITH, got %q", ErrRejected, s.first)
	}
	if err := checkSingle(s); err != nil {
		return "", err
	}
	if err := checkWords(s); err != nil {
		return "", err
	}
	for _, w := range s.words {
		if w == "analyze" {
			return "", fmt.Errorf("%w: EXPLAIN ANALYZE executes the query and is not allowed", ErrRejected)
		}
	}
	return s.cleaned, nil
}

func checkSingle(s scanResult) error {
	if s.semicolons > 1 || (s.semicolons == 1 && s.contentAfterSemi) {
		return fmt.Errorf("%w: multiple statements are not allowed", ErrRejected)
	}
	return nil
}

func checkWords(s scanResult) error {
	for _, w := range s.words {
		if bannedWords[w] {
			return fmt.Errorf("%w: keyword %q is not allowed", ErrRejected, w)
		}
		if bannedFuncs[w] {
			return fmt.Errorf("%w: function %q is not allowed", ErrRejected, w)
		}
	}
	return nil
}

// scan lexes SQL well enough to ignore strings, identifiers, dollar-quoted
// bodies and comments, and to detect a second statement.
func scan(sql string) (scanResult, error) {
	var r scanResult
	lastContent := 0
	i := 0
	seenSemi := false
	for i < len(sql) {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			depth := 1
			i += 2
			for i < len(sql) && depth > 0 {
				if i+1 < len(sql) && sql[i] == '/' && sql[i+1] == '*' {
					depth++
					i += 2
				} else if i+1 < len(sql) && sql[i] == '*' && sql[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth != 0 {
				return r, fmt.Errorf("%w: unterminated block comment", ErrRejected)
			}
		case c == '\'':
			start := i
			escape := escapeString(sql, i)
			i++
			closed := false
			for i < len(sql) {
				if escape && sql[i] == '\\' && i+1 < len(sql) {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < len(sql) && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return r, fmt.Errorf("%w: unterminated string literal", ErrRejected)
			}
			lastContent = i
			_ = start
		case c == '"':
			i++
			start := i
			var b strings.Builder
			closed := false
			for i < len(sql) {
				if sql[i] == '"' {
					if i+1 < len(sql) && sql[i+1] == '"' {
						b.WriteByte('"')
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				b.WriteByte(sql[i])
				i++
			}
			if !closed {
				return r, fmt.Errorf("%w: unterminated quoted identifier", ErrRejected)
			}
			_ = start
			w := strings.ToLower(strings.TrimSpace(b.String()))
			if w != "" {
				addWord(&r, w)
			}
			lastContent = i
		case c == '$':
			tag, end, ok := dollarTag(sql, i)
			if ok {
				closing := "$" + tag + "$"
				idx := strings.Index(sql[end:], closing)
				if idx < 0 {
					return r, fmt.Errorf("%w: unterminated dollar-quoted string", ErrRejected)
				}
				i = end + idx + len(closing)
				lastContent = i
			} else {
				i++
				lastContent = i
			}
		case isWordStart(c):
			start := i
			i++
			for i < len(sql) && isWordPart(sql[i]) {
				i++
			}
			addWord(&r, strings.ToLower(sql[start:i]))
			lastContent = i
		case c == ';':
			// Top-level semicolon (strings/comments consumed above).
			if seenSemi {
				r.semicolons++
				seenSemi = true
			} else {
				r.semicolons = 1
				seenSemi = true
			}
			i++
			// Any meaningful char after this point marks a second statement.
			if hasMeaningfulAfter(sql, i) {
				r.contentAfterSemi = true
			}
		default:
			i++
			lastContent = i
		}
	}
	r.cleaned = strings.TrimSpace(sql[:lastContent])
	return r, nil
}

// escapeString reports whether the quote at i opens an E'...' string, the only
// single-quoted form where a backslash escapes a quote. Ordinary strings follow
// standard_conforming_strings=on, i.e. backslash is literal.
//
// U&'...' is deliberately scanned as an ordinary string: its backslash is the
// Unicode escape character, never a quote delimiter, so a doubled quote still
// closes it and statement boundaries stay correct.
func escapeString(sql string, i int) bool {
	return i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') &&
		(i < 2 || !isWordPart(sql[i-2]))
}

// hasMeaningfulAfter reports whether sql[j:] contains anything other than
// whitespace, comments and semicolons.
func hasMeaningfulAfter(sql string, j int) bool {
	for j < len(sql) {
		c := sql[j]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' || c == ';':
			j++
		case c == '-' && j+1 < len(sql) && sql[j+1] == '-':
			for j < len(sql) && sql[j] != '\n' {
				j++
			}
		case c == '/' && j+1 < len(sql) && sql[j+1] == '*':
			depth := 1
			j += 2
			for j < len(sql) && depth > 0 {
				if j+1 < len(sql) && sql[j] == '/' && sql[j+1] == '*' {
					depth++
					j += 2
				} else if j+1 < len(sql) && sql[j] == '*' && sql[j+1] == '/' {
					depth--
					j += 2
				} else {
					j++
				}
			}
		default:
			return true
		}
	}
	return false
}

// dollarTag parses $tag$ at i and returns tag and the index just past it.
func dollarTag(sql string, i int) (tag string, end int, ok bool) {
	j := i + 1
	for j < len(sql) {
		c := sql[j]
		if c == '$' {
			return sql[i+1 : j], j + 1, true
		}
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return "", 0, false
		}
		j++
	}
	return "", 0, false
}

func addWord(r *scanResult, w string) {
	if r.first == "" {
		r.first = w
	}
	r.words = append(r.words, w)
}

func isWordStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isWordPart(c byte) bool {
	return isWordStart(c) || c >= '0' && c <= '9' || c == '$'
}
