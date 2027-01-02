# 2026-12-25 — the workspace kebab's version badge reads the workspace's harness (#2501)

Lane: issue #2501 (the owner-reported "the kebab menu's version badge hardcodes 'opencode' — pi workspaces show the wrong harness name") · worktree `/workspace/wt-kebab` · branch `fix/2501-kebab-harness-badge` off origin/main @ 1f2bb869c · 2026-12-25

## The defect (found — TWO kebab surfaces carry the hardcode)

The charter's site — `frontend/src/components/layout/Sidebar.tsx` (the `WorkspaceGroup` kebab's `versionFooter`, was line 517):

```tsx
...(workspace.agentVersion ? [`opencode v${workspace.agentVersion}`] : []),
```

And, found first-hand in this lane's scope grep — the SAME shape on the SECOND kebab surface, `frontend/src/pages/ChatPage.tsx:1448` (the chat view's header kebab footer):

```tsx
...(status?.agentHealth?.agentVersion ? [`opencode v${status.agentHealth.agentVersion}`] : []),
```

Both version badges **hardcode the "opencode" harness name** regardless of the workspace's actual harness — a pi workspace displays "opencode v0.44.x" instead of "pi v0.44.x", in the sidebar AND in the chat view. The charter's line reference is the first-found instance; the defect statement ("the kebab menu's version badge hardcodes 'opencode'") covers both surfaces, so both are fixed here (the #2495 lane's precedent: the same shape at every site, one lane).

## The infra (already in place — the prior RCA landed the chain)

The agentd-version-visibility RCA (worklog NNNN_agentd-version-visibility-rca-2026-10-30.md) landed the full chain: the controller's `mirrorAgentdVersion` mirrors the running agentd's self-reported build identity onto the Workspace CRD (`status.agentdVersion`/`agentdCommit`/`agentdBuildTime`) → the API's `GET /workspaces/{id}/status` → the frontend's `workspace.agentVersion`. **The version data was present; only the harness name was hardcoded.** This lane is therefore a one-expression display fix plus its pins.

## The deliverable

### `frontend/src/components/layout/Sidebar.tsx` — the badge reads the workspace's harness

```tsx
...(workspace.agentVersion
  ? [`${workspace.harness ?? DEFAULT_HARNESS} v${workspace.agentVersion}`]
  : []),
```

- `workspace.harness` is the SAME field the `HarnessBadge` consumes one element below (the `bound workspace renders the read-only harness badge` shape) — the fix's reference pattern, per the charter.
- The fallback is `DEFAULT_HARNESS` (harnessMeta's platform-default constant, union-enforced server-side, `=== "opencode"`) rather than a re-hardcoded `"opencode"` literal: renders identically to the charter's `?? "opencode"` shape, but the default stays OWNED in one place — re-hardcoding the literal at the fix site would recreate the exact defect class this lane removes.
- The `agentVersion` presence guard is unchanged: a workspace whose status predates the mirrored version renders no version line (and the footer stays absent, so the kebab renders no footer at all — the `KebabMenu` `footer={versionFooter.length > 0 ? ... : undefined}` contract is untouched).

### `frontend/src/pages/ChatPage.tsx` — the same fix at the second kebab surface

```tsx
...(status?.agentHealth?.agentVersion
  ? [`${activeWorkspaceData?.harness ?? DEFAULT_HARNESS} v${status.agentHealth.agentVersion}`]
  : []),
```

- The harness rides the workspace LIST the page already queries (`useQuery ["workspaces"]` → `activeWorkspaceData = data.items.find(w => w.id === workspaceId)`, ChatPage.tsx:237-246) — the `WorkspaceStatus` payload does NOT carry `harness` (only `WorkspaceListItem` does), so the badge reads the same field the Sidebar kebab reads. `activeWorkspaceData` is already in scope at the footer (same component, ChatPage.tsx:187).
- The version source stays `status.agentHealth.agentVersion` (the health-watchdog's read of the running agentd) — this lane changes the NAME, never the version chain.
- Same `?? DEFAULT_HARNESS` degrade: no re-hardcoded literal.

### `frontend/src/components/layout/Sidebar.harness.test.tsx` — the kebab-badge describe (#2501)

Four pins in a new `describe("Sidebar — kebab version badge reads the workspace's harness (#2501)")` block (the file that already owns the Sidebar's harness shapes; same `makeWorkspace` fixture, same kebab-open helper style):

- **The born-red pin (the wrong-harness shape):** a pi workspace (`harness: "pi"`, `agentVersion: "0.44.50"`) opens the kebab → the badge reads `"pi v0.44.50"` AND the hardcoded `"opencode v0.44.50"` is ABSENT. Both assertions are the pin: pre-fix the badge rendered the hardcoded name, so the first fails (name absent) and the second fails too (the wrong name present).
- **The companion pin (the agentd version's presence):** the badge renders `v0.44.50` (harness-agnostic regex) — the RCA chain's terminal leg asserted present, so the version cannot silently drop out of the footer while the harness identity evolves.
- **The contrast pin:** an opencode workspace reads `"opencode v0.44.50"` — the shape is unchanged BECAUSE the workspace is opencode, not because a string was hardcoded.
- **The degrade pin:** a workspace whose listing predates the harness field (`harness` unset, `agentVersion` present) degrades to the platform default — `"opencode v0.44.50"` via `?? DEFAULT_HARNESS` (the bind-once story's legacy-cluster shape).

### `frontend/src/pages/ChatPage.test.tsx` — the header-kebab describe (#2501)

Three pins in a new `describe("ChatPage — header kebab version badge reads the workspace's harness (#2501)")` block (the file that owns the header kebab's behaviors; same `renderChatPage` helper, same `workspacesApi.list`/`getStatus` mock conventions):

- **The born-red pin:** a pi workspace (`harness: "pi"` on the list item, `agentHealth.agentVersion: "0.44.50"`) opens the header kebab → `"pi v0.44.50"` present AND `"opencode v0.44.50"` absent.
- **The contrast pin:** an opencode workspace reads `"opencode v0.44.50"` — unchanged because the workspace IS opencode.
- **The degrade pin:** a list item without `harness` degrades to the platform default (`"opencode v0.44.50"`).

(The version-presence companion is inherent to all three — every assertion names the version; the sidebar describe owns the harness-agnostic presence shape.)

## The born-red record (first-hand, both directions — both surfaces)

Verified with the stash cycle (both source fixes stashed → run → popped → run), per the #2416 convention and this lane's own honesty rule:

- **Sidebar** pre-fix (origin/main's Sidebar.tsx + this PR's tests): **1 of 4 pins reddens** — the pi badge pin fails on `Unable to find an element with the text: pi v0.44.50` (the badge rendered the hardcoded `"opencode v0.44.50"`; both halves of the pin are red). The companion/contrast/degrade pins PASS pre-fix by construction: the presence regex matches the hardcoded render too; the contrast and degrade shapes happen to coincide with the hardcode's output (that coincidence IS the defect — the wrong name is only visible on a pi workspace).
- **ChatPage** pre-fix (origin/main's ChatPage.tsx + this PR's tests): **1 of 3 pins reddens** — the pi badge pin (the identical error shape); contrast/degrade pass pre-fix by the same coincidence.
- Post-fix: **all pins green** (Sidebar file 25/25; ChatPage file 29/29 — the battery: 16 files, 197 tests).

The one reddening pin is exactly the charter's born-red shape: "the pi workspace's badge's shape: the harness's name: the pin's assertion: the badge reads the workspace's harness, never the hardcoded name."

## The evidence

- `Sidebar.harness.test.tsx` 25/25 green (the full layout suite: 15 files, 168 tests); `ChatPage.test.tsx` 29/29 green — the combined battery: 16 files, 197 tests, zero failures.
- `tsc -b` clean; `eslint` clean on all four touched files; `make repolint` all-checks-passed (including the #2480 G4 coverage-completeness gate: 18 behaviors × 83 executed pins, lane-included).
- Not run locally: the Playwright e2e battery (a string render in two kebab footers; the component batteries pin the shapes) — CI runs it on the PR.

## Reviewability notes

- Why `?? DEFAULT_HARNESS` and not the charter's literal `?? "opencode"`: identical render, but the fallback rides the platform-default constant the picker and the degrade path already use (`harnessMeta.ts` — the one place the default is defined and documented). Re-hardcoding the literal at either fix site would be the defect class restated.
- Why the fix does not touch `HarnessBadge`: the badge already reads `workspace.harness` correctly — it is the pattern's reference, not a defect site.
- Scope (the first-hand grep record): the hardcode lived at exactly TWO kebab surfaces — the sidebar's workspace-group footer (the charter's line) and the chat page's header footer (found in this lane's scope grep, `grep -rn "opencode v"` over `frontend/src`; `ChatPage.tsx:1448`). Both fixed, both pinned. `HarnessBadge` and the harness picker never hardcoded the name (they render the id/meta verbatim).
