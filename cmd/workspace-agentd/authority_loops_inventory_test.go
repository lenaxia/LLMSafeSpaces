// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// startupInventory is the per-topology inventory of every background
// loop / starter the two entry points call directly (the 2026-12-29 P0
// follow-up: the copies drifted and nothing noticed). single =
// main()'s call site; sidecar = runSidecarCommand or buildSidecarDeps
// (opencode and pi share that body; the pi/opencode split is on the
// note). A starter present in only one topology MUST say why. When
// single-container mode is removed (tsk-claret-octave-upholds), drop the
// single column and the single-only rows.
type startupInventoryRow struct {
	single, sidecar bool
	note            string
}

var startupInventory = map[string]startupInventoryRow{
	// Shared by both entry points.
	"startAuthorityLoops":        {true, true, "the shared table: reseed, watchdog, presence publisher, zombie sweep, boot turn replay (authority_loops.go)"},
	"resolveServerGeneration":    {true, true, "#2238 boot generation pin"},
	"startBootCredentialSweep":   {true, true, "#2534 stale empty-key sweep (pi starts nothing)"},
	"waitForCredentialsVerified": {true, true, "boot gate, not a loop"},
	"wireSidecarNotifierBus":     {true, true, "notifier + eventbus consumers + notifier loops"},
	"startBackgroundLoops":       {true, true, "SSE/fillGaps/pressure monitor/ops metrics/health; pi: piSidecarLoops (readiness + pi presence publisher)"},
	"maybeStartRelayInjector":    {true, true, "relay injector"},
	"wireHTTPServers":            {true, true, "admin + user muxes"},

	// Single-container only: agentd is the harness's parent there; in
	// sidecar mode the supervisor in the workspace container owns these.
	"startManagedProcess":          {true, false, "the harness child; sidecar: supervise-opencode/supervise-pi"},
	"runGoCacheTrimmer":            {true, false, "sidecar carries no GOCACHE; the supervisor runs it"},
	"watchAgentConfigForChanges":   {true, false, "sidecar: supervise-opencode watches the config in the workspace container"},
	"installAdmissionWatchRestart": {true, false, "sidecar: installAdmissionWatchRestartSidecar (control-socket restart)"},
	// Started in every topology, but not inline in sidecar mode: the
	// sidecar-opencode leg arms it through authorityLoopTable's
	// boot_turn_replay row (pinned by TestStartupInventory_TableStarted);
	// main() fires it inline after its credential + SSE-connect gates;
	// pi's startPiTurnResumeSupervisor runs its own boot leg.
	"startBootTurnReplay": {true, false, "single: inline after the gates; sidecar-opencode: authorityLoopTable row boot_turn_replay; sidecar-pi: startPiTurnResumeSupervisor's boot leg"},
	// Single-container only, NOT covered in sidecar mode (gaps the
	// inventory found; see the PR body).
	"boardPressureLoop":  {true, false, "GAP: sidecar pushes no #1747 resource pressure / #2265 spawn_defer"},
	"startRelayLiveness": {true, false, "GAP: sidecar healthz carries no US-72.4 relay liveness"},

	// Sidecar only.
	"installAdmissionWatchRestartSidecar":     {false, true, "the socket-backed twin of installAdmissionWatchRestart"},
	"startSupervisorStatusPollerWithInterval": {false, true, "the supervisor link (generation boundaries, crash attribution)"},
	"startStateAuthorityReseed":               {false, true, "generation-change reseed from the poller; single: startManagedProcess's hook"},
	"startStagingSweeper":                     {false, true, "upload staging is a sidecar feature"},
	"wirePiSidecarAuthority":                  {false, true, "pi only: the pi authority + event pump"},
	"startPiTurnResumeSupervisor":             {false, true, "pi only; opencode uses the sseTracker.onTurnEvent hook"},
	"installPiArchivedRelease":                {false, true, "pi only: release-on-archive hook"},
	"runArchivedReleaseLoop":                  {false, true, "pi only"},
}

// Calls the scan matches that are not background loops.
var startupInventoryIgnore = map[string]bool{
	"runShutdown": true, "runSupervisorSelfVerify": true, "runSidecarBootSecrets": true,
	"runInitFSCommand": true, "runSuperviseOpencodeCommand": true, "runSupervisePiCommand": true,
	"runSidecarCommand": true, "runMaterializeCommand": true, "runBootstrapCommand": true,
	"runRedactCommand": true, "runScrubLegacyKeysCommand": true,
}

var startupCallPattern = regexp.MustCompile(`(?:^|[^\w])\.?((?:start|maybeStart|install|wire|run)[A-Z]\w*|boardPressureLoop|resolveServerGeneration|watchAgentConfigForChanges|waitForCredentialsVerified)\(`)

func startupCalls(t *testing.T, sites ...[2]string) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	for _, s := range sites {
		for _, line := range strings.Split(entryFuncBody(t, s[0], s[1]), "\n") {
			l := strings.TrimSpace(line)
			if strings.HasPrefix(l, "//") || strings.HasPrefix(l, "func ") {
				continue
			}
			for _, m := range startupCallPattern.FindAllStringSubmatch(l, -1) {
				if !startupInventoryIgnore[m[1]] {
					found[m[1]] = true
				}
			}
		}
	}
	return found
}

// TestStartupInventory_MatchesEntryPoints fails when a starter is added
// to (or dropped from) either entry point without updating the
// inventory — the drift that let the opencode sidecar boot without its
// presence publisher.
func TestStartupInventory_MatchesEntryPoints(t *testing.T) {
	single := startupCalls(t, [2]string{"main.go", "main"})
	sidecar := startupCalls(t,
		[2]string{"sidecar_mode.go", "runSidecarCommand"},
		[2]string{"sidecar_mode.go", "buildSidecarDeps"})

	var problems []string
	for name, row := range startupInventory {
		if single[name] != row.single {
			problems = append(problems, name+": main() call present="+bstr(single[name])+", inventory says "+bstr(row.single))
		}
		if sidecar[name] != row.sidecar {
			problems = append(problems, name+": sidecar call present="+bstr(sidecar[name])+", inventory says "+bstr(row.sidecar))
		}
		if row.single != row.sidecar {
			require.NotEmpty(t, strings.TrimSpace(row.note), "%s: a one-topology starter needs its reason", name)
		}
	}
	for _, set := range []map[string]bool{single, sidecar} {
		for name := range set {
			if _, ok := startupInventory[name]; !ok {
				problems = append(problems, name+": not in startupInventory — declare it (and its per-topology exception)")
			}
		}
	}
	sort.Strings(problems)
	require.Empty(t, problems)
}

func bstr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// TestStartupInventory_TableStarted pins the inventory rows whose sidecar
// start is an authorityLoopTable row rather than an inline call: the row
// must exist, start in sidecar-opencode, and be skipped (with a reason)
// only where another starter covers it.
func TestStartupInventory_TableStarted(t *testing.T) {
	var row *authorityLoop
	for i := range authorityLoopTable {
		if authorityLoopTable[i].name == "boot_turn_replay" {
			row = &authorityLoopTable[i]
		}
	}
	require.NotNil(t, row, "startBootTurnReplay's inventory row says the sidecar starts it via the boot_turn_replay table row")
	_, skipped := row.skip[topologySidecarOpencode]
	require.False(t, skipped, "sidecar-opencode must start the boot turn replay (the pre-fix GAP)")
	require.Contains(t, row.skip, topologySingleContainer)
	require.Contains(t, row.skip, topologySidecarPi)
	require.True(t, startupInventory["startBootTurnReplay"].single)
	require.Contains(t, entryFuncBody(t, "sidecar_mode.go", "runSidecarCommand"), "startPiTurnResumeSupervisor(",
		"the pi skip relies on the pi resume supervisor's boot leg")
}
