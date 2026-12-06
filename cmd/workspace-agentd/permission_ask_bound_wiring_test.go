// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// permission_ask_bound_wiring_test.go — the #2191 leg-consumption pin:
// the deny-bound knob resolves once at the authority construction entry
// (sessionstate.New) and the OPENCODE harness leg consumes that single
// site through its production wiring (newStateAuthority — the real boot
// probes, the real actor). Pre-#2191 the leg resolved the env knob
// itself; post-#2191 the leg leaves Config.PermissionAskBound unset and
// the construction site resolves it. The pin guards the consumption: an
// env-set bound must reach the leg-constructed authority — the mutation
// class it reddens under is a leg that hardcodes or ignores the knob
// (the drift the round-2 audit flagged).
//
// The pi leg carries the same construction (newPiStateAuthority also
// leaves the field to New) but is a permission-less harness by design —
// its actor has no answer_question surface (errPiActionUnsupported) —
// so a deny can never fire there; its consumption is structural (the
// Config literal no longer resolves the knob), covered by the
// construction pins in the sessionstate package.

// TestPin_2191_OpencodeLegConsumesConstructionResolution: env
// LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND=1 → the production-wired
// opencode leg's authority denies a board worker's aged ask at the
// env-resolved bound, forwarding the reject reply (with the deny
// feedback naming the resolved bound) to the harness.
func TestPin_2191_OpencodeLegConsumesConstructionResolution(t *testing.T) {
	var mu sync.Mutex
	var replies []map[string]any

	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "1.18.15"})
		case strings.HasPrefix(r.URL.Path, "/api/session/"):
			// The V2 namespace is absent on the pinned harness shape
			// (the with2145Harness posture): only the switchAgent probe
			// consults it; answer_question is declared unconditionally.
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/permission/") && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			replies = append(replies, body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && (r.URL.Path == "/question" || r.URL.Path == "/permission"):
			// The honest post-reply registry: the ask was dropped when
			// the reply landed (the deny forward happened first — the
			// arm runs before the lease diff in every pass).
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", "1")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	sid := "ses_w2191_leg"
	boardWorkerSessions.record(sid) // the spawner-minted claim
	authority.IngestForTest(&abiv1.Event{
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
		SessionId: sid,
		Input: &abiv1.InputRequest{
			Id: "per_w2191", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION,
			Permission: "bash", Tool: &abiv1.ToolRef{CallId: "call_w2191"},
		},
	})
	time.Sleep(1300 * time.Millisecond) // past the 1s env-resolved bound

	stats := authority.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied,
		"the env knob reached the leg's authority through the construction site")

	mu.Lock()
	require.Len(t, replies, 1, "exactly one deny forward through the production actor")
	reply, message := replies[0]["reply"], replies[0]["message"]
	mu.Unlock()
	require.Equal(t, "reject", reply, "the bound resolves DENIED")
	msg, _ := message.(string)
	require.Contains(t, msg, "1s", "the deny feedback names the construction-resolved bound")

	// The resolution folds (the production shape: the harness's
	// INPUT_RESOLVED event lands on the stream after the reply; the
	// fold is idempotent with the lease diff's resolve-by-absence).
	authority.IngestForTest(&abiv1.Event{
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED,
		SessionId: sid,
		Input:     &abiv1.InputRequest{Id: "per_w2191"},
	})
	st := authority.State()
	require.NotNil(t, st.Sessions[sid], "the session stays projected")
	require.Empty(t, st.Sessions[sid].PendingInputs, "the resolution folded — the turn proceeds")
	require.EqualValues(t, 1, authority.Metrics().PermissionAskDenied, "the cumulative metric counts the deny")
}
