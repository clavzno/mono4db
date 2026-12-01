# Prompt: Tests for `crud`

Read [generate_test_cases.md](generate_test_cases.md) first; its rules apply. This file narrows them to one package.

**Package directory:** `internal/crud`

## What to Cover
- Handlers: all 400 validation paths of create/update/delete/get; `writeError` status mapping (404, 409, 503, 500), including wrapped errors.
- Local queries: get, list ordering, empty non-nil slice, insert, update, delete, `pgx.ErrNoRows`, NULL timestamps.
- Routing (`router.go`) with fake peers: Self answers when ready; forwarding when not ready; `served_by`; C down falls back to leaves; 404 only when every possible holder answered, else 503; station codes needing URL escaping.
- Internal endpoints never forward and answer 503 while not ready.
- End-to-end writes through `NewCoordinator` for create, update, delete with 201/200/404/409 results.

## Out of Scope
Not implemented yet, so do not write tests for it: the `trace` object in responses.

## Shared Rules
- Write only `*_test.go` files inside the package directory above. Never edit production code, `internal/testutil`, or other packages (other agents are working on them at the same time).
- Extend existing tests; don't rewrite or duplicate them.
- DB tests use `testutil.NewDB(t)` (one fresh database per call, one call per simulated node) and `testutil.GID(site)` for hand-made gids. It skips when `TEST_DB_URL` is unset.
- Simulate peer nodes with `httptest.Server`. Never contact ports 8081-8083 or 5441-5443: that is a live cluster.
- Bound every call that could hang with a context or channel timeout, so a bug fails the test instead of stalling the run. Keep the package's run under about 60 s.
- Assert the behaviour documented in `docs/ddbms.md` and the package docs. If the code disagrees, keep the failing test, say why in its failure message, and report it. Do not weaken the assertion to make it pass.
- Finish with `gofmt -l`, `go vet`, and `go test -race -count=1` on your package, both without `TEST_DB_URL` and with it.
- Report: files written, what is covered, pass/fail/skip counts, and each suspected production bug with file and line.
