// Package ui is the loopback-only credential editor. It edits connection
// files only; every database query it runs is the same read-only app path the
// CLI uses.
package ui

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/developer/pinhole/internal/app"
	"github.com/developer/pinhole/internal/store"
)

//go:embed ui.html
var uiHTML string

// Server edits a connection store over loopback HTTP.
type Server struct {
	st    *store.Store
	token string
	tpl   *template.Template
	log   *slog.Logger
}

// New builds a server for st and generates its per-run token.
func New(st *store.Store, log *slog.Logger) (*Server, error) {
	if st == nil {
		st = store.New("")
	}
	if log == nil {
		log = slog.Default()
	}
	tpl, err := template.New("ui").Parse(uiHTML)
	if err != nil {
		return nil, err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return &Server{st: st, token: hex.EncodeToString(b[:]), tpl: tpl, log: log}, nil
}

// Handler returns the authenticated HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleList)
	mux.HandleFunc("/save", s.handleSave)
	mux.HandleFunc("/delete", s.handleDelete)
	mux.HandleFunc("/test", s.handleTest)
	mux.HandleFunc("/gitignore", s.handleGitignore)
	mux.HandleFunc("/clone", s.handleClone)
	return s.requireToken(mux)
}

// requireToken accepts the per-run token in the query string (setting a
// cookie) or in the cookie it set earlier. Mutations from a foreign origin are
// refused.
func (s *Server) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if t := r.URL.Query().Get("t"); t != "" && t == s.token {
			http.SetCookie(w, &http.Cookie{
				Name:     "pinhole_ui",
				Value:    s.token,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("pinhole_ui"); err == nil && c.Value == s.token {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return u.Host == r.Host
}

type connectionRow struct {
	FormID      string
	Name        string
	Type        string
	Mode        string
	Target      string
	Updated     string
	UpdatedAt   string
	ModTime     time.Time
	Corrupt     bool
	Badge       string
	URL         string
	Host        string
	Port        string
	PortHint    string
	User        string
	Password    string
	Database    string
	SSLMode     string
	TLS         bool
	Scheme      string
	APIKey      string
	Insecure    bool
	AllowUnsafe bool
	Disabled    bool
}

type listPage struct {
	Token      string
	StorePath  string
	KeyPath    string
	Rows       []connectionRow
	GitWarn    bool
	GitRelPath string
	New        connectionRow
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st := s.st
	names, err := st.List()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	page := listPage{
		Token:   s.token,
		KeyPath: s.st.KeyPath,
		New: connectionRow{
			FormID: "f-new", Type: "postgres", Mode: "url", Scheme: "https", PortHint: "5432",
		},
	}
	if abs, err := filepath.Abs(s.st.Dir); err == nil {
		page.StorePath = abs
	}
	if gs, ok := st.GitStatus(); ok && !gs.Ignored {
		page.GitWarn = true
		page.GitRelPath = filepath.ToSlash(gs.RelPath) + "/"
	}
	for _, name := range names {
		conn, err := st.Read(name)
		if err != nil {
			row := connectionRow{
				FormID: "f-" + name, Name: name, Type: "postgres", Mode: "url",
				Badge: "cannot read", PortHint: "5432",
			}
			if fi, statErr := os.Stat(mustPath(st, name)); statErr == nil {
				row.ModTime = fi.ModTime()
				row.Updated = relTime(fi.ModTime(), time.Now())
				row.UpdatedAt = fi.ModTime().Format("2006-01-02 15:04")
			}
			page.Rows = append(page.Rows, row)
			continue
		}
		row := connectionRow{
			FormID:      "f-" + name,
			Name:        name,
			Type:        string(conn.Type),
			Mode:        string(conn.Mode),
			URL:         conn.URL,
			Host:        conn.Host,
			User:        conn.User,
			Password:    conn.Password,
			Database:    conn.Database,
			SSLMode:     conn.SSLMode,
			TLS:         conn.TLS,
			Scheme:      conn.Scheme,
			APIKey:      conn.APIKey,
			Insecure:    conn.Insecure,
			AllowUnsafe: conn.AllowUnsafe,
			Disabled:    conn.Disabled,
			PortHint:    portHint(conn.Type),
			Target:      store.Target(conn),
		}
		if conn.Port > 0 {
			row.Port = strconv.Itoa(conn.Port)
		}
		if row.Mode == "" {
			row.Mode = "url"
		}
		if store.Validate(conn) != nil {
			row.Corrupt = true
			row.Badge = "invalid"
		}
		if fi, err := os.Stat(mustPath(st, name)); err == nil {
			row.ModTime = fi.ModTime()
			row.Updated = relTime(fi.ModTime(), time.Now())
			row.UpdatedAt = fi.ModTime().Format("2006-01-02 15:04")
		}
		page.Rows = append(page.Rows, row)
	}
	sort.SliceStable(page.Rows, func(i, j int) bool {
		return page.Rows[i].ModTime.After(page.Rows[j].ModTime)
	})
	s.render(w, http.StatusOK, "page", page)
}

func portHint(t store.Type) string {
	switch t {
	case store.TypeRedis:
		return "6379"
	case store.TypeElasticsearch:
		return "9200"
	default:
		return "5432"
	}
}

func mustPath(st *store.Store, name string) string {
	p, _ := st.Path(name)
	return p
}

func (s *Server) handleSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !store.ValidName(name) {
		http.Error(w, "invalid connection name; use lowercase letters, digits, dot, dash, underscore", http.StatusBadRequest)
		return
	}
	port := 0
	if rawPort := strings.TrimSpace(r.PostFormValue("port")); rawPort != "" {
		n, err := strconv.Atoi(rawPort)
		if err != nil {
			http.Error(w, "port must be a number", http.StatusBadRequest)
			return
		}
		port = n
	}
	conn := store.Connection{
		Type:        store.Type(strings.TrimSpace(r.PostFormValue("type"))),
		Mode:        store.Mode(strings.TrimSpace(r.PostFormValue("mode"))),
		URL:         strings.TrimSpace(r.PostFormValue("url")),
		Host:        strings.TrimSpace(r.PostFormValue("host")),
		Port:        port,
		User:        strings.TrimSpace(r.PostFormValue("user")),
		Password:    r.PostFormValue("password"),
		Database:    strings.TrimSpace(r.PostFormValue("database")),
		SSLMode:     strings.TrimSpace(r.PostFormValue("sslmode")),
		TLS:         r.PostFormValue("tls") != "",
		Scheme:      strings.TrimSpace(r.PostFormValue("scheme")),
		APIKey:      strings.TrimSpace(r.PostFormValue("api_key")),
		Insecure:    r.PostFormValue("tls_skip_verify") != "",
		AllowUnsafe: r.PostFormValue("allow_unsafe") != "",
		Disabled:    r.PostFormValue("disabled") != "",
	}
	if err := store.Validate(conn); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.Write(name, conn); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !store.ValidName(name) {
		http.Error(w, "invalid connection name", http.StatusBadRequest)
		return
	}
	if err := s.st.Delete(name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleClone(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	to := strings.TrimSpace(r.PostFormValue("to"))
	if !store.ValidName(name) || !store.ValidName(to) {
		http.Error(w, "invalid connection name", http.StatusBadRequest)
		return
	}
	if name == to {
		http.Error(w, "clone target equals source", http.StatusBadRequest)
		return
	}
	conn, err := s.st.Read(name)
	if err != nil {
		http.Error(w, "cannot read "+name, http.StatusBadRequest)
		return
	}
	if _, err := s.st.Read(to); err == nil {
		http.Error(w, to+" already exists", http.StatusConflict)
		return
	}
	if err := s.st.Write(to, conn); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type testResponse struct {
	OK    bool   `json:"ok"`
	Role  string `json:"role,omitempty"`
	Error string `json:"error,omitempty"`
}

func (s *Server) handleTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !store.ValidName(name) {
		writeJSON(w, http.StatusBadRequest, testResponse{Error: "invalid connection name"})
		return
	}
	conn, err := app.Open(r.Context(), s.st, name, s.log)
	if err != nil {
		writeJSON(w, http.StatusOK, testResponse{Error: err.Error()})
		return
	}
	defer conn.Close()
	if err := conn.Test(r.Context()); err != nil {
		writeJSON(w, http.StatusOK, testResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, testResponse{OK: true, Role: conn.Role})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleGitignore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, ok := s.st.GitStatus()
	if !ok {
		http.Error(w, "not inside a git repository", http.StatusBadRequest)
		return
	}
	if err := store.AppendGitignore(st.TopLevel, st.RelPath); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) render(w http.ResponseWriter, status int, tmpl string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.tpl.ExecuteTemplate(w, tmpl, data); err != nil {
		return
	}
}

func relTime(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("2006-01-02")
	}
}

// NormalizeAddr accepts a bare port, localhost, ::1, or a 127.0.0.0/8 literal.
func NormalizeAddr(addr string) (string, error) {
	if addr == "" {
		return "127.0.0.1:0", nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if p, perr := strconv.Atoi(addr); perr == nil && p >= 0 && p <= 65535 {
			return "127.0.0.1:" + addr, nil
		}
		return "", fmt.Errorf("invalid --addr %q: use host:port or a port", addr)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return "", fmt.Errorf("invalid port in --addr %q", addr)
	}
	if strings.EqualFold(host, "localhost") {
		ips, err := net.LookupHost(host)
		if err != nil {
			return "", fmt.Errorf("resolve localhost: %w", err)
		}
		for _, s := range ips {
			ip := net.ParseIP(s)
			if ip == nil || !ip.IsLoopback() {
				return "", fmt.Errorf("localhost resolves to non-loopback %s", s)
			}
		}
		return addr, nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", fmt.Errorf("--addr host %q is not an IP address or localhost", host)
	}
	if !ip.IsLoopback() {
		return "", fmt.Errorf("--addr %q is not loopback; the UI refuses non-local access", addr)
	}
	return addr, nil
}

// Run binds the UI to a loopback address, prints the token URL, and serves.
func (s *Server) Run(addr string, openBrowser bool) error {
	norm, err := NormalizeAddr(addr)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", norm)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		_ = ln.Close()
		return fmt.Errorf("refusing to serve on non-loopback address %s", ln.Addr())
	}
	u := "http://" + ln.Addr().String() + "/?t=" + s.token
	fmt.Fprintln(os.Stderr, u)
	if openBrowser {
		go openInBrowser(u)
	}
	return http.Serve(ln, s.Handler())
}

func openInBrowser(u string) {
	for _, bin := range []string{"xdg-open", "open"} {
		if _, err := exec.LookPath(bin); err == nil {
			_ = exec.Command(bin, u).Start()
			return
		}
	}
}
