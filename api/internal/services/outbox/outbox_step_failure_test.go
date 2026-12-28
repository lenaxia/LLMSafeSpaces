// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

// Latent defect L6 (coverage audit 01-matrix.md §7.1b): the package doc's
// crash-ordering argument ("worst case DUPLICATE, never LOSS") orders each
// two-step move so the COPY lands before the REMOVE. That holds for a crash
// between the steps — but the steps' results were unchecked, so a FAILED
// copy followed by a successful remove (a Valkey blip between two commands,
// a write rejected under memory pressure while deletes still pass) removed
// the entry from both lists: loss without any crash.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failOnceHook fails the first command whose name is in names and whose
// first key has prefix — before it reaches Valkey (the command never runs).
type failOnceHook struct {
	names  map[string]bool
	prefix string
	armed  atomic.Bool
	fired  atomic.Bool
}

func (h *failOnceHook) BeforeProcess(ctx context.Context, cmd redis.Cmder) (context.Context, error) {
	if !h.armed.Load() || h.fired.Load() {
		return ctx, nil
	}
	args := cmd.Args()
	if len(args) >= 2 && h.names[strings.ToLower(cmd.Name())] {
		if key, ok := args[1].(string); ok && strings.HasPrefix(key, h.prefix) {
			h.fired.Store(true)
			return ctx, errors.New("injected: valkey write failed")
		}
	}
	return ctx, nil
}
func (h *failOnceHook) AfterProcess(context.Context, redis.Cmder) error { return nil }
func (h *failOnceHook) BeforeProcessPipeline(ctx context.Context, _ []redis.Cmder) (context.Context, error) {
	return ctx, nil
}
func (h *failOnceHook) AfterProcessPipeline(context.Context, []redis.Cmder) error { return nil }

func newHookedService(t *testing.T, h redis.Hook) (*Service, *redis.Client) {
	t.Helper()
	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	c := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	c.AddHook(h)
	return New(c), c
}

// entryHeld reports whether an entry with id is in the main queue or staging.
func entryHeld(ctx context.Context, t *testing.T, c *redis.Client, id string) bool {
	t.Helper()
	for _, k := range []string{qKey("ws", "ses"), dKey("ws", "ses")} {
		vals, err := c.LRange(ctx, k, 0, -1).Result()
		require.NoError(t, err)
		for _, v := range vals {
			if strings.Contains(v, id) {
				return true
			}
		}
	}
	return false
}

// Stage-out: RPUSH staging fails, LREM main succeeds. While the send is in
// flight the entry must still be durable somewhere — a crash at that
// moment (the send can take the whole DeliveryTimeout) must not lose it.
func TestOutbox_StageOutCopyFailure_NeverLoses(t *testing.T) {
	h := &failOnceHook{names: map[string]bool{"rpush": true}, prefix: "outboxd:"}
	s, c := newHookedService(t, h)
	ctx := context.Background()
	e, err := s.Accept(ctx, "ws", "ses", "u-1", "c1", "hello", nil)
	require.NoError(t, err)
	h.armed.Store(true)
	before := promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("stage_out"))

	heldDuringSend := true
	s.deliverOne(ctx, "ws", "ses", func(dctx context.Context, _, _ string, _ Entry) error {
		heldDuringSend = entryHeld(dctx, t, c, e.ID)
		return errors.New("adapter down") // and the send fails
	})

	assert.True(t, heldDuringSend, "an in-flight entry must be in main or staging — a crash now would lose it")
	assert.True(t, entryHeld(ctx, t, c, e.ID), "the accepted entry must survive a failed staging write")
	assert.Equal(t, float64(1), promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("stage_out"))-before)
}

// Restore: the send fails, the reinsert into main fails, LREM staging
// succeeds — the entry vanished with no crash at all.
func TestOutbox_RestoreCopyFailure_NeverLoses(t *testing.T) {
	h := &failOnceHook{names: map[string]bool{"rpush": true, "lpush": true, "linsert": true}, prefix: "outboxq:"}
	s, c := newHookedService(t, h)
	ctx := context.Background()
	e, err := s.Accept(ctx, "ws", "ses", "u-1", "c1", "hello", nil)
	require.NoError(t, err)
	h.armed.Store(true)
	before := promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("restore"))

	s.deliverOne(ctx, "ws", "ses", func(context.Context, string, string, Entry) error {
		return errors.New("adapter down")
	})

	require.True(t, h.fired.Load(), "the restore's reinsert must have been the injected failure")
	assert.True(t, entryHeld(ctx, t, c, e.ID), "a failed restore must leave the entry staged (Recover requeues it), not drop it")
	assert.Equal(t, float64(1), promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("restore"))-before,
		"a stranded-in-staging entry must be visible to operators")
}

// Recover: requeueing a staged entry into main fails, DEL staging succeeds.
func TestOutbox_RecoverRequeueFailure_NeverLoses(t *testing.T) {
	h := &failOnceHook{names: map[string]bool{"lpush": true}, prefix: "outboxq:"}
	s, c := newHookedService(t, h)
	ctx := context.Background()
	e, err := s.Accept(ctx, "ws", "ses", "u-1", "c1", "hello", nil)
	require.NoError(t, err)
	// A crash mid-send: the entry sits in staging only.
	vals, err := c.LRange(ctx, qKey("ws", "ses"), 0, -1).Result()
	require.NoError(t, err)
	require.NoError(t, c.RPush(ctx, dKey("ws", "ses"), vals[0]).Err())
	require.NoError(t, c.LRem(ctx, qKey("ws", "ses"), 1, vals[0]).Err())
	h.armed.Store(true)
	before := promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("recover"))

	s.Recover(ctx)

	require.True(t, h.fired.Load())
	assert.Equal(t, float64(1), promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("recover"))-before)
	assert.True(t, entryHeld(ctx, t, c, e.ID), "a failed requeue must not be followed by dropping staging")

	// The next pass (a later boot) requeues it.
	assert.Equal(t, 1, s.Recover(ctx))
	assert.True(t, entryHeld(ctx, t, c, e.ID))
}

// pivotThiefHook removes the LINSERT pivot just before the LINSERT runs (via
// a separate, unhooked client), so Redis answers -1 "pivot not found" with
// no error — the shape a lock-discipline regression would produce.
type pivotThiefHook struct {
	thief *redis.Client
	armed atomic.Bool
	fired atomic.Bool
}

func (h *pivotThiefHook) BeforeProcess(ctx context.Context, cmd redis.Cmder) (context.Context, error) {
	if !h.armed.Load() || h.fired.Load() || strings.ToLower(cmd.Name()) != "linsert" {
		return ctx, nil
	}
	args := cmd.Args() // linsert key BEFORE pivot value
	if key, ok := args[1].(string); ok && strings.HasPrefix(key, "outboxq:") {
		h.fired.Store(true)
		pivot, _ := args[3].(string)
		if err := h.thief.LRem(ctx, key, 0, pivot).Err(); err != nil {
			return ctx, err
		}
	}
	return ctx, nil
}
func (h *pivotThiefHook) AfterProcess(context.Context, redis.Cmder) error { return nil }
func (h *pivotThiefHook) BeforeProcessPipeline(ctx context.Context, _ []redis.Cmder) (context.Context, error) {
	return ctx, nil
}
func (h *pivotThiefHook) AfterProcessPipeline(context.Context, []redis.Cmder) error { return nil }

// Restore via LINSERT with a vanished pivot: no error, nothing inserted —
// the staged copy must be kept.
func TestOutbox_RestorePivotMissing_KeepsStaged(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	h := &pivotThiefHook{thief: redis.NewClient(&redis.Options{Addr: mr.Addr()})}
	c := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	c.AddHook(h)
	s := New(c)
	ctx := context.Background()

	// [parked, target, neighbor]: deliverOne skips the parked head, so the
	// target restores at idx 1 — LINSERT BEFORE the neighbor.
	parked, err := s.Accept(ctx, "ws", "ses", "u-1", "c0", "parked", nil)
	require.NoError(t, err)
	target, err := s.Accept(ctx, "ws", "ses", "u-1", "c1", "target", nil)
	require.NoError(t, err)
	_, err = s.Accept(ctx, "ws", "ses", "u-1", "c2", "neighbor", nil)
	require.NoError(t, err)
	parked.Status = StatusError
	require.NoError(t, c.LSet(ctx, qKey("ws", "ses"), 0, string(mustMarshal(*parked))).Err())
	h.armed.Store(true)
	before := promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("restore"))

	s.deliverOne(ctx, "ws", "ses", func(_ context.Context, _, _ string, e Entry) error {
		require.Equal(t, target.ID, e.ID)
		return errors.New("adapter down")
	})

	require.True(t, h.fired.Load(), "the restore must have gone through LINSERT")
	assert.True(t, entryHeld(ctx, t, c, target.ID), "a no-op LINSERT must not be followed by dropping the staged copy")
	assert.Equal(t, float64(1), promtestutil.ToFloat64(outboxStepFailures.WithLabelValues("restore"))-before)
}
