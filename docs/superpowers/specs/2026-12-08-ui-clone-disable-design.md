# ph ui: clone + disable connections (design)

Date: 2026-12-08 · Status: approved (approach picked in chat)

## Intent and why

Two UI features for connection lists:

1. **Clone** — duplicate an existing connection (same type/URL/fields, secrets
   included) under a new name, from the `ph ui` page.
2. **Disable** — mark a connection disabled so AI agents cannot use it. The
   human keeps it in the UI; the CLI refuses it everywhere.

Why disable exists: `ph` is the AI's data bridge. A disabled connection is an
off-switch that survives restarts and needs no file juggling.

## Goals

- Clone copies the stored connection server-side; secrets never round-trip
  through the browser beyond what the row form already shows.
- Disabled connections are unusable by every CLI path and hidden from the AI's
  `ph --list` view; direct use of a disabled name gets a clear error.
- UI state stays transparent: the row form is the truth, save commits it.

## Non-goals / anti-goals

- No per-command scoping (e.g. "query only"). A disabled connection is fully off.
- No toggle button / `/toggle` endpoint — chosen against: hides state, needs
  read-modify-write in handleSave.
- No decrypt/test restrictions for humans: `ph decrypt` and the UI `test`
  button keep working on disabled connections (they are human operations).

## Chosen approach

- `store.Connection` gains `Disabled bool` (json `disabled,omitempty`).
- Gate in `app.Open`: after read, refused with `connection %q is disabled`.
  One choke point covers query/tables/describe/explain/redis/es.
- `ph --list` skips disabled connections. Direct named use → the Open error.
- UI row form gains a `disabled` checkbox (checked rows: badge "disabled",
  dimmed row). Save commits checked state like any other field.
- UI actions gain `clone`: JS `prompt("clone as", name + "-copy")` → POST
  `/clone` with `name` + `to` → server reads the stored connection and writes
  it to `to` (existing target → 409; unreadable source → 400). Copies verbatim,
  including `Disabled` (human can uncheck after save).

Constraints honored: mutation only via same-origin POST with per-run token
(existing middleware); disabled stays inside the encrypted 0600 file.

## Left to the builder

- Test updates: store roundtrip incl. `Disabled`, Open refusal message,
  `--list` skip, `/clone` happy + duplicate-target + bad-name, UI row rendering.
- SKILL.md / README one-liner about disabled behavior.
