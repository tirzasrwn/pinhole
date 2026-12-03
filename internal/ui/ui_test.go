package ui

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/developer/pinhole/internal/store"
)

func newTestServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "connections"), slog.New(slog.NewJSONHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.token = "testtoken"
	return s, s.Handler()
}

func postForm(h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMissingToken(t *testing.T) {
	_, h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestTokenCookie(t *testing.T) {
	_, h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "pinhole_ui" {
		t.Fatalf("cookies = %v", cookies)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cookie status = %d", rec.Code)
	}
}

func TestListShowsTarget(t *testing.T) {
	s, h := newTestServer(t)
	if err := store.New(s.dir).Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://alice:super-secret@db.example:5432/app?sslmode=disable"}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "api") || !strings.Contains(body, "alice@db.example") {
		t.Fatalf("status = %d, body missing connection", rec.Code)
	}
	if strings.Contains(body, "alice@db.example:super-secret") {
		t.Fatal("target cell leaked the password")
	}
}

func TestSaveRejectsBadInput(t *testing.T) {
	s, h := newTestServer(t)
	if rec := postForm(h, "/save?t=testtoken", url.Values{"name": {"../evil"}, "type": {"postgres"}, "url": {"postgres://u@h/db"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad name status = %d", rec.Code)
	}
	if rec := postForm(h, "/save?t=testtoken", url.Values{"name": {"api"}, "type": {"postgres"}, "url": {"not a dsn"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad dsn status = %d", rec.Code)
	}
	if names, _ := store.New(s.dir).List(); len(names) != 0 {
		t.Fatalf("store changed on invalid input: %v", names)
	}
}

func TestSaveAndDelete(t *testing.T) {
	s, h := newTestServer(t)
	if rec := postForm(h, "/save?t=testtoken", url.Values{"name": {"api"}, "type": {"postgres"}, "url": {"postgres://u@h:5432/db"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got, err := store.New(s.dir).Read("api"); err != nil || got.URL != "postgres://u@h:5432/db" {
		t.Fatalf("stored = %+v, %v", got, err)
	}
	if rec := postForm(h, "/delete?t=testtoken", url.Values{"name": {"api"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete status = %d", rec.Code)
	}
	if names, _ := store.New(s.dir).List(); len(names) != 0 {
		t.Fatalf("not deleted: %v", names)
	}
}

func TestSaveFieldsMode(t *testing.T) {
	s, h := newTestServer(t)
	rec := postForm(h, "/save?t=testtoken", url.Values{
		"name": {"pg"}, "type": {"postgres"}, "mode": {"fields"},
		"host": {"db.example"}, "port": {"5432"}, "user": {"alice"},
		"password": {"super-secret"}, "database": {"app"}, "sslmode": {"require"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := store.New(s.dir).Read("pg")
	if err != nil || got.Mode != store.ModeFields || got.Host != "db.example" || got.Port != 5432 {
		t.Fatalf("read = %+v, %v", got, err)
	}
	if raw, err := store.EffectiveURL(got); err != nil || !strings.Contains(raw, "alice") || !strings.Contains(raw, "sslmode=require") {
		t.Fatalf("effective URL = %q, %v", raw, err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	if !strings.Contains(rec.Body.String(), `name="host"`) || !strings.Contains(rec.Body.String(), "alice@db.example:5432/app") {
		t.Fatal("page missing field editor or target")
	}
}

func TestSaveRedisAndElastic(t *testing.T) {
	s, h := newTestServer(t)
	cases := []struct {
		name, typ, target string
		form              url.Values
	}{
		{"cache", "redis", "127.0.0.1:6379/0", url.Values{"name": {"cache"}, "type": {"redis"}, "url": {"redis://127.0.0.1:6379/0"}}},
		{"search", "elasticsearch", "127.0.0.1:9200", url.Values{"name": {"search"}, "type": {"elasticsearch"}, "url": {"http://127.0.0.1:9200"}, "api_key": {"secret-key"}}},
	}
	for _, tc := range cases {
		if rec := postForm(h, "/save?t=testtoken", tc.form); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s save status = %d, body = %s", tc.name, rec.Code, rec.Body.String())
		}
		got, err := store.New(s.dir).Read(tc.name)
		if err != nil || string(got.Type) != tc.typ {
			t.Fatalf("%s read = %+v, %v", tc.name, got, err)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "redis") || !strings.Contains(body, "elasticsearch") || !strings.Contains(body, "127.0.0.1:9200") {
		t.Fatalf("page missing types/targets: %s", body)
	}
	if strings.Contains(body, "127.0.0.1:9200secret-key") {
		t.Fatal("target cell leaked the API key")
	}
}

func TestSaveRejectsUnknownType(t *testing.T) {
	s, h := newTestServer(t)
	if rec := postForm(h, "/save?t=testtoken", url.Values{"name": {"x"}, "type": {"mysql"}, "url": {"mysql://h/db"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if names, _ := store.New(s.dir).List(); len(names) != 0 {
		t.Fatalf("store changed: %v", names)
	}
}

func TestTestEndpointDoesNotLeak(t *testing.T) {
	_, h := newTestServer(t)
	rec := postForm(h, "/test?t=testtoken", url.Values{"name": {"missing"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var got struct {
		OK    bool   `json:"ok"`
		Role  string `json:"role"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v (%s)", err, rec.Body.String())
	}
	if got.OK {
		t.Fatal("missing connection reported ok")
	}
	if strings.Contains(rec.Body.String(), "postgres://") {
		t.Fatalf("test response leaked DSN: %s", rec.Body.String())
	}
}

func TestCrossOriginPostRejected(t *testing.T) {
	_, h := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/save?t=testtoken", strings.NewReader("name=api&type=postgres&url=postgres%3A%2F%2Fu%40h%2Fdb"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestNormalizeAddr(t *testing.T) {
	for _, ok := range []string{"", "127.0.0.1:0", "localhost:8080", "0"} {
		if _, err := NormalizeAddr(ok); err != nil {
			t.Errorf("NormalizeAddr(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:8080", "10.0.0.1:8080", "example.com:8080", "nope"} {
		if _, err := NormalizeAddr(bad); err == nil {
			t.Errorf("NormalizeAddr(%q) accepted", bad)
		}
	}
}
