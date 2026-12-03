// Package store owns the local connection files.
//
// Connections are JSON files on purpose, like portlog's stored curls: the UI
// is the editor and the OS permission bits are the protection. They are never
// part of the CLI's output.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

// Type is a supported connection kind.
type Type string

const (
	TypePostgres      Type = "postgres"
	TypeRedis         Type = "redis"
	TypeElasticsearch Type = "elasticsearch"
)

// Connection is one stored target.
type Connection struct {
	Type   Type   `json:"type"`
	URL    string `json:"url"`
	APIKey string `json:"api_key,omitempty"`
}

// Store is one directory of <name>.json connection files.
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

// Path returns the JSON file path for name, rejecting unsafe names.
func (s *Store) Path(name string) (string, error) {
	if !ValidName(name) {
		return "", fmt.Errorf("invalid connection name %q", name)
	}
	return filepath.Join(s.Dir, name+".json"), nil
}

func (s *Store) legacyPath(name string) string {
	return filepath.Join(s.Dir, name+".dsn")
}

// List returns sorted, unique connection names from both JSON and legacy DSN
// files.
func (s *Store) List() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	seen := make(map[string]bool)
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := ""
		for _, ext := range []string{".json", ".dsn"} {
			if n, ok := strings.CutSuffix(e.Name(), ext); ok {
				name = n
				break
			}
		}
		if name == "" || !ValidName(name) || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// Read returns the connection stored for name. A legacy <name>.dsn is read as
// a PostgreSQL connection; a JSON file wins when both exist.
func (s *Store) Read(name string) (Connection, error) {
	path, err := s.Path(name)
	if err != nil {
		return Connection{}, err
	}
	b, err := os.ReadFile(path)
	if err == nil {
		var c Connection
		if err := json.Unmarshal(b, &c); err != nil {
			return Connection{}, fmt.Errorf("invalid connection file %q", name)
		}
		return c, nil
	}
	if !os.IsNotExist(err) {
		return Connection{}, err
	}
	b, err = os.ReadFile(s.legacyPath(name))
	if err != nil {
		return Connection{}, err
	}
	return Connection{Type: TypePostgres, URL: strings.TrimSpace(string(b))}, nil
}

// Write stores c atomically with 0600 permissions and removes any legacy DSN.
func (s *Store) Write(name string, c Connection) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	if err := Validate(c); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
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
	if _, err := f.Write(b); err != nil {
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
	if err := os.Remove(s.legacyPath(name)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Delete removes both the JSON and legacy DSN files.
func (s *Store) Delete(name string) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	for _, p := range []string{path, s.legacyPath(name)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// Validate checks a connection without connecting. Errors are deliberately
// generic so an invalid credential can never be echoed back.
func Validate(c Connection) error {
	switch c.Type {
	case TypePostgres, TypeRedis, TypeElasticsearch:
	default:
		return errors.New("unknown connection type")
	}
	raw := strings.TrimSpace(c.URL)
	if raw == "" {
		return errors.New("URL is empty")
	}
	if c.APIKey != "" && c.Type != TypeElasticsearch {
		return errors.New("API key is only valid for Elasticsearch")
	}
	switch c.Type {
	case TypePostgres:
		if _, err := pgxpool.ParseConfig(raw); err != nil {
			return errors.New("invalid PostgreSQL URL")
		}
	case TypeRedis:
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Host == "" {
			return errors.New("invalid Redis URL")
		}
	case TypeElasticsearch:
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("invalid Elasticsearch URL")
		}
	}
	return nil
}

// Target renders user@host:port/database from a connection, never the password
// or API key. Invalid connections return "".
func Target(c Connection) string {
	raw := strings.TrimSpace(c.URL)
	switch c.Type {
	case TypePostgres:
		cfg, err := pgxpool.ParseConfig(raw)
		if err != nil {
			return ""
		}
		cc := cfg.ConnConfig
		host := cc.Host
		if host == "" {
			host = "localhost"
		}
		target := fmt.Sprintf("%s@%s:%d", cc.User, host, cc.Port)
		if cc.Database != "" {
			target += "/" + cc.Database
		}
		return target
	case TypeRedis, TypeElasticsearch:
		if err := Validate(c); err != nil {
			return ""
		}
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		target := u.Host + u.Path
		if u.User != nil && u.User.Username() != "" {
			target = u.User.Username() + "@" + target
		}
		return target
	}
	return ""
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
