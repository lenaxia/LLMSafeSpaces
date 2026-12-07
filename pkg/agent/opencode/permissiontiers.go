// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"fmt"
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
// TIER MAP (per the 2026-09-19 ruling, amended 2026-10-19 by #1759,
// 2026-12-07 by #2149 — the owner-approved scoped auto-allow):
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
//   - DEFAULT-ALLOW A4 (#2149): /exchange — the root-level payload
//     exchange mount (board payload traffic). Same both-keys shape.
//     Kills the #1 permission-ask class (every board payload write).
//   - PRE-ALLOW (kernel-ro verified live for the artifact/cgroup paths —
//     the mount is the boundary; the rule only stops prompts):
//     /sys/fs/cgroup (carved out of the /sys deny), /opencode.
//   - ASK (ambient, no rule): everything not matched — /sandbox-cfg,
//     /agentd-config, /sandbox-runtime, and the credential SYMLINK
//     NAMES rt/ssh + rt/git-credentials (git/ssh tooling consumes them
//     out-of-band, ungated by permissions; the ambient ask catches a
//     curious agent typing the name). #2149 made this honest for the
//     bare credential names too: their exact-key "denies" never fired
//     live, so the bare names now sit exactly where the live engine
//     always had them — ask/deny-bound by the children globs.
//   - HARD-DENY: /etc /proc /sys /dev /run /root /var /home (parent);
//     the home credential CHILDREN globs .ssh/*, .secrets/*,
//     .git-credentials/* (bash-typed tripwire — matching for parsed
//     bash commands uses the TYPED path; #2149 D5 removed the five
//     inert exact-key denies — see the map block comments); the #1777
//     children deny /workspace/.local/opencode/*; the #2149 D4
//     children deny /home/sandbox/.config/opencode/* (the live config
//     artifact carries the opengist Bearer token and agentd basic
//     password in plaintext under an allowed tree); and the RESOLVED
//     secret targets /sandbox-runtime/rt/secrets/* (children) plus
//     rt/auth.json (exact — kept as the G1 deny-bound backstop; see
//     the map block comment: in the MODEL only the resolved target
//     denies read-tool access; live the exact key never fires a deny
//     but IS the filter guard against operator allows targeting the
//     credential path).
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

	// --- D4 (#2149): the opencode CONFIG dir under the home root —
	//     children deny. The live config artifact
	//     (/home/sandbox/.config/opencode/opencode.json) carries the
	//     opengist Bearer token and the agentd basic password in
	//     PLAINTEXT under an allowed tree; any agent could read it
	//     (verified on the live pod). Same accepted trade as #1777:
	//     agent bash/file tools lose the dir; the opencode server's own
	//     config read is not gated (external_directory gates tool
	//     invocations only). Sorts after "/home/sandbox/*" ('*' 0x2A <
	//     '.' 0x2E) — the deny is the last matching rule for every
	//     path under the dir. The bare dir itself stays allowed (the
	//     listing is not the exposure; only X/* keys fire denies). ---
	"/home/sandbox/.config/opencode/*": "deny",

	// --- credential-name denies (bash-typed tripwire; each sorts after
	//     the "/home/sandbox/*" allow: '*' 0x2A < '.' 0x2E — in the
	//     MODEL the deny is the LAST matching rule for every credential
	//     path; live, the bare/exact keys never fire a deny and the /*
	//     variants are what bite — residual 3(a)). #2149 D5 removed the
	//     five INERT exact-key denies (dead rules in a security floor:
	//     exact keys never fire a deny live, and every operator-allow
	//     pattern they could have stopped in the floor-dominance filter
	//     is already stopped by a surviving sibling or the /home/*
	//     parent): the bare names .git-credentials, .secrets, .ssh, the
	//     home auth.json, and the resolved rt/secrets directory. The
	//     engine verdicts are unchanged (those keys never fired); the
	//     honest posture for the bare names is ambient ask on the name
	//     + the children /* denies as the backstop. ---
	"/home/sandbox/.git-credentials/*": "deny",
	"/home/sandbox/.secrets/*":         "deny",
	"/home/sandbox/.ssh/*":             "deny",

	// --- /sys carve-out: cgroup2 is ro at the kernel level (runtime
	//     default — assert before trusting; see the residuals). BOTH
	//     keys, same bare-path rule as the home carve: without the bare
	//     key the directory itself denies (^/sys/.*$ matches it, the
	//     /* variant does not) — r4 finding 2.
	"/sys/fs/cgroup":   "allow",
	"/sys/fs/cgroup/*": "allow",

	// --- standalone pre-allows ---
	"/opencode/*": "allow",

	// --- A4 (#2149): the /exchange payload mount root, read-write. The
	//     root-level board-payload surface (workspace ↔ platform file
	//     exchange — board bodyFile/patchFile/planFile traffic), NOT
	//     under /workspace: before this key every board payload write
	//     was an ambient external_directory ask — the #1 permission-ask
	//     class. BOTH keys (bare + children), same rule as the other
	//     roots. No tier deny governs anything under /exchange, so no
	//     precedence coupling. ---
	"/exchange":   "allow",
	"/exchange/*": "allow",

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
	//     out-of-band, ungated by the permission model. #2149 D5 removed
	//     the inert exact deny for the rt/secrets DIRECTORY (its filter
	//     role is fully covered by the children key: any operator allow
	//     pattern that can match the directory or anything under it
	//     reopens "/sandbox-runtime/rt/secrets/*" and is dropped).
	//     rt/auth.json is the ONE kept exact deny — the G1 deny-bound
	//     backstop (#2149 ruleset: credential material = ambient ask +
	//     backstop): live it never fires (engine deny grammar, residual
	//     3), but it is NOT dead — allowReopensTierDeny evaluates it via
	//     the ported model, and it is the ONLY tier key covering the
	//     exact resolved-credential path (no parent, no sibling), so it
	//     is what drops an operator allow targeting
	//     /sandbox-runtime/rt/auth.json outright. ---
	"/sandbox-runtime/rt/auth.json": "deny",
	"/sandbox-runtime/rt/secrets/*": "deny",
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

// platformPermissionGateDomains is the #2149 NON-external_directory
// permission floor (ruleset G3/G4/G5 — the owner-approved scoped
// auto-allow's complement: the friction classes are auto-allowed in
// platformPermissionTiers and the settings default; the
// exfiltration-shaped classes stay human-gated HERE). Rendered into
// the TOP-LEVEL permission object by the writer (configwriter.go) and
// RE-STAMPED every rebuild — the tamper defense must extend beyond
// external_directory: the artifact is agent-writable, and without the
// re-stamp a seeded value in any other domain round-trips verbatim.
//
// Value shapes follow the pinned harness schema
// (testdata/opencode-config.schema.json, PermissionConfig) and the
// live-probed 1.18.35 grammar:
//   - "webfetch" is a BARE action string — the schema gives webfetch
//     no pattern grammar (PermissionActionConfig, not a rule map);
//     the host allowlist accumulates via persisted always-approvals
//     instead.
//   - "bash" is a command-pattern map (PermissionRuleConfig object
//     form) — the same Glob grammar the external_directory matcher
//     compiles, matched against the typed command.
//   - the opengist gist-creation MCP tool key is a bare action —
//     MCP tools surface as "<server>_<tool>" (the engine's transformed
//     name), and additionalProperties of PermissionConfig admits any
//     tool-name key as a PermissionRuleConfig.
//
// The gate is a FLOOR, not a pin: a stronger local verdict at a gate
// domain ("deny") is not a weakening and survives the re-stamp; only
// "allow" is a weakening and is replaced by the gate action. Map
// domains compose with seeded/user entries under the same findLast +
// byte-sorted-key precedence as external_directory: "*" (0x2A) sorts
// before every letter, so a broad allow-all does NOT defeat a gate
// key; an allow that can still match strings a gate rule governs
// (e.g. a deeper pattern sorting after it) is DROPPED by
// allowWeakensGateRule — the allowReopensTierDeny analysis, per-domain.
var platformPermissionGateDomains = map[string]any{
	// G3: webfetch → ask. Fetching arbitrary URLs stays human-gated
	// (network exfiltration of workspace content); hosts the human
	// approves accumulate via the persisted always-approvals.
	"webfetch": "ask",

	// G5: gh gist create/edit via bash → ask (exfil-of-content shape —
	// a gist publish IS a content upload). Tripwire-grade, stated
	// honestly: quoting bypasses exist ("bash -c 'gh gist create …'"
	// parses as a bash command, not a gh command) — the pod egress
	// lane is the real boundary; this rule is the checkpoint.
	"bash": map[string]string{
		"gh gist create*": "ask",
		"gh gist edit*":   "ask",
	},

	// G4: the opengist gist-creation MCP tool → ask (exfil-of-content
	// shape: create_gist uploads file content off-pod). The key is the
	// engine's transformed MCP tool name "<server>_<tool>" for the
	// "opengist" server's create_gist tool.
	"opengist_opengist-create_gist": "ask",
}

// gateDomains is the ordered (deterministic) domain list of
// platformPermissionGateDomains — map iteration order is random in Go;
// the render and the tests need a stable sequence.
func gateDomains() []string {
	out := make([]string, 0, len(platformPermissionGateDomains))
	for k := range platformPermissionGateDomains {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// allowWeakensGateRule reports whether an allow-valued pattern in a
// map-valued gate domain can match ANY string a gate rule of that
// domain governs — the allowReopensTierDeny analysis transposed from
// path denies to command gates: gate keys are exact commands or
// command globs (no trailing-"/\*" premise), so the gate's literal
// prefix is the bytes before its FIRST wildcard of either kind, and
// the pattern P (also exact or glob) intersects gate G iff:
//
//   - G exact: tierMatch(G, P) — P matches the concrete command;
//   - G glob with literal prefix g: with L the literal prefix of P,
//     iff L is empty (P matches anything), g is empty (G matches
//     anything), L extends g, or g extends L.
//
// Over-drops are conservative in the same direction as the tier
// filter: a pattern that cannot actually share a command with the
// gate is dropped only when its literal prefix prefixes the gate's —
// the safe direction for a floor that must not be weakened.
func allowWeakensGateRule(pattern, gateKey string) bool {
	// Normalize like the matcher (r6): the shared Glob helper
	// backslash-normalizes before compiling.
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	gateKey = strings.ReplaceAll(gateKey, "\\", "/")
	wild := strings.IndexAny(pattern, "*?")
	litPrefix := pattern
	if wild >= 0 {
		litPrefix = pattern[:wild]
	}
	gWild := strings.IndexAny(gateKey, "*?")
	if gWild < 0 {
		return tierMatch(gateKey, pattern)
	}
	gatePrefix := gateKey[:gWild]
	return litPrefix == "" || gatePrefix == "" ||
		strings.HasPrefix(litPrefix, gatePrefix) ||
		strings.HasPrefix(gatePrefix, litPrefix)
}

// weakensGateDomain reports whether an existing (seeded/operator)
// value at a gate domain would weaken the gate: only "allow" is a
// weakening ("ask" equals, "deny" exceeds the floor). A value of any
// other shape (bare "allow", an object carrying allow entries, or an
// unparseable/tampered blob) weakens when it can render an allow at
// the gate's scope.
func weakensGateDomain(existing json.RawMessage, gate map[string]string) bool {
	if len(existing) == 0 {
		return false
	}
	var action string
	if err := json.Unmarshal(existing, &action); err == nil {
		return action == "allow"
	}
	var m map[string]string
	if err := json.Unmarshal(existing, &m); err == nil {
		for k, v := range m {
			if v != "allow" {
				continue
			}
			for gk := range gate {
				if allowWeakensGateRule(k, gk) {
					return true
				}
			}
		}
		return false
	}
	// Unparseable at both shapes: tampered noise — the stamp replaces
	// it wholesale (treated as weakening).
	return true
}

// renderGateDomains stamps the platformPermissionGateDomains floor
// into the TOP-LEVEL permission object (perm — the live key's parsed
// map, mutated in place). Called from rebuildLocked on EVERY rebuild:
// the re-stamp IS the tamper defense — the artifact is agent-writable,
// and without it a seeded value in any non-external_directory domain
// would round-trip verbatim.
//
// Floor semantics (the gate is a MINIMUM, not a pin):
//   - an existing "deny" at a gate domain or gate key is STRONGER than
//     the gate and survives (ask/deny are not weakenings — the
//     external_directory ingress precedent);
//   - an existing "allow" (the only weakening) is replaced by the gate
//     action — at a map domain only after the per-domain drop of any
//     allow entry that can reopen a gate rule (allowWeakensGateRule,
//     the allowReopensTierDeny analysis transposed);
//   - everything else non-weakening survives and COMPOSES with the
//     gate under findLast (byte-sorted keys: "*" sorts before every
//     gate key, so a broad allow-all does not defeat the gate).
func renderGateDomains(perm map[string]json.RawMessage) error {
	for _, domain := range gateDomains() {
		existing, _ := perm[domain]

		switch gate := platformPermissionGateDomains[domain].(type) {
		case string:
			// Bare-action domain (webfetch; MCP tool keys per the pinned
			// schema's PermissionRuleConfig): the gate action replaces an
			// absent, weakening ("allow"), or tampered (unparseable)
			// existing value; "ask"/"deny" satisfy or exceed the floor
			// and round-trip untouched.
			action := ""
			if len(existing) > 0 {
				if err := json.Unmarshal(existing, &action); err != nil || action == "" {
					action = "allow" // unparseable/noise → treated as a weakening, replaced
				}
			}
			if action == "" || action == "allow" {
				j, err := json.Marshal(gate)
				if err != nil {
					return fmt.Errorf("gate domain %s: %w", domain, err)
				}
				perm[domain] = j
			}

		case map[string]string:
			// Map domain (bash command patterns): merge the existing map
			// (dropping allow entries that reopen a gate rule) with the
			// gate entries stamped last. A bare-string existing value
			// weakens only when it is "allow" (a blanket allow-all);
			// "ask"/"deny" satisfy or exceed the floor and round-trip
			// verbatim (no merge — the domain-wide verdict already covers
			// every gate rule).
			var action string
			if err := json.Unmarshal(existing, &action); err == nil && (action == "ask" || action == "deny") {
				continue
			}
			merged := make(map[string]string, len(gate))
			var m map[string]string
			if json.Unmarshal(existing, &m) == nil && m != nil {
				for k, v := range m {
					if v == "allow" {
						weakens := false
						for gk := range gate {
							if allowWeakensGateRule(k, gk) {
								weakens = true
								break
							}
						}
						if weakens {
							// Dropped: this allow can match strings a gate
							// rule governs and would sort after or collide
							// with it under findLast — the reopen.
							continue
						}
					}
					merged[k] = v
				}
			}
			for k, v := range gate {
				if cur, ok := merged[k]; ok && cur == "deny" {
					continue // stronger local policy at the gate key survives
				}
				merged[k] = v
			}
			j, err := json.Marshal(merged)
			if err != nil {
				return fmt.Errorf("gate domain %s: %w", domain, err)
			}
			perm[domain] = j
		}
	}
	return nil
}
