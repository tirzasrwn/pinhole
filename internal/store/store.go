// Package store owns the local connection files.
//
// Connections are JSON files on purpose, like portlog's stored curls: the UI
// is the editor and the OS permission bits are the protection. They are never
// part of the CLI's output.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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

// Mode selects how a connection is described: a raw URL/DSN, or individual
// fields composed into one.
type Mode string

const (
	ModeURL    Mode = "url"
	ModeFields Mode = "fields"
)

const (
	TypePostgres      Type = "postgres"
	TypeRedis         Type = "redis"
	TypeElasticsearch Type = "elasticsearch"
)

// Connection is one stored target. ModeURL uses URL; ModeFields uses the
// individual fields. Password and APIKey are secrets and never rendered by
// Target.
type Connection struct {
	Type        Type   `json:"type"`
	Mode        Mode   `json:"mode,omitempty"`
	URL         string `json:"url,omitempty"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	User        string `json:"user,omitempty"`
	Password    string `json:"password,omitempty"`
	Database    string `json:"database,omitempty"`
	SSLMode     string `json:"sslmode,omitempty"`
	TLS         bool   `json:"tls,omitempty"`
	Scheme      string `json:"scheme,omitempty"`
	APIKey      string `json:"api_key,omitempty"`
	Insecure    bool   `json:"tls_skip_verify,omitempty"`
	AllowUnsafe bool   `json:"allow_unsafe,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// Store is one directory of <name>.json connection files.
type Store struct {
	Dir     string
	KeyPath string

	key    []byte
	keyErr error
}

// New returns a plaintext Store. An empty dir selects DefaultDir.
func New(dir string) *Store {
	if dir == "" {
		dir = DefaultDir
	}
	return &Store{Dir: dir}
}

// NewWithKey returns a Store that encrypts writes when keyPath exists. A
// missing key file means plaintext mode until EnsureKey creates one.
func NewWithKey(dir, keyPath string) *Store {
	s := New(dir)
	s.KeyPath = keyPath
	s.key, s.keyErr = loadKey(keyPath)
	return s
}

// DefaultKeyPath returns the user-local key file. PH_KEY_FILE overrides it.
func DefaultKeyPath() string {
	if p := strings.TrimSpace(os.Getenv("PH_KEY_FILE")); p != "" {
		return p
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "ph", "key")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config", "ph", "key")
	}
	return filepath.Join(".config", "ph", "key")
}

// EnsureKey loads the key or creates a new 32-byte key with 0600 permissions.
func (s *Store) EnsureKey() error {
	if s.KeyPath == "" {
		s.KeyPath = DefaultKeyPath()
	}
	if s.keyErr != nil {
		return s.keyErr
	}
	if s.key != nil {
		return nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return errors.New("generate encryption key")
	}
	if err := os.MkdirAll(filepath.Dir(s.KeyPath), 0o700); err != nil {
		return errors.New("create key directory")
	}
	f, err := os.CreateTemp(filepath.Dir(s.KeyPath), ".key-*")
	if err != nil {
		return errors.New("create key file")
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return errors.New("secure key file")
	}
	if _, err := f.WriteString(hex.EncodeToString(key)); err != nil {
		_ = f.Close()
		return errors.New("write key file")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return errors.New("sync key file")
	}
	if err := f.Close(); err != nil {
		return errors.New("close key file")
	}
	if err := os.Rename(tmp, s.KeyPath); err != nil {
		return errors.New("install key file")
	}
	tmp = ""
	s.key = key
	return nil
}

func loadKey(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errors.New("read encryption key")
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid encryption key")
	}
	return key, nil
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
		plain, err := s.open(b)
		if err != nil {
			return Connection{}, err
		}
		var c Connection
		if err := json.Unmarshal(plain, &c); err != nil {
			return Connection{}, fmt.Errorf("invalid connection file %q", name)
		}
		c.Mode = modeOf(c)
		return c, nil
	}
	if !os.IsNotExist(err) {
		return Connection{}, err
	}
	b, err = os.ReadFile(s.legacyPath(name))
	if err != nil {
		return Connection{}, err
	}
	return Connection{Type: TypePostgres, Mode: ModeURL, URL: strings.TrimSpace(string(b))}, nil
}

// ReadRaw returns the decrypted bytes of a stored connection, for the explicit
// "ph decrypt" command. It is the only store API that intentionally exposes
// secrets.
func (s *Store) ReadRaw(name string) ([]byte, error) {
	path, err := s.Path(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err == nil {
		return s.open(b)
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	return os.ReadFile(s.legacyPath(name))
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
	if s.keyErr != nil {
		return s.keyErr
	}
	c.Mode = modeOf(c)
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if s.key != nil {
		b, err = seal(s.key, b)
		if err != nil {
			return errors.New("encrypt connection")
		}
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

// EffectiveURL returns the URL the engine client should use. Fields mode is
// composed into a URL; password/API key are never part of error text.
func EffectiveURL(c Connection) (string, error) {
	switch modeOf(c) {
	case ModeURL:
		raw := strings.TrimSpace(c.URL)
		if raw == "" {
			return "", errors.New("URL is empty")
		}
		return raw, nil
	case ModeFields:
		return composeURL(c)
	default:
		return "", errors.New("unknown connection mode")
	}
}

func modeOf(c Connection) Mode {
	if c.Mode == ModeURL || c.Mode == ModeFields {
		return c.Mode
	}
	if strings.TrimSpace(c.URL) != "" {
		return ModeURL
	}
	if strings.TrimSpace(c.Host) != "" {
		return ModeFields
	}
	return ModeURL
}

func defaultPort(t Type) int {
	switch t {
	case TypePostgres:
		return 5432
	case TypeRedis:
		return 6379
	case TypeElasticsearch:
		return 9200
	default:
		return 0
	}
}

func composeURL(c Connection) (string, error) {
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return "", errors.New("host is required")
	}
	port := c.Port
	if port == 0 {
		port = defaultPort(c.Type)
	}
	if port < 1 || port > 65535 {
		return "", errors.New("port must be between 1 and 65535")
	}
	hostport := net.JoinHostPort(host, strconv.Itoa(port))

	switch c.Type {
	case TypePostgres:
		u := &url.URL{Scheme: "postgres", Host: hostport}
		if c.Database != "" {
			u.Path = "/" + c.Database
		}
		if c.User != "" || c.Password != "" {
			u.User = url.UserPassword(c.User, c.Password)
		}
		q := u.Query()
		if c.SSLMode != "" {
			q.Set("sslmode", c.SSLMode)
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	case TypeRedis:
		scheme := "redis"
		if c.TLS {
			scheme = "rediss"
		}
		u := &url.URL{Scheme: scheme, Host: hostport}
		if c.Database != "" {
			u.Path = "/" + c.Database
		}
		if c.User != "" || c.Password != "" {
			u.User = url.UserPassword(c.User, c.Password)
		}
		return u.String(), nil
	case TypeElasticsearch:
		scheme := strings.ToLower(strings.TrimSpace(c.Scheme))
		if scheme == "" {
			scheme = "https"
		}
		if scheme != "http" && scheme != "https" {
			return "", errors.New("Elasticsearch scheme must be http or https")
		}
		u := &url.URL{Scheme: scheme, Host: hostport}
		if c.User != "" || c.Password != "" {
			u.User = url.UserPassword(c.User, c.Password)
		}
		return u.String(), nil
	default:
		return "", errors.New("unknown connection type")
	}
}

// Validate checks a connection without connecting. Errors are deliberately
// generic so an invalid credential can never be echoed back.
func Validate(c Connection) error {
	switch c.Type {
	case TypePostgres, TypeRedis, TypeElasticsearch:
	default:
		return errors.New("unknown connection type")
	}
	if c.APIKey != "" && c.Type != TypeElasticsearch {
		return errors.New("API key is only valid for Elasticsearch")
	}
	if c.Insecure && c.Type != TypeElasticsearch {
		return errors.New("TLS skip-verify is only valid for Elasticsearch")
	}
	if c.Mode != "" && c.Mode != ModeURL && c.Mode != ModeFields {
		return errors.New("unknown connection mode")
	}
	switch modeOf(c) {
	case ModeURL:
		raw := strings.TrimSpace(c.URL)
		if raw == "" {
			return errors.New("URL is empty")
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
	case ModeFields:
		if strings.TrimSpace(c.Host) == "" {
			return errors.New("host is required")
		}
		if c.Port < 0 || c.Port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
		if c.Type == TypePostgres {
			switch c.SSLMode {
			case "", "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
			default:
				return errors.New("invalid sslmode")
			}
		}
		if c.Type == TypeRedis && c.Database != "" {
			n, err := strconv.Atoi(c.Database)
			if err != nil || n < 0 {
				return errors.New("Redis database must be a non-negative number")
			}
		}
		if c.Type == TypeElasticsearch && c.Scheme != "" {
			s := strings.ToLower(c.Scheme)
			if s != "http" && s != "https" {
				return errors.New("Elasticsearch scheme must be http or https")
			}
		}
	default:
		return errors.New("unknown connection mode")
	}
	return nil
}

// Target renders user@host:port/database from a connection, never the password
// or API key. Invalid connections return "".
func Target(c Connection) string {
	if err := Validate(c); err != nil {
		return ""
	}
	raw, err := EffectiveURL(c)
	if err != nil {
		return ""
	}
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

type envelope struct {
	V          int    `json:"v"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

var envelopeAAD = []byte("ph-connection-v1")

func seal(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plaintext, envelopeAAD)
	return json.Marshal(envelope{
		V:          1,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	})
}

// open decrypts an encrypted envelope, or returns the bytes unchanged when
// they are a legacy plaintext connection.
func (s *Store) open(b []byte) ([]byte, error) {
	var env envelope
	if err := json.Unmarshal(b, &env); err != nil || env.V != 1 || env.Nonce == "" {
		return b, nil
	}
	if s.keyErr != nil {
		return nil, s.keyErr
	}
	if s.key == nil {
		return nil, errors.New("connection is encrypted but the key is not available")
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, errors.New("invalid encrypted connection")
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, errors.New("invalid encrypted connection")
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, errors.New("invalid encryption key")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("invalid encryption key")
	}
	plain, err := gcm.Open(nil, nonce, ct, envelopeAAD)
	if err != nil {
		return nil, errors.New("cannot decrypt connection (wrong key?)")
	}
	return plain, nil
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
