// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) lines() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func fetchCall(session, host string) Call {
	return Call{HarnessSessionID: session, Session: session, Tool: "webfetch",
		Class: Classification{Network: true, Kind: KindFetch, Dests: []Destination{{host, 443}}}}
}

func startEmitter(t *testing.T, cfg Config) *Emitter {
	t.Helper()
	e := NewEmitter(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return e
}

func TestEmitter_DedupesSessionHostWithinWindow(t *testing.T) {
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	sink := &syncBuf{}
	e := startEmitter(t, Config{Sink: sink, Window: time.Minute, Now: clk.now})

	for i := 0; i < 5; i++ {
		e.Record(fetchCall("s1", "a.example.com"))
	}
	e.Record(fetchCall("s1", "b.example.com")) // another host: its own line
	e.Record(fetchCall("s2", "a.example.com")) // another session: its own line
	clk.add(61 * time.Second)
	e.Record(fetchCall("s1", "a.example.com")) // past the window: logged, carrying the fold count

	require.Eventually(t, func() bool { return len(sink.lines()) == 4 }, 2*time.Second, 5*time.Millisecond)
	lines := sink.lines()
	assert.Equal(t, "a.example.com", lines[0]["host"])
	assert.Nil(t, lines[0]["suppressed_since_last"])
	assert.Equal(t, "a.example.com", lines[3]["host"])
	assert.Equal(t, float64(4), lines[3]["suppressed_since_last"])
	assert.Equal(t, int64(4), e.Stats().Deduped)
}

func TestEmitter_RateLimitBoundsTotalVolume(t *testing.T) {
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	sink := &syncBuf{}
	e := startEmitter(t, Config{Sink: sink, Rate: 1, Burst: 3, Now: clk.now})
	for i := 0; i < 10; i++ {
		e.Record(fetchCall("s", strings.Repeat("x", i+1)+".example.com"))
	}
	require.Eventually(t, func() bool { return len(sink.lines()) == 3 }, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(7), e.Stats().RateLimited)
	clk.add(2 * time.Second)
	e.Record(fetchCall("s", "later.example.com"))
	require.Eventually(t, func() bool { return len(sink.lines()) == 4 }, 2*time.Second, 5*time.Millisecond)
}

func TestEmitter_DedupeTableIsBounded(t *testing.T) {
	e := NewEmitter(Config{Sink: &syncBuf{}, MaxKeys: 8, Rate: 1e9, Burst: 1e9, Queue: 1 << 12})
	for i := 0; i < 1000; i++ {
		e.Record(fetchCall("s", strings.Repeat("h", i%50+1)+".example.com"))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	assert.LessOrEqual(t, len(e.keys), 8)
}

type errSink struct{}

func (errSink) Write([]byte) (int, error) { return 0, errors.New("sink down") }

type panicSink struct{}

func (panicSink) Write([]byte) (int, error) { panic("sink exploded") }

type blockSink struct{ release chan struct{} }

func (b blockSink) Write(p []byte) (int, error) { <-b.release; return len(p), nil }

// A failing, panicking, blocking or absent sink never reaches the
// caller: Record returns immediately and the failure is only counted.
func TestEmitter_FailingSinkNeverAffectsTheCaller(t *testing.T) {
	block := blockSink{release: make(chan struct{})}
	sinks := map[string]Config{
		"erroring":  {Sink: errSink{}},
		"panicking": {Sink: panicSink{}},
		"blocking":  {Sink: block, Queue: 4},
		"absent":    {},
	}
	for name, cfg := range sinks {
		t.Run(name, func(t *testing.T) {
			cfg.Rate, cfg.Burst = 1e9, 1e9
			e := startEmitter(t, cfg)
			if name == "blocking" {
				t.Cleanup(func() { close(block.release) }) // LIFO: unblocks the writer before Run is joined
			}
			start := time.Now()
			for i := 0; i < 5000; i++ {
				e.Record(fetchCall("s", strings.Repeat("z", i%200+1)+".example.com"))
			}
			assert.Less(t, time.Since(start), 2*time.Second, "Record must never wait on the sink")
			if name != "blocking" {
				require.Eventually(t, func() bool { return e.Stats().SinkErrors > 0 }, 2*time.Second, 5*time.Millisecond)
				assert.Zero(t, e.Stats().Emitted)
			} else {
				assert.Positive(t, e.Stats().QueueDrops, "a stuck sink drops lines instead of queueing without bound")
			}
		})
	}
}

func TestEmitter_NilSafe(t *testing.T) {
	var e *Emitter
	assert.NotPanics(t, func() {
		e.Record(fetchCall("s", "a.example.com"))
		e.Run(context.Background())
		_ = e.Stats()
	})
}
