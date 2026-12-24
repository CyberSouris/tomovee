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

## Checks before finishing

```sh
gofmt -w <changed go files>
go test ./...
go vet ./...
test -z "$(gofmt -l .)"
```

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
