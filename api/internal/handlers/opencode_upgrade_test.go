// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// --- session index mock ---
//
// US-69.11: the persistTitleFromEvent / persistContextFromEvent dialect
// parsing tests (opencode session.updated JSON of several wire
// generations) were deleted with the tracker — the ABI consumer now
// delivers titles and context usage as structured fields, so there is
// no dialect left to pin (the ABI decode is pinned in
// api/internal/services/usagestream tests). What survives is the
// HANDLER contract: bridge-provided titles/usage reach the session
// index; deleted sessions are skipped (see also proxy_test.go).

type mockSessionIndex struct {
	mu            sync.Mutex
	titles        map[string]string // key: "workspaceID/sessionID"
	parents       map[string]string // key: "workspaceID/sessionID" → parent (UpsertParent recording)
	contextUsed   map[string]*int64 // key: "workspaceID/sessionID"
	deletedTree   map[string]bool   // key: "workspaceID/sessionID" (DeleteSession recording)
	markedDeleted map[string]bool   // key: "workspaceID/sessionID" (S4 durable tombstone)
	cleanCalls    int               // S4: CleanTombstoned invocations (the pass's hard-clean)
	failDelete    bool              // DeleteSession returns an error when set
	failList      bool              // ListByWorkspace returns an error when set
	rebuiltCounts map[string]int    // key: "workspaceID/sessionID" (#1481 count rebuilds)
	rows          map[string][]types.SessionListItem
	archived      map[string]bool   // key: "workspaceID/sessionID" (#1627)
	failArchived  bool              // IsArchived returns an error when set (#1627 fail-open pin)
	phrases       map[string]string // key: "workspaceID/sessionID" → the minted phrase (#1817 dual-id fixtures)
	registerCalls map[string]int    // key: "workspaceID/sessionID" → Register call count (#1817 piece 3 double-translation pin)
	failRebuild   map[string]bool   // key: "workspaceID/sessionID" → RebuildMessageCount errors when set (#1880 r2 persist-error pin)
	mint          bool              // model production: mint a new phrase for an unknown session
	mintSeq       int
	created       map[string]types.SessionBirth // key: "workspaceID/sessionID" → the registry Create's birth (ID1)
	observedMiss  map[string]int                // key: "workspaceID/sessionID" → Observe calls on an unknown id (queued for the adopter)
	reaped        map[string]bool               // key: "workspaceID/sessionID" (ID1: Reap — the tombstoning reap)
	dropOnDelete  bool                          // DeleteSession also removes the row from rows (the DB's tree delete; convergence tests)
}

func (m *mockSessionIndex) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func newMockSessionIndex() *mockSessionIndex {
	return &mockSessionIndex{
		titles:        make(map[string]string),
		contextUsed:   make(map[string]*int64),
		deletedTree:   make(map[string]bool),
		markedDeleted: make(map[string]bool),
		rows:          make(map[string][]types.SessionListItem),
		phrases:       map[string]string{},
		registerCalls: map[string]int{},
	}
}

func (m *mockSessionIndex) UpsertTitle(_ context.Context, workspaceID, sessionID, title string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.titles[workspaceID+"/"+sessionID] = title
	return nil
}

func (m *mockSessionIndex) RecordMessage(_, _, _ string, _ time.Time) {}
func (m *mockSessionIndex) ListByWorkspace(_ context.Context, workspaceID string) ([]types.SessionListItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failList {
		return nil, assert.AnError
	}
	out := append([]types.SessionListItem{}, m.rows[workspaceID]...)
	// DB-layer contract (#1756): seeded ID is the harness key; the
	// list query's InternalID mirror is always populated.
	for i := range out {
		if out[i].InternalID == "" {
			out[i].InternalID = out[i].ID
		}
	}
	return out, nil
}

// seedRow / seedRowCounted are test helpers for reconciliation scenarios.
func (m *mockSessionIndex) seedRow(workspaceID, sessionID string) {
	m.seedRowCounted(workspaceID, sessionID, 0)
}

func (m *mockSessionIndex) seedRowCounted(workspaceID, sessionID string, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[workspaceID] = append(m.rows[workspaceID], types.SessionListItem{ID: sessionID, Title: sessionID, MessageCount: count})
}
func (m *mockSessionIndex) DeleteByWorkspace(_ context.Context, _ string) error { return nil }
func (m *mockSessionIndex) TombstoneSession(ctx context.Context, workspaceID, sessionID string) error {
	m.mu.Lock()
	m.markedDeleted[workspaceID+"/"+sessionID] = true
	m.mu.Unlock()
	return m.DeleteSession(ctx, workspaceID, sessionID)
}

// CleanTombstoned models the S4 hard-clean: every row of the workspace
// that carries a tombstone (markedDeleted) is removed, history or not.
func (m *mockSessionIndex) CleanTombstoned(_ context.Context, workspaceID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanCalls++
	kept := m.rows[workspaceID][:0]
	var n int64
	for _, r := range m.rows[workspaceID] {
		if m.markedDeleted[workspaceID+"/"+r.ID] {
			n++
			continue
		}
		kept = append(kept, r)
	}
	m.rows[workspaceID] = kept
	return n, nil
}
func (m *mockSessionIndex) DeleteSession(_ context.Context, workspaceID, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failDelete {
		return assert.AnError
	}
	m.deletedTree[workspaceID+"/"+sessionID] = true
	if m.dropOnDelete {
		kept := m.rows[workspaceID][:0]
		for _, row := range m.rows[workspaceID] {
			if row.ID != sessionID && row.InternalID != sessionID {
				kept = append(kept, row)
			}
		}
		m.rows[workspaceID] = kept
	}
	return nil
}
func (m *mockSessionIndex) RebuildMessageCount(_ context.Context, workspaceID, sessionID string, count int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRebuild != nil && m.failRebuild[workspaceID+"/"+sessionID] {
		return assert.AnError
	}
	if m.rebuiltCounts == nil {
		m.rebuiltCounts = make(map[string]int)
	}
	m.rebuiltCounts[workspaceID+"/"+sessionID] = count
	return nil
}

func (m *mockSessionIndex) UpsertParent(_ context.Context, workspaceID, sessionID, parentID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.parents == nil {
		m.parents = map[string]string{}
	}
	m.parents[workspaceID+"/"+sessionID] = parentID
	return nil
}
func (m *mockSessionIndex) UpsertContextUsed(_ context.Context, workspaceID, sessionID string, contextUsed int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := contextUsed
	m.contextUsed[workspaceID+"/"+sessionID] = &v
	return nil
}
func (m *mockSessionIndex) UpdateLastSeen(_ context.Context, _, _ string) error { return nil }
func (m *mockSessionIndex) SetArchived(_ context.Context, workspaceID, sessionID string, archived bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.archived == nil {
		m.archived = make(map[string]bool)
	}
	m.archived[workspaceID+"/"+sessionID] = archived
	return nil
}
func (m *mockSessionIndex) IsArchived(_ context.Context, workspaceID, sessionID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failArchived {
		return false, assert.AnError
	}
	return m.archived[workspaceID+"/"+sessionID], nil
}
func (m *mockSessionIndex) Start() error { return nil }
func (m *mockSessionIndex) Stop() error  { return nil }

var _ interfaces.SessionIndexService = (*mockSessionIndex)(nil)

// --- usage bridge persistence tests (US-69.11) ---

func newBridgeIndexHandler(t *testing.T) (*ProxyHandler, *mockSessionIndex) {
	t.Helper()
	env := newTestEnvWithBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	env.handler.SetSessionIndex(newMockSessionIndex())
	si := env.handler.sessionIndex.(*mockSessionIndex)
	t.Cleanup(stubUsageStream())
	return env.handler, si
}

func TestBridgeSessionTitle_Persists(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).SessionTitle("ws-1", "ses_123", "Hello World", "")

	assert.Equal(t, "Hello World", si.titles["ws-1/ses_123"])
}

// tsk-spurious-wagon-types: a subagent child's session record carries
// its parent — the bridge writes the session index's parent link (the
// sidebar's nesting key) live, with or without a title.
func TestBridgeSessionTitle_PersistsParent(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).SessionTitle("ws-1", "ses_child", "Audit settings-like dialogs", "ses_parent")
	(&usageBridge{h: h}).SessionTitle("ws-1", "ses_child2", "", "ses_parent")

	assert.Equal(t, "Audit settings-like dialogs", si.titles["ws-1/ses_child"])
	assert.Equal(t, map[string]string{"ws-1/ses_child": "ses_parent", "ws-1/ses_child2": "ses_parent"}, si.parents)
}

func TestBridgeSessionTitle_EmptyTitleOrSession_Skipped(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).SessionTitle("ws-1", "ses_123", "", "")
	(&usageBridge{h: h}).SessionTitle("ws-1", "", "Orphan", "")

	assert.Empty(t, si.titles)
}

func TestBridgeContextUsed_Persists(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_abc", 1050)

	v := si.contextUsed["ws-1/ses_abc"]
	require.NotNil(t, v, "bridge-provided usage must be stored")
	assert.Equal(t, int64(1050), *v)
}

func TestBridgeContextUsed_NonPositiveSkipped(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_abc", 0)
	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_abc", -5)

	assert.Nil(t, si.contextUsed["ws-1/ses_abc"], "non-positive usage must not write")
}

func TestBridgeContextUsed_OverwritesPreviousValue(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_1", 5000)
	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_1", 61500)

	v := si.contextUsed["ws-1/ses_1"]
	require.NotNil(t, v)
	assert.Equal(t, int64(61500), *v, "latest step overwrites previous contextUsed")
}

func TestBridgeContextUsed_MultipleSessionsTrackedIndependently(t *testing.T) {
	h, si := newBridgeIndexHandler(t)

	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_1", 5000)
	(&usageBridge{h: h}).ContextUsed("ws-1", "ses_2", 80000)

	assert.Equal(t, int64(5000), *si.contextUsed["ws-1/ses_1"])
	assert.Equal(t, int64(80000), *si.contextUsed["ws-1/ses_2"])
}

func TestBridge_NilSessionIndex_NoPanic(t *testing.T) {
	env := newTestEnvWithBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	t.Cleanup(stubUsageStream())

	assert.NotPanics(t, func() {
		(&usageBridge{h: env.handler}).SessionTitle("ws-1", "s", "t", "")
		(&usageBridge{h: env.handler}).ContextUsed("ws-1", "s", 10)
	})
}

// Create: the ID1 registry birth — records the birth and returns the
// seeded phrase, or mints one (production Create always births).
func (m *mockSessionIndex) Create(_ context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	if !birth.Evidence.Valid() {
		return "", types.ErrNoExistenceEvidence
	}
	key := workspaceID + "/" + sessionID
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.markedDeleted[key] {
		return "", types.ErrSessionTombstoned
	}
	m.registerCalls[key]++
	if m.created == nil {
		m.created = map[string]types.SessionBirth{}
	}
	m.created[key] = birth
	if birth.Parent != "" {
		if m.parents == nil {
			m.parents = map[string]string{}
		}
		m.parents[key] = birth.Parent
	}
	if p, ok := m.phrases[key]; ok {
		return p, nil
	}
	m.mintSeq++
	minted := fmt.Sprintf("minted-phrase-%d", m.mintSeq)
	m.phrases[key] = minted
	return minted, nil
}

// Observe: the ID1 update-only identity read — the seeded (or created)
// phrase, never a mint; an unknown id is recorded as queued.
func (m *mockSessionIndex) Observe(_ context.Context, workspaceID, sessionID string) string {
	key := workspaceID + "/" + sessionID
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registerCalls[key]++
	if p, ok := m.phrases[key]; ok && !m.markedDeleted[key] {
		return p
	}
	if m.observedMiss == nil {
		m.observedMiss = map[string]int{}
	}
	m.observedMiss[key]++
	return ""
}

// Reap: the ID1 tombstoning reap — the tombstone plus the row removal.
func (m *mockSessionIndex) Reap(ctx context.Context, workspaceID, sessionID string) error {
	if err := m.DeleteSession(ctx, workspaceID, sessionID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reaped == nil {
		m.reaped = map[string]bool{}
	}
	m.reaped[workspaceID+"/"+sessionID] = true
	m.markedDeleted[workspaceID+"/"+sessionID] = true
	return nil
}

// Register: design 0066 registration seam — returns a seeded phrase
// when the fixture planted one (the #1817 dual-id contract), else "".
// When mint is set (the production shape — EnsureSessionRegistered INSERTs
// a new row for an unknown session), it mints a fresh phrase for any
// session not already registered, recording the call. The double-translation
// pin uses mint to assert the phrase is NEVER registered (no phantom row).
func (m *mockSessionIndex) Register(_ context.Context, workspaceID, sessionID, harnessType string) string {
	key := workspaceID + "/" + sessionID
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registerCalls[key]++
	if m.phrases == nil {
		return ""
	}
	if p, ok := m.phrases[key]; ok {
		return p
	}
	if m.mint {
		m.mintSeq++
		minted := fmt.Sprintf("minted-phrase-%d", m.mintSeq)
		m.phrases[key] = minted
		return minted
	}
	return ""
}

// ResolveShortID: the #1817 piece-3 read-only seam — this mock returns the
// seeded phrase when planted (LRU-hit shape), else "" (no mint).
func (m *mockSessionIndex) ResolveShortID(workspaceID, sessionID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.phrases == nil {
		return ""
	}
	return m.phrases[workspaceID+"/"+sessionID]
}

// registeredCalls returns the number of Register calls seen per
// "workspaceID/sessionID" (the #1817 piece 3 double-translation pin).
func (m *mockSessionIndex) registeredCalls() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int, len(m.registerCalls))
	for k, v := range m.registerCalls {
		out[k] = v
	}
	return out
}
