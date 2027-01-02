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
	"startAuthorityLoops":               {true, true, "the shared table: reseed, watchdog, presence publisher, zombie sweep, relay liveness (authority_loops.go; relay liveness was a sidecar GAP until tsk-savvy-javelin-recants)"},
	"refuseUnsupportedServerGeneration": {true, true, "boot opencode 1.x refusal"},
	"startBootCredentialSweep":          {true, true, "#2534 stale empty-key sweep (pi starts nothing)"},
	"waitForCredentialsVerified":        {true, true, "boot gate, not a loop"},
	"wireSidecarNotifierBus":            {true, true, "notifier + eventbus consumers + notifier loops"},
	"startBackgroundLoops":              {true, true, "SSE/fillGaps/pressure monitor/ops metrics/health; pi: piSidecarLoops (readiness + pi presence publisher)"},
	"maybeStartRelayInjector":           {true, true, "relay injector"},
	"wireHTTPServers":                   {true, true, "admin + user muxes"},
	"startToolNetAudit":                 {true, true, "tool-call network audit (tool-net stream) on the authority stream"},

	// Single-container only: agentd is the harness's parent there; in
	// sidecar mode the supervisor in the workspace container owns these.
	"startManagedProcess":          {true, false, "the harness child; sidecar: supervise-opencode/supervise-pi"},
	"runGoCacheTrimmer":            {true, false, "sidecar carries no GOCACHE; the supervisor runs it"},
	"watchAgentConfigForChanges":   {true, false, "sidecar: supervise-opencode watches the config in the workspace container"},
	"installAdmissionWatchRestart": {true, false, "sidecar: installAdmissionWatchRestartSidecar (control-socket restart)"},
	"boardPressureLoop":            {true, false, "reads the local cgroup; sidecar: startSidecarBoardPressureReporter (#2689)"},
	// Single-container only, NOT covered in sidecar mode (gaps the
	// inventory found; see the PR body).
	"startBootTurnReplay": {true, false, "GAP: sidecar runs no #2420 item-6 boot resume-replay"},

	// Sidecar only.
	"installAdmissionWatchRestartSidecar":     {false, true, "the socket-backed twin of installAdmissionWatchRestart"},
	"startSupervisorStatusPollerWithInterval": {false, true, "the supervisor link (generation boundaries, crash attribution)"},
	"startStateAuthorityReseed":               {false, true, "generation-change reseed from the poller; single: startManagedProcess's hook"},
	"startStagingSweeper":                     {false, true, "upload staging is a sidecar feature"},
	"startSidecarBoardPressureReporter":       {false, true, "#2689: the twin of boardPressureLoop; reads the workspace container's memory over the control socket"},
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

var startupCallPattern = regexp.MustCompile(`(?:^|[^\w])\.?((?:start|maybeStart|install|wire|run)[A-Z]\w*|boardPressureLoop|refuseUnsupportedServerGeneration|watchAgentConfigForChanges|waitForCredentialsVerified)\(`)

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
