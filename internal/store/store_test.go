package store

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONRoundTripListDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	s := New(dir)

	names, err := s.List()
	if err != nil || len(names) != 0 {
		t.Fatalf("empty List = %v, %v", names, err)
	}
	want := Connection{
		Type: TypePostgres,
		Mode: ModeURL,
		URL:  "postgres://ai_readonly:secret@db.example:5432/app?sslmode=disable",
	}
	if err := s.Write("api", want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read("api")
	if err != nil || got != want {
		t.Fatalf("Read = %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "api.json")); err != nil {
		t.Fatalf("json file: %v", err)
	}
	if names, _ := s.List(); len(names) != 1 || names[0] != "api" {
		t.Fatalf("List = %v", names)
	}

	over := Connection{Type: TypeRedis, Mode: ModeURL, URL: "redis://cache:6379/0"}
	if err := s.Write("api", over); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read("api"); got != over {
		t.Fatalf("overwrite = %+v", got)
	}
	if err := s.Delete("api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read("api"); !os.IsNotExist(err) {
		t.Fatalf("Read after delete = %v", err)
	}
	if err := s.Delete("api"); err != nil {
		t.Fatalf("Delete missing = %v", err)
	}
}

func TestJSONContentsAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	s := New(dir)
	c := Connection{Type: TypeElasticsearch, Mode: ModeURL, URL: "https://es.example:9200", APIKey: "s3cret"}
	if err := s.Write("logs", c); err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %o, want 700", di.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "logs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", fi.Mode().Perm())
	}
	b, err := os.ReadFile(filepath.Join(dir, "logs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded Connection
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if decoded != c {
		t.Fatalf("json = %+v", decoded)
	}
}

func TestLegacyDSNReadAndJSONWins(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := "postgres://alice:pw@db:5432/app\n"
	if err := os.WriteFile(filepath.Join(dir, "old.dsn"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir)

	got, err := s.Read("old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != TypePostgres || got.URL != strings.TrimSpace(legacy) {
		t.Fatalf("legacy read = %+v", got)
	}
	if names, _ := s.List(); len(names) != 1 || names[0] != "old" {
		t.Fatalf("List = %v", names)
	}

	// Both present: .json wins.
	both := Connection{Type: TypeRedis, Mode: ModeURL, URL: "redis://cache:6379/0"}
	if err := os.WriteFile(filepath.Join(dir, "both.dsn"), []byte("postgres://legacy@h/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Write("both", both); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read("both"); got != both {
		t.Fatalf("json should win, got %+v", got)
	}

	// List is sorted and unique.
	names, _ := s.List()
	if len(names) != 2 || names[0] != "both" || names[1] != "old" {
		t.Fatalf("List = %v", names)
	}
}

func TestWriteJSONRemovesLegacyDSN(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.dsn"), []byte("postgres://h/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir)
	c := Connection{Type: TypePostgres, Mode: ModeURL, URL: "postgres://new@h:5432/db"}
	if err := s.Write("old", c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.dsn")); !os.IsNotExist(err) {
		t.Fatalf("legacy .dsn still present: %v", err)
	}
	if got, _ := s.Read("old"); got != c {
		t.Fatalf("read = %+v", got)
	}
}

func TestDeleteRemovesBoth(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.dsn"), []byte("postgres://h/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir)
	if err := s.Write("x", Connection{Type: TypePostgres, URL: "postgres://h/db"}); err != nil {
		t.Fatal(err)
	}
	// Recreate the legacy file after Write removed it.
	if err := os.WriteFile(filepath.Join(dir, "x.dsn"), []byte("postgres://h/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("x"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"x.json", "x.dsn"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", name, err)
		}
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name string
		c    Connection
		ok   bool
	}{
		{"postgres", Connection{Type: TypePostgres, URL: "postgres://u:p@h:5432/db"}, true},
		{"redis", Connection{Type: TypeRedis, URL: "redis://cache:6379/0"}, true},
		{"rediss", Connection{Type: TypeRedis, URL: "rediss://cache:6379"}, true},
		{"elasticsearch", Connection{Type: TypeElasticsearch, URL: "https://es.example:9200", APIKey: "k"}, true},
		{"unknown type", Connection{Type: "mysql", URL: "mysql://h/db"}, false},
		{"empty url", Connection{Type: TypePostgres, URL: "  "}, false},
		{"bad postgres", Connection{Type: TypePostgres, URL: "not a dsn"}, false},
		{"redis bad scheme", Connection{Type: TypeRedis, URL: "postgres://h/db"}, false},
		{"redis no host", Connection{Type: TypeRedis, URL: "redis:///0"}, false},
		{"es bad scheme", Connection{Type: TypeElasticsearch, URL: "ftp://es/db"}, false},
		{"es no host", Connection{Type: TypeElasticsearch, URL: "https://"}, false},
		{"api key on postgres", Connection{Type: TypePostgres, URL: "postgres://u@h/db", APIKey: "k"}, false},
		{"api key on redis", Connection{Type: TypeRedis, URL: "redis://h:6379", APIKey: "k"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.c)
			if tt.ok && err != nil {
				t.Fatalf("valid rejected: %v", err)
			}
			if !tt.ok && err == nil {
				t.Fatal("invalid accepted")
			}
		})
	}
}

func TestTargetHidesSecrets(t *testing.T) {
	pg := Connection{Type: TypePostgres, URL: "postgres://alice:super-secret@db.example:5432/app?sslmode=disable"}
	got := Target(pg)
	if strings.Contains(got, "super-secret") {
		t.Fatalf("target leaked password: %q", got)
	}
	if !strings.Contains(got, "alice@db.example:5432/app") {
		t.Fatalf("target = %q", got)
	}

	redis := Connection{Type: TypeRedis, URL: "redis://bob:redis-secret@cache.example:6379/1"}
	got = Target(redis)
	if strings.Contains(got, "redis-secret") {
		t.Fatalf("target leaked password: %q", got)
	}
	if !strings.Contains(got, "cache.example:6379") {
		t.Fatalf("target = %q", got)
	}

	es := Connection{Type: TypeElasticsearch, URL: "https://es.example:9200", APIKey: "api-secret"}
	got = Target(es)
	if strings.Contains(got, "api-secret") {
		t.Fatalf("target leaked api key: %q", got)
	}
	if !strings.Contains(got, "es.example:9200") {
		t.Fatalf("target = %q", got)
	}

	if got := Target(Connection{Type: TypeRedis, URL: "not a url"}); got != "" {
		t.Fatalf("invalid target = %q", got)
	}
}

func TestFieldsModeComposesURLs(t *testing.T) {
	pg := Connection{
		Type: TypePostgres, Mode: ModeFields, Host: "db.example", Port: 5432,
		User: "alice", Password: "super-secret", Database: "app", SSLMode: "require",
	}
	raw, err := EffectiveURL(pg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "postgres://") || !strings.Contains(raw, "sslmode=require") {
		t.Fatalf("postgres URL = %q", raw)
	}
	got := Target(pg)
	if strings.Contains(got, "super-secret") || !strings.Contains(got, "alice@db.example:5432/app") {
		t.Fatalf("target = %q", got)
	}

	redis := Connection{
		Type: TypeRedis, Mode: ModeFields, Host: "cache.example",
		Password: "redis-secret", Database: "2", TLS: true,
	}
	raw, err = EffectiveURL(redis)
	if err != nil || !strings.HasPrefix(raw, "rediss://") || !strings.HasSuffix(raw, "/2") {
		t.Fatalf("redis URL = %q, %v", raw, err)
	}
	if got := Target(redis); strings.Contains(got, "redis-secret") || !strings.Contains(got, "cache.example:6379/2") {
		t.Fatalf("redis target = %q", got)
	}

	es := Connection{
		Type: TypeElasticsearch, Mode: ModeFields, Scheme: "https", Host: "es.example",
		Port: 9200, User: "elastic", Password: "es-secret", APIKey: "api-secret",
	}
	raw, err = EffectiveURL(es)
	if err != nil || !strings.HasPrefix(raw, "https://elastic:") {
		t.Fatalf("es URL = %q, %v", raw, err)
	}
	if got := Target(es); strings.Contains(got, "es-secret") || strings.Contains(got, "api-secret") {
		t.Fatalf("es target leaked: %q", got)
	}
}

func TestFieldsModeValidation(t *testing.T) {
	bad := []Connection{
		{Type: TypePostgres, Mode: ModeFields},
		{Type: TypePostgres, Mode: ModeFields, Host: "h", Port: -1},
		{Type: TypePostgres, Mode: ModeFields, Host: "h", SSLMode: "nope"},
		{Type: TypeRedis, Mode: ModeFields, Host: "h", Database: "x"},
		{Type: TypeElasticsearch, Mode: ModeFields, Host: "h", Scheme: "ftp"},
		{Type: TypePostgres, Mode: ModeFields, Host: "h", APIKey: "k"},
		{Type: TypePostgres, Mode: ModeFields, Host: "h", Insecure: true},
		{Type: TypePostgres, Mode: "weird", URL: "postgres://u@h/db"},
	}
	for _, c := range bad {
		if err := Validate(c); err == nil {
			t.Errorf("Validate(%+v) accepted", c)
		}
	}
}

func TestEncryptedStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	keyPath := filepath.Join(t.TempDir(), "config", "ph", "key")
	s := NewWithKey(dir, keyPath)
	if err := s.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	secret := "super-secret-password"
	c := Connection{
		Type: TypePostgres, Mode: ModeFields, Host: "db.example", Port: 5432,
		User: "alice", Password: secret, Database: "app", SSLMode: "require",
	}
	if err := s.Write("api", c); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{secret, "db.example", "postgres://"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("encrypted file leaked %q: %s", leak, raw)
		}
	}
	if !strings.Contains(string(raw), `"ciphertext"`) {
		t.Fatalf("file is not an envelope: %s", raw)
	}
	got, err := s.Read("api")
	if err != nil || got.Password != secret || got.Host != "db.example" {
		t.Fatalf("read = %+v, %v", got, err)
	}

	ki, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if ki.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %o", ki.Mode().Perm())
	}
	kd, err := os.Stat(filepath.Dir(keyPath))
	if err != nil {
		t.Fatal(err)
	}
	if kd.Mode().Perm() != 0o700 {
		t.Fatalf("key dir mode = %o", kd.Mode().Perm())
	}

	// Without the key the encrypted file must not decrypt.
	if _, err := New(dir).Read("api"); err == nil {
		t.Fatal("plaintext store read an encrypted file")
	}

	// A different key must fail, not silently return garbage.
	otherKey := filepath.Join(t.TempDir(), "key")
	os := NewWithKey(dir, otherKey)
	if err := os.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Read("api"); err == nil {
		t.Fatal("wrong key decrypted the file")
	}
}

func TestPlaintextStillReadsAndEncryptsOnSave(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	plain := Connection{Type: TypeRedis, Mode: ModeURL, URL: "redis://cache:6379/0"}
	b, _ := json.Marshal(plain)
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "key")
	s := NewWithKey(dir, keyPath)
	got, err := s.Read("cache")
	if err != nil || got.URL != plain.URL {
		t.Fatalf("plaintext read = %+v, %v", got, err)
	}
	if err := s.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	if err := s.Write("cache", got); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "cache.json"))
	if strings.Contains(string(raw), "redis://") {
		t.Fatalf("save did not encrypt: %s", raw)
	}
}

func TestReadRawDecrypts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	key := filepath.Join(t.TempDir(), "key")
	s := NewWithKey(dir, key)
	if err := s.EnsureKey(); err != nil {
		t.Fatal(err)
	}
	secret := "raw-secret-42"
	if err := s.Write("api", Connection{
		Type: TypePostgres, Mode: ModeFields, Host: "db.example", Port: 5432,
		User: "alice", Password: secret, Database: "app",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.ReadRaw("api")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "db.example") {
		t.Fatalf("raw = %s", raw)
	}
	if !json.Valid(raw) {
		t.Fatalf("raw is not JSON: %s", raw)
	}
	if _, err := New(dir).ReadRaw("api"); err == nil {
		t.Fatal("ReadRaw without key succeeded")
	}
}

func TestRejectsInvalidNames(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "connections"))
	c := Connection{Type: TypePostgres, URL: "postgres://u@h/db"}
	for _, name := range []string{"", "../evil", "UI", "has space", strings.Repeat("a", 65), ".hidden"} {
		if err := s.Write(name, c); err == nil {
			t.Errorf("Write(%q) accepted", name)
		}
		if _, err := s.Read(name); err == nil {
			t.Errorf("Read(%q) accepted", name)
		}
		if _, err := s.Path(name); err == nil {
			t.Errorf("Path(%q) accepted", name)
		}
		if err := s.Delete(name); err == nil {
			t.Errorf("Delete(%q) accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "..", "evil.json")); err == nil {
		t.Fatal("wrote outside store")
	}
}

func TestGitStatusAndAppend(t *testing.T) {
	top := t.TempDir()
	if err := exec.Command("git", "-C", top, "init", "-q").Run(); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	dir := filepath.Join(top, "connections")
	s := New(dir)
	st, ok := s.GitStatus()
	if !ok {
		t.Fatal("GitStatus not ok")
	}
	if st.Ignored {
		t.Fatal("store should not be ignored yet")
	}
	if err := AppendGitignore(st.TopLevel, st.RelPath); err != nil {
		t.Fatal(err)
	}
	if err := AppendGitignore(st.TopLevel, st.RelPath); err != nil {
		t.Fatal(err)
	}
	st, ok = s.GitStatus()
	if !ok || !st.Ignored {
		t.Fatalf("GitStatus after append = %+v, %v", st, ok)
	}
	content, _ := os.ReadFile(filepath.Join(top, ".gitignore"))
	if strings.Count(string(content), "connections/") != 1 {
		t.Fatalf(".gitignore = %q", content)
	}
}

func TestDisabledRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	st := New(dir)
	if err := st.Write("pg", Connection{Type: TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Read("pg")
	if err != nil || !got.Disabled {
		t.Fatalf("read = %+v, %v: want Disabled=true", got, err)
	}
	got.Disabled = false
	if err := st.Write("pg", got); err != nil {
		t.Fatal(err)
	}
	got, err = st.Read("pg")
	if err != nil || got.Disabled {
		t.Fatalf("read = %+v, %v: want Disabled=false", got, err)
	}
}
