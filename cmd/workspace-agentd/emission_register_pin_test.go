package main

// The #2469 emission-register pins — born-red per docs/testing/bug-to-pin-procedure.md.
//
// The defect shape (#2469, issuecomment-7988153868's candidate 3, root-caused at
// the emission id-join seam): when the pod's phrase replica cannot resolve a
// harness session id, contract-stream frames leave harness-keyed with NO
// additive internal id (the heal window's passthrough, authority.go wireEvent) —
// a shape the frontend can never join (sessionAliases.ts learnSessionAlias
// requires the pair; ChatPage's first gate drops every non-matching session id).
// The existing repair was a PULL ONLY: a session the platform index lacks has
// no registry row, so every pull returns unresolved and the frames leave
// harness-keyed FOREVER — the no-streaming / no-live-appearance /
// reload-required shape (reload works: REST history is phrase-keyed through
// the API's own index translation).
//
// The fix: the warm worker's miss path gains the REGISTER arm (the idempotent
// platform mint — POST /internal/v1/session-register) AFTER the pull (the pull
// cadence is the worker's contract — the register never gates it; the next
// cycle's pull converges), plus the emission seam's own visibility (the
// agentd_emission_unresolved_phrase_total counter + the loud-once warn — the
// #2367 owning-pod lesson at the emission seam). The pins below redden against
// the pre-fix tree (no register call, no convergence, no counter) and green
// post-fix.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// pinERPlatform is the fake platform API the register-arm pins drive: the
// registry lists NOTHING until the session is registered (the #2470
// registration-gap shape), then serves the minted phrase.
type pinERPlatform struct {
	mu          sync.Mutex
	registered  map[string]int
	registryGET int
	phrase      string
}

func (p *pinERPlatform) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/session-registry":
			p.mu.Lock()
			p.registryGET++
			rows := make([]gin_H, 0)
			for sid := range p.registered {
				rows = append(rows, gin_H{"sessionID": sid, "shortID": p.phrase})
			}
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": rows})
		case "/internal/v1/session-register":
			var req struct {
				WorkspaceID string `json:"workspaceID"`
				SessionID   string `json:"sessionID"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SessionID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			p.mu.Lock()
			p.registered[req.SessionID]++
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"shortID": p.phrase})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{}"))
		}
	})
}

// gin_H is gin.H without the import (the pin stays in package main).
type gin_H = map[string]any

// pinERSetup wires the pod env the automation seam reads (the same env the
// board_sub_wake battery drives), a cold replica, and fresh warm state.
// Returns the platform recorder.
func pinERSetup(t *testing.T) *pinERPlatform {
	t.Helper()

	platform := &pinERPlatform{registered: map[string]int{}, phrase: "calm-pin-phrase"}
	srv := httptest.NewServer(platform.handler())
	t.Cleanup(srv.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("pin-sa-token"), 0o600))

	t.Setenv("WORKSPACE_ID", "ws-pin-er")
	t.Setenv("LLMSAFESPACE_API_URL", srv.URL)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", tokenFile)

	// A COLD replica at a temp path — the pre-boot state the production
	// miss rides (no registry knowledge at all).
	oldStore := sessionShortIDsAtomic.Load()
	sessionShortIDsAtomic.Store(newSessionShortIDStore(filepath.Join(t.TempDir(), "replica.json")))
	t.Cleanup(func() { sessionShortIDsAtomic.Store(oldStore) })

	// Fresh warm worker state (process globals — the pin owns them for its
	// lifetime) and an injectable pull floor so the cycle is fast.
	warmMu.Lock()
	oldPending, oldBackoff, oldWarned := warmPending, warmBackoff, warmEmissionWarned
	warmPending = map[string]struct{}{}
	warmBackoff = map[string]shortIDWarmBackoff{}
	warmEmissionWarned = map[string]struct{}{}
	warmMu.Unlock()
	t.Cleanup(func() {
		warmMu.Lock()
		warmPending, warmBackoff, warmEmissionWarned = oldPending, oldBackoff, oldWarned
		warmMu.Unlock()
	})

	oldFloor := shortIDWarmMinPullInterval
	shortIDWarmMinPullInterval = time.Millisecond
	t.Cleanup(func() { shortIDWarmMinPullInterval = oldFloor })

	// Silence the production warn for the pin's own output (the loud-once
	// warn still fires — the counter assertion pins it).
	oldLog := log
	log = zap.NewNop()
	t.Cleanup(func() { log = oldLog })

	return platform
}

// pinERDriveWorker runs ONE warm-worker cycle against the pin's own
// context — the worker's internals (pull → register → settle), not the
// process singleton, so the pin is deterministic. done reports
// the cycle's first settled state (the id resolved OR backoff-stamped).
func pinERDriveWorker(t *testing.T, id string, waitFor func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	warmSessionShortIDsOnMiss(id)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shortIDWarmWorker(ctx)
	}()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case <-deadline:
			cancel()
			<-done
			return
		case <-time.After(10 * time.Millisecond):
		}
		if waitFor() {
			cancel()
			<-done
			return
		}
	}
}

// TestPin_ER_UnresolvedEmissionRegistersAndConverges is THE #2469 pin: an
// emission miss for a live session the platform index lacks must REGISTER
// the session (the idempotent mint) and CONVERGE — the next emission
// carries the phrase, so the contract-stream frames join the phrase-keyed
// chat view and the live plane works without a reload.
//
// Born-RED against the pre-fix tree: the pull-only repair never calls the
// register endpoint and never converges (the registry lists nothing —
// 'delivered 0 phrases, want 1'), the exact no-streaming shape.
func TestPin_ER_UnresolvedEmissionRegistersAndConverges(t *testing.T) {
	platform := pinERSetup(t)

	const harnessID = "ses_pin_unregistered"

	// The emission miss (the production path: an unresolved contract-stream
	// frame's session id hits the translator).
	phrase := emissionIDTranslator(harnessID)
	require.Empty(t, phrase, "the cold replica must miss (the pre-fix shape's premise)")

	// The warm worker's cycle: pull → register → settle (the register
	// never gates the pull).
	pinERDriveWorker(t, harnessID, func() bool {
		return currentSessionShortIDs().shortIDFor(harnessID) != ""
	})

	platform.mu.Lock()
	registers := platform.registered[harnessID]
	platform.mu.Unlock()

	assert.GreaterOrEqual(t, registers, 1,
		"the unresolved emission must drive the platform REGISTER arm (the idempotent mint) — a pull-only repair cannot converge a session the index lacks")

	got := emissionIDTranslator(harnessID)
	assert.Equal(t, platform.phrase, got,
		"the emission must converge on the minted phrase — subsequent contract-stream frames carry the pair and the phrase-keyed chat view joins them (the no-streaming shape closed)")
}

// TestPin_ER_RegisteredSessionNeverReRegisters pins the arm's idempotence
// guard: an id the replica already resolves never re-registers (the hot
// path's discipline — the register fires from the MISS, never per frame).
func TestPin_ER_RegisteredSessionNeverReRegisters(t *testing.T) {
	platform := pinERSetup(t)
	platform.mu.Lock()
	platform.registered["ses_pin_known"] = 0
	platform.mu.Unlock()

	const harnessID = "ses_pin_known"
	// The replica KNOWS the session (the boot pull's normal state).
	currentSessionShortIDs().put(platform.phrase, harnessID)

	require.Equal(t, platform.phrase, emissionIDTranslator(harnessID),
		"a replica-resolved session emits the phrase (the healthy path)")
	assert.Equal(t, 0, platform.registered[harnessID],
		"a resolved session must never drive the register arm (the miss owns it)")
}

// TestPin_ER_EmissionUnresolvedCountedAndWarnedOnce pins the visibility
// arm (#2367's owning-pod lesson at the emission seam): every unresolved
// emission frame is counted; the session's FIRST miss warns once — a hot
// delta stream costs one warn, never one per frame.
//
// Born-RED against the pre-fix tree: the counter did not exist and the
// miss was silent.
func TestPin_ER_EmissionUnresolvedCountedAndWarnedOnce(t *testing.T) {
	pinERSetup(t)

	const harnessID = "ses_pin_dark"
	const workspace = "ws-pin-er"

	// (Re)build the package metrics around a FRESH registry so the pin's
	// counter starts at zero even if a sibling test already incremented
	// the shared collector (promauto registers on the default registry;
	// the pin reads the ABSOLUTE delta across its own emissions instead —
	// the admission_watch precedent).
	before := testutil.ToFloat64(pkgOpsMetrics.emissionUnresolved.WithLabelValues(workspace))

	for i := 0; i < 5; i++ {
		if got := emissionIDTranslator(harnessID); got != "" {
			t.Fatalf("the cold replica must miss, got %q", got)
		}
	}

	after := testutil.ToFloat64(pkgOpsMetrics.emissionUnresolved.WithLabelValues(workspace))
	assert.Equal(t, before+5, after,
		"every unresolved emission frame must be counted (the never-works shape's smoke detector — a live plane dead to unresolved ids is visible from the pod alone)")

	// The warn-once discipline: the five emissions above consumed the
	// episode's single warn for harnessID (the first emission owned it —
	// recordEmissionUnresolved calls emissionMissFirstWarn), so a direct
	// ask is already-warned. A FRESH id's first ask owns its warn.
	assert.False(t, emissionMissFirstWarn(harnessID),
		"a warned session never re-warns inside its episode (a hot stream costs one warn — the five emissions above own it)")

	const fresh = "ses_pin_fresh_warn"
	assert.True(t, emissionMissFirstWarn(fresh), "a fresh id's FIRST miss owns the warn")
	assert.False(t, emissionMissFirstWarn(fresh), "the same episode never re-warns")
}

// TestPin_ER_ArchivedSessionSkipsRegister pins the ghost-guard: an id in
// the pod's freshness-gated archived set never drives the register arm —
// the register arm must not re-mint rows the platform has archived away
// (the usage bridge's r2-finding-4 ghost-row class stays closed).
func TestPin_ER_ArchivedSessionSkipsRegister(t *testing.T) {
	platform := pinERSetup(t)

	// The archived-set cache is process-global; seed it directly with the
	// pin's id (the freshness gate reads archivedSetCacheFetchedAt — the
	// same cache forceArchivedSetRefresh fills — seeded fresh here).
	archivedSetCacheMu.Lock()
	oldVal, oldAt, oldFetched := archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt
	archivedSetCacheVal = map[string]bool{"ses_pin_archived": true}
	archivedSetCacheAt = time.Now()
	archivedSetCacheFetchedAt = time.Now()
	archivedSetCacheMu.Unlock()
	t.Cleanup(func() {
		archivedSetCacheMu.Lock()
		archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt = oldVal, oldAt, oldFetched
		archivedSetCacheMu.Unlock()
	})

	pinERDriveWorker(t, "ses_pin_archived", func() bool {
		// The settle's backoff stamp IS the cycle's completion signal for
		// a never-converging (archived) id.
		warmMu.Lock()
		defer warmMu.Unlock()
		_, tracked := warmBackoff["ses_pin_archived"]
		return tracked
	})

	platform.mu.Lock()
	registers := platform.registered["ses_pin_archived"]
	platform.mu.Unlock()

	assert.Equal(t, 0, registers,
		"an archived session never drives the register arm (the ghost-row class stays closed)")
}
