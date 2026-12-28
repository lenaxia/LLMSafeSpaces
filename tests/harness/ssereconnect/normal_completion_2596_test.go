// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// normal_completion_2596_test.go — #2596 review r1: the interrupted-turn
// marking (pkg/agent/opencode interruptedTurnV2) reads "registry absent
// AND row still busy" as "the process running this turn died". That is
// sound only if the 2.x harness never shows a LIVE process's session as
// absent from GET /api/session/active while its row reads busy
// (time.busy > time.idle). Two transitions could open that window:
//
//   - turn END: the registry drops the session before the Succeeded
//     projection stamps time.idle;
//   - turn START: the Started projection stamps time.busy before the
//     registry lists the session.
//
// Read in the pinned 2.5.1 bundle (SessionExecution / its run
// coordinator): the coordinator inserts the session into the registry
// map BEFORE `started` publishes session.execution.started (the
// time_busy projector), and removes it only in the exit finalizer that
// runs AFTER `settled` has published succeeded|failed|interrupted (the
// projector that writes the idle record and time_idle). Both windows are
// closed by construction inside the harness. This arm is the execution
// evidence on the real binary: it drives NORMAL turns (instant and paced
// streams) while a probe alternates the r1-era read pair (registry, then
// the row — non-atomic, so it can straddle a turn START) with the
// bracketed sequence interruptedTurnV2 now performs (row, registry,
// row), plus the production GetHistory. It asserts that the turn-END
// window is never observed, that the bracketed sequence never returns an
// interrupted verdict, and that no completed turn is ever served
// aborted_system.
//
// Gate: the real harness binary only (the stub relay is the provider).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

const normalSlowGate = "n2596-slow"

// orderingProbe is one (registry, row) sample in interruptedTurnV2's
// read order.
type orderingProbe struct {
	listed bool  // the registry lists the session as running
	busy   int64 // row time.busy (0 = absent)
	idle   int64 // row time.idle (0 = absent)
}

func (p orderingProbe) rowBusy() bool { return p.busy > p.idle }

func rawGetJSON(ctx context.Context, spawn *localspawn.Server, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", spawn.Port, path), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth("opencode", spawn.Password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}

func readRegistry(ctx context.Context, spawn *localspawn.Server, sid string) (bool, error) {
	var active struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	if err := rawGetJSON(ctx, spawn, "/api/session/active", &active); err != nil {
		return false, err
	}
	entry, ok := active.Data[sid]
	return ok && entry.Type != "idle", nil
}

func readRowStamps(ctx context.Context, spawn *localspawn.Server, sid string) (busy, idle int64, err error) {
	var row struct {
		Data struct {
			Time struct {
				Busy *int64 `json:"busy"`
				Idle *int64 `json:"idle"`
			} `json:"time"`
		} `json:"data"`
	}
	if err := rawGetJSON(ctx, spawn, "/api/session/"+sid, &row); err != nil {
		return 0, 0, err
	}
	if row.Data.Time.Busy != nil {
		busy = *row.Data.Time.Busy
	}
	if row.Data.Time.Idle != nil {
		idle = *row.Data.Time.Idle
	}
	return busy, idle, nil
}

// sampleOrdering performs the r1-era read pair (the registry, THEN the
// row) and a follow-up registry read that classifies a window hit: a
// session listed again right after is a turn that STARTED between the
// two reads (the pair is not atomic), not a dead one.
func sampleOrdering(ctx context.Context, spawn *localspawn.Server, sid string) (p orderingProbe, listedAfter bool, err error) {
	if p.listed, err = readRegistry(ctx, spawn, sid); err != nil {
		return p, false, err
	}
	if p.busy, p.idle, err = readRowStamps(ctx, spawn, sid); err != nil {
		return p, false, err
	}
	listedAfter, err = readRegistry(ctx, spawn, sid)
	return p, listedAfter, err
}

// sampleBracketed performs the fixed interruptedTurnV2 sequence: the
// row, the registry, the row again; "interrupted" = both row reads busy
// with the SAME busy stamp and the registry absent between them.
func sampleBracketed(ctx context.Context, spawn *localspawn.Server, sid string) (interrupted bool, err error) {
	b1, i1, err := readRowStamps(ctx, spawn, sid)
	if err != nil || b1 <= i1 {
		return false, err
	}
	listed, err := readRegistry(ctx, spawn, sid)
	if err != nil || listed {
		return false, err
	}
	b2, i2, err := readRowStamps(ctx, spawn, sid)
	if err != nil {
		return false, err
	}
	return b2 == b1 && b2 > i2, nil
}

func TestNormalCompletion_NeverMarkedAbortedSystem_2596(t *testing.T) {
	requireStubRelayLane(t, "#2596 normal-completion ordering")
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}

	// Gated prompts stream paced deltas; every other call (the instant
	// turns, the title generation) answers at once.
	s := stubrelay.Start(t, stubrelay.Script{Gate: normalSlowGate, SlowDeltas: 3, DeltaDelay: 80 * time.Millisecond})
	stubCredentials(t, s)
	spawn := localspawn.OpenCodeWithConfigDir(t, t.TempDir())
	if !spawn.Generation2 {
		t.Skipf("SKIP (typed, loud): the ordering arm pins the 2.x registry + row shapes; the resolved binary is %s", spawn.Version)
	}
	t.Logf("#2596 ordering arm: harness version=%s generation2=%v", spawn.Version, spawn.Generation2)
	ad := opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn.Password, nil },
		tearPodResolver("127.0.0.1"), zap.NewNop(), opencode.WithAdapterPort(spawn.Port))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const userID, wsID = "n-2596", "ws-n-2596"
	sess, err := ad.CreateSession(ctx, userID, wsID, "the #2596 normal-completion ordering arm")
	require.NoError(t, err)
	sid := sess.ID

	var (
		samples, listedBusy, listedIdle, absentIdle atomic.Int64
		bracketed, histReads                        atomic.Int64
		mu                                          sync.Mutex
		pairStartRace, pairEndWindow                []orderingProbe
		bracketedHits                               int
		abortedSeen                                 []string
	)
	probeCtx, stopProbe := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// The ordering probe, as fast as the harness answers, alternating
	// the r1-era pair (registry, row) and the fixed bracketed sequence
	// (row, registry, row).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for probeCtx.Err() == nil {
			p, listedAfter, perr := sampleOrdering(probeCtx, spawn, sid)
			if perr == nil {
				samples.Add(1)
				switch {
				case p.listed && p.rowBusy():
					listedBusy.Add(1)
				case p.listed:
					listedIdle.Add(1)
				case p.rowBusy() && listedAfter:
					mu.Lock()
					pairStartRace = append(pairStartRace, p)
					mu.Unlock()
				case p.rowBusy():
					mu.Lock()
					pairEndWindow = append(pairEndWindow, p)
					mu.Unlock()
				default:
					absentIdle.Add(1)
				}
			}
			hit, berr := sampleBracketed(probeCtx, spawn, sid)
			if berr == nil {
				bracketed.Add(1)
				if hit {
					mu.Lock()
					bracketedHits++
					mu.Unlock()
				}
			}
		}
	}()
	// The production read: GetHistory runs v2OpenTurn +
	// interruptedTurnV2 itself; a completed (or running) turn must never
	// come back aborted_system.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for probeCtx.Err() == nil {
			hist, herr := ad.GetHistory(probeCtx, userID, wsID, sid)
			if herr != nil {
				continue
			}
			histReads.Add(1)
			for _, m := range hist {
				if m.Error != nil && m.Error.Code == session.ErrCodeAbortedSystem {
					mu.Lock()
					abortedSeen = append(abortedSeen, m.ID)
					mu.Unlock()
				}
			}
		}
	}()

	const turns = 12
	for i := 0; i < turns; i++ {
		prevBusy, _, err := readRowStamps(ctx, spawn, sid)
		require.NoError(t, err)
		prompt := fmt.Sprintf("Reply with one line. turn=%d", i)
		if i%2 == 1 {
			prompt += " marker=" + normalSlowGate
		}
		_, err = ad.SendAsync(ctx, userID, wsID, sid, prompt, session.SendOpts{DedupKey: fmt.Sprintf("n-2596-%d", i)})
		require.NoError(t, err, "turn %d must be admitted", i)
		require.Eventually(t, func() bool {
			listed, lerr := readRegistry(ctx, spawn, sid)
			busy, idle, rerr := readRowStamps(ctx, spawn, sid)
			return lerr == nil && rerr == nil && !listed && idle >= busy && busy > prevBusy
		}, 60*time.Second, 20*time.Millisecond, "turn %d must complete (registry absent, idle stamped)", i)
		// Let the probes straddle the settled state, not only the edge.
		time.Sleep(150 * time.Millisecond)
	}
	stopProbe()
	wg.Wait()

	hist, err := ad.GetHistory(ctx, userID, wsID, sid)
	require.NoError(t, err)
	assistants := 0
	for _, m := range hist {
		if m.Type == session.MessageAssistant {
			assistants++
			assert.Nil(t, m.Error, "a normally-completed turn carries no error (msg %s)", m.ID)
		}
	}
	assert.Equal(t, turns, assistants, "every normal turn completed with an assistant reply")

	t.Logf("#2596 ordering evidence (opencode %s), %d turns: r1-era pair (registry, then row) %d samples — listed+busy=%d listed+idle=%d absent+idle=%d absent+BUSY=%d (start race: listed again right after=%d, end window: still absent=%d); bracketed (row, registry, row) %d samples, interrupted verdicts=%d; production GetHistory %d reads, aborted_system served=%d",
		spawn.Version, turns, samples.Load(), listedBusy.Load(), listedIdle.Load(), absentIdle.Load(),
		len(pairStartRace)+len(pairEndWindow), len(pairStartRace), len(pairEndWindow),
		bracketed.Load(), bracketedHits, histReads.Load(), len(abortedSeen))
	for _, p := range pairStartRace {
		t.Logf("#2596 start race (pair read straddled a turn start): busy=%d idle=%d (busy-idle=%dms)", p.busy, p.idle, p.busy-p.idle)
	}
	for _, p := range pairEndWindow {
		t.Logf("#2596 END WINDOW (registry dropped before time.idle): busy=%d idle=%d", p.busy, p.idle)
	}
	require.Greater(t, listedBusy.Load(), int64(0), "the probe must have observed running turns (else it proves nothing)")
	require.Greater(t, absentIdle.Load(), int64(0), "the probe must have observed settled turns")
	assert.Empty(t, pairEndWindow, "turn end: the 2.x harness must stamp time.idle BEFORE dropping the session from the registry")
	assert.Zero(t, bracketedHits, "the bracketed read (interruptedTurnV2) must never call a live harness's turn interrupted")
	assert.Empty(t, abortedSeen, "a normal completion must never be served aborted_system")
}
