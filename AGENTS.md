# Notes for coding agents

## DeepSource Go analyzer (runs on every push)

A "Failed" Go run on `app.deepsource.com/gh/CyberSouris/tomovee` blocks the badge
and is reported to the user; check the run's issue list before considering a
change done. These are the checks that have bitten us:

- **CRT-A0004 (empty string test):** write `s == ""`, never `len(s) == 0`, when
  `s` is a `string`. (`len(slice) == 0` is fine.)
- **RVV-B0013 (unused method receiver):** omit the receiver *name* on interface
  implementations that don't use it — `func (*T) Search_movie(...)`. A named
  blank receiver `func (_ *T) ...` is still flagged by DeepSource.
- **GO-R1005 (cyclomatic complexity):** flagged for functions with complexity
  >15, **including `*_test.go`**. Long tests full of `if err != nil {
  t.Fatalf(...) }` blow past it quickly; use `must_no_err(t, err, "step")` from
  `internal/matching/matching_more_test.go` (or an equivalent package-local
  helper) so each setup step costs no branch. Extract setup/assertion helpers
  instead of adding more `if`/`||` decisions to an already long test.
- **GO-W4001 (`filepath.Join`):** don't pass slash-containing literals such as
  `"/xdg/config"` or `"/tmp/data"` as arguments; in tests use
  `filepath.FromSlash("/xdg/config/tomovee/config.yaml")` instead.
- **RVV-B0012 (unused parameter):** name unused handler parameters `_`, e.g.
  `func (s *Server) handle_x_cancel(w http.ResponseWriter, _ *http.Request)`.
- **RVV-B0001 (case-only name collisions):** don't give a private helper the
  same name as an exported method differing only by capitalization (`Run` vs
  `run`, `Run_libraries` vs `run_libraries`); pick a descriptive name instead.
- **RVV-A0002 (`context.Context` first):** put `ctx context.Context` first even
  in package-private helpers and test helpers (`save_file(ctx, t, store, ...)`).

The issues page can lag HEAD by one or more commits (an analysis run from
before the latest commit still lists issues that have since been fixed), so
always verify each occurrence in the working tree before editing.

## DeepSource JavaScript/Cypress analyzer

- **JS-0067 (global scope):** Cypress `.cy.js` specs are scripts, not modules;
  declare polling helpers and shared state *inside* `describe(...)` as `const`
  /`let` rather than at top level.
- **JS-0241 (callbacks):** prefer arrow functions for Cypress hooks (`before(() => { ... })`)
  when the hook doesn't use `this`.
- **JS-0833 (syntax error on `import`/`export`):** false positive. DeepSource's
  JS analyzer is configured for `commonjs`, while `internal/webui/package.json`
  declares `"type": "module"`; `node --check` and `npm run build` pass on all
  flagged files. Don't rewrite ES modules to silence it. The fix is the
  repo-level `.deepsource.toml`, which sets the JavaScript analyzer's
  `module_system` to `es-modules`.

## Checks before finishing

```sh
gofmt -w <changed go files>
go test ./...
go vet ./...
test -z "$(gofmt -l .)"
```

`gofmt -l .` also descends into gitignored `tmp/_gomod` (unformatted vendored
deps); check `gofmt -l cmd internal` for our own code.

CI also runs `golangci-lint` v2.13.2 (`.github/workflows/lint.yaml`); it isn't
installed locally, so don't claim it passed unless you actually ran that version.
`.gitignore` excludes `tmp/` for scratch code — delete scratch programs before
committing anyway.

## Commits in this checkout

Git config enables `commit.gpgsign`, but this machine has no GPG secret key, so
commits must be made with `git -c commit.gpgsign=false commit --no-gpg-sign`
(leave repo config unchanged). HEAD is detached from `origin/main`; don't
assume a commit lands on `main` unless explicitly asked to move a branch.

## Frontend build vs. Cypress

There is no root `package.json`: the frontend lives in `internal/webui`, so
running npm from the repo root creates a stray empty `package-lock.json` —
remove it rather than committing it.

Cypress is intentionally **not** in `internal/webui/package.json` or its
lockfile; `make` (`make frontend`) only runs `cd internal/webui && npm ci &&
npm run build` and must not install or warn about Cypress. `make install-cypress`
installs it on demand for `make e2e` / `make coverage` using
`npm install --no-save --ignore-scripts 'cypress@^16.7.0'` followed by
`npx --no-install cypress install`. `--ignore-scripts` is deliberate: npm
11.16+/12 blocks (or warns about) Cypress's `postinstall`, so the binary is
downloaded explicitly instead. Don't re-add Cypress to the frontend
dependencies or add an `allowScripts` entry to silence the warning.
