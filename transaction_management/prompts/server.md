# Prompt: Tests for `server`

Read [generate_test_cases.md](generate_test_cases.md) first; its rules apply. This file narrows them to one package.

**Package directory:** `internal/server`

## What to Cover
- `New`: not ready initially; participant and coordinator share the ready flag.
- `Routes`: every endpoint is registered with the right method (405 on wrong method), `/` serves the embedded frontend.
- `health`: 503 with `db:"down"`; 503 not bootstrapped; 503 bootstrapped but not caught up; 200 once ready; JSON fields.
- Not-ready node: user writes refused, `/internal/stops` 503, PREPARE votes NO, while `/internal/log`, `/internal/2pc/status`, commit and abort still answer.
- `retry`: succeeds, retries until success, returns false on context cancel.
- `Run`: waits for bootstrap, recovers pending coordinator entries, catches up, sets ready; returns promptly on cancel.

## Shared Rules
- Write only `*_test.go` files inside the package directory above. Never edit production code, `internal/testutil`, or other packages (other agents are working on them at the same time).
- Extend existing tests; don't rewrite or duplicate them.
- DB tests use `testutil.NewDB(t)` (one fresh database per call, one call per simulated node) and `testutil.GID(site)` for hand-made gids. It skips when `TEST_DB_URL` is unset.
- Simulate peer nodes with `httptest.Server`. Never contact ports 8081-8083 or 5441-5443: that is a live cluster.
- Bound every call that could hang with a context or channel timeout, so a bug fails the test instead of stalling the run. Keep the package's run under about 60 s.
- Assert the behaviour documented in `docs/ddbms.md` and the package docs. If the code disagrees, keep the failing test, say why in its failure message, and report it. Do not weaken the assertion to make it pass.
- Finish with `gofmt -l`, `go vet`, and `go test -race -count=1` on your package, both without `TEST_DB_URL` and with it.
- Report: files written, what is covered, pass/fail/skip counts, and each suspected production bug with file and line.
