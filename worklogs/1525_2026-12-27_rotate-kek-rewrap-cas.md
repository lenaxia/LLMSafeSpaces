# Worklog: rotate-kek re-wrap compare-and-swap (audit L2)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L2 (`test-audit/01-matrix.md` §7.1b) — reproduce, then fix.
**Status:** Complete

---

## Objective

Confirm or refute L2: "`rotate-kek` re-wrap is a blind write with no CAS, so a
concurrent API credential update during a zero-downtime rotation is lost."
If real, reproduce with a failing PG integration test and land the minimal fix.

---

## Work Completed

### Confirmation (code read)

- `cmd/rotate-kek/store.go:166-177` (pre-fix): `UPDATE <table> SET <ct> = $1,
  key_version = $2 WHERE <id> = $3` — no predicate on the value that was read.
- `pkg/secrets/rotation.go:119-190`: the coordinator lists a batch
  (`ListRotationRows`), decrypts `row.Ciphertext` with the old provider,
  re-encrypts, then writes. Nothing ties the write to the listed value.
- `helm/KEK-ROTATION.md:13-15`: the runbook requires the API to be running
  ("zero-downtime"), and `pkg/secrets/pg_credential_store.go:445-460`
  (`UpdateCredential`) rewrites `ciphertext` + `key_version` at any time. So
  the read→write window is reachable in production.

### Reproduction (red)

`cmd/rotate-kek/rotation_cas_integration_test.go`
`TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost`: real Postgres
store + real coordinator; a wrapper runs an API-shaped `UPDATE
provider_credentials` once, right before the first `UpdateRotationRow`. On the
old code the row ended at `key_version=2` decrypting to `sk-stale` — the
user's `sk-fresh` was lost and the coordinator reported `processed=1`.

### Fix (green)

- `RotationStore.UpdateRotationRow` takes the listed ciphertext
  (`oldCiphertext`) and the PG store adds `AND <ct> = $4 … RETURNING 1`; a
  miss returns the new sentinel `secrets.ErrRotationRowChanged` and writes
  nothing.
- The coordinator passes `row.Ciphertext`; a conflict is a per-row failure
  through the existing path (cursor frozen, `Failed++`, error recorded), so
  the CLI exits non-zero and the row — still below the target version — is
  rotated by a plain re-run (asserted by the test's second run).
- Runbook troubleshooting entry for the new error; CHANGELOG entry.

---

## Key Decisions

- **CAS on ciphertext, not on `key_version`/`version`.** `api_keys`,
  `org_sso_configs` and `user_keys` have no value-version column, and an API
  write during the window can keep `key_version` unchanged (the repro does
  exactly that). Every encrypt draws a fresh random AES-GCM nonce, so two
  writes never produce equal ciphertext: equality is a sound "unchanged since
  read" witness for all four tables with one predicate.
- **Conflict = failed row, not silent skip or in-place retry.** Re-listing and
  retrying inside the coordinator would add a loop for a rare race; reporting
  it reuses the existing resume/failed semantics and the operator's documented
  recovery (re-run). Nothing is lost either way.
- **READ COMMITTED is sufficient.** A concurrent `UPDATE` holding the row lock
  makes Postgres re-evaluate the CAS predicate on the newest tuple version
  (EvalPlanQual), so the check and the write are atomic.

---

## Blockers

None.

---

## Tests Run

- Red (pre-fix store + coordinator, test adapted to the old signature):
  `go test -tags integration -run ConcurrentCredentialUpdateNotLost ./cmd/rotate-kek/`
  → FAIL `expected "sk-fresh", actual "sk-stale"`; `key_version` 2; processed 1.
- Green: `go test -tags integration -count=1 ./cmd/rotate-kek/` → ok (local PG 16).
- `go test -count=1 -run Rotat ./pkg/secrets/` → ok.
- `go vet -tags integration ./cmd/rotate-kek/ ./pkg/secrets/` → clean.

---

## Next Steps

- The M4 KeyRotation TLA+ model (separate story) can encode the pre-fix write
  as `NEG_BlindRotateWrite` violating `NoLostUpdate`.

---

## Files Modified

- `cmd/rotate-kek/store.go`
- `cmd/rotate-kek/store_integration_test.go`
- `cmd/rotate-kek/rotation_cas_integration_test.go` (new)
- `pkg/secrets/rotation.go`
- `pkg/secrets/rotation_test.go`
- `helm/KEK-ROTATION.md`
- `CHANGELOG.md`
- `worklogs/1525_2026-12-27_rotate-kek-rewrap-cas.md` (new)
