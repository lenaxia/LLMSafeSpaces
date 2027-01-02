// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"crypto/sha1" //nolint:gosec // G505: opencode snapshot-key reproduction (dataDirAncestorSnapshotKeys)
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
)

// permissiontiers.go — the platform-baked external_directory permission
// floor (the 2026-09-19 ruling, transcribed in
// design/0060_2026-09-21_credential-plane-closure.md row A2, the #825
// credential-plane lineage): the pre-allow set stops the recurring
// folder prompts; the deny tier is the security boundary; ask stays
// ambient (opencode's built-in external_directory default is ask, so
// no rule is needed for the ask tier).
//
// PRECEDENCE MODEL (pinned by TestPermissionTier_PrecedenceModel, ported
// from the decompiled 1.18.15 matcher): rules evaluate findLast — the
// LAST matching rule wins — in rule-list order, which for a rendered
// JSON object is KEY ORDER. Go's encoding/json marshals map keys in
// BYTE-SORTED order, so precedence between our patterns is alphabetical
// and deterministic. The tier set is constructed so that every carve-out
// sorts AFTER the deny it carves:
//
//	"/home/*" (deny)      < "/home/sandbox/*" (allow #1759) — '*' (0x2A) < 's'
//	"/sys/*"  (deny)      < "/sys/fs/cgroup/*" (allow)
//	"/home/sandbox/*" allow < "/home/sandbox/.ssh…" denies — '*' (0x2A) < '.' (0x2E)
//
// TIER MAP (per the 2026-09-19 ruling, amended 2026-10-19 by #1759):
//
//   - DEFAULT-ALLOW (#1759, the PVC mount points): /workspace, /tmp,
//     /home/sandbox — the three subPath mounts of the one workspace
//     PVC are the agent's own filesystem by design; read-write, no
//     prompts. In the MODEL every credential deny under the home root
//     still wins (each sorts after "/home/sandbox/*": '*' 0x2A <
//     '.' 0x2E); live, the bare/exact keys never fire a deny and the
//     /* variants are what bite (residual 3(a)). The
//     pre-#1759 subpath pre-allows (.cache/.config/.local) are
//     superseded by the root allow and removed — dead rules in a
//     security floor are noise.
//   - PRE-ALLOW (kernel-ro verified live for the artifact/cgroup paths —
//     the mount is the boundary; the rule only stops prompts):
//     /sys/fs/cgroup (carved out of the /sys deny), /opencode.
//   - ASK (ambient, no rule): everything not matched — /sandbox-cfg,
//     /agentd-config, /sandbox-runtime, and the credential SYMLINK
//     NAMES rt/ssh + rt/git-credentials (git/ssh tooling consumes them
//     out-of-band, ungated by permissions; the ambient ask catches a
//     curious agent typing the name).
//   - HARD-DENY: /etc /proc /sys /dev /run /root /var /home (parent);
//     the home credential names /home/sandbox/.ssh, .secrets,
//     .git-credentials, .local/opencode/auth.json (bash-typed
//     tripwire — matching for parsed bash commands uses the TYPED
//     path); and the RESOLVED secret targets /sandbox-runtime/rt/secrets
//     and rt/auth.json (file tools resolve symlinks to canonical paths
//     before asking, so in the MODEL only the resolved target denies
//     read-tool access; live, both targets are keyed as exact denies
//     — the shape that never fires — so read-tool reads fall to
//     ambient ask, while rt/secrets children stay denied by the /*
//     key: residual 3).
//
// Design 0060 Part D transcribes the pre-allow set as
// "caches/config/workspace". #1759 makes the workspace/home/tmp roots
// first-class allow keys: the harness still exempts the PROJECT ROOT
// from external_directory governance (residual 1) — the /workspace
// entries govern bash-typed and tool-resolved paths in the merged
// permission model and keep the config self-describing about which
// filesystem is the agent's.
//
// RESIDUALS (documented, not solved — PR + ruling):
//  1. bash-typed reads of PROJECT-RELATIVE credential paths
//     (/workspace/.local/opencode/auth.json) are inside the workspace
//     root: external_directory does not govern them. Same trust class
//     as the tokens already in the agent's env.
//  2. No read-only granularity exists in the permission model: one
//     action per directory. The ro mounts carry the real boundary for
//     the two read-only pre-allows (assert cgroup2 ro before trusting —
//     runtime default, not our pod spec; /opencode ro is ours).
//  3. ENGINE DENY GRAMMAR (observed live on the pinned 1.18.15 during
//     the #1759 investigation — the 18-probe grammar set recorded with
//     the closed #1764, plus the two salvage experiments (the env
//     mutation boot, which probed env resolution rather than a grammar
//     shape, and the children-deny probe in (d)); the ported
//     model above is faithful for "/*" rules
//     and optimistic elsewhere): only "X/*"-suffixed patterns ever
//     fire a deny. Exact keys ("X") and terminal-star keys ("X*") load
//     into the engine's rule list but never fire a deny, while
//     both shapes DO fire for an ALLOW. Consequences, recorded so
//     nobody re-derives them:
//     (a) The bare credential names below are intent/model rules:
//     live, a typed `ls /home/sandbox/.ssh` executes under the root
//     allow (pre-#1759 the home carve's ask key blocked it headless);
//     the CONTENTS stay hard-denied by the "/*" variants (proven live
//     — the deny-preservation leg in the integration corpus).
//     (b) A single FILE under an allowed glob has no live-effective
//     deny shape of its own: e.g. /workspace/.local/opencode/auth.json
//     under "/workspace/*" — its protection is the DIRECTORY children
//     deny "/workspace/.local/opencode/*", ADOPTED by #1777 (the
//     owner-funded resolution of this residual); files under an
//     allowed glob with no children deny remain allowed wherever
//     external_directory governs them (proven with a foreign project
//     root — the integration legs boot opencode outside /workspace);
//     on the default pod residual 1's project-root exemption is the
//     governing claim. The pre-#1777 exposure was the config allow's
//     own trade (#1759's owner spec). The closed
//     #1764 asserted an engine auth-store self-allow that was never
//     observed (no rule dump ever showed one) and concluded from it
//     that a children deny could not protect the auth path — the
//     conclusion is falsified jointly by the dump-absence record above
//     (no appended auth-store rule was ever observed) and by (d)
//     below — with the caveat that (d)'s boot ran the harness's
//     synthetic XDG_DATA_HOME, so it proves the children deny bites
//     for the probed path; its shipped body still
//     carries the claim uncorrected, and THIS note is the in-repo
//     correction pointer.
//     (c) The engine APPENDS self-allows after the config rules
//     (observed shapes: the boot's tool-output directory,
//     "/tmp/opencode/*"); appended rules beat config under findLast.
//     (d) A live-effective protective shape EXISTS for the
//     directory case: a children deny "/workspace/.local/opencode/*"
//     byte-sorts after the root allow and BITES live (probed
//     2026-10-20: a bash cat of the auth path denied with our rule
//     quoted in the engine's dump; pinned permanently by
//     TestPermissionTier_BashDeniesOpencodeDataDir). ADOPTED by #1777:
//     the owner accepted the scope trade — agent bash/file tools also
//     lose opencode.db-class session state; the opencode server's own
//     native IO is unaffected (external_directory gates tool
//     invocations only).
//     UPSTREAM ASKS: (i) honor exact/terminal-star denies; (ii) an
//     exclude shape that beats allow-globs; (iii) document which
//     paths the engine self-allows (supersedes #1764's ask iii,
//     "stop self-allowing the auth store", per the corrected
//     attribution above).

// platformPermissionTiers is the external_directory floor the writer
// bakes into the TOP-LEVEL permission key (the LIVE shape on the
// pinned 1.18.15 — mode.permissions is inert, the corpse the ruling surfaced).
// Map keys are exactly the rendered JSON keys (marshal-sorted =
// precedence, see the file comment). Values are the opencode actions:
// "allow", "ask", "deny".
//
// The bare-directory entries (no trailing /*) document the symlink
// NAME itself in the MODEL (e.g. an `ls /home/sandbox/.ssh`); the /*
// variants govern children typed through the name. On the live engine
// the bare keys do not fire for denies — residual 3(a): the children
// globs are what bite.
var platformPermissionTiers = map[string]string{
	// --- deny tier (parents first alphabetically; carves below) ---
	"/dev/*":  "deny",
	"/etc/*":  "deny",
	"/home/*": "deny",
	"/proc/*": "deny",
	"/root/*": "deny",
	"/run/*":  "deny",
	"/sys/*":  "deny",
	"/var/*":  "deny",

	// --- /home carve (#1759): the home PVC root is DEFAULT-ALLOW. BOTH
	// keys are needed: the /* variant governs children; the bare key
	// governs the directory itself (the ported matcher treats a
	// wildcardless pattern as an exact match, so ^/home/.*$ would
	// otherwise deny the bare path with the /home/* deny — r0 finding
	// 3). The bare key sorts after "/home/*" ('*' 0x2A < 's') — the
	// allow wins over the parent deny.
	"/home/sandbox":   "allow",
	"/home/sandbox/*": "allow",

	// --- credential-name denies (bash-typed tripwire; each sorts after
	//     the "/home/sandbox/*" allow: '*' 0x2A < '.' 0x2E — in the
	//     MODEL the deny is the LAST matching rule for every credential
	//     path; live, the bare/exact keys never fire a deny and the /*
	//     variants are what bite — residual 3(a)) ---
	"/home/sandbox/.git-credentials":          "deny",
	"/home/sandbox/.git-credentials/*":        "deny",
	"/home/sandbox/.local/opencode/auth.json": "deny",
	"/home/sandbox/.secrets":                  "deny",
	"/home/sandbox/.secrets/*":                "deny",
	"/home/sandbox/.ssh":                      "deny",
	"/home/sandbox/.ssh/*":                    "deny",

	// --- /sys carve-out: cgroup2 is ro at the kernel level (runtime
	//     default — assert before trusting; see the residuals). BOTH
	//     keys, same bare-path rule as the home carve: without the bare
	//     key the directory itself denies (^/sys/.*$ matches it, the
	//     /* variant does not) — r4 finding 2.
	"/sys/fs/cgroup":   "allow",
	"/sys/fs/cgroup/*": "allow",

	// --- standalone pre-allows ---
	"/opencode/*": "allow",

	// --- #1759: the tmp PVC mount root, read-write by default. BOTH
	//     keys (bare + children), same rule as the other roots. ---
	"/tmp":   "allow",
	"/tmp/*": "allow",

	// --- #1759: the workspace PVC mount root, read-write by default.
	//     BOTH keys. The harness additionally exempts the project root
	//     from external_directory governance (residual 1) — these
	//     entries govern bash-typed/tool-resolved paths in the merged
	//     permission model. ---
	"/workspace":   "allow",
	"/workspace/*": "allow",

	// --- #1777: the opencode data dir under the workspace root —
	//     children deny (the live-effective shape; residual 3(d)).
	//     Protects the auth store symlink AND opencode.db-class state
	//     from agent tools; the opencode server's own IO is not gated.
	//     Sorts after "/workspace/*" ('*' 0x2A < '.' 0x2E) — the deny
	//     is the last matching rule for every path under the dir. ---
	"/workspace/.local/opencode/*": "deny",

	// --- resolved secret targets (canonical matching for file tools).
	//     rt/ssh and rt/git-credentials are deliberately ABSENT: ambient
	//     ask on the name only; the git/ssh tooling reads them
	//     out-of-band, ungated by the permission model. ---
	"/sandbox-runtime/rt/auth.json": "deny",
	"/sandbox-runtime/rt/secrets":   "deny",
	"/sandbox-runtime/rt/secrets/*": "deny",
}

// shellExemptTierDenies are the floor's system-directory denies. They
// govern the external_directory plane only and never render as 2.x
// shell rules: a substring shell rule for a system root matches any
// command that mentions the path (`2>/dev/null`), which denied ordinary
// commands. Shell is allowed by default; the credential denies remain
// the shell plane's tripwires.
var shellExemptTierDenies = map[string]bool{
	"/dev/*":  true,
	"/etc/*":  true,
	"/home/*": true,
	"/proc/*": true,
	"/root/*": true,
	"/run/*":  true,
	"/sys/*":  true,
	"/var/*":  true,
}

// opencodeDataDir is the pod's opencode data dir (XDG_DATA_HOME/opencode
// = /workspace/.local/opencode). Every data-dir rule in the render names a path
// under it; permissionRulesV2ForDataDir rebases them.
const opencodeDataDir = "/workspace/.local/opencode"

// opencodeDataDirDeny is the #1777 children deny over the opencode data
// dir.
const opencodeDataDirDeny = opencodeDataDir + "/*"

// shellCarveOuts are the shell-plane ALLOW carve-outs under a credential
// deny, keyed by the deny they carve. They render ONLY on the shell plane
// (the external_directory plane is unchanged).
//
// Why: the opencode 2.x shell tool writes every command's output to
// <data>/shell/<project-id>/sh_<id>.out — in the pinned v2.5.1 binary,
// `mc="shell"` and `Ti.join(R.data,mc,e.project.id)` + `${id}.out`; the
// path derives from Global.Path.data and has no separate config/env knob
// (moving XDG_DATA_HOME also moves auth.json and opencode.db). Truncated
// tool output lands in <data>/tool-output/tool_<id> (`WS="tool-output"`,
// `join(s.data,WS)`). The tools' own messages tell the agent to read
// those files, and the substring tripwire "*/workspace/.local/opencode/**"
// denied every such `cat`/`tail` with permission.rejected — agents read
// it as "shell revoked" and stopped.
//
// snapshot/ (tsk-rainy-gondola-exhales): opencode's per-project,
// per-worktree snapshot git dirs — <data>/snapshot/<projectID>/
// <sha1(worktree realpath)> (v2.5.1 packages/core/src/snapshot.ts;
// the same key on the V1 floor 1.18.35; layout proven against the real
// binary by pkg/ocstorage's integration leg). They hold the agent's own
// worktree content and are the data dir's largest consumer (2.x never
// prunes them), so the agent must be able to inspect them (du, ls, git
// --git-dir … count-objects). Repos keyed by an ANCESTOR of the data
// dir would hold the data dir's own bytes and stay denied
// (dataDirAncestorSnapshotKeys).
var shellCarveOuts = map[string][]string{
	opencodeDataDirDeny: {
		opencodeDataDir + "/shell/*",
		opencodeDataDir + "/snapshot/*",
		opencodeDataDir + "/tool-output/*",
	},
}

// shellCarvedCredentialFiles are the credential file NAMES inside a
// carved deny, re-asserted as shell denies AFTER the carve-out allows so
// a command naming both a carve-out path and a credential still denies
// under last-match-wins. Each renders as "*<dir>/*<name>*" — the infix
// wildcard also catches traversal out of a carve-out
// (".../opencode/shell/../auth.json", "cd …/shell && cat ../auth.json").
// Enumerated from the pinned v2.5.1 binary's data-dir writers:
//   - auth.json — the legacy credential store (`join(i.data,"auth.json")`,
//     imported by migration 20260805200742_import_legacy_credentials; on
//     the pod a symlink into /sandbox-runtime/rt).
//   - opencode*.db (+ -wal/-shm, and the per-channel opencode-<ch>.db) —
//     the 2.x credential table lives in the database (`SELECT id FROM
//     credential WHERE integration_id = …`), so the db is a credential
//     store too.
//
// Everything else under the data dir (log/, blobs/, snapshot/, …) stays
// covered by the directory deny for any command that does not also name
// a carve-out path.
//
// Two path-shape guards ride the same list (tsk-rainy-gondola-exhales,
// added with the snapshot/ carve-out):
//   - ".." — any parent traversal inside the data dir. The infix
//     credential names already catch "shell/../auth.json"; this denies
//     traversal to ANY sibling (log/, repos/, a future store) and the
//     traversal half of glob tricks ("snapshot/../a*"). Cost: a command
//     that names a carve-out path AND contains ".." anywhere later
//     (`cat …/shell/x.out; cd ..`) is denied — rare and conservative.
//   - the snapshot repos keyed by an ancestor of the data dir
//     (dataDirAncestorSnapshotKeys): a git repo rooted at /, /workspace,
//     /workspace/.local or the data dir itself would snapshot auth.json
//     and opencode.db into git objects under the carved subtree.
//
// RESIDUAL (string gate, documented, not solved): shell glob characters
// cannot be matched literally by the rule grammar (* and ? are
// wildcards), so a command that names a carve-out path AND a globbed
// credential name in the data dir root (`…/shell/x …/opencode/auth.js?`)
// is not caught here. The external_directory plane and the credential
// files' own modes remain the load-bearing boundary — unchanged since
// #2574.
var shellCarvedCredentialFiles = map[string][]string{
	opencodeDataDirDeny: append([]string{
		"auth.json",
		"opencode*.db",
		"..",
	}, dataDirAncestorSnapshotKeys()...),
}

// dataDirAncestorSnapshotKeys are the snapshot repo names (opencode's
// Hash.fast = sha1 hex of the worktree realpath) of every ancestor of
// the pod's data dir, data dir included.
func dataDirAncestorSnapshotKeys() []string {
	var out []string
	for _, p := range []string{"/", "/workspace", "/workspace/.local", "/workspace/.local/opencode"} {
		sum := sha1.Sum([]byte(p)) //nolint:gosec // G401: reproduces opencode's key, not a security use
		out = append(out, hex.EncodeToString(sum[:]))
	}
	return out
}

// tierRule is one rendered external_directory rule (pattern, action).
type tierRule struct{ pattern, action string }

// tierMatch is the ported 1.18.15 external_directory matcher (moved
// verbatim from the test-side model into production when the render
// gained floor dominance — r4): backslashes normalize to slashes, the
// pattern is regex-quoted with \* → .* and \? → ., anchored both ends.
// The precedence tests exercise THIS function — the model and the
// enforcement share one source.
func tierMatch(resource, pattern string) bool {
	p := strings.ReplaceAll(pattern, "\\", "/")
	p = regexp.QuoteMeta(p)
	p = strings.ReplaceAll(p, `\*`, `.*`)
	p = strings.ReplaceAll(p, `\?`, `.`)
	return regexp.MustCompile(`^` + p + `$`).MatchString(strings.ReplaceAll(resource, "\\", "/"))
}

// allowReopensTierDeny — the floor-dominance filter (r4): reports
// whether an operator allow pattern can match ANY path a tier deny
// governs. Exact-key collision handling alone is insufficient: under
// findLast, a deeper operator pattern ("/etc/latency/*") sorts AFTER
// the deny it carves ("/etc/*") and would WIN — reopening the deny.
// The render DROPS any operator allow that reopens; the tier map is
// never weakened by operator input.
//
// Soundness: every tier deny is an exact path or a trailing-"/\*"
// prefix glob — AND carries NO "?" bytes (the deny-shape premise pin
// enforces both test-side; a "?-bearing deny would under-approximate
// here: the exact branch feeds its bytes to tierMatch as a literal
// resource while the live matcher compiles them as any-char). An exact
// deny D intersects pattern p iff p matches D
// (single concrete string — complete check). A deny "X/\*" intersects
// p iff p can match some string beginning "X/": with L the literal
// prefix of p before its FIRST WILDCARD of either kind ("\*" or "?",
// both of which the ported matcher compiles to match-any runes — r5
// closed the ? gap: a leading-? pattern's bytes are NOT literal), that
// holds iff L is empty, L is itself under "X/", or "X/" extends L
// (p's wildcard can absorb the rest of X plus the slash). That branch
// is a live overlap or a CONSERVATIVE OVER-DROP (e.g. "/et?" matches
// only bare 4-char "/etX" paths — "/etc", "/etx", "/et/" — none of
// which any deny governs, but dropping the pattern is the safe
// direction); it is never an under-drop. Patterns outside every deny keep their allow.
func allowReopensTierDeny(pattern string) bool {
	// Normalize EXACTLY like the matcher (r6): tierMatch maps \ → /
	// before matching, so a backslashed pattern ("\etc/*") IS the
	// deny-root pattern to the engine while its raw bytes share no
	// prefix with the deny key — and \ (0x5C) sorts after every
	// /-prefixed key, making the reopen live under findLast. The filter
	// and the matcher must agree on the string they analyze.
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	wild := strings.IndexAny(pattern, "*?")
	litPrefix := pattern
	if wild >= 0 {
		litPrefix = pattern[:wild]
	}
	for k, v := range platformPermissionTiers {
		if v != "deny" {
			continue
		}
		if !strings.Contains(k, "*") {
			if tierMatch(k, pattern) {
				return true
			}
			continue
		}
		denyRoot := strings.TrimSuffix(k, "*") // "X/"
		if litPrefix == "" || strings.HasPrefix(litPrefix, denyRoot) || strings.HasPrefix(denyRoot, litPrefix) {
			return true
		}
	}
	return false
}

// PermissionRuleV2 is one entry of opencode 2.x's `permissions` config:
// an ORDERED rule array ({"action","resource","effect"}) with
// last-match-wins — the 2.x rewrite of the 1.x `permission` map (V1
// action "bash" became "shell", the per-action pattern maps became the
// shared rule array; upstream's own migration note: "In V2, use
// `permissions`, `shell`, and `subagent` instead of `permission`,
// `bash`, and `task`").
type PermissionRuleV2 struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// PermissionRulesV2 renders the platform permission floor for the 2.x
// wire from the same external_directory map the V1 render emits — the
// #2255 re-advance's tier port. Without this the floor is INERT on a
// 2.x pod: the harness reads only the `permissions` array and ignores
// the 1.x `permission` key (live-probed on 2.4.5 — the V1 key's rules
// never fire; reads fall to 2.x's own default governance, shell
// commands run ungated, and the #825/#1759 credential-plane closure
// the floor exists for is gone).
//
//   - external_directory rules: the map's entries in BYTE-SORTED key
//     order — the exact order the V1 map's findLast iteration used, so
//     the last-match-wins precedence (the bare-key carves, the
//     credential-name denies sorting after the root allows) carries
//     over verbatim. Read/edit/glob paths match these (2.x keeps the
//     external_directory action for the directory-boundary checks).
//   - shell rules: opencode 2.x gates the shell action on the
//     scanner-produced command string. The shell plane opens with a
//     catch-all {shell, "*", allow}: shell is allowed by default. It
//     then carries only the floor's CREDENTIAL denies as tripwires
//     ("*<path>*" — any command naming the path), appended after the
//     allow so last-match-wins makes them bite. The system-directory
//     denies (shellExemptTierDenies) are deliberately NOT rendered on
//     this plane: as substring rules they matched any command that
//     merely mentioned the path, so `2>/dev/null` and
//     `curl -o /dev/null` hit "*/dev/**" and `/usr/local/etc/x` hit
//     "*/etc/**" — ordinary commands denied outright. Allow entries
//     are not rendered either; the catch-all covers them — EXCEPT the
//     shellCarveOuts (the opencode data dir's shell/ and tool-output/
//     subtrees, where the harness itself writes command output and
//     tells the agent to read it), which render as allows right after
//     the deny they carve, ahead of every other credential deny, with
//     the carved dir's credential files (shellCarvedCredentialFiles)
//     re-denied last. Best-effort,
//     the same class of string gate the 1.x tripwire was: the
//     external_directory plane above (which 2.x also checks for the
//     directories its scanner infers from a command) and the
//     credential files' own permissions remain the load-bearing
//     boundary.
//   - web-access grants (#2464, the owner-reported "web search and web
//     fetch seem to be DISABLED by default" on 2.4.5+/1.10+): TWO
//     rules, {action "websearch", resource "*", effect "allow"} and
//     {action "webfetch", resource "*", effect "allow"}, appended
//     AFTER the shell rules. The action names are verified first-hand
//     on the pinned binary (v2.5.1 and re-probed on the owner-reported
//     2.4.5 — the shapes are the 2.x permission engine's, unchanged
//     across the line): the websearch tool's execute opens with a
//     permission assert carrying the TOOL NAME as the action
//     ({action:"websearch",resources:[query],save:["*"]} — binary
//     strings: the opencode.tool.websearch plugin's
//     `s.assert({action:q0,...})` with `var q0="websearch"`), and the
//     webfetch tool likewise asserts {action:"webfetch",resources:
//     [url]}. The grants are the exact shapes upstream itself uses for
//     web access — the binary's built-in subagent ruleset carries
//     {action:"webfetch",resource:"*",effect:"allow"} and
//     {action:"websearch",resource:"*",effect:"allow"} verbatim; the
//     legacy permission map's schema enumerates websearch/webfetch as
//     plain ask/allow/deny keys (in-tree:
//     testdata/opencode-config.schema.json PermissionConfig; the live
//     asks capture sse_events_2_4_5_asks_live.jsonl pins the
//     permission.asked action=tool-name shape with "read").
//     LIVE VERDICTS (the honest re-derivation, both pins probed): the
//     2.x resolver's no-match fallback IS {effect:"ask"} (in the
//     binary), but the TOOL asserts on these boots resolve ALLOW even
//     ruleless — a grantless webfetch runs end-to-end, and websearch
//     never produces a permission ask at all. The websearch "disabled"
//     symptom's REAL mechanism is the websearch.provider CONSENT FORM
//     (kind "websearch.provider" — "Allow OpenCode to search the web…?"
//     allow/choose/disable) that no one answers on a headless pod; the
//     permission-layer grant does not skip it (live-probed). The
//     grants therefore pin the PERMISSION plane explicitly — in
//     upstream's own vocabulary, load-bearing the moment the engine
//     default or any later rule resolves a web action non-allow (under
//     last-match-wins a later deny would otherwise win; the grants are
//     appended last so the platform, not ambient engine defaults,
//     owns the verdict) — while the consent form remains the ask-lane
//     wiring's cure, not the config render's. Ordering safety: the
//     grants' action patterns match ONLY their own action names (the
//     matcher pattern-matches the rule's action against the asserted
//     action), so they cannot interact with the external_directory or
//     shell rules — appended last, they are the findLast winner only
//     for websearch/webfetch asserts, and the credential-plane deny
//     tier is untouched (a different action namespace; the parity pin
//     lives in TestPermissionRulesV2_WebGrantsDoNotWeakenTheFloor).
//     Web access is agent capability by design — the same posture as
//     the pi leg (#2464: pkg/agent/pi/configwriter.go
//     webAccessDefaultTools ships +web_search/+fetch_content in pi's
//     defaultTools, and pi has no permission system to gate them) —
//     the file-tool and shell boundaries above remain the
//     load-bearing security plane.
func PermissionRulesV2(extDir map[string]string) []PermissionRuleV2 {
	keys := make([]string, 0, len(extDir))
	for k := range extDir {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rules := make([]PermissionRuleV2, 0, 2*len(keys)+1+len(webAccessGrantActionsV2))
	for _, k := range keys {
		rules = append(rules, PermissionRuleV2{
			Action:   "external_directory",
			Resource: k,
			Effect:   extDir[k],
		})
	}
	rules = append(rules, PermissionRuleV2{Action: "shell", Resource: "*", Effect: "allow"})
	// Shell-plane order (last match wins): catch-all allow; each CARVED
	// credential deny followed by its carve-out allows; then every other
	// credential deny; then the carved dirs' credential files. Every
	// credential deny except the carved directory deny itself therefore
	// sorts AFTER the carve-out allows — a carve-out path can only
	// reopen the directory deny, never another credential guard.
	shellDeny := func(k string) bool { return extDir[k] == "deny" && !shellExemptTierDenies[k] }
	var carved []string
	for _, k := range keys {
		if shellDeny(k) && len(shellCarveOuts[k]) > 0 {
			carved = append(carved, k)
			rules = append(rules, PermissionRuleV2{Action: "shell", Resource: "*" + k + "*", Effect: "deny"})
			for _, c := range shellCarveOuts[k] {
				rules = append(rules, PermissionRuleV2{Action: "shell", Resource: "*" + c + "*", Effect: "allow"})
			}
		}
	}
	for _, k := range keys {
		if !shellDeny(k) || len(shellCarveOuts[k]) > 0 {
			continue
		}
		rules = append(rules, PermissionRuleV2{
			Action:   "shell",
			Resource: "*" + k + "*",
			Effect:   "deny",
		})
	}
	for _, k := range carved {
		dir := strings.TrimSuffix(k, "*") // "X/"
		for _, f := range shellCarvedCredentialFiles[k] {
			rules = append(rules, PermissionRuleV2{Action: "shell", Resource: "*" + dir + "*" + f + "*", Effect: "deny"})
		}
	}
	// The #2464 web-access grants, LAST: under last-match-wins a later
	// rule wins its action, and the grants' actions intersect nothing
	// above — append order is also precedence order here, so the
	// grants are the plain findLast verdict for every websearch/
	// webfetch assert.
	for _, action := range webAccessGrantActionsV2 {
		rules = append(rules, PermissionRuleV2{
			Action:   action,
			Resource: "*",
			Effect:   "allow",
		})
	}
	return rules
}

// permissionRulesV2ForDataDir is PermissionRulesV2 for an opencode whose
// data dir is dataDir instead of the pod's opencodeDataDir: every rule
// resource naming a path under the pod data dir is rebased onto dataDir;
// every other rule, and the rule order, is unchanged. At dataDir ==
// opencodeDataDir it is PermissionRulesV2 itself.
//
// Why it exists: the data-dir rules (the #1777 deny, the shell/ and
// tool-output/ carve-outs, the auth.json/opencode*.db re-denies) match
// command STRINGS on the shell plane, so a live leg can only exercise
// them against a binary whose data dir is the path the rules name. The
// pod's path is under /workspace; a CI runner has no /workspace.
// Rebasing the render (instead of the runner) lets the live legs boot
// the real binary with a synthetic XDG_DATA_HOME and still run the exact
// production rule set.
func permissionRulesV2ForDataDir(extDir map[string]string, dataDir string) []PermissionRuleV2 {
	rules := PermissionRulesV2(extDir)
	dataDir = strings.TrimSuffix(dataDir, "/")
	if dataDir == opencodeDataDir {
		return rules
	}
	for i := range rules {
		rules[i].Resource = strings.ReplaceAll(rules[i].Resource, opencodeDataDir+"/", dataDir+"/")
	}
	return rules
}

// webAccessGrantActionsV2 is the #2464 grant list, in render order: the
// 2.x permission action names the websearch/webfetch tools assert
// (verified first-hand on the pinned binary — the tools carry their
// own names as the actions; see PermissionRulesV2's comment).
var webAccessGrantActionsV2 = []string{"websearch", "webfetch"}
