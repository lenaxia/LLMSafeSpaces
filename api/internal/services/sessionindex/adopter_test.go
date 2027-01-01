// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Session anti-entropy ID1: the registry's Create / Observe / adopter
// contract, against the mocked DB seam (the real-PG twins live in
// api/internal/handlers/session_registry_id1_integration_test.go).

type probeRecorder struct {
	mu     sync.Mutex
	calls  []string
	answer map[string]AdoptProbeResult
}

func (p *probeRecorder) probe(_ context.Context, _, sessionID string) AdoptProbeResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, sessionID)
	return p.answer[sessionID]
}

func (p *probeRecorder) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func TestCreate_RefusesWithoutExistenceEvidence(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	svc := New(db, nil)

	_, err := svc.Create(context.Background(), "ws-1", "0123456789abcdef0123456789abcdef", types.SessionBirth{Harness: "opencode"})
	require.ErrorIs(t, err, types.ErrNoExistenceEvidence)
	db.AssertNotCalled(t, "EnsureSessionRegistered", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestCreate_PassesTheBirthAndCachesThePhrase(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	birth := types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode", Origin: types.SessionOriginWorker}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_w", birth).Return("amber-falcon-glides", nil).Once()
	svc := New(db, nil)

	got, err := svc.Create(context.Background(), "ws-1", "ses_w", birth)
	require.NoError(t, err)
	assert.Equal(t, "amber-falcon-glides", got)
	// LRU-resident: the second Create (and an Observe) cost no DB call.
	got, err = svc.Create(context.Background(), "ws-1", "ses_w", birth)
	require.NoError(t, err)
	assert.Equal(t, "amber-falcon-glides", got)
	assert.Equal(t, "amber-falcon-glides", svc.Observe(context.Background(), "ws-1", "ses_w"))
	db.AssertNumberOfCalls(t, "EnsureSessionRegistered", 1)
}

// A parented birth always reaches the statement: the cached row may
// predate its parent link.
func TestCreate_ParentedBirthBypassesTheLRU(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_c", mock.Anything).Return("calm-otter-naps", nil)
	svc := New(db, nil)
	svc.markRegistered("ws-1", "ses_c", "calm-otter-naps")

	_, err := svc.Create(context.Background(), "ws-1", "ses_c", types.SessionBirth{Evidence: types.SessionEvidenceListed, Parent: "ses_p"})
	require.NoError(t, err)
	db.AssertCalled(t, "EnsureSessionRegistered", mock.Anything, "ws-1", "ses_c",
		types.SessionBirth{Evidence: types.SessionEvidenceListed, Parent: "ses_p"})
}

func TestCreate_TombstonedIsRefused(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_dead", mock.Anything).Return("", types.ErrSessionTombstoned)
	svc := New(db, nil)

	got, err := svc.Create(context.Background(), "ws-1", "ses_dead", types.SessionBirth{Evidence: types.SessionEvidencePod})
	require.ErrorIs(t, err, types.ErrSessionTombstoned)
	assert.Empty(t, got)
	assert.Empty(t, svc.ResolveShortID("ws-1", "ses_dead"))
}

// Observe never births: an unknown id is queued for the adopter, whose
// live verdict Creates the row with the harness's parent and title.
func TestObserve_UnknownIsAdoptedOnlyOnALiveProbe(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_child").Return("", types.ErrSessionUnknown)
	adopted := types.SessionBirth{Evidence: types.SessionEvidenceProbed, Parent: "ses_parent"}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_child", adopted).Return("linen-orchard-chirps", nil).Once()
	db.On("UpsertSessionTitle", mock.Anything, "ws-1", "ses_child", "Subagent task").Return(nil).Once()
	p := &probeRecorder{answer: map[string]AdoptProbeResult{
		"ses_child": {Verdict: AdoptLive, Parent: "ses_parent", Title: "Subagent task"},
	}}
	svc := New(db, nil)
	svc.SetAdopter(p.probe)
	require.NoError(t, svc.Start())
	defer func() { _ = svc.Stop() }()

	assert.Empty(t, svc.Observe(context.Background(), "ws-1", "ses_child"), "Observe answers \"\" for an unknown id")
	require.Eventually(t, func() bool {
		return svc.ResolveShortID("ws-1", "ses_child") == "linen-orchard-chirps"
	}, 2*time.Second, 10*time.Millisecond)
	db.AssertExpectations(t)
}

func TestObserve_GoneOrIndeterminateProbeCreatesNothing(t *testing.T) {
	for name, verdict := range map[string]AdoptVerdict{"gone": AdoptGone, "indeterminate": AdoptIndeterminate} {
		t.Run(name, func(t *testing.T) {
			db := &mocks.MockDatabaseService{}
			db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_x").Return("", types.ErrSessionUnknown)
			p := &probeRecorder{answer: map[string]AdoptProbeResult{"ses_x": {Verdict: verdict}}}
			svc := New(db, nil)
			svc.SetAdopter(p.probe)
			require.NoError(t, svc.Start())

			svc.Observe(context.Background(), "ws-1", "ses_x")
			require.Eventually(t, func() bool { return p.count() == 1 }, 2*time.Second, 10*time.Millisecond)
			require.NoError(t, svc.Stop())
			db.AssertNotCalled(t, "EnsureSessionRegistered", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

// A tombstoned id is never even probed.
func TestObserve_TombstonedIsNotQueued(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_dead").Return("", types.ErrSessionTombstoned)
	p := &probeRecorder{}
	svc := New(db, nil)
	svc.SetAdopter(p.probe)

	assert.Empty(t, svc.Observe(context.Background(), "ws-1", "ses_dead"))
	assert.Empty(t, svc.adoptQ, "a tombstoned id is never queued")
}

// Every frame of a new session observes it; the adopter probes once per
// cooldown.
func TestObserve_RepeatObservationsCoalesce(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_x").Return("", types.ErrSessionUnknown)
	svc := New(db, nil)
	svc.SetAdopter((&probeRecorder{}).probe)

	for i := 0; i < 5; i++ {
		svc.Observe(context.Background(), "ws-1", "ses_x")
	}
	assert.Len(t, svc.adoptQ, 1)
}

// The field writers are Observe legs: an unknown id is queued with the
// observation's hint, and the error reaches the caller.
func TestFieldWriters_UnknownIsQueuedWithTheHint(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("UpsertSessionParent", mock.Anything, "ws-1", "ses_c", "ses_p").Return(types.ErrSessionUnknown)
	svc := New(db, nil)
	svc.SetAdopter((&probeRecorder{}).probe)

	err := svc.UpsertParent(context.Background(), "ws-1", "ses_c", "ses_p")
	require.ErrorIs(t, err, types.ErrSessionUnknown)
	require.Len(t, svc.adoptQ, 1)
	job := <-svc.adoptQ
	assert.Equal(t, adoptJob{workspaceID: "ws-1", sessionID: "ses_c", hint: adoptHint{parent: "ses_p"}}, job)
}

// The message drain: a message for a session with no row is never a
// birth; it is queued for the adopter.
func TestDrain_UnknownSessionIsQueuedNotMinted(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("UpsertSessionMessage", mock.Anything, "ws-1", "ses_new", mock.Anything).Return(types.ErrSessionUnknown)
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_new",
		types.SessionBirth{Evidence: types.SessionEvidenceProbed}).Return("quiet-heron-sings", nil)
	p := &probeRecorder{answer: map[string]AdoptProbeResult{"ses_new": {Verdict: AdoptLive}}}
	svc := New(db, nil)
	svc.SetAdopter(p.probe)
	require.NoError(t, svc.Start())
	defer func() { _ = svc.Stop() }()

	svc.RecordMessage("ws-1", "ses_new", "", time.Now())
	require.Eventually(t, func() bool {
		return svc.ResolveShortID("ws-1", "ses_new") == "quiet-heron-sings"
	}, 2*time.Second, 10*time.Millisecond)
}

// Adopt (the board sweep's synchronous seam): the existing row's phrase,
// else a probe-gated Create; never a blind mint.
func TestAdopt_SynchronousProbeGatedCreate(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_live").Return("", types.ErrSessionUnknown)
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_gone").Return("", types.ErrSessionUnknown)
	db.On("EnsureSessionPhrase", mock.Anything, "ws-1", "ses_known").Return("amber-falcon-glides", nil)
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", "ses_live",
		types.SessionBirth{Evidence: types.SessionEvidenceProbed}).Return("linen-orchard-chirps", nil)
	p := &probeRecorder{answer: map[string]AdoptProbeResult{
		"ses_live": {Verdict: AdoptLive},
		"ses_gone": {Verdict: AdoptGone},
	}}
	svc := New(db, nil)
	svc.SetAdopter(p.probe)

	assert.Equal(t, "linen-orchard-chirps", svc.Adopt(context.Background(), "ws-1", "ses_live"))
	assert.Empty(t, svc.Adopt(context.Background(), "ws-1", "ses_gone"))
	assert.Equal(t, "amber-falcon-glides", svc.Adopt(context.Background(), "ws-1", "ses_known"))
	assert.Equal(t, []string{"ses_live", "ses_gone"}, p.calls, "a known row is never probed")
	db.AssertNotCalled(t, "EnsureSessionRegistered", mock.Anything, "ws-1", "ses_gone", mock.Anything)

	unwired := New(db, nil)
	assert.Empty(t, unwired.Adopt(context.Background(), "ws-1", "ses_live"), "no probe, no birth")
}
