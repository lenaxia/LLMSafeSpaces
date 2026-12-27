# NNNN — fix: agentd removes stale empty-key credentials at boot (follow-up to #2534)

## Objective

#2534 (merged `91540871`, released v0.44.77) stopped `PushCredentials`
writing `{"type":"key","key":""}` for IRSA-backed providers and, on the
runtime secrets-reload path, deletes any such row for the batch's skipped
providers. It cannot reach a pod whose opencode store already holds the
row and that restarts without a newer batch:

- opencode 2.x keeps credentials in its own SQLite DB on the workspace
  PVC, so the row survives a restart.
- At boot agentd only writes the pre-boot `auth.json`
  (`writeStagedProvidersToAuthStoreW`, which skips empty keys). That file
  is a one-time migration source for 2.x.
- `POST /v1/resync-secrets` returns `not_modified` before
  `applySecretsBatch` when the batch seq is not newer (the W2 apply
  guard, by design), so a resync does not clean up either.

Live on workspace 091fa3f6 after the restart onto the fixed agentd:
`GET /api/credential` still listed an active `amazon-bedrock` key
credential with an empty key, and every turn failed with "Missing auth
credential: value" ("generation produced no content") until it was
deleted by hand (`DELETE /api/credential/amazon-bedrock` → 204).

## §1 Option choice

- **Option A (chosen):** list opencode's credentials and delete key
  credentials whose key is empty.
- **Option B:** record the IRSA-backed slugs when the boot batch is
  materialized and delete exactly those.

A is the safer correct choice:

1. **It filters on the damage itself.** The bad row is identified by its
   stored value (`value.type=="key"` and `value.key==""`, the key field
   present). The delete can never reach a credential with a non-empty
   key. B deletes by slug without seeing the value, so it would remove a
   working credential stored under an IRSA slug.
2. **An empty key credential is never valid for any provider.** For an
   IRSA-backed provider it pre-empts the SigV4 path; for any other
   provider it is an empty bearer token. Since #2534, agentd never writes
   one on either path. Removing one can only move the provider back to
   the path it would have used with no credential.
3. **No batch is needed.** B needs the persisted batch decrypted inside
   the boot sequence (thread 210's assumption) or a new hand-off from the
   materialize step to the boot sequence. A needs only the opencode
   client the pod already has.
4. **It covers every slug the pre-fix push could have damaged**, not
   only those in the current batch (a provider removed from the batch
   since the bad write is still cleaned).

The match is exact. A whitespace key, a key-arm value without a `key`
field, `key: null`, oauth/external values, and values that do not decode
are all left alone.

## §2 The change

- `pkg/agent/opencode/credential_sweep.go` (new):
  - `ListCredentialsV2` reads `GET /api/credential` (`{data:
    [Credential.Entry]}`, openapi-2.4.5). A body that does not decode
    (the 1.x HTML catch-all) or has no `data` array is an error, never an
    empty store.
  - `RemoveEmptyKeyCredentials` lists, then calls `DeleteCredentialV2`
    (404 is success) for each matching entry by its listed id. It
    returns the removed ids. Delete failures are joined and returned
    after every other match was attempted. An id that would need path
    escaping is skipped and reported (agentd writes slug ids). On a
    client not pinned to 2.x it is a no-op with no wire traffic.
- `cmd/workspace-agentd/boot_credential_sweep.go` (new):
  - `startBootCredentialSweep` runs the sweep in a goroutine and returns
    a done channel. A pi workspace starts nothing.
  - The goroutine waits for the process generation latch
    (`agentdServerGeneration`) to read 2.x, then attempts
    list+delete (10s per attempt), retrying every 1s while opencode is in
    its boot window (503s) or a delete fails. The whole sweep is capped
    at 90s.
  - After at least one removal it calls `ReloadLocationV2` (best-effort,
    the same 2.x reload `applySecretsBatch` runs after a credential
    change).
  - Every outcome is logged. None is fatal.
- `cmd/workspace-agentd/main.go`: the sweep starts right after
  `startManagedProcess`. Before `startBootTurnReplay`, the boot sequence
  waits for it at most 5s (`waitBootCredentialSweep`). That way the
  replay's first LLM call normally sees the clean store, and readiness is
  never gated on it.
- `cmd/workspace-agentd/sidecar_mode.go`: the sidecar boot sequence
  starts the same sweep (async, not waited on), right after its
  generation pin starts.
- **The V1 (1.x) arm:** the 1.x server has no credential list or delete
  route, and its live auth store is the `auth.json` file. The merge in
  `writeStagedProvidersToAuthStoreW` now drops existing entries typed
  `api` or `key` whose `key` field is present and empty, and logs each
  drop. This also keeps a stale entry out of the 2.x one-time
  migration. The merge only runs when the batch stages at least one
  provider. An IRSA-only workspace qualifies, because its IRSA provider
  is staged.

## §3 Tests

`cmd/workspace-agentd/boot_credential_sweep_test.go` drives the real
`opencode.Client` against a fake opencode 2.x server (credential list,
delete, location reload). No test touches the AWS credential resolver.

- `TestBootCredentialSweep_RemovesStaleEmptyKeyBedrock` (the born-red
  pin): the fake opencode starts with the live
  `amazon-bedrock {"type":"key","key":""}` row plus `openai` with a real
  key. After the sweep the bedrock row is gone, `openai` survives, the
  only DELETE was for bedrock, and one reload was sent.
- `TestBootCredentialSweep_CleanStoreNoReload`
- `TestBootCredentialSweep_DeleteFailureNotFatal`: DELETE answers 500
  every time. The sweep retries, stops at its bound, and returns. The
  non-empty credential survives.
- `TestBootCredentialSweep_DeleteNotFoundIsSuccess`
- `TestBootCredentialSweep_WaitsForOpencodeUp`: the latch resolves late
  and the first three lists 503. The sweep waits, then removes the row.
- `TestBootCredentialSweep_NotV2SendsNothing`,
  `TestBootCredentialSweep_ContextCancelEnds`,
  `TestWaitBootCredentialSweep_Bounded`,
  `TestStartBootCredentialSweep_PiIsNoOp`
- `TestWriteStagedProvidersToAuthStore_DropsStaleEmptyKeyEntries` (the
  1.x arm): `api`/`key` entries with an empty key are dropped. A real
  key and an oauth entry with an empty `access` survive.

`pkg/agent/opencode/credential_sweep_test.go` pins
`RemoveEmptyKeyCredentials`:

- only exact empty-key key credentials are deleted (a whitespace key, a
  missing key field, oauth, and a real key all survive);
- 404 is success;
- a delete failure continues with the other matches;
- a list failure (HTML body, 503, no `data`) deletes nothing;
- an unsafe id is skipped;
- an unpinned (V1) client sends nothing;
- `isEmptyKeyCredential` truth table.

Born-red, first-hand, as scratch mutations that were reverted and never
committed:

- `isEmptyKeyCredential` forced to `false` (the store is never swept,
  which behaves like the pre-fix boot) →
  `TestBootCredentialSweep_RemovesStaleEmptyKeyBedrock` RED ("the stale
  empty-key amazon-bedrock credential must be gone after boot"). Reverted
  → GREEN.
- the `auth.json` drop loop disabled →
  `TestWriteStagedProvidersToAuthStore_DropsStaleEmptyKeyEntries` RED (3
  assertion failures). Reverted → GREEN.

## §4 Verification

- `gofmt -l` clean on the touched files; `go vet ./cmd/workspace-agentd/
  ./pkg/agent/opencode/` clean.
- `go test -timeout 900s -race -short -count=1 ./cmd/workspace-agentd/...`
  and `./pkg/agent/opencode/...`: results in §5.

## §5 Results

Run locally on this branch (`go test -timeout 900s -race -short -count=1`):

- `./pkg/agent/opencode/...`: `pkg/agent/opencode` ok 26.8s, `filediff`
  ok, `wire` ok.
- `./cmd/workspace-agentd/...`: `cmd/workspace-agentd` ok 683.7s (run
  alongside the pkg suite on a shared host), `faultmatrix` ok 40.7s,
  `sessionstate` ok 43.7s. The new tests add about 2s and use short
  bounds and an in-process fake opencode; none reach the real AWS
  resolver.
- After rebasing onto `origin/main` @ `4e1a7aae9` (post-#2533), the same
  command over both trees: `cmd/workspace-agentd` ok 615.7s,
  `faultmatrix` ok, `sessionstate` ok, `pkg/agent/opencode` ok 26.4s,
  `filediff` ok, `wire` ok.
- `go run ./cmd/repolint`: all checks passed.
