# Prompt: Tests for `fragmentation`

Read [generate_test_cases.md](generate_test_cases.md) first; its rules apply. This file narrows them to one package.

**Package directory:** `internal/ddbms/fragmentation`

## What to Cover (extend the two existing test files; find the gaps first with `go test -cover`)
- `Participants`: every op kind, moves across `s0` in both directions, every validation error.
- `ReadTargets`: all up/down combinations, with and without station code; leaves not probed while C is up.
- `OwningLeaf` byte order, `Sources`, `NodeInsertOffset`, including panics.
- Bootstrap handlers: 403, 400, 500, 200; peer failure midway then successful re-run.
- Metadata: `RequireBootstrapped` caching and invalidation, concurrent access under `-race`.
- The existing integration test isolates by schema; leave it as is.

## Shared Rules
- Write only `*_test.go` files inside the package directory above. Never edit production code, `internal/testutil`, or other packages (other agents are working on them at the same time).
- Extend existing tests; don't rewrite or duplicate them.
- DB tests use `testutil.NewDB(t)` (one fresh database per call, one call per simulated node) and `testutil.GID(site)` for hand-made gids. It skips when `TEST_DB_URL` is unset.
- Simulate peer nodes with `httptest.Server`. Never contact ports 8081-8083 or 5441-5443: that is a live cluster.
- Bound every call that could hang with a context or channel timeout, so a bug fails the test instead of stalling the run. Keep the package's run under about 60 s.
- Assert the behaviour documented in `docs/ddbms.md` and the package docs. If the code disagrees, keep the failing test, say why in its failure message, and report it. Do not weaken the assertion to make it pass.
- Finish with `gofmt -l`, `go vet`, and `go test -race -count=1` on your package, both without `TEST_DB_URL` and with it.
- Report: files written, what is covered, pass/fail/skip counts, and each suspected production bug with file and line.
