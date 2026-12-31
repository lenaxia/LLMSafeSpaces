// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// proxy_queue_stall.go — #2761: /queue observability. A blocked queue
// entry carries WHY it is blocked and SINCE WHEN, so the chat renders
// "turn stuck since T — Stop?" instead of silently re-polling. The turn
// facts come from the pod's statusz turn_stalls (the agentd in-flight
// watchdog's view), cached briefly per workspace: the browser polls
// /queue every few seconds and the statusz read must not ride every
// poll.

// Blocking reasons on /queue entries.
const (
	// queueBlockedTurnInFlight: the session's turn is running; the entry
	// sends when it settles.
	queueBlockedTurnInFlight = "turn_in_flight"
	// queueBlockedTurnStalled: the pod's watchdog declared the in-flight
	// turn a wedge suspect (event silence or blocked starvation).
	queueBlockedTurnStalled = "turn_stalled"
	// queueBlockedDeliveryLock: the delivery lock is held but the pod
	// reports no in-flight turn for the session (a delivery in progress
	// or a stale lock).
	queueBlockedDeliveryLock = "delivery_lock"
)

// queueStallCacheTTL bounds how stale the cached turn facts may be.
var queueStallCacheTTL = 5 * time.Second

type queueStallCacheEntry struct {
	at     time.Time
	ok     bool
	stalls map[string]agentd.TurnStall
}

var queueStallCache = struct {
	mu sync.Mutex
	m  map[string]queueStallCacheEntry
}{m: map[string]queueStallCacheEntry{}}

// queueStatuszFetch is the statusz source (tests inject a fake).
var queueStatuszFetch = func(h *ProxyHandler, ctx context.Context, workspaceID string) (*agentd.StatuszResponse, error) {
	if h.k8sClient == nil {
		return nil, errNoStatuszSource
	}
	return h.FetchStatuszPublic(ctx, workspaceID)
}

type queueStallErr string

func (e queueStallErr) Error() string { return string(e) }

const errNoStatuszSource = queueStallErr("no statusz source")

// queueTurnFacts returns the in-flight turn's start (RFC3339, "" when
// unknown) and the blocking reason for a blocked session.
func (h *ProxyHandler) queueTurnFacts(ctx context.Context, workspaceID, sessionID string) (turnStartedAt, reason string) {
	now := time.Now()
	queueStallCache.mu.Lock()
	ce, hit := queueStallCache.m[workspaceID]
	queueStallCache.mu.Unlock()
	if !hit || now.Sub(ce.at) > queueStallCacheTTL {
		fctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		sz, err := queueStatuszFetch(h, fctx, workspaceID)
		cancel()
		ce = queueStallCacheEntry{at: now, ok: err == nil && sz != nil}
		if ce.ok {
			ce.stalls = sz.TurnStalls
		}
		queueStallCache.mu.Lock()
		if len(queueStallCache.m) > 4096 {
			queueStallCache.m = map[string]queueStallCacheEntry{} // bounded: a cold miss only re-reads statusz
		}
		queueStallCache.m[workspaceID] = ce
		queueStallCache.mu.Unlock()
	}
	if !ce.ok || ce.stalls == nil {
		// Unknown (pod unreachable, or an older pod without the field):
		// the pre-#2761 meaning of blockedByInFlight.
		return "", queueBlockedTurnInFlight
	}
	row, inFlight := ce.stalls[sessionID]
	if !inFlight {
		return "", queueBlockedDeliveryLock
	}
	if row.Suspect != "" {
		return row.TurnStartedAt, queueBlockedTurnStalled
	}
	return row.TurnStartedAt, queueBlockedTurnInFlight
}
