// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint_test

// The second 2026-12-14 v0.44.47 leg (run 49390556829): after the tag was
// deleted and re-pushed for a lint re-run, the GitHub Release creation
// 422'd with `Validation Failed` — and the manual API call had to complete
// the release. The #1918 re-run guard (probe `gh release view` → edit, else
// create) is not idempotent across the delete-and-re-tag flow: `gh release
// view` resolves the /releases/tags/{tag} endpoint, which matches NEITHER
// a DRAFT release carrying the same tag_name (drafts are not published, so
// the endpoint 404s while POST /releases still 422s on the tag_name
// collision) NOR a release object that outlived its deleted tag. Every
// view-based probe says "missing", the create 422s, and pre-fix the step
// dies bare.
//
// The contract (lookup-then-create-or-update): the authoritative lookup is
// the REST release LIST (`gh api repos/$GITHUB_REPOSITORY/releases`,
// drafts included) matched on tag_name; an existing release is completed in
// place (edit; a DRAFT is also published — this workflow never creates
// drafts deliberately, a draft with our tag is leftover state from a
// partial attempt); a create failure is classified — if the release exists
// NOW the update path recovers, otherwise the failure is LOUD with the
// post-re-tag remediation text instead of a bare 422.
//
// This EXECUTES the real create step's run block from release.yml against
// a stubbed gh (same discipline as release_npm_preflight_script_test.go):
// the stub pins the `gh api --paginate ... --jq '... select(.tag_name =='`
// lookup shape and replays each release-state machine per $RETAG_CASE.
// Born-red against the pre-fix script, which exits 1 with the raw 422 and
// no remediation on the post-re-tag case.
//
// Review round 0 (PR #2373) added two born-red legs to the same pin:
//   - edit-fails: a failing `gh release edit` (transient 5xx, secondary
//     rate limit) must NOT be swallowed into a green step — the exact
//     v0.44.47 incomplete-release state, silent instead of bare. Both
//     update-path call sites are exercised (the probe-first path and the
//     post-create-recovery path).
//   - old-tag-beyond-page1: the release LIST lookup must --paginate — a
//     repo with >100 releases (this one) has old tags beyond page 1, and
//     the workflow_dispatch re-release flow targets exactly those; a
//     page-1-capped lookup misses, the create 422s, and the bare error
//     misdiagnoses "NO release present".

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseWorkflow_CreateReleasePostReTagIdempotent(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH; skipping create-release behavior check")
	}
	wf := parseReleaseWorkflow(t)
	cr, ok := wf.Jobs["create-release"]
	if !ok {
		t.Fatalf("release.yml has no create-release job — moved? extend the pin, do not skip it")
	}
	script := ""
	for _, s := range cr.Steps {
		if strings.Contains(s.Run, "gh release create") {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatalf("create-release has no step running `gh release create` — the release step moved? extend the pin, do not skip it")
	}
	// Structural legs (born-red pre-fix): the drafts-inclusive REST list
	// lookup and the draft-completion path must exist in the run block —
	// the view-only probe cannot see drafts and the bare create 422s.
	if !strings.Contains(script, `gh api --paginate "repos/${GITHUB_REPOSITORY}/releases`) {
		t.Errorf("create step has no REST release-list lookup (`gh api --paginate \"repos/${GITHUB_REPOSITORY}/releases\"`) — the view-only probe cannot see a DRAFT release with the same tag_name, so the post-re-tag create 422s bare (v0.44.47 run 49390556829); without --paginate a >100-release repo misses old tags (review round 0)")
	}
	if !strings.Contains(script, `gh api --paginate "repos/${GITHUB_REPOSITORY}/releases`) {
		t.Errorf("create step's release-list lookup lacks --paginate — a repo with >100 releases has old tags beyond page 1 and the workflow_dispatch re-release flow targets exactly those; the lookup misses, the create 422s, and the bare error misdiagnoses \"NO release present\" (review round 0, release-list-page1-cap)")
	}
	if !strings.Contains(script, "--draft=false") {
		t.Errorf("create step has no draft-completion path (`gh release edit --draft=false`) — a leftover draft with the same tag_name blocks the create (422 already_exists) forever, and the manual-API-completion the v0.44.47 incident needed stays manual")
	}

	stubGh := `#!/usr/bin/env bash
# Test stub: pins the invocation shapes, plays the release registry per $RETAG_CASE.
# STATE_DIR is where the stub records invocations and the create-race flag.
set -u
mode="$1"; shift
record() { printf '%s\n' "$*" >> "${STATE_DIR}/calls.log"; }
case "$mode" in
  api)
    # --paginate is REQUIRED: a repo with >100 releases (this one, ~194)
    # has old tags beyond page 1, and the workflow_dispatch re-release
    # flow targets exactly those (review round 0, release-list-page1-cap).
    [ "$1" = "--paginate" ] || { echo "stub gh: api list lacks --paginate (page-1-capped lookup misdiagnoses old-tag releases as absent)" >&2; exit 64; }
    shift
    url="$1"; shift
    [ "$1" = "--jq" ] || { echo "stub gh: api wants --jq, got: $*" >&2; exit 64; }
    filter="$2"
    printf '%s' "$filter" | grep -q 'select(.tag_name ==' || { echo "stub gh: --jq filter respelled from the canonical tag_name lookup: $filter" >&2; exit 64; }
    printf '%s' "$url" | grep -q '/releases' || { echo "stub gh: api url is not the release list: $url" >&2; exit 64; }
    # The canned JSON is played through REAL jq with the script's own
    # filter — the filter spelling is exercised end-to-end, exactly as
    # the runner will run it. --paginate makes gh loop this invocation:
    # a page counter plays the paged registry per case.
    PAGE=$(( $(cat "${STATE_DIR}/page.count" 2>/dev/null || echo 0) + 1 ))
    echo "$PAGE" > "${STATE_DIR}/page.count"
    case "${RETAG_CASE:-}" in
      post-re-tag-422-draft)
        # A draft with tag_name v0.44.47 exists: the LIST sees it (the
        # whole point), the tags/{tag} view lookup below must NOT.
        canned='[{"id": 123456, "tag_name": "v0.44.47", "draft": true, "name": "v0.44.47"}]' ;;
      rerun-exists|edit-fails-probe)
        # The #1918 same-tag re-run: a PUBLISHED release with the tag —
        # visible to both the list lookup and the view probe.
        canned='[{"id": 123456, "tag_name": "v0.44.47", "draft": false, "name": "v0.44.47"}]' ;;
      create-race-422|edit-fails-recovery)
        # List empty until the create was attempted, then a published
        # release appears — the create lost a race and must recover.
        if [ -f "${STATE_DIR}/create_attempted" ]; then
          canned='[{"id": 123456, "tag_name": "v0.44.47", "draft": false, "name": "v0.44.47"}]'
        else
          canned='[]'
        fi ;;
      old-tag-beyond-page1)
        # Page 1: 100 filler releases (gh keeps paging only while a page
        # is full); page 2: OUR old tag; page 3+: empty (paging stops).
        if [ "$PAGE" -eq 1 ]; then
          canned=$(jq -cn '[range(0;100) | {id: ., tag_name: ("v0.0.\(.)-filler"), draft: false}]')
        elif [ "$PAGE" -eq 2 ]; then
          canned='[{"id": 654321, "tag_name": "v0.44.47", "draft": false, "name": "v0.44.47"}]'
        else
          canned='[]'
        fi ;;
      fresh-create-ok|hard-fail-404)
        canned='[]' ;;
      *) echo "stub gh: unknown RETAG_CASE '$RETAG_CASE'" >&2; exit 64 ;;
    esac
    printf '%s' "$canned" | jq -r "$filter" ;;
  release)
    sub="$1"; shift
    case "$sub" in
      view)
        record "view $*"
        case "${RETAG_CASE:-}" in
          rerun-exists) exit 0 ;; # published release visible to the tags/{tag} lookup
          *) exit 1 ;;            # drafts + fresh state: the view lookup misses (the bug)
        esac ;;
      edit)
        record "edit $*"
        printf '%s\n' "edit: $*" >> "${STATE_DIR}/edit.args"
        # edit-fails-*: the completion edit fails (transient 5xx) — the
        # caller must NOT swallow it into a green step (review round 0,
        # retag-edit-failure-swallowed).
        case "${RETAG_CASE:-}" in
          edit-fails-probe|edit-fails-recovery)
            echo "gh: HTTP 502: Bad Gateway (transient API failure editing v0.44.47)" >&2
            exit 1 ;;
          *) exit 0 ;;
        esac ;;
      create)
        record "create $*"
        printf '%s\n' "create $*" >> "${STATE_DIR}/create.args"
        touch "${STATE_DIR}/create_attempted"
        case "${RETAG_CASE:-}" in
          post-re-tag-422-draft)
            echo "gh: HTTP 422: Validation Failed (release with tag v0.44.47 already exists)" >&2
            exit 1 ;;
          create-race-422|edit-fails-recovery)
            echo "gh: HTTP 422: Validation Failed (release with tag v0.44.47 already exists)" >&2
            exit 1 ;;
          old-tag-beyond-page1)
            echo "gh: HTTP 422: Validation Failed (release with tag v0.44.47 already exists)" >&2
            exit 1 ;;
          fresh-create-ok) exit 0 ;;
          hard-fail-404)
            echo "gh: HTTP 404: Not Found (no git tag exists for v0.44.47)" >&2
            exit 1 ;;
          *) echo "stub gh: unknown RETAG_CASE '$RETAG_CASE'" >&2; exit 64 ;;
        esac ;;
      *) echo "stub gh: unexpected release subcommand: $sub" >&2; exit 64 ;;
    esac ;;
  *) echo "stub gh: unexpected mode: $mode" >&2; exit 64 ;;
esac
`

	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// release-notes.md is produced by the preceding extraction step; the
	// create step's script `cat`s it into the release body.
	if err := os.WriteFile(filepath.Join(dir, "release-notes.md"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(stubGh), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		caseEnv    string
		wantExit   int // 0 or any non-zero
		wantOut    []string
		notWantOut []string
		wantEdit   []string // substrings required in the recorded edit invocation
	}{
		{
			// THE evidence case: simulated post-re-tag 422. A draft with
			// the same tag_name is invisible to the view probe; the create
			// 422s (Validation Failed); the step must classify, find the
			// draft via the list lookup, complete it (edit + publish), and
			// narrate the recovery LOUDLY. Pre-fix: bare 422, exit 1.
			name:     "post-re-tag 422 over an invisible draft recovers via update path",
			caseEnv:  "post-re-tag-422-draft",
			wantExit: 0,
			wantOut: []string{
				"::warning::",
				"DRAFT",
				"422",
				"Validation Failed",
			},
			wantEdit: []string{"--draft=false", "--notes-file"},
		},
		{
			// The #1918 same-tag re-run (published release visible to the
			// view probe): notes updated in place, exit 0 — existing
			// contract preserved through the extension.
			name:     "same-tag re-run still takes the edit-in-place path",
			caseEnv:  "rerun-exists",
			wantExit: 0,
			wantOut:  []string{"already exists", "updating notes in place"},
			wantEdit: []string{"--notes-file"},
		},
		{
			// Fresh cut: no release anywhere, create succeeds.
			name:     "fresh create on a never-released tag stays a create",
			caseEnv:  "fresh-create-ok",
			wantExit: 0,
			wantOut:  []string{"created"},
		},
		{
			// Create 422s but the release exists NOW (the race, or a draft
			// the view probe missed): recover through the update path —
			// never die bare with the 422.
			name:     "create-lost-race 422 recovers instead of dying bare",
			caseEnv:  "create-race-422",
			wantExit: 0,
			wantOut: []string{
				"::warning::",
				"422",
			},
			wantEdit: []string{"--notes-file"},
		},
		{
			// Review round 0 (retag-edit-failure-swallowed): a failing
			// completion edit must NOT be swallowed into a green step — the
			// exact v0.44.47 incomplete-release state, now silent. Call site
			// 1: the probe-first path (release found, edit 502s).
			name:     "failing completion edit is loud on the probe-first path",
			caseEnv:  "edit-fails-probe",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"edit",
				"re-run",
			},
			notWantOut: []string{"Release v0.44.47 created."},
			wantEdit:   []string{"--notes-file"},
		},
		{
			// Same swallow-guard on call site 2: create 422s, recovery finds
			// the release, and THAT edit fails — loud, non-zero, never green.
			name:     "failing completion edit is loud on the post-create recovery path",
			caseEnv:  "edit-fails-recovery",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"re-run",
			},
			wantEdit: []string{"--notes-file"},
		},
		{
			// Review round 0 (release-list-page1-cap): the old tag sits
			// beyond page 1 of the release list (the workflow_dispatch
			// re-release flow targets exactly those) — --paginate must find
			// it and take the update path. Pre-fix (page-1-capped): the
			// lookup misses, the create 422s, loud misdiagnosis, exit 1.
			name:     "old tag beyond release-list page 1 is found via --paginate",
			caseEnv:  "old-tag-beyond-page1",
			wantExit: 0,
			wantOut: []string{
				"already exists",
				"updating notes in place",
			},
			wantEdit: []string{"--notes-file"},
		},
		{
			// Genuinely unrecoverable (tag gone from the remote): exit
			// non-zero but LOUD — the post-re-tag remediation text names
			// the tag-state check and the re-run. Pre-fix: exit 1 with the
			// raw 404 and no remediation.
			name:     "unrecoverable create failure is loud with post-re-tag remediation",
			caseEnv:  "hard-fail-404",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"post-re-tag",
				"git ls-remote",
				"re-run",
			},
			notWantOut: []string{"Release created"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			cmd := exec.Command("bash", "-c", script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"RETAG_CASE="+tc.caseEnv,
				"STATE_DIR="+stateDir,
				"GITHUB_REPOSITORY=lenaxia/llmsafespaces",
				"VERSION=0.44.47",
				"GH_TOKEN=stub-token",
			)
			out, err := cmd.CombinedOutput()
			got := string(out)
			exit := 0
			if ee, ok := err.(*exec.ExitError); ok {
				exit = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("bash failed to run: %v", err)
			}
			if tc.wantExit == 0 && exit != 0 {
				t.Errorf("case %s: exit %d, want 0 (idempotent recovery)\noutput:\n%s", tc.caseEnv, exit, got)
			}
			if tc.wantExit != 0 && exit == 0 {
				t.Errorf("case %s: exit 0, want non-zero (an unrecoverable create failure must not fake success)\noutput:\n%s", tc.caseEnv, got)
			}
			for _, w := range tc.wantOut {
				if !strings.Contains(got, w) {
					t.Errorf("case %s: output missing %q — the loud narrative is the contract (v0.44.47 bare-422 class)\noutput:\n%s", tc.caseEnv, w, got)
				}
			}
			for _, w := range tc.notWantOut {
				if strings.Contains(got, w) {
					t.Errorf("case %s: output must not contain %q\noutput:\n%s", tc.caseEnv, w, got)
				}
			}
			if len(tc.wantEdit) > 0 {
				editArgs, err := os.ReadFile(filepath.Join(stateDir, "edit.args"))
				if err != nil {
					t.Errorf("case %s: no `gh release edit` invocation recorded — the update path never ran\noutput:\n%s", tc.caseEnv, got)
				} else {
					for _, w := range tc.wantEdit {
						if !strings.Contains(string(editArgs), w) {
							t.Errorf("case %s: edit invocation missing %q (got: %s)", tc.caseEnv, w, string(editArgs))
						}
					}
				}
			}
		})
	}
}
