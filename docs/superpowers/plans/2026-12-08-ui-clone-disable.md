# ph ui clone + disable Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `clone` (duplicate any connection server-side) and `disable` (AI-side off switch) to the `ph` credential UI.

**Architecture:** `Disabled` is a field on the stored connection; the single gate is `app.Open`, which every CLI path and the UI `/test` go through. `--list` omits disabled connections. Clone is a new same-origin POST `/clone` that reads the stored connection and writes it to a new name — secrets never cross the browser.

**Tech Stack:** Go 1.x stdlib only (net/http, html/template, encoding/json); existing test style with `httptest` and table asserts.

**Spec:** `docs/superpowers/specs/2026-12-08-ui-clone-disable-design.md`

## Global Constraints

- Secrets must never appear in error text, log output, or HTML outside the masked row-form inputs (existing tests pin this).
- Mutations are POST with per-run token + same-origin only (existing middleware; `/clone` must use `s.requireToken` chain via `s.Handler()` mux).
- Connection names validated by `store.ValidName` at every new entry point.
- No new dependencies.

## Review Focus

- Disabled connection used by direct command name (`ph query prod "SELECT 1"`) → refusal naming the connection ("disabled"), no partial engine work. (Task 2 test.)
- Disabled connection absent from `ph --list` output, enabled ones unchanged. (Task 3 test.)
- Clone target that already exists → rejected, source untouched. (Task 4 test.)
- Save of an existing row keeps `Disabled` when the form carries it and no other endpoint flips it. (Task 4 test.)
- UI shows disabled state (checkbox checked, badge) and clone button; no secret leaks in cloned-row rendering. (Task 5 test.)

---

### Task 1: `Disabled` field on stored connections

**Files:**
- Modify: `internal/store/store.go` (Connection struct, ~line 59-74)
- Test: `internal/store/store_test.go`

**Interfaces:**
- Produces: `Connection.Disabled bool` with json tag `disabled,omitempty`. Later tasks read and write it via existing `store.Read` / `store.Write` — no signature changes.

- [ ] **Step 1: Write the failing test**

Add to `internal/store/store_test.go`, same style as `TestJSONRoundTripListDelete`:

```go
func TestDisabledRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	st := store.New(dir)
	if err := st.Write("pg", store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db", Disabled: true}); err != nil {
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
```

- [ ] **Step 2: Run test, expect fail**

Run: `go test ./internal/store/ -run TestDisabledRoundTrip -v`
Expected: FAIL (`read = ... Disabled=false` or compile error "unknown field Disabled").

- [ ] **Step 3: Implement**

In `internal/store/store.go`, add to the `Connection` struct after `AllowUnsafe`:

```go
	Disabled    bool   `json:"disabled,omitempty"`
```

(keep same field alignment as neighbors, same gofmt tag column order).

- [ ] **Step 4: Run all store tests**

Run: `go test ./internal/store/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/store.go internal/store/store_test.go
git commit -m "feat(store): disabled flag on connections"
```

### Task 2: `app.Open` refusal is the single gate

**Files:**
- Modify: `internal/app/app.go` (Open, after `st.Read` ~line 36-41)
- Test: `internal/app/app_test.go`

**Interfaces:**
- Consumes: `Connection.Disabled` (Task 1).
- Produces: error text `connection "x" is disabled` for all commands that use `app.Open` (query, tables, describe, explain, redis, es). No signature change.

- [ ] **Step 1: Write the failing test**

Add to `internal/app/app_test.go`:

```go
func TestOpenRefusesDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	st := store.New(dir)
	if err := st.Write("off", store.Connection{Type: store.TypeRedis, URL: "redis://127.0.0.1:1/0", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), st, "off", slog.Default())
	if err == nil || !strings.Contains(err.Error(), `connection "off" is disabled`) {
		t.Fatalf("error = %v, want disabled refusal", err)
	}
}
```

- [ ] **Step 2: Run test, expect fail**

Run: `go test ./internal/app/ -run TestOpenRefusesDisabled -v`
Expected: FAIL (Open currently opens Redis even when disabled; error text differs).

- [ ] **Step 3: Implement**

In `app.Open`, immediately after the successful `st.Read(name)` and before building `out`, add:

```go
	if c.Disabled {
		return nil, fmt.Errorf("connection %q is disabled; enable it in ph ui", name)
	}
```

- [ ] **Step 4: Run all app tests**

Run: `go test ./internal/app/`
Expected: PASS (existing tests use disabled=false implicitly, so unaffected).

- [ ] **Step 5: Commit**

```bash
git add internal/app/app.go internal/app/app_test.go
git commit -m "feat(app): refuse disabled connections at Open"
```

### Task 3: `--list` skip disabled connections

**Files:**
- Modify: `cmd/pinhole/main.go` (listConnections ~line 106-121)
- Test: `cmd/pinhole/main_test.go`

**Interfaces:**
- Consumes: `Connection.Disabled` (Task 1).
- Produces: `--list` output still exactly `name\ttype\n` per enabled connection; disabled connections produce no row.

- [ ] **Step 1: Write the failing test**

Add to `cmd/pinhole/main_test.go`, mirroring `TestList`:

```go
func TestListSkipsDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "connections")
	t.Setenv("PH_CONNECTIONS_DIR", dir)
	st := store.New(dir)
	if err := st.Write("api", store.Connection{Type: store.TypePostgres, URL: "postgres://u:p@127.0.0.1:1/db"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("off", store.Connection{Type: store.TypeRedis, URL: "redis://127.0.0.1:1/0", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--list"}, &out, &errb, testLog()); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errb.String())
	}
	if out.String() != "api\tpostgres\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}
```

- [ ] **Step 2: Run test, expect fail**

Run: `go test ./cmd/pinhole/ -run TestListSkipsDisabled -v`
Expected: FAIL (output includes `off\tredis`).

- [ ] **Step 3: Implement**

In `listConnections`, inside the loop right after the successful `st.Read(name)`, add:

```go
		if c.Disabled {
			continue
		}
```

- [ ] **Step 4: Run package tests**

Run: `go test ./cmd/pinhole/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/pinhole/main.go cmd/pinhole/main_test.go
git commit -m "feat(cli): --list omits disabled connections"
```

### Task 4: UI server — `/clone` endpoint and `disabled` in save/list

**Files:**
- Modify: `internal/ui/ui.go` (connectionRow ~line 110, handleSave ~line 248, new handleClone, Handler mux ~line 60)
- Test: `internal/ui/ui_test.go`

**Interfaces:**
- Consumes: `Connection.Disabled` (Task 1).
- Produces: `POST /clone` (form fields `name`, `to`) — 303 redirect on success; `connectionRow.Disabled bool` consumed by the template (Task 5); `handleSave` now stores `disabled` checkbox value.

- [ ] **Step 1: Write the failing tests**

Add to `internal/ui/ui_test.go`:

```go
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
	if rec := postForm(h, "/clone?t=testtoken", url.Values{"name": {"api"}, "to": {"api-copy"}}); rec.Code != http.StatusOK {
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
```

- [ ] **Step 2: Run tests, expect fail**

Run: `go test ./internal/ui/ -run 'TestSaveDisabledCheckbox|TestClone' -v`
Expected: FAIL (404 from missing `/clone`; `Disabled=false` after save).

- [ ] **Step 3: Implement in `internal/ui/ui.go`**

a) `connectionRow` gains `Disabled bool` (after `AllowUnsafe`); `handleList` row literal gains `Disabled: conn.Disabled`.

b) In `handleSave`, the `conn` struct literal gains:

```go
		Disabled:    r.PostFormValue("disabled") != "",
```

c) Register `mux.HandleFunc("/clone", s.handleClone)` in `Handler()` next to `/delete`.

d) New handler:

```go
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
```

- [ ] **Step 4: Run package tests**

Run: `go test ./internal/ui/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ui/ui.go internal/ui/ui_test.go
git commit -m "feat(ui): /clone endpoint and disabled in save + list"
```

### Task 5: UI page — disabled checkbox, badge, clone button

**Files:**
- Modify: `internal/ui/ui.html`
- Test: `internal/ui/ui_test.go`

**Interfaces:**
- Consumes: `connectionRow.Disabled` (Task 4), `POST /clone` (Task 4), `fetch('/test...')` pattern for the clone JS.

- [ ] **Step 1: Write the failing test**

Add to `internal/ui/ui_test.go`:

```go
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
	prodIdx := strings.Index(body, "f-prod")
	apiIdx := strings.Index(body, "f-api")
	if prodIdx < 0 || apiIdx < 0 {
		t.Fatalf("rows missing: %s", body)
	}
	prod := body[prodIdx:apiIdx]
	if !strings.Contains(prod, `name="disabled" checked`) {
		t.Fatalf("prod disabled checkbox not checked: %s", prod)
	}
	if strings.Contains(prod, `name="disabled" checked`) && !strings.Contains(prod, "is-disabled") {
		t.Fatalf("prod row not dimmed: %s", prod)
	}
	if !strings.Contains(body, "cloneConn") || !strings.Contains(body, `formaction="/clone`) {
		t.Fatal("clone control missing")
	}
}
```

- [ ] **Step 2: Run test, expect fail**

Run: `go test ./internal/ui/ -run TestPageShowsDisabledAndClone -v`
Expected: FAIL (checkbox and clone control absent).

- [ ] **Step 3: Implement in `internal/ui/ui.html`**

a) Row open tag (`{{range .Rows}}` block) becomes:

```html
      <tr class="connect{{if .Disabled}} is-disabled{{end}}">
```

b) Target cell gets a badge when disabled (keep `else` branch order: disabled beats plain target but `{{if .Badge}}` stays first):

```html
          {{if .Badge}}<span class="badge">{{.Badge}}</span>{{else if .Disabled}}<span class="badge off">disabled</span>{{else}}<span class="target" title="{{.Target}}">{{.Target}}</span>{{end}}
```

c) Actions cell gains, before the test button:

```html
            <label class="chkai" title="AI cannot use {{.Name}} while checked">
              <input form="f-{{.Name}}" type="checkbox" name="disabled" {{if .Disabled}}checked{{end}}>ai off
            </label>
            <button class="iconbtn" type="button" onclick="cloneConn('{{.Name}}')" title="Clone {{.Name}}">clone</button>
```

d) CSS additions after the `.badge` rule:

```css
  .badge.off { background: rgba(223,142,29,.12); color: var(--yellow); }
  tr.is-disabled { opacity: .55; }
  .chkai { display: inline-flex; align-items: center; gap: .2rem; font-family: var(--mono); font-size: .62rem;
    letter-spacing: .05em; text-transform: uppercase; color: var(--subtext0); cursor: pointer; }
  .chkai input { margin: 0; accent-color: var(--yellow); }
```

e) JS after `testConn`, same token variable:

```js
async function cloneConn(name) {
  const to = prompt('Clone ' + name + ' as:', name + '-copy');
  if (to === null) return;
  const res = await fetch('/clone?t=' + encodeURIComponent(token), {
    method: 'POST',
    headers: {'Content-Type': 'application/x-www-form-urlencoded'},
    body: new URLSearchParams({name, to: to.trim()})
  });
  if (res.ok) { location.reload(); return; }
  alert('clone failed: ' + ((await res.text()).trim() || res.status));
}
```

- [ ] **Step 4: Run all ui tests + gofmt**

Run: `gofmt -l ./internal ./cmd && go test ./internal/ui/`
Expected: no gofmt output, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ui/ui.html internal/ui/ui_test.go
git commit -m "feat(ui): disabled checkbox, badge, clone button"
```

### Task 6: Docs + full gate

**Files:**
- Modify: `SKILL.md` (Rules section)
- Modify: `README.md` (options/config section, if it documents `--list`)
- Test: full suite

**Interfaces:**
- Consumes: all prior tasks.

- [ ] **Step 1: One-line doc updates**

In `SKILL.md`, under Rules, after rule 3 add:

```md
5. Disabled connections are off: they are omitted from `--list` and every
   engine command refuses them ("connection X is disabled"). The human
   re-enables them in `ph ui`.
```

(renumber the existing rule 4/5 if they exist below the insert point). Same single sentence in `README.md` wherever connection options are listed ("set `disabled` in the UI to make a connection unusable by the CLI").

- [ ] **Step 2: Full verification**

Run: `gofmt -l ./internal ./cmd && go vet ./... && go test ./...`
Expected: no gofmt output, vet clean, all packages PASS.

- [ ] **Step 3: Manual smoke (no secrets)**

```bash
cd /tmp/opencode && mkdir -p ph-smoke/connections && cd ph-smoke
PH_CONNECTIONS_DIR=connections /home/developer/personal/pinhole/bin/ph --list
```

Run `ph ui` briefly with `PH_CONNECTIONS_DIR`, save a connection, tick "ai off", save, `ph --list` shows nothing; untick; `--list` shows it; `clone` button creates `-copy`. Stop the server, remove `/tmp/opencode/ph-smoke`.

- [ ] **Step 4: Commit**

```bash
git add SKILL.md README.md
git commit -m "docs(skill): disabled connections omit from --list and refuse commands"
```

## Self-review notes

- Spec coverage: store field (T1), Open gate (T2), `--list` skip (T3), /clone + save checkbox (T4), UI state + button (T5), docs (T6). Decrypt and UI `/test` intentionally untouched (design: human operations).
- `handleTest` uses `app.Open`, so a disabled row's test returns the refusal — accepted design consequence, error text says "disabled".
- Clone copies `Disabled` verbatim (design decision); human unchecks after if wanted.
- Legacy `.dsn` connections read as `Disabled=false`; disable requires a JSON save via the UI, which converts them (existing behavior of any UI save).
