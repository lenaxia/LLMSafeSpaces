// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// status_checker_factory.go — the ONE harness-selection point for the
// reload/drain status checkers (#2174, parent #2164 scope 6; the
// AgentConfigWriter ruling — pkg/agent/agentconfig.go, "analogous to
// registering a database driver" — applied to the status-probe seam).
//
// Pre-#2174 both consumers (the single-reload and bulk drain legs,
// handlers/agent_reload.go) wired agentoc.NewClient: GET /session/status
// against podIP:4096. On a pi pod 4096 is the supervise-pi bridge,
// which serves only /v1/pi/* — every opencode-shaped probe 404s, and
// WaitUntilIdle treats read failures as transient, so every drain-mode
// reload on pi burned to its full timeout. This is the selection point
// those factories route through instead: explicit arm selection keyed
// on the workspace's bound harness — no shape sniffing, no 404
// fallback, because a wrong-shaped probe is precisely the failure
// class this seam exists to prevent.
//
// Arms:
//   - pi      → pkg/agent/pi.StatusClient → GET /v1/pi/status (the
//     bridge route serving the supervisor's live harness_status
//     snapshot — the design-0055 busy authority on pi; the state
//     authority is nil on the pi sidecar leg and a per-session
//     get_state fan-out was rejected deliberately: a busy child queues
//     RPC behind in-flight work and could never report the busy state
//     a drain waits on).
//   - opencode/"" (the mixed-fleet encoding — nil/"" Harness on the
//     workspace row) → agentoc.NewClient → GET /session/status,
//     unchanged shape and address.

import (
	"context"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// newHarnessStatusCheckerFactory builds the harness-keyed
// SessionStatusChecker factory injected into both reload handlers. The
// harness argument is the workspace's bound harness ("" = opencode,
// the mixed-fleet encoding); podAddr is "podIP:agentPort".
func newHarnessStatusCheckerFactory(log *logger.Logger) func(harness, podAddr, password string) handlers.SessionStatusChecker {
	var zapLog *zap.Logger
	if log != nil {
		zapLog = log.ZapLogger()
	}
	return func(harness, podAddr, password string) handlers.SessionStatusChecker {
		switch agent.AgentType(harness) {
		case agent.AgentTypePi:
			return agentpi.NewStatusClient("http://"+podAddr, password, zapLog)
		case agent.AgentTypeOpenCode, "":
			// opencode and the "" mixed-fleet encoding: the original
			// arm, byte-identical probe shape.
			return agentoc.NewClient("http://"+podAddr, password, zapLog)
		default:
			// A harness with no arm here is a wiring gap, not a
			// default-harness probe: fail closed with the typed
			// verdict (the #2168 fail-open lesson — an unknown harness
			// probing the opencode shape is the wrong-shape burn this
			// seam exists to prevent; #2222 gap 1: the verdict is the
			// shared agent.UnknownHarnessError, errors.As-able).
			return unknownHarnessStatusChecker{harness: harness}
		}
	}
}

// unknownHarnessStatusChecker answers every probe with the typed
// fail-closed error naming the harness that has no status-checker arm.
type unknownHarnessStatusChecker struct {
	harness string
}

var _ handlers.SessionStatusChecker = unknownHarnessStatusChecker{}

func (c unknownHarnessStatusChecker) GetSessionStatuses(context.Context) (map[string]string, error) {
	return nil, &agent.UnknownHarnessError{
		Harness: c.harness,
		Site:    "status checker: no arm (add it at api/internal/app/status_checker_factory.go)",
	}
}
