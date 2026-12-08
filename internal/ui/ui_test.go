package ui

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/developer/pinhole/internal/store"
)

func newTestServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "connections")
	s, err := New(store.New(dir), slog.New(slog.NewJSONHandler(&strings.Builder{}, nil)))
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
	if err := s.st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://alice:super-secret@db.example:5432/app?sslmode=disable"}); err != nil {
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
	if !strings.Contains(body, `type="password" name="url"`) {
		t.Fatal("URL/DSN is not masked by default")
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
	if names, _ := s.st.List(); len(names) != 0 {
		t.Fatalf("store changed on invalid input: %v", names)
	}
}

func TestSaveAndDelete(t *testing.T) {
	s, h := newTestServer(t)
	if rec := postForm(h, "/save?t=testtoken", url.Values{"name": {"api"}, "type": {"postgres"}, "url": {"postgres://u@h:5432/db"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got, err := s.st.Read("api"); err != nil || got.URL != "postgres://u@h:5432/db" {
		t.Fatalf("stored = %+v, %v", got, err)
	}
	if rec := postForm(h, "/delete?t=testtoken", url.Values{"name": {"api"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete status = %d", rec.Code)
	}
	if names, _ := s.st.List(); len(names) != 0 {
		t.Fatalf("not deleted: %v", names)
	}
}

func TestSaveFieldsMode(t *testing.T) {
	s, h := newTestServer(t)
	rec := postForm(h, "/save?t=testtoken", url.Values{
		"name": {"pg"}, "type": {"postgres"}, "mode": {"fields"},
		"host": {"db.example"}, "port": {"5432"}, "user": {"alice"},
		"password": {"super-secret"}, "database": {"app"}, "sslmode": {"require"},
		"allow_unsafe": {"on"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := s.st.Read("pg")
	if err != nil || got.Mode != store.ModeFields || got.Host != "db.example" || got.Port != 5432 || !got.AllowUnsafe {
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
		{"search", "elasticsearch", "127.0.0.1:9200", url.Values{"name": {"search"}, "type": {"elasticsearch"}, "url": {"http://127.0.0.1:9200"}, "api_key": {"secret-key"}, "tls_skip_verify": {"on"}}},
	}
	for _, tc := range cases {
		if rec := postForm(h, "/save?t=testtoken", tc.form); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s save status = %d, body = %s", tc.name, rec.Code, rec.Body.String())
		}
		got, err := s.st.Read(tc.name)
		if err != nil || string(got.Type) != tc.typ {
			t.Fatalf("%s read = %+v, %v", tc.name, got, err)
		}
	}
	es, err := store.New(s.st.Dir).Read("search")
	if err != nil || !es.Insecure {
		t.Fatalf("elasticsearch tls_skip_verify = %+v, %v", es, err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "redis") || !strings.Contains(body, "elasticsearch") || !strings.Contains(body, "127.0.0.1:9200") {
		t.Fatalf("page missing types/targets: %s", body)
	}
	if !strings.Contains(body, `name="tls_skip_verify"`) {
		t.Fatal("skip TLS verify checkbox missing")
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
	if names, _ := s.st.List(); len(names) != 0 {
		t.Fatalf("store changed: %v", names)
	}
}

func TestEncryptedSave(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	key := filepath.Join(t.TempDir(), "config", "ph", "key")
	st := store.NewWithKey(dir, key)
	if err := st.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	s, err := New(st, slog.New(slog.NewJSONHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.token = "testtoken"
	h := s.Handler()
	rec := postForm(h, "/save?t=testtoken", url.Values{
		"name": {"pg"}, "type": {"postgres"}, "mode": {"fields"},
		"host": {"db.example"}, "port": {"5432"}, "user": {"alice"},
		"password": {"super-secret"}, "database": {"app"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "pg.json"))
	if strings.Contains(string(raw), "super-secret") || strings.Contains(string(raw), "db.example") {
		t.Fatalf("encrypted file leaked: %s", raw)
	}
	got, err := st.Read("pg")
	if err != nil || got.Password != "super-secret" {
		t.Fatalf("read = %+v, %v", got, err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	if !strings.Contains(rec.Body.String(), "alice@db.example:5432/app") {
		t.Fatal("page did not decrypt the connection")
	}
}

func TestEncryptedWithoutKeyIsVisible(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	key := filepath.Join(t.TempDir(), "key")
	enc := store.NewWithKey(dir, key)
	if err := enc.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	if err := enc.Write("locked", store.Connection{Type: store.TypeRedis, URL: "redis://cache:6379/0"}); err != nil {
		t.Fatal(err)
	}
	s, err := New(store.New(dir), slog.New(slog.NewJSONHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.token = "testtoken"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "locked") || !strings.Contains(body, "cannot read") {
		t.Fatalf("locked connection not shown: %s", body)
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

func TestSaveDisabledCheckbox(t *testing.T) {
	s, h := newTestServer(t)
	form := url.Values{"name": {"pg"}, "type": {"postgres"}, "url": {"postgres://u@h:5432/db"}, "disabled": {"on"}}
	if rec := postForm(h, "/save?t=testtoken", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := s.st.Read("pg")
	if err != nil || !got.Disabled {
		t.Fatalf("read = %+v, %v: want Disabled=true", got, err)
	}
	delete(form, "disabled")
	if rec := postForm(h, "/save?t=testtoken", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d", rec.Code)
	}
	if got, err := s.st.Read("pg"); err != nil || got.Disabled {
		t.Fatalf("read = %+v, %v: want Disabled=false after save without checkbox", got, err)
	}
}

func TestClone(t *testing.T) {
	s, h := newTestServer(t)
	if err := s.st.Write("api", store.Connection{Type: store.TypePostgres, Host: "db.example", User: "alice",
		Password: "super-secret", Database: "app", SSLMode: "require", Port: 5432, Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"api-copy"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("clone status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := s.st.Read("api-copy")
	if err != nil || got.Host != "db.example" || got.Password != "super-secret" || got.SSLMode != "require" || got.Disabled != true {
		t.Fatalf("clone = %+v, %v", got, err)
	}
	if names, _ := s.st.List(); len(names) != 2 {
		t.Fatalf("names = %v", names)
	}
	src, err := s.st.Read("api")
	if err != nil || src.Password != "super-secret" {
		t.Fatalf("source changed: %+v, %v", src, err)
	}
}

func TestCloneRejectsBadInput(t *testing.T) {
	s, h := newTestServer(t)
	if err := s.st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u@h:5432/db"}); err != nil {
		t.Fatal(err)
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"../evil"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad target status = %d, want 400", rec.Code)
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"api"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("same name status = %d, want 400", rec.Code)
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"api-copy"}}); rec.Code != http.StatusSeeOther {
		t.Fatal("first clone to free name should succeed")
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"api-copy"}}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate target status = %d, want 409", rec.Code)
	}
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"missing"}, "to": {"x"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing source status = %d, want 400", rec.Code)
	}
	if names, _ := s.st.List(); len(names) != 2 {
		t.Fatalf("store changed: %v", names)
	}
}

func TestPageShowsDisabledAndClone(t *testing.T) {
	s, h := newTestServer(t)
	if err := s.st.Write("prod", store.Connection{Type: store.TypePostgres, URL: "postgres://u@db:5432/app?sslmode=disable", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u@db:5432/other?sslmode=disable"}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?t=testtoken", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(body, `type="checkbox" name="disabled"`) {
		t.Fatal("disabled checkbox missing")
	}
	if !strings.Contains(body, `name="disabled" checked`) {
		t.Fatal("prod disabled checkbox not checked")
	}
	if !strings.Contains(body, `class="connect is-disabled"`) {
		t.Fatal("prod row not dimmed")
	}
	if !strings.Contains(body, "cloneConn") || !strings.Contains(body, `onclick="cloneConn('prod')"`) {
		t.Fatal("clone control missing")
	}
	if n := strings.Count(body, `name="disabled" checked`); n != 1 {
		t.Fatalf("checked disabled checkboxes = %d, want 1 (prod only)", n)
	}
}
