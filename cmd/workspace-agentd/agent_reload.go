// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// agentReloadHandler reloads the agent's credential view. This is the
// only path in the system that calls dispose after Epic 27a ships.
// Harness-keyed arms (#2174, parent #2164 scope 6 — the
// AgentConfigWriter ruling applied to the reload seam):
//
//   - opencode (harness "" — the mixed-fleet encoding): the original
//     semantics, byte-identical — POST /instance/dispose against
//     opencode serve on the harness port; in-flight LLM streams are
//     aborted, sessions persist in SQLite.
//
//   - pi: honest no-op success. pi children read config at spawn (the
//     recorded piSupervisorProc.Restart ruling, pi_supervisor.go: the
//     ConfigWriter Apply IS the credential delivery — auth.json
//     !command keys re-resolve at first need, models.json dynamic keys
//     at request time), so there is no instance cache to dispose and a
//     blanket child restart would cut in-flight turns for nothing. The
//     response says so: {"harness":"pi","disposed":false}. A
//     session-aware restart decision remains reachable through the
//     control socket if a future pi config source ever returns
//     restartRequired=true (the seam contract, pkg/agent/agentconfig.go).
//
// Authentication: Basic auth against the workspace password at entry
// (#848) — the dispose is a disruption primitive, on BOTH arms (pi's
// no-op stays behind the gate so the disruption surface is not
// widened). Defense-in-depth on top of the NetworkPolicy (which
// allows only the API server pod to reach port 4097); see auth.go.
//
// Idempotent: opencode's InstanceStore short-circuits on
// already-disposed entries; the pi arm is a no-op by construction.
// Design 0051 US-3 (§D1): control-plane route. workspacePassword is BOTH
// an accepted credential and the CLIENT credential for the opencode
// dispose call (opencode's own auth — the sidecar retains it as a client
// secret by design). extraAuth carries additional ACCEPTED credentials
// (the agentdPassword in sidecar mode; D6.1 mixed-generation window).
// #848's gate stays; the credential SET widened.
// The reload seam's two arms, named for the statusz seam-routing block
// (#2192, epic #2164 Am. 10). reloadArmFor is the ONE arm-selection
// point: the handler's dispatch and the statusz reload:harness-aware
// leg both route through it — the leg compares the arm the LIVE route
// actually wired (recordReloadSeamArm, below) against the arm this
// pod's reported harness selects, so a hardcoded or missing key at
// either site flips the leg, never a silent wrong-shape probe.
const (
	reloadArmPi       = "pi:spawn-bounded-no-dispose"
	reloadArmOpencode = "opencode:instance-dispose"
	// reloadArmUnknown is the fail-closed "arm" an unknown harness
	// wires (#2222 gap 1): the route exists and answers, but with the
	// typed refusal — never an opencode-shaped probe. The recorded
	// value lets the statusz leg see and report exactly that.
	reloadArmUnknown = "unknown-harness:fail-closed"
)

// reloadArmFor names the reload arm a harness key selects. ""
// (the mixed-fleet opencode encoding) and "opencode" select the
// opencode arm; "pi" selects the pi arm. Any OTHER value fails
// CLOSED with the typed UnknownHarnessError (#2222 gap 1): the
// pre-#2222 arm sent opencode instance-dispose to ANY unknown
// harness — the wrong-shape-probe class this seam exists to prevent.
func reloadArmFor(harness string) (string, error) {
	switch agent.AgentType(harness) {
	case agent.AgentTypePi:
		return reloadArmPi, nil
	case agent.AgentTypeOpenCode, "":
		return reloadArmOpencode, nil
	default:
		return "", &agent.UnknownHarnessError{
			Harness: harness,
			Site:    "agent reload arm selection",
		}
	}
}

// reloadSeamMu + reloadSeamArm carry the arm the /v1/agent/reload route
// ACTUALLY wired (recorded at handler construction, read per statusz
// render) — the seamPiBusyStatuses precedent: package-scoped wiring
// fact, mutex-guarded, "" until the route is wired.
var (
	reloadSeamMu  sync.RWMutex
	reloadSeamArm string
)

// recordReloadSeamArm records the reload seam's wired arm.
func recordReloadSeamArm(arm string) {
	reloadSeamMu.Lock()
	defer reloadSeamMu.Unlock()
	reloadSeamArm = arm
}

// reloadSeamArmNow reads the wired arm; "" = the route never wired (a
// reload-seam regression the statusz leg reports, never hides).
func reloadSeamArmNow() string {
	reloadSeamMu.RLock()
	defer reloadSeamMu.RUnlock()
	return reloadSeamArm
}

func agentReloadHandler(log *zap.Logger, harness string, workspacePassword string, extraAuth ...string) http.HandlerFunc {
	// The arm is resolved ONCE at construction and recorded for the
	// statusz seam-routing block — the leg sees what the route serves.
	// An unknown harness wires the FAIL-CLOSED arm (#2222 gap 1): the
	// route answers the typed refusal, never an opencode dispose
	// probe (the wrong-shape burn the pre-#2222 arm performed).
	arm, armErr := reloadArmFor(harness)
	if armErr != nil {
		log.Error("agent reload: refusing to wire an arm for an unknown harness — the route fails closed",
			zap.String("harness", harness), zap.Error(armErr))
		arm = reloadArmUnknown
	}
	recordReloadSeamArm(arm)
	return func(w http.ResponseWriter, r *http.Request) {
		if !checkBasicAuthAny(r, append([]string{workspacePassword}, extraAuth...)...) {
			rejectUnauthorized(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if armErr != nil {
			// Fail closed: the typed verdict names the harness; no
			// probe of any shape runs. 502 (the route's existing
			// "cannot serve this request" class), retryable once the
			// harness value is fixed at the source.
			log.Error("agent reload: unknown harness — fail closed", zap.String("harness", harness), zap.Error(armErr))
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":   armErr.Error(),
				"harness": harness,
			})
			return
		}

		if arm == reloadArmPi {
			// Pi reload semantics: the credential delivery is the
			// ConfigWriter apply that already ran on the resync; children
			// read config at spawn. No instance dispose exists on pi —
			// probing the opencode shape would 404 at the bridge and
			// report a failure the apply already succeeded past.
			log.Info("agent reload: pi harness — children read config at spawn; nothing to dispose")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"harness": "pi", "disposed": false})
			return
		}

		oc := opencode.NewClient(
			fmt.Sprintf("http://localhost:%d", agentd.AgentPort),
			workspacePassword,
			log,
			// #2269: the client is GENERATION-PINNED — the process latch
			// (server_generation.go), the same wiring the credential
			// stager carries. The pre-port construction was unpinned: a
			// 2.x pod left the client on the V1 route set, and the dispose
			// POST hit the deleted route group (405) while the reload
			// route answered nothing. The latch is a memory read at
			// construction, never a wire probe; the re-pin per call is the
			// boot-window convergence (a late latch answer converges the
			// next call — the atom-ic re-pin discipline).
			opencode.WithServerGeneration(agentdServerGeneration.Load()),
		)
		oc.PinServerGeneration(agentdServerGeneration.Load())

		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()

		if err := oc.DisposeInstance(ctx); err != nil {
			log.Error("agent reload: dispose failed", zap.Error(err))
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "dispose failed: " + err.Error(),
			})
			return
		}

		log.Info("agent reload: dispose succeeded")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"disposed": true})
	}
}
