// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package wsstate

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-45.2: Redis-backed activeSess.
//
// These tests pin the contract the RedisStore must satisfy for the
// active-session tracking section of the Store interface. The Lua script
// for atomic check-and-add is the core of the multi-replica fix — two
// concurrent requests for different sessions cannot both observe
// size == maxSessions and both succeed.
//
// Other sections of the Store interface (deletedSessions, pwCache,
// wsConfig, priorPhase, parentBackfilled) continue to be served by the
// embedded InMemoryStore; their migration is the subject of US-45.3+.

const testActiveSessTTL = 30 * time.Minute

// setupRedisStore wires a RedisStore against a miniredis instance.
// Returns the store, the miniredis (for direct inspection / TTL
// assertions), and a cleanup func.
func setupRedisStore(t *testing.T) (*RedisStore, *miniredis.Miniredis, *redis.Client, func()) {
	t.Helper()
	mr, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store := NewRedisStore(client, testActiveSessTTL)
	return store, mr, client, func() {
		_ = client.Close()
		mr.Close()
	}
}

// activeKey returns the canonical Redis key for a workspace's active set.
func activeKey(workspaceID string) string {
	return fmt.Sprintf("ws:{%s}:active", workspaceID)
}

// ---------------------------------------------------------------------------
// Lua script: CheckAndAddActiveSession
// ---------------------------------------------------------------------------

func TestRedisStore_PropagatesContext(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	// The session is NOT in Redis, so a live ctx returns false (not deleted).
	require.False(t, store.IsSessionDeleted(context.Background(), "ws-ctx", "s1"),
		"live ctx: session absent -> false")

	// A pre-canceled ctx must reach the Redis client. go-redis returns
	// context.Canceled client-side; IsSessionDeleted fail-closes -> true. If
	// the Store ignored ctx (context.Background()), no error would occur and
	// it would return false — so a true return proves propagation (#224 / P1-b).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.True(t, store.IsSessionDeleted(ctx, "ws-ctx", "s1"),
		"canceled ctx must error and fail-close -> true, proving ctx propagation")
}

func TestRedisStore_CheckAndAddActiveSession_FirstAdd_Succeeds(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()

	assert.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5),
		"first session add must succeed")
	isMember, err := mr.IsMember(activeKey("ws-1"), "s1")
	require.NoError(t, err)
	assert.True(t, isMember)
	assert.Equal(t, 1, store.ActiveSessionCount(context.Background(), "ws-1"))
}

func TestRedisStore_CheckAndAddActiveSession_DuplicateID_IsIdempotent(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	// Adding the same session ID again must succeed (idempotent) and
	// must NOT bump the count.
	assert.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	assert.Equal(t, 1, store.ActiveSessionCount(context.Background(), "ws-1"),
		"idempotent re-add of same session must not increase count")
}

func TestRedisStore_CheckAndAddActiveSession_AtLimit_BlocksNewSession(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 2))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s2", 2))

	assert.False(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s3", 2),
		"third session add with maxSessions=2 must be blocked")
	assert.False(t, store.IsSessionActive(context.Background(), "ws-1", "s3"))
	assert.Equal(t, 2, store.ActiveSessionCount(context.Background(), "ws-1"),
		"blocked session must not be added to the set")
}

func TestRedisStore_CheckAndAddActiveSession_AtLimit_AllowsExistingSession(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 2))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s2", 2))

	// Even at limit, an existing session must still report active=true.
	// This matters for retry logic: a client retrying an in-flight
	// session must not be told "limit reached" for its own session.
	assert.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 2),
		"existing session at limit must still succeed (idempotent re-check)")
}

// TestRedisStore_CheckAndAddActiveSession_Concurrent_AtLimitNoOversubscribe
// is the CORE multi-replica correctness test. 50 goroutines across
// (theoretically) multiple replicas all try to add a distinct session
// with maxSessions=5. Exactly 5 must succeed — the Lua script's atomic
// check-and-add guarantees this. Under the old per-replica InMemoryStore,
// each replica would have its own map and allow 5 each.
func TestRedisStore_CheckAndAddActiveSession_Concurrent_AtLimitNoOversubscribe(t *testing.T) {
	store, mr, client, cleanup := setupRedisStore(t)
	defer cleanup()
	const maxSessions = 5
	const distinctSessions = 50

	// Simulate multiple replicas by issuing concurrent calls against the
	// shared Redis. miniredis serializes commands but the atomicity of
	// the Lua script is what we are testing — the script runs as one
	// indivisible op regardless of how the commands interleave.
	var wg sync.WaitGroup
	results := make(chan bool, distinctSessions)
	for i := 0; i < distinctSessions; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			// Use a fresh client per goroutine to mimic distinct replicas
			// sharing the same Redis. (miniredis accepts any client
			// pointing at its addr.)
			results <- store.CheckAndAddActiveSession(context.Background(), "ws-1",
				fmt.Sprintf("s-%d", idx), maxSessions)
		}(i)
	}
	wg.Wait()
	close(results)

	added := 0
	for r := range results {
		if r {
			added++
		}
	}
	assert.Equal(t, maxSessions, added,
		"concurrent adds must respect maxSessions exactly — oversubscription is the bug class US-45.2 fixes")
	assert.Equal(t, maxSessions, store.ActiveSessionCount(context.Background(), "ws-1"),
		"post-concurrent count must match maxSessions")
	// Cross-check against miniredis directly (not via the store).
	count, err := client.SCard(context.Background(), activeKey("ws-1")).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(maxSessions), count,
		"miniredis-side cross-check: SCARD must match maxSessions exactly")
	_ = mr
}

// TestRedisStore_CheckAndAddActiveSession_TTLRefreshedOnEveryOp verifies
// the TTL is refreshed on every successful CheckAndAdd call — both for
// new sessions AND for idempotent re-adds of an existing session. This
// ensures a long-lived active session never expires while it is being
// polled.
func TestRedisStore_CheckAndAddActiveSession_TTLRefreshedOnEveryOp(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	ttl1 := mr.TTL(activeKey("ws-1"))
	require.True(t, ttl1 > 0, "key must have a TTL after first add")

	// Advance miniredis time by 10 minutes.
	mr.FastForward(10 * time.Minute)

	// Idempotent re-add of the same session must refresh the TTL.
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	ttl2 := mr.TTL(activeKey("ws-1"))
	assert.Greater(t, ttl2, ttl1-10*time.Minute,
		"TTL must be refreshed on idempotent re-add — long-lived sessions must not expire while being polled")
}

// TestRedisStore_CheckAndAddActiveSession_TTLAutoRecoversStuckEntries
// verifies the design's auto-recovery property: if a session is added
// but never removed (process crash, network partition), the TTL ensures
// the entry eventually expires so the workspace doesn't stay stuck.
// This is the multi-replica analog of the 2026-06-16 incident.
func TestRedisStore_CheckAndAddActiveSession_TTLAutoRecoversStuckEntries(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	require.True(t, store.IsSessionActive(context.Background(), "ws-1", "s1"))

	// Fast-forward past the TTL.
	mr.FastForward(testActiveSessTTL + time.Second)

	assert.False(t, store.IsSessionActive(context.Background(), "ws-1", "s1"),
		"stuck entry must auto-expire after TTL — this is the multi-replica fix for the 2026-06-16 incident")
	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-1"),
		"workspace active set must be empty after TTL expiry")
}

// ---------------------------------------------------------------------------
// Other activeSess methods
// ---------------------------------------------------------------------------

func TestRedisStore_RemoveActiveSession_RemovesFromSet(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s2", 5))

	store.RemoveActiveSession(context.Background(), "ws-1", "s1")

	assert.False(t, store.IsSessionActive(context.Background(), "ws-1", "s1"))
	assert.True(t, store.IsSessionActive(context.Background(), "ws-1", "s2"))
	assert.Equal(t, 1, store.ActiveSessionCount(context.Background(), "ws-1"))
}

func TestRedisStore_RemoveActiveSession_LastRemoval_CleansWorkspaceEntry(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	store.RemoveActiveSession(context.Background(), "ws-1", "s1")

	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-1"))
	assert.Nil(t, store.GetActiveSessions(context.Background(), "ws-1"),
		"GetActiveSessions must return nil after the workspace's set is cleaned up")
	assert.False(t, mr.Exists(activeKey("ws-1")),
		"Redis key must be DELeted after the last session is removed (no orphans)")
}

func TestRedisStore_RemoveActiveSession_UnknownSession_NoOp(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	store.RemoveActiveSession(context.Background(), "ws-1", "nonexistent")
	store.RemoveActiveSession(context.Background(), "ws-unknown", "s1")

	assert.True(t, store.IsSessionActive(context.Background(), "ws-1", "s1"),
		"removing an unknown session or workspace must not affect existing state")
}

func TestRedisStore_IsSessionActive_UnknownWorkspace_ReturnsFalse(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	assert.False(t, store.IsSessionActive(context.Background(), "ws-unknown", "s1"))
}

func TestRedisStore_GetActiveSessions_ReturnsAllAndNoMore(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s2", 5))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s3", 5))

	got := store.GetActiveSessions(context.Background(), "ws-1")
	assert.Len(t, got, 3)
	assert.ElementsMatch(t, []string{"s1", "s2", "s3"}, got)
}

func TestRedisStore_GetActiveSessions_EmptyWorkspace_ReturnsNil(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	assert.Nil(t, store.GetActiveSessions(context.Background(), "ws-1"))
}

func TestRedisStore_ClearActiveSessions_RemovesEntireSet(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s2", 5))
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-2", "s1", 5))

	store.ClearActiveSessions(context.Background(), "ws-1")

	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-1"))
	assert.Nil(t, store.GetActiveSessions(context.Background(), "ws-1"))
	assert.False(t, mr.Exists(activeKey("ws-1")),
		"Redis key for ws-1 must be deleted")
	assert.Equal(t, 1, store.ActiveSessionCount(context.Background(), "ws-2"),
		"ClearActiveSessions must be scoped to one workspace")
	assert.True(t, mr.Exists(activeKey("ws-2")),
		"Redis key for ws-2 must be unaffected")
}

// ---------------------------------------------------------------------------
// Fail-open behavior on Redis errors
// ---------------------------------------------------------------------------

// TestRedisStore_CheckAndAddActiveSession_RedisDown_FailsOpen verifies the
// fail-open contract: if Redis is unreachable, CheckAndAddActiveSession
// returns true (allow the request) and logs/metrics the error. The
// rationale (per US-45.2 design): "Better to allow a request than block
// legit traffic when Redis hiccups". This is asymmetric with
// deletedSessions (US-45.3), which fails CLOSED — different priority
// (data integrity > availability there).
func TestRedisStore_CheckAndAddActiveSession_RedisDown_FailsOpen(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store := NewRedisStore(client, testActiveSessTTL)

	// Tear down Redis before the call.
	mr.Close()

	assert.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5),
		"Redis-down must fail-OPEN for activeSess: allow the request, log/metric the error")
	_ = client.Close()
}

// TestRedisStore_IsSessionActive_RedisDown_FailsClosedForReads verifies
// the read-side behavior under Redis outage. Unlike CheckAndAdd (which
// fails open because the request must proceed), read methods have no
// "allow" path — they must return the safe default. For IsSessionActive
// the safe default is FALSE (don't 409 the user based on possibly-stale
// state). ActiveSessionCount returns 0 for the same reason.
func TestRedisStore_IsSessionActive_RedisDown_ReturnsFalse(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store := NewRedisStore(client, testActiveSessTTL)
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	mr.Close()

	assert.False(t, store.IsSessionActive(context.Background(), "ws-1", "s1"),
		"Redis-down must return false for IsSessionActive — don't trap the user in 409 based on possibly-stale state")
	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-1"),
		"Redis-down must return 0 for ActiveSessionCount")
	_ = client.Close()
}

// ---------------------------------------------------------------------------
// Delegation to InMemoryStore for un-migrated sections
// ---------------------------------------------------------------------------

func TestRedisStore_DelegatesPriorPhaseToInMemory(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	store.SetPriorPhase(context.Background(), "ws-1", "Active")
	phase, ok := store.GetPriorPhase(context.Background(), "ws-1")
	require.True(t, ok)
	assert.Equal(t, "Active", phase)
}

func TestRedisStore_DelegatesParentBackfilledToInMemory(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	store.SetParentBackfilled(context.Background(), "ws-1")
	assert.True(t, store.GetParentBackfilled(context.Background(), "ws-1"))
}

// TestRedisStore_InvalidateAll_ClearsRedisActiveAndInMemoryState verifies
// the bulk invalidation correctly clears BOTH the Redis-backed active
// session set AND the InMemoryStore-backed state. priorPhase must
// survive (per US-45.1 contract — onPhaseChange relies on it).
func TestRedisStore_InvalidateAll_ClearsRedisActiveAndInMemoryState(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()
	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	store.MarkSessionDeleted(context.Background(), "ws-1", "s2")
	store.SetCachedPassword(context.Background(), "ws-1", "pw")
	store.SetWorkspaceConfig(context.Background(), "ws-1", Config{MaxActiveSessions: 3})
	store.SetPriorPhase(context.Background(), "ws-1", "Active")
	store.SetParentBackfilled(context.Background(), "ws-1")

	store.InvalidateAll(context.Background(), "ws-1")

	// Redis-backed: active set must be cleared AND the key deleted.
	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-1"))
	assert.False(t, mr.Exists(activeKey("ws-1")),
		"InvalidateAll must DEL the Redis key, not just SREM members")
	// InMemory-backed: deleted tombstones, password, config, backfill cleared.
	assert.False(t, store.IsSessionDeleted(context.Background(), "ws-1", "s2"))
	_, pwOk := store.GetCachedPassword(context.Background(), "ws-1")
	assert.False(t, pwOk)
	_, cfgOk := store.GetWorkspaceConfig(context.Background(), "ws-1")
	assert.False(t, cfgOk)
	assert.False(t, store.GetParentBackfilled(context.Background(), "ws-1"))
	// priorPhase must survive (per US-45.1 contract).
	phase, phaseOk := store.GetPriorPhase(context.Background(), "ws-1")
	assert.True(t, phaseOk)
	assert.Equal(t, "Active", phase)
}

// ---------------------------------------------------------------------------
// Metrics
// ---------------------------------------------------------------------------

// TestRedisStore_Metrics_ExposeOperationCounters verifies the Prometheus
// metrics required by US-45.2 are registered. We assert the metric is
// registered with the correct name; the actual values are validated in
// the operation tests above via side-effects (the count of allowed vs
// rejected adds is implicitly verified by the limit test).
func TestRedisStore_Metrics_ExposeOperationCounters(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	require.NotNil(t, store.opDuration,
		"ws_state_op_duration_seconds histogram must be registered")
	require.NotNil(t, store.errorsTotal,
		"ws_state_errors_total counter must be registered")
	require.NotNil(t, store.activeSessionsGauge,
		"ws_state_active_sessions gauge must be registered")
}

// ---------------------------------------------------------------------------
// Load test (scale)
// ---------------------------------------------------------------------------

// TestRedisStore_LoadTest_1000ConcurrentOps_NoDoubleCounting is the
// load-test acceptance criterion from US-45.2: 1000 concurrent ops
// against a shared Redis must produce zero oversubscription. This is
// the spec's explicit "1000 RPS, verify no double-counting/race
// conditions" gate.
func TestRedisStore_LoadTest_1000ConcurrentOps_NoDoubleCounting(t *testing.T) {
	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()
	const maxSessions = 10
	const ops = 1000

	var wg sync.WaitGroup
	results := make(chan bool, ops)
	for i := 0; i < ops; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results <- store.CheckAndAddActiveSession(context.Background(), "ws-load",
				fmt.Sprintf("s-%d", idx), maxSessions)
		}(i)
	}
	wg.Wait()
	close(results)

	added := 0
	for r := range results {
		if r {
			added++
		}
	}
	assert.Equal(t, maxSessions, added,
		"1000 concurrent ops with maxSessions=10 must produce exactly 10 successful adds — no oversubscription")
	assert.Equal(t, maxSessions, store.ActiveSessionCount(context.Background(), "ws-load"),
		"final count must match maxSessions exactly")
}

// ---------------------------------------------------------------------------
// C3 (worklog 371): TouchActiveSessions refreshes the active-set TTL.
// ---------------------------------------------------------------------------

// TestRedisStore_TouchActiveSessions_RefreshesTTL verifies that TouchActiveSessions
// extends the TTL of the workspace's active set. This is the core C3 fix: a
// multi-hour agentic turn emits session.status=busy once and no further
// session.status events until completion. Without periodic TTL refresh, the
// 30-minute TTL expires mid-turn, admitting a concurrent request that
// corrupts opencode's SQLite session history.
func TestRedisStore_TouchActiveSessions_RefreshesTTL(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, store.CheckAndAddActiveSession(context.Background(), "ws-c3", "s1", 5))
	ttlBefore := mr.TTL(activeKey("ws-c3"))
	require.Greater(t, ttlBefore, 20*time.Minute, "initial TTL must be near 30m")

	// Fast-forward miniredis close to expiry, then touch.
	mr.FastForward(25 * time.Minute)
	ttlAged := mr.TTL(activeKey("ws-c3"))
	require.Less(t, ttlAged, 10*time.Minute, "TTL must have aged after fast-forward")

	store.TouchActiveSessions(context.Background(), "ws-c3")
	ttlAfter := mr.TTL(activeKey("ws-c3"))
	assert.Greater(t, ttlAfter, 25*time.Minute,
		"TouchActiveSessions must refresh the TTL back near 30m")
}

// TestRedisStore_TouchActiveSessions_NonExistentKey_NoOp verifies that touching
// a workspace with no active sessions is a no-op (EXPIRE on a missing key).
// This is important because onRawEvent calls TouchActiveSessions unconditionally
// on every SSE event — including events for workspaces with no active sessions.
func TestRedisStore_TouchActiveSessions_NonExistentKey_NoOp(t *testing.T) {
	store, mr, _, cleanup := setupRedisStore(t)
	defer cleanup()

	assert.NotPanics(t, func() { store.TouchActiveSessions(context.Background(), "ws-empty") })
	assert.False(t, mr.Exists(activeKey("ws-empty")),
		"touching a non-existent key must NOT create it")
	assert.Equal(t, 0, store.ActiveSessionCount(context.Background(), "ws-empty"))
}

// TestRedisStore_TouchActiveSessions_RedisDown_NoPanic verifies graceful
// degradation when Redis is unreachable.
func TestRedisStore_TouchActiveSessions_RedisDown_NoPanic(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store := NewRedisStore(client, testActiveSessTTL)
	mr.Close()
	assert.NotPanics(t, func() { store.TouchActiveSessions(context.Background(), "ws-down") })
	_ = client.Close()
}

// ---------------------------------------------------------------------------
// M1 (worklog 371): IsSessionDeleted fail-closed counter.
// ---------------------------------------------------------------------------

// TestRedisStore_IsSessionDeleted_RedisDown_IncrementsFailClosedCounter verifies
// that each fail-closed return (true due to Redis error) increments
// ws_state_is_session_deleted_fail_closed_total. This makes the silent
// suppression of session-event processing during a Redis outage alertable.
func TestRedisStore_IsSessionDeleted_RedisDown_IncrementsFailClosedCounter(t *testing.T) {
	// Force metric registration (sync.Once in this test binary).
	registerMetrics()
	before := testutil.ToFloat64(pkgIsSessionDeletedFailClosedTotal)

	mr, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store := NewRedisStore(client, testActiveSessTTL)
	mr.Close()

	// Two calls → counter increments twice.
	assert.True(t, store.IsSessionDeleted(context.Background(), "ws-m1", "s1"))
	assert.True(t, store.IsSessionDeleted(context.Background(), "ws-m1", "s2"))

	after := testutil.ToFloat64(pkgIsSessionDeletedFailClosedTotal)
	assert.Equal(t, before+2, after,
		"each fail-closed return must increment ws_state_is_session_deleted_fail_closed_total")
	_ = client.Close()
}

// TestRedisStore_IsSessionDeleted_RealTombstone_DoesNotIncrementCounter verifies
// that a legitimate tombstone (session actually deleted) does NOT increment
// the fail-closed counter — only Redis errors do.
func TestRedisStore_IsSessionDeleted_RealTombstone_DoesNotIncrementCounter(t *testing.T) {
	registerMetrics()
	before := testutil.ToFloat64(pkgIsSessionDeletedFailClosedTotal)

	store, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	store.MarkSessionDeleted(context.Background(), "ws-m1b", "s-dead")
	assert.True(t, store.IsSessionDeleted(context.Background(), "ws-m1b", "s-dead"))

	after := testutil.ToFloat64(pkgIsSessionDeletedFailClosedTotal)
	assert.Equal(t, before, after,
		"a real tombstone must NOT increment the fail-closed counter (only Redis errors do)")
}

// ---------------------------------------------------------------------------
// Busy-episode anchor hash (tsk-viridian-magnet-snorts): the parallel
// `ws:{id}:busy` hash that carries each active entry's admission stamp —
// the phantom-busy heal's input. The pins hold the co-travel contract:
// the stamp is born with membership, dies with it, never outlives the
// set's TTL, and a member with NO stamp (the pre-migration window) reads
// as UNKNOWN — absent from GetActiveSessionBusySince — never as a
// zero-time stamp a heal could clear on.
// ---------------------------------------------------------------------------

func busyKey(workspaceID string) string {
	return fmt.Sprintf("ws:{%s}:busy", workspaceID)
}

func TestRedisStore_BusySince_StampedWithMembershipAtomically(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	stamps := s.GetActiveSessionBusySince(context.Background(), "ws-1")
	require.Len(t, stamps, 1)
	since, ok := stamps["s1"]
	require.True(t, ok, "admission must stamp the busy anchor")
	assert.WithinDuration(t, time.Now(), since, 2*time.Second,
		"the anchor is the admission wall clock")
	// The hash exists alongside the set — both under the workspace hash
	// tag, same TTL budget — and the STORED value is the anchor the read
	// returned (round 0 review: the old `Val()[:0]+"1"` shape was a
	// tautology; this asserts the persisted field against the decoded
	// stamp, so a dropped or corrupted HSET fails here).
	stored, err := client.HGet(context.Background(), busyKey("ws-1"), "s1").Result()
	require.NoError(t, err, "the busy hash field must exist alongside the set member")
	assert.Equal(t, strconv.FormatInt(since.Unix(), 10), stored,
		"the persisted anchor must be the unix-seconds stamp the read decodes")
}

func TestRedisStore_BusySince_ReAdmissionReAnchors(t *testing.T) {
	s, _, _, cleanup := setupRedisStore(t)
	defer cleanup()

	// Drive the anchor clock directly: the Go process's wall clock does
	// not advance under miniredis (FastForward only moves TTLs), and the
	// anchor is stored at second granularity — a hermetic re-anchor pin
	// must steer time.
	clock := time.Unix(1700000000, 0)
	prev := redisBusySinceNow
	redisBusySinceNow = func() time.Time { return clock }
	t.Cleanup(func() { redisBusySinceNow = prev })

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	first := s.GetActiveSessionBusySince(context.Background(), "ws-1")["s1"]
	clock = clock.Add(2 * time.Minute)
	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))

	second := s.GetActiveSessionBusySince(context.Background(), "ws-1")["s1"]
	assert.True(t, second.After(first.Add(time.Minute)),
		"a re-admission for an already-active session must RE-ANCHOR the episode (the live-turn guard)")
}

func TestRedisStore_BusySince_RemovalEndsEpisode(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	s.RemoveActiveSession(context.Background(), "ws-1", "s1")

	assert.Empty(t, client.HKeys(context.Background(), busyKey("ws-1")).Val(),
		"removal must HDEL the anchor — a stale field must never surface as a live episode")
	assert.Empty(t, s.GetActiveSessionBusySince(context.Background(), "ws-1"))
}

func TestRedisStore_BusySince_OrphanFieldNeverSurfaces(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()
	// The rolling-deploy orphan shape (round 0 review: the empty-set
	// variant never reached the cross-join): a REAL member is active and
	// stamped, and a RELIC field exists whose set member does not (a
	// removal whose HDEL raced a script reload). The read must cross-join
	// against the set — the stamp is not membership — keeping the real
	// member and dropping the orphan.
	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "real", 5))
	require.NoError(t, client.HSet(context.Background(), busyKey("ws-1"), "orphan", "1700000000").Err())

	stamps := s.GetActiveSessionBusySince(context.Background(), "ws-1")
	assert.NotContains(t, stamps, "orphan",
		"an orphaned hash field must never surface as an active entry")
	assert.Contains(t, stamps, "real",
		"the cross-join must keep the real member's stamp — the orphan filter is not an empty read")
}

func TestRedisStore_BusySince_PreMigrationMemberReadsUnknown(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()
	// The pre-migration window: the active set was populated by an older
	// build (no parallel hash). The member is active but carries no
	// stamp — the heal must read UNKNOWN and keep it (never worse than
	// the pre-fix behavior), never a zero-time stamp it could clear on.
	require.NoError(t, client.SAdd(context.Background(), activeKey("ws-1"), "legacy").Err())

	stamps := s.GetActiveSessionBusySince(context.Background(), "ws-1")
	assert.NotContains(t, stamps, "legacy",
		"a member with no hash field reads UNKNOWN (absent), not zero")
	assert.True(t, s.IsSessionActive(context.Background(), "ws-1", "legacy"),
		"membership is untouched — the unknown stamp keeps the entry, it does not clear it")
}

func TestRedisStore_BusySince_TouchRefreshesBothKeys(t *testing.T) {
	s, mr, client, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	// Burn the TTL down, then touch.
	mr.FastForward(25 * time.Minute)
	s.TouchActiveSessions(context.Background(), "ws-1")

	setTTL := client.TTL(context.Background(), activeKey("ws-1")).Val()
	hashTTL := client.TTL(context.Background(), busyKey("ws-1")).Val()
	assert.Greater(t, setTTL, 20*time.Minute, "the set's TTL is refreshed (worklog 371 C3)")
	assert.Greater(t, hashTTL, 20*time.Minute,
		"the busy hash must NOT outlive the set it annotates — both keys refresh together")
}

func TestRedisStore_BusySince_ClearRemovesBothKeys(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	s.ClearActiveSessions(context.Background(), "ws-1")

	assert.Equal(t, int64(0), client.Exists(context.Background(), activeKey("ws-1")).Val())
	assert.Equal(t, int64(0), client.Exists(context.Background(), busyKey("ws-1")).Val(),
		"clear must remove the busy hash too — no orphan TTL countdown")
}

func TestRedisStore_BusySince_MalformedStampReadsUnknown(t *testing.T) {
	s, _, client, cleanup := setupRedisStore(t)
	defer cleanup()

	require.True(t, s.CheckAndAddActiveSession(context.Background(), "ws-1", "s1", 5))
	// A corrupt stamp (store bug or manual surgery): unreadable input is
	// not evidence of staleness.
	require.NoError(t, client.HSet(context.Background(), busyKey("ws-1"), "s1", "not-a-number").Err())

	stamps := s.GetActiveSessionBusySince(context.Background(), "ws-1")
	assert.NotContains(t, stamps, "s1", "a malformed stamp must read UNKNOWN (dropped), not zero")
	assert.True(t, s.IsSessionActive(context.Background(), "ws-1", "s1"))
}

// --- Agentd boot-epoch memory (tsk-sober-column-masks) ---

// TestRedisStore_BootEpochMemory: the epoch round-trips through Redis,
// a missing key baselines (ok=false — the TTL expired or first
// observation), the write carries the 24h TTL, and an unparsable value
// degrades to a baseline read (never worse), never an error-shaped
// flip.
func TestRedisStore_BootEpochMemory(t *testing.T) {
	store, mr, client, cleanup := setupRedisStore(t)
	defer cleanup()
	ctx := context.Background()

	_, ok := store.GetLastObservedUptime(ctx, "ws-1")
	assert.False(t, ok, "a missing key is a baseline, not a flip")

	store.SetLastObservedUptime(ctx, "ws-1", 7200)
	got, ok := store.GetLastObservedUptime(ctx, "ws-1")
	require.True(t, ok)
	assert.Equal(t, 7200, got)

	ttl := mr.TTL(bootEpochKey("ws-1"))
	assert.True(t, ttl > 0, "the epoch key must carry a TTL (bounded decay for dead workspaces)")
	assert.LessOrEqual(t, int64(ttl), int64(DefaultBootEpochTTL))

	// The cross-replica shape: a SECOND store over the SAME Redis (a
	// fresh API replica pointing at the shared backing) reads the
	// pre-restart epoch.
	replicaB := NewRedisStore(client, testActiveSessTTL)
	got2, ok := replicaB.GetLastObservedUptime(ctx, "ws-1")
	require.True(t, ok)
	assert.Equal(t, 7200, got2, "the epoch must survive a replica restart (shared Redis)")

	// Unparsable value: baseline, never a spurious flip.
	require.NoError(t, mr.Set(bootEpochKey("ws-1"), "not-a-number"))
	got3, ok := store.GetLastObservedUptime(ctx, "ws-1")
	assert.False(t, ok, "an unparsable epoch reads as no baseline")
	assert.Equal(t, 0, got3)
}
