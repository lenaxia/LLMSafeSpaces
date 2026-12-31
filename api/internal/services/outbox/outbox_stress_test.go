// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

// Stress tests (#987): the accept path under concurrent accepts — the
// dedupe and cap invariants hold exactly.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestStress_ConcurrentAcceptDedupeAndCap: concurrent accepts of the
// same clientMessageID collapse to ONE entry; distinct cmids respect
// the cap exactly.
func TestStress_ConcurrentAcceptDedupeAndCap(t *testing.T) {
	origCap := Cap
	Cap = 25
	t.Cleanup(func() { Cap = origCap })
	s, _ := newTestService(t)
	ctx := context.Background()

	const racers = 50
	var wg sync.WaitGroup
	var accepted, duplicated atomic.Int32
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var dup *Duplicate
			_, err := s.Accept(ctx, "ws-race", "ses-race", "u-1", "cm-same", "same text", nil)
			switch {
			case err == nil:
				accepted.Add(1)
			case errors.As(err, &dup):
				duplicated.Add(1)
			case errors.Is(err, ErrCapped):
			default:
				t.Errorf("unexpected accept error: %v", err)
			}
		}()
	}
	wg.Wait()

	entries, err := s.List(ctx, "ws-race", "ses-race")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("concurrent same-cmid accepts produced %d entries, want 1", len(entries))
	}
	if accepted.Load() != 1 {
		t.Fatalf("accepted=%d duplicated=%d, want exactly one winner", accepted.Load(), duplicated.Load())
	}

	// Fill to cap with distinct cmids concurrently; overflow must 429-class.
	var capped atomic.Int32
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.Accept(ctx, "ws-race", "ses-race", "u-1", fmt.Sprintf("cm-d-%d", i), "distinct", nil); err == ErrCapped {
				capped.Add(1)
			}
		}(i)
	}
	wg.Wait()
	entries, _ = s.List(ctx, "ws-race", "ses-race")
	if len(entries) != Cap {
		t.Fatalf("queue length %d after flood, want cap %d", len(entries), Cap)
	}
}

func requireEventually(t *testing.T, cond func() bool, timeout time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout: " + msg)
}
