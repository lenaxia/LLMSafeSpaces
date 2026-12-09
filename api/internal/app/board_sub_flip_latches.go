// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_sub_flip_latches.go — design 0076 §5(b): the derived-flip
// latches (epic drained / epic completed / the entity status from-
// latch) in Redis, per workspace, at boardsub-flip:{ws} — the
// DASH-PREFIX discipline (the asknotify-digest precedent) so the wake
// outbox's SCAN pattern boardsubwake:* never sees it.
//
// The latch semantics (the 0071 §4 latch/watermark posture):
//
//   - A flip fires on the LATCH FLIP ONLY — current true vs latched
//     false. A re-drain after a gap-filed story re-arms the latch to
//     false and fires again under the NEW trigger's deterministic id.
//   - Latches persist in Redis across API restarts (Redis outlives the
//     matcher): a restart must not re-fire an old flip (latch stays
//     true), nor swallow a flip that landed while down (latch stays
//     false; the next trigger event fires it).
//   - Boot and subscribe initialize latches ONLY where absent
//     (init-if-absent): a latch that was never observed cannot attest
//     a transition, and initializing never clobbers a live latch.
//   - The status fields (epic-status:{id}, project-status:{id}) hold
//     the last-observed status — the honest from of a lifecycle wake.
//
// TTL: the whole key expires after latchTTL (refreshed on every
// write). Latches only matter while edges exist; loss is healed by
// the boot/subscribe init (and worst case costs one advisory wake).

import (
	"context"
	"fmt"
	"time"

	"github.com/go-redis/redis/v8"
)

// boardSubFlipLatchTTL bounds the latch hash (refreshed on every
// write; the boot/subscribe reconciliation heals expiry).
var boardSubFlipLatchTTL = 7 * 24 * time.Hour

// epicFlipLatch is one epic's latched derived state.
type epicFlipLatch struct {
	Drained   bool
	Completed bool
	Status    string
}

func flipKey(workspaceID string) string {
	return fmt.Sprintf("boardsub-flip:%s", workspaceID)
}

func flipEpicFields(epicID string) (drained, completed, status string) {
	return "drained:" + epicID, "completed:" + epicID, "epic-status:" + epicID
}

func flipProjectField(projectID string) string {
	return "project-status:" + projectID
}

// initEpicScript initializes one epic's latch triple ONLY where the
// status field does not already exist (HSETNX semantics for the
// triple — a live latch is never clobbered). KEYS[1] = the flip hash.
// ARGV: drained, completed, status, epic-status field, drained field,
// completed field, TTL seconds.
var initEpicScript = redis.NewScript(`
if redis.call('HEXISTS', KEYS[1], ARGV[4]) == 1 then
  return 0
end
redis.call('HSET', KEYS[1], ARGV[5], ARGV[1], ARGV[6], ARGV[2], ARGV[4], ARGV[3])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[7]))
return 1
`)

// boardFlipLatches is the latch store over the shared Redis client.
type boardFlipLatches struct {
	client *redis.Client
}

func newBoardFlipLatches(client *redis.Client) *boardFlipLatches {
	if client == nil {
		return nil
	}
	return &boardFlipLatches{client: client}
}

// Epic reads one epic's latched state. present=false when no status
// field exists (never observed — initialize before comparing).
func (l *boardFlipLatches) Epic(ctx context.Context, workspaceID, epicID string) (epicFlipLatch, bool, error) {
	_, _, statusField := flipEpicFields(epicID)
	vals, err := l.client.HMGet(ctx, flipKey(workspaceID), statusField).Result()
	if err != nil {
		return epicFlipLatch{}, false, fmt.Errorf("boardsubwake: latch read: %w", err)
	}
	if len(vals) == 0 || vals[0] == nil {
		return epicFlipLatch{}, false, nil
	}
	status, _ := vals[0].(string)
	drained, completed, _ := flipEpicFields(epicID)
	dv, err := l.client.HMGet(ctx, flipKey(workspaceID), drained, completed).Result()
	if err != nil {
		return epicFlipLatch{}, false, fmt.Errorf("boardsubwake: latch read: %w", err)
	}
	latch := epicFlipLatch{Status: status}
	if len(dv) == 2 {
		latch.Drained = dv[0] == "1"
		latch.Completed = dv[1] == "1"
	}
	return latch, true, nil
}

// SetEpic writes the latch triple verbatim (the evaluation's committed
// view; refreshes the key TTL).
func (l *boardFlipLatches) SetEpic(ctx context.Context, workspaceID, epicID string, latch epicFlipLatch) error {
	drained, completed, status := flipEpicFields(epicID)
	fields := map[string]any{
		drained:   boolLatch(latch.Drained),
		completed: boolLatch(latch.Completed),
		status:    latch.Status,
	}
	if err := l.client.HSet(ctx, flipKey(workspaceID), fields).Err(); err != nil {
		return fmt.Errorf("boardsubwake: latch write: %w", err)
	}
	return l.client.Expire(ctx, flipKey(workspaceID), boardSubFlipLatchTTL).Err()
}

// InitEpicIfAbsent initializes the latch triple only where absent
// (boot/subscribe reconciliation — never clobbers a live latch).
// Reports whether it initialized.
func (l *boardFlipLatches) InitEpicIfAbsent(ctx context.Context, workspaceID, epicID string, latch epicFlipLatch) (bool, error) {
	drained, completed, status := flipEpicFields(epicID)
	n, err := initEpicScript.Run(ctx, l.client,
		[]string{flipKey(workspaceID)},
		boolLatch(latch.Drained), boolLatch(latch.Completed), latch.Status,
		status, drained, completed,
		int(boardSubFlipLatchTTL.Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: latch init: %w", err)
	}
	return n == 1, nil
}

// ProjectStatus reads the project's latched status ("" when absent).
func (l *boardFlipLatches) ProjectStatus(ctx context.Context, workspaceID, projectID string) (string, error) {
	v, err := l.client.HGet(ctx, flipKey(workspaceID), flipProjectField(projectID)).Result()
	if err == redis.Nil {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("boardsubwake: latch read: %w", err)
	}
	return v, nil
}

// SetProjectStatus writes the project's latched status.
func (l *boardFlipLatches) SetProjectStatus(ctx context.Context, workspaceID, projectID, status string) error {
	if err := l.client.HSet(ctx, flipKey(workspaceID), flipProjectField(projectID), status).Err(); err != nil {
		return fmt.Errorf("boardsubwake: latch write: %w", err)
	}
	return l.client.Expire(ctx, flipKey(workspaceID), boardSubFlipLatchTTL).Err()
}

// InitProjectStatusIfAbsent initializes the project's status latch
// only where absent. Reports whether it initialized.
func (l *boardFlipLatches) InitProjectStatusIfAbsent(ctx context.Context, workspaceID, projectID, status string) (bool, error) {
	ok, err := l.client.HSetNX(ctx, flipKey(workspaceID), flipProjectField(projectID), status).Result()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: latch init: %w", err)
	}
	if ok {
		return true, l.client.Expire(ctx, flipKey(workspaceID), boardSubFlipLatchTTL).Err()
	}
	return false, nil
}

func boolLatch(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
