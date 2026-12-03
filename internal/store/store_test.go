package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReadListDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	s := New(dir)

	names, err := s.List()
	if err != nil || len(names) != 0 {
		t.Fatalf("empty List = %v, %v", names, err)
	}
	dsn := "postgres://ai_readonly:secret@db.example:5432/app?sslmode=disable"
	if err := s.Write("api", dsn); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read("api")
	if err != nil || got != dsn {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if names, _ := s.List(); len(names) != 1 || names[0] != "api" {
		t.Fatalf("List = %v", names)
	}
	if err := s.Write("api", "postgres://other"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read("api"); got != "postgres://other" {
		t.Fatalf("overwrite = %q", got)
	}
	if err := s.Delete("api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read("api"); !os.IsNotExist(err) {
		t.Fatalf("Read after delete = %v", err)
	}
}

func TestPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	s := New(dir)
	if err := s.Write("api", "postgres://u:p@h/db"); err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %o, want 700", di.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "api.dsn"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestRejectsInvalidNames(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "connections"))
	for _, name := range []string{"", "../evil", "UI", "has space", strings.Repeat("a", 65), ".hidden"} {
		if err := s.Write(name, "postgres://u@h/db"); err == nil {
			t.Errorf("Write(%q) accepted", name)
		}
		if _, err := s.Read(name); err == nil {
			t.Errorf("Read(%q) accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "..", "evil.dsn")); err == nil {
		t.Fatal("wrote outside store")
	}
}

func TestValidateDSN(t *testing.T) {
	if err := ValidateDSN("not a dsn"); err == nil {
		t.Fatal("invalid DSN accepted")
	}
	if err := ValidateDSN("postgres://u:p@h:5432/db"); err != nil {
		t.Fatalf("valid DSN rejected: %v", err)
	}
}

func TestTargetHidesPassword(t *testing.T) {
	got := Target("postgres://alice:super-secret@db.example:5432/app?sslmode=disable")
	if strings.Contains(got, "super-secret") {
		t.Fatalf("target leaked password: %q", got)
	}
	if !strings.Contains(got, "alice@db.example:5432/app") {
		t.Fatalf("target = %q", got)
	}
	if got := Target("not a dsn"); got != "" {
		t.Fatalf("invalid target = %q", got)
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
