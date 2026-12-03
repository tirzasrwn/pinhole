package elastic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newTestClient(t *testing.T, rawURL, apiKey string) *Client {
	t.Helper()
	c, err := New(rawURL, apiKey)
	if err != nil {
		t.Fatalf("New(%q): %v", rawURL, err)
	}
	return c
}

func TestPingUsesGETRoot(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	if err := newTestClient(t, srv.URL, "").Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/" {
		t.Errorf("path = %q, want /", gotPath)
	}
}

func TestIndicesUsesGETCatIndices(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL, "").Indices(context.Background())
	if err != nil {
		t.Fatalf("Indices: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/_cat/indices" {
		t.Errorf("path = %q, want /_cat/indices", gotPath)
	}
	if gotQuery != "format=json" {
		t.Errorf("query = %q, want format=json", gotQuery)
	}
	if resp.Status != http.StatusOK || string(resp.Body) != "[]" {
		t.Errorf("resp = %d %s, want 200 []", resp.Status, resp.Body)
	}
}

func TestMappingEscapesIndex(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	if _, err := newTestClient(t, srv.URL, "").Mapping(context.Background(), "a/b"); err != nil {
		t.Fatalf("Mapping: %v", err)
	}
	if gotPath != "/a%2Fb/_mapping" {
		t.Errorf("path = %q, want /a%%2Fb/_mapping", gotPath)
	}
}

func TestCountEscapesIndex(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, `{"count":0}`)
	}))
	defer srv.Close()

	if _, err := newTestClient(t, srv.URL, "").Count(context.Background(), "logs-2024"); err != nil {
		t.Fatalf("Count: %v", err)
	}
	if gotPath != "/logs-2024/_count" {
		t.Errorf("path = %q, want /logs-2024/_count", gotPath)
	}
}

func TestGetDocEscapesIndexAndID(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, `{"found":true}`)
	}))
	defer srv.Close()

	if _, err := newTestClient(t, srv.URL, "").GetDoc(context.Background(), "idx", "id/1"); err != nil {
		t.Fatalf("GetDoc: %v", err)
	}
	if gotPath != "/idx/_doc/id%2F1" {
		t.Errorf("path = %q, want /idx/_doc/id%%2F1", gotPath)
	}
}

func TestSearchSendsGETWithJSONBody(t *testing.T) {
	var gotMethod, gotPath, gotContentType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"hits":{}}`)
	}))
	defer srv.Close()

	body := []byte(`{"query":{"match_all":{}}}`)
	resp, err := newTestClient(t, srv.URL, "").Search(context.Background(), "idx", body)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/idx/_search" {
		t.Errorf("path = %q, want /idx/_search", gotPath)
	}
	if gotContentType != "application/json" {
		t.Errorf("content type = %q, want application/json", gotContentType)
	}
	if string(gotBody) != string(body) {
		t.Errorf("body = %s, want %s", gotBody, body)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.Status)
	}
}

func TestAPIKeyHeader(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	if err := newTestClient(t, srv.URL, "secret-key").Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if gotAuth != "ApiKey secret-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "ApiKey secret-key")
	}
}

func TestInsecureSkipVerify(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	if err := newTestClient(t, srv.URL, "").Ping(context.Background()); err == nil {
		t.Fatal("self-signed TLS accepted by default")
	}
	c, err := NewWithOptions(srv.URL, Options{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("insecure Ping: %v", err)
	}
}

func TestBasicAuthFromUserinfo(t *testing.T) {
	var gotUser, gotPass string
	var gotAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, gotAuth = r.BasicAuth()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	raw := strings.Replace(srv.URL, "http://", "http://elastic:pw@", 1)
	c := newTestClient(t, raw, "")
	if c.base.User != nil {
		t.Errorf("stored base URL still has userinfo: %v", c.base.User)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if !gotAuth || gotUser != "elastic" || gotPass != "pw" {
		t.Errorf("basic auth = (%q, %q, %v), want (elastic, pw, true)", gotUser, gotPass, gotAuth)
	}
}

func TestNon2xxErrorHasStatusAndNoBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `leaked-secret-body`)
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL, "").Indices(context.Background())
	if err == nil {
		t.Fatal("expected error for 500 response")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q does not contain status", err)
	}
	if strings.Contains(err.Error(), "leaked-secret-body") {
		t.Errorf("error leaked response body: %q", err)
	}
	if !strings.Contains(err.Error(), "GET") || !strings.Contains(err.Error(), "/_cat/indices") {
		t.Errorf("error %q does not contain method/path", err)
	}
}

func TestRejectAbsolutePath(t *testing.T) {
	c := newTestClient(t, "http://example.invalid", "")
	if _, err := c.do(context.Background(), "http://evil.example", nil); err == nil {
		t.Fatal("expected error for absolute path")
	}
	if _, err := c.do(context.Background(), "relative/path", nil); err == nil {
		t.Fatal("expected error for path without leading slash")
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()

	err := newTestClient(t, source.URL, "secret-key").Ping(context.Background())
	if err == nil {
		t.Fatal("expected error for redirect response")
	}
	if n := targetHits.Load(); n != 0 {
		t.Errorf("redirect target received %d requests, want 0", n)
	}
}

func TestOversizedResponseRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, maxBody+1))
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL, "").Indices(context.Background())
	if err == nil {
		t.Fatal("expected error for oversized response")
	}
}

func TestNewRejectsInvalidURLsWithoutLeakingPassword(t *testing.T) {
	tests := []struct {
		name   string
		rawURL string
	}{
		{"invalid scheme", "ftp://user:secret-password@example.com"},
		{"missing scheme", "example.com:9200"},
		{"missing host", "http://user:secret-password@"},
		{"malformed", "http://user:secret-password@[::1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.rawURL, "")
			if err == nil {
				t.Fatalf("New(%q) succeeded, want error", tt.rawURL)
			}
			if strings.Contains(err.Error(), "secret-password") {
				t.Errorf("error leaked password: %q", err)
			}
		})
	}
}
