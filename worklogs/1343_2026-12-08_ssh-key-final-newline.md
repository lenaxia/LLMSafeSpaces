# Worklog: #2240 — delivered SSH keys are newline-truncated (the fast-path suffix gap)

**Date:** 2026-12-08
**Related:** #2240 (this fix), #1793 (the belt this extends), #2226 (the file-class delivery whose landing surfaced this), the live investigation (paste.thekao.cloud/mike/6dd53b01739f4a3aa3688dc83b8615e2, workspace 08d4585f)

**R1 (review round 1, the AI reviewer's finding):** the same parser-asymmetry class has a second shape — a PEM opened by a LEADING BLANK LINE (`\n-----BEGIN…`). Every line trim-clean, final newline present, no CRLF — the fast path staged it verbatim while C OpenSSH (which requires MARK_BEGIN at offset 0) refused it with the same `error in libcrypto`. The reviewer probed this end-to-end on real keys through the real belt. Fixed with the ENVELOPE rule (BEGIN marker at offset 0 in `structurallyCleanPEMLines`) + a leading-blank strip in the repair join + born-red `TestSSHKey_LeadingBlankLineRepaired` / `TestSSHKey_StructuralCleanRequiresBeginAtOffsetZero`.

**R2 (review round 2):** the envelope rule was half-complete — the fast path refused any non-BEGIN-at-0 prefix, but the repair stripped only BLANK lines, so a stray non-blank paste line before BEGIN staged intact (`repaired=true`, parse gate green because x/crypto's `pem.Decode` skips prelude) while C OpenSSH refused it. Probed by the reviewer on both parser sides. Fixed by generalizing the repair to TRUNCATE the pre-BEGIN region (everything before the first `-----BEGIN ` line — prelude is not key material; parse gate still governs; verbatim fallback keeps never-worse) + born-red `TestSSHKey_PreBeginJunkRepaired` / `TestSSHKey_PreBeginBlankAndJunkTogetherRepaired`.

---

## The defect (observed live)

The workspace's delivered `id_ed25519_github` was a **valid key missing only the trailing `\n`** after `-----END OPENSSH PRIVATE KEY-----`. Every C OpenSSH consumer refused it — `ssh`, `ssh-keygen`, git-over-ssh — with the misleading `error in libcrypto`, while `ssh -T git@github.com` failed publickey. Appending one newline made the identical bytes parse and authenticate. Because the STORED credential is newline-less at the source, every materialize cycle re-delivered the broken shape (reproduced three times in one session: each resync reverted manual repairs).

## Root cause

`normalizeOpenSSHPrivateKey`'s fast path passes stored bytes VERBATIM when `structurallyCleanPEMLines` AND `parsesOrPassphraseProtected` both hold. A newline-less key satisfies both: no line carries edge whitespace, no CRLF (the structural check never looked at the suffix), and **Go's x/crypto parses the bytes fine — C OpenSSH's PEM reader does not**. The #1793 belt comment already names this asymmetry class ("structural detection, not parser detection") for trailing spaces; the missing final newline is the same class, the other direction: a shape Go tolerates and stock OpenSSH rejects. The repair path had the same hole — split/trim/join reproduces the missing suffix when the last line is the END marker (no trailing `""` element to re-emit it).

## The fix

1. **The suffix rule** (`structurallyCleanPEMLines`): the final newline after the END marker is part of the stock round-trip shape — its absence is structural uncleanliness, so the fast path refuses to pass it byte-identical.
2. **The restore** (repair path): after the per-line trim join, append exactly one `\n` when missing. The parse gate still governs what is staged; a trailing newline is formatting, never key material — the belt's never-worse rule is unbroken.
3. **The envelope rule** (R1): the BEGIN marker must sit at offset 0 — a leading blank line is structurally unclean.
4. **The pre-BEGIN truncation** (R2): the repair drops the whole pre-BEGIN region — blank lines and stray paste debris alike — before the join. Prelude is not key material; the parse gate still governs; the verbatim fallback on repair failure keeps never-worse.

Healthy keys (newline present, BEGIN at offset 0) remain staged byte-identical through the fast path — no gratuitous rewrite.

## Born-red pins (verified red against the pre-fix behavior, then green)

- `TestSSHKey_MissingFinalNewlineRepaired` — the live byte-shape (clean key, ONLY the trailing newline stripped) stages with the END marker + exactly one `\n`, parses, and equals the clean PEM.
- `TestSSHKey_TrailingSpacesAndMissingNewlineRepaired` — #1793 and #2240 stacked: per-line trim + suffix restore converge on the original bytes.
- `TestSSHKey_StructuralCleanRequiresFinalNewline` — the helper's suffix rule pinned directly.
- `TestSSHKey_LeadingBlankLineRepaired` / `TestSSHKey_StructuralCleanRequiresBeginAtOffsetZero` — the R1 envelope rule: the lead-blank shape stages repaired to the clean PEM, and the helper refuses a BEGIN marker not at offset 0.

Born-red proof method: `git stash` of the sshkey.go hunks → all three pins FAIL at the pre-fix behaviors (verbatim newline-less staging) → restore → package green.

## Tests run

- `go test ./pkg/agentd/secrets/ -count=1` — green (the full belt suite: every pre-existing #1793/r1/r2 pin unchanged, including verbatim passthrough and the never-worse garbage pin).

## Next steps

- The stored credential for this workspace is still newline-less platform-side; once this ships, the next materialize cycle repairs it in-place and manual repairs stop being reverted.
- The env-class half (pi children never receive spawn-env — `GH_TOKEN`/`AGENTIC_ACTOR_CODER_APPID` unreachable) is documented in the investigation gist and still open.

## Files modified

- `pkg/agentd/secrets/sshkey.go` — the suffix rule + the restore, with the belt-semantics header extended.
- `pkg/agentd/secrets/sshkey_belt_test.go` — the three #2240 pins.
