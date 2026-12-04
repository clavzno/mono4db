# Prompt: Tests for Concurrent Reads Across Two or More Nodes

Read `transaction_management/prompts/generate_test_cases.md` first; its rules apply. This prompt narrows them to **Step 3, Case #1** ("Concurrent transactions in two or more nodes are reading the same data item", also labeled **R1** in `transaction_management/docs/ddbms.md` and `transaction_management/docs/test_cases.md`).

**Working directory:** `transaction_management/`
**Package directory:** `transaction_management/internal/server`

## Inputs

Before writing any tests, read:

1. `transaction_management/prompts/generate_test_cases.md`
2. `transaction_management/docs/ddbms.md` (specifically *Horizontal Fragmentation*, *Replication and Availability*, *Concurrency Control*, *Behavior in the Step 3 Cases*, and *Test Script* — Case R1)
3. `transaction_management/docs/test_cases.md` (Case R1)
4. `transaction_management/db/schema.sql`
5. Existing tests and helpers in `transaction_management/internal/server` and `transaction_management/internal/crud` so you match conventions and avoid duplication.

## What to Cover

Write focused, idiomatic Go tests (in a dedicated `*_test.go` file inside `internal/server`, e.g., `concurrent_reads_test.go`) that verify **Case #1: Concurrent transactions in two or more nodes are reading the same data item**:

1. **Full 3-Node Concurrent Reads of the Same Row (`GET /api/stops/:stop_id`, DB-backed):**
   - Spin up all three nodes (`C` = `site1`, `A` = `site2`, `B` = `site3`) as in-process `httptest.Server` instances wired with real `server.New` / `Routes`, each backed by its own isolated PostgreSQL database via `testutil.NewDB(t)`.
   - Bootstrap/seed the three databases consistently with a known split `s0` and `id_base`:
     - Row `r_A` (`station_code < s0` under byte order / `COLLATE "C"`) present on `C` and `A`.
     - Row `r_B` (`station_code >= s0` under byte order / `COLLATE "C"`) present on `C` and `B`.
   - Launch concurrent `GET /api/stops/:stop_id` requests for `r_A` across `A`, `B`, and `C` simultaneously (using a start barrier channel so requests truly overlap; test both 1 reader per node and a burst of multiple concurrent readers per node).
   - Assert:
     - Every request returns `200 OK` with identical row contents (`stop_id`, `rdt_id`, `station_code`, `arrival_time`, `departure_time`).
     - Routing (`served_by`) matches `docs/ddbms.md` and `docs/test_cases.md` (R1): for `r_A`, `A` serves locally (`site2`) while `B` and `C` are served by `C` (`site1`).
     - Repeat symmetrically for `r_B`: `B` serves locally (`site3`) while `A` and `C` are served by `C` (`site1`).
     - Non-blocking behavior: reads take no locks and all concurrent requests complete well within a tight bounded timeout.
     - Post-condition consistency check: `R_A ∩ R_B = ∅`, `R_A ∪ R_B = R_C`, row values are unchanged, `pg_prepared_xacts` count is `0`, and `replication_log` count is `0` on all three databases.

2. **Concurrent Station Reads (`GET /api/stops?station_code=:code`, DB-backed):**
   - Issue concurrent reads for the same `station_code` across `A`, `B`, and `C` simultaneously.
   - Verify identical ordered row sets, correct `served_by` per `R(q)`, and no blocking.

3. **Concurrent Reads Under Node Unavailability (`R(q)` fallback, DB-backed):**
   - With `C` unavailable (not ready / returning `503` or unreachable), issue concurrent reads for `r_A` at `A` and `B`; verify both return `200 OK` with identical data and `served_by == site2` without blocking.
   - With `A` unavailable, issue concurrent reads for `r_A` at `B` and `C`; verify both return `200 OK` with identical data and `served_by == site1` without blocking.

4. **Offline / No-DB Concurrent Read Routing Test:**
   - Ensure there is at least one test (using fake `httptest.Server` peers and no PostgreSQL dependency, or verifying graceful skipping) so `go test -race -count=1 ./internal/server` exercises concurrent read behavior cleanly even when `TEST_DB_URL` is unset.

## Out of Scope

- Concurrent writes or write-plus-read overlap (Cases #2 and #3).
- Response `trace` fields if not yet implemented in production code.

## Shared Rules

- Write only `*_test.go` files inside `transaction_management/internal/server`. Never edit production code, `internal/testutil`, or other packages.
- Extend existing tests (or add a new `*_test.go` file); don't rewrite or duplicate existing tests.
- DB tests use `testutil.NewDB(t)` (one fresh database per call, one call per simulated node) and `testutil.GID(site)` if needed. It skips when `TEST_DB_URL` is unset.
- Simulate peer nodes with `httptest.Server`. Never contact ports 8081-8083 or 5441-5443: that is a live cluster.
- Bound every call that could hang with a context or channel timeout, so a bug fails the test instead of stalling the run. Keep the package's run under about 60 s.
- Assert the behaviour documented in `docs/ddbms.md` and the package docs. If the code disagrees, keep the failing test, say why in its failure message, and report it. Do not weaken the assertion to make it pass.
- Finish with `gofmt -l`, `go vet`, and `go test -race -count=1` on `./internal/server` (from `transaction_management/`), both without `TEST_DB_URL` and with it (if available).
- Report: files written, what is covered, pass/fail/skip counts, and each suspected production bug with file and line.
