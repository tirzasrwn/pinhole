// Package store owns the local connection files.
//
// Files are plaintext on purpose, like portlog's stored curls: the UI is the
// editor and the OS permission bits are the protection. They are never part of
// the CLI's output.
package store

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultDir is where ph looks for connection files when PH_CONNECTIONS_DIR is
// not set.
const DefaultDir = "connections"

const namePattern = `^[a-z0-9][a-z0-9._-]{0,63}$`

var nameRE = regexp.MustCompile(namePattern)

// Store is one directory of <name>.dsn files.
type Store struct {
	Dir string
}

// New returns a Store. An empty dir selects DefaultDir.
func New(dir string) *Store {
	if dir == "" {
		dir = DefaultDir
	}
	return &Store{Dir: dir}
}

// ValidName reports whether name is safe to use as a connection file name.
func ValidName(name string) bool {
	return nameRE.MatchString(name)
}

// Path returns the file path for name, rejecting unsafe names.
func (s *Store) Path(name string) (string, error) {
	if !ValidName(name) {
		return "", fmt.Errorf("invalid connection name %q", name)
	}
	return filepath.Join(s.Dir, name+".dsn"), nil
}

// List returns sorted connection names.
func (s *Store) List() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".dsn")
		if !ok || !e.Type().IsRegular() || !ValidName(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// Read returns the raw DSN stored for name.
func (s *Store) Read(name string) (string, error) {
	path, err := s.Path(name)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Write stores dsn atomically with 0600 permissions.
func (s *Store) Write(name, dsn string) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	if err := ValidateDSN(dsn); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.WriteString(dsn); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	tmp = ""
	return nil
}

// Delete removes a connection file.
func (s *Store) Delete(name string) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// ValidateDSN parses a DSN without connecting. Errors are deliberately generic
// so an invalid credential can never be echoed back.
func ValidateDSN(dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return errors.New("DSN is empty")
	}
	if _, err := pgxpool.ParseConfig(dsn); err != nil {
		return errors.New("invalid PostgreSQL DSN")
	}
	return nil
}

// Target renders user@host:port/database from a DSN, never the password.
func Target(dsn string) string {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return ""
	}
	c := cfg.ConnConfig
	host := c.Host
	if host == "" {
		host = "localhost"
	}
	target := fmt.Sprintf("%s@%s:%d", c.User, host, c.Port)
	if c.Database != "" {
		target += "/" + c.Database
	}
	return target
}

// GitStatus reports whether the store directory is ignored by git.
type GitStatus struct {
	TopLevel string
	RelPath  string
	Ignored  bool
}

// GitStatus returns the repository status of the store directory. ok is false
// when git is missing, the store is outside a repo, or git errors.
func (s *Store) GitStatus() (GitStatus, bool) {
	abs, err := filepath.Abs(s.Dir)
	if err != nil {
		return GitStatus{}, false
	}
	if _, err := exec.LookPath("git"); err != nil {
		return GitStatus{}, false
	}
	runDir := abs
	for {
		if fi, err := os.Stat(runDir); err == nil && fi.IsDir() {
			break
		}
		parent := filepath.Dir(runDir)
		if parent == runDir {
			return GitStatus{}, false
		}
		runDir = parent
	}
	out, err := exec.Command("git", "-C", runDir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return GitStatus{}, false
	}
	top := strings.TrimSpace(string(out))
	rel, err := filepath.Rel(top, abs)
	if err != nil {
		return GitStatus{}, false
	}
	st := GitStatus{TopLevel: top, RelPath: rel}
	err = exec.Command("git", "-C", top, "check-ignore", "-q", "--no-index", "--", rel+"/").Run()
	if err == nil {
		st.Ignored = true
		return st, true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return st, true
	}
	return GitStatus{}, false
}

// AppendGitignore adds relPath + "/" to the repository's top-level .gitignore
// once. The UI calls it only after a human clicks the button.
func AppendGitignore(topLevel, relPath string) error {
	line := filepath.ToSlash(relPath) + "/"
	path := filepath.Join(topLevel, ".gitignore")
	content := ""
	if b, err := os.ReadFile(path); err == nil {
		content = string(b)
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, l := range strings.Split(content, "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += line + "\n"
	return os.WriteFile(path, []byte(content), 0o644)
}
