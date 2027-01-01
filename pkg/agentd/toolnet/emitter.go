// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"context"
	"encoding/json"
	"io"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // ts_pt must not depend on the image's zoneinfo
)

// The stream identity. Vector routes lines whose "event" is EventName
// to the Loki stream {app="agentd", stream="tool-net"}.
const (
	EventName = "agentd.tool_net"
	App       = "agentd"
	Stream    = "tool-net"
)

// Result classes.
const (
	ResultOK    = "ok"
	ResultError = "error"
)

// Event is one audit line. It deliberately has no field for a URL
// path or query string, a body, a header, or message/prompt text —
// adding one is a security review, not a refactor.
type Event struct {
	Event            string `json:"event"`
	App              string `json:"app"`
	Stream           string `json:"stream"`
	TsUTC            string `json:"ts_utc"`
	TsPT             string `json:"ts_pt"`
	WorkspaceID      string `json:"workspace_id"`
	Session          string `json:"session"`
	HarnessSessionID string `json:"harness_session_id"`
	TaskID           string `json:"task_id,omitempty"`
	Tool             string `json:"tool"`
	Kind             Kind   `json:"kind"`
	Host             string `json:"host"`
	Port             int    `json:"port,omitempty"`
	Result           string `json:"result"`
	CallID           string `json:"call_id,omitempty"`
	// Suppressed counts the identical (session, host, port) events the
	// dedupe window folded since the previous line for that key.
	Suppressed int `json:"suppressed_since_last,omitempty"`
}

// Call is one finished network-capable tool call, as the consumer
// hands it to the emitter.
type Call struct {
	At               time.Time
	WorkspaceID      string
	Session          string
	HarnessSessionID string
	TaskID           string
	Tool             string
	CallID           string
	Failed           bool
	Class            Classification
}

var (
	ptOnce sync.Once
	ptLoc  *time.Location
)

func pacific() *time.Location {
	ptOnce.Do(func() {
		loc, err := time.LoadLocation("America/Los_Angeles")
		if err != nil {
			loc = time.FixedZone("PT", -8*3600)
		}
		ptLoc = loc
	})
	return ptLoc
}

const tsLayout = "2006-01-02T15:04:05.000Z07:00"

// idSafe bounds identifier-ish fields (tool names, ids) to a plain
// charset so no free text can ride them.
var idSafe = regexp.MustCompile(`[^A-Za-z0-9_.:@/-]`)

func safeID(s string) string {
	s = idSafe.ReplaceAllString(s, "_")
	if len(s) > 128 {
		s = s[:128]
	}
	return s
}

// Events renders a call into its audit lines: one per destination, or
// one with an empty host when the call was network-capable but named no
// readable host.
func Events(c Call) []Event {
	if !c.Class.Network {
		return nil
	}
	at := c.At
	if at.IsZero() {
		at = time.Now()
	}
	base := Event{
		Event: EventName, App: App, Stream: Stream,
		TsUTC:            at.UTC().Format(tsLayout),
		TsPT:             at.In(pacific()).Format(tsLayout),
		WorkspaceID:      safeID(c.WorkspaceID),
		Session:          safeID(c.Session),
		HarnessSessionID: safeID(c.HarnessSessionID),
		TaskID:           safeID(c.TaskID),
		Tool:             safeID(c.Tool),
		Kind:             c.Class.Kind,
		Result:           ResultOK,
		CallID:           safeID(c.CallID),
	}
	if c.Failed {
		base.Result = ResultError
	}
	if len(c.Class.Dests) == 0 {
		return []Event{base}
	}
	out := make([]Event, 0, len(c.Class.Dests))
	for _, d := range c.Class.Dests {
		ev := base
		ev.Host = cleanHost(d.Host) // belt and braces: parsers already validated
		ev.Port = d.Port
		out = append(out, ev)
	}
	return out
}

// Config tunes the emitter. Zero values take the defaults.
type Config struct {
	// Sink receives one JSON line per event (production: os.Stdout, the
	// container log Vector tails).
	Sink io.Writer
	// Window is the (session, host, port) dedupe window (default 60s).
	Window time.Duration
	// MaxKeys bounds the dedupe table (default 4096).
	MaxKeys int
	// Rate / Burst bound the emitted lines per second across all keys
	// (default 20/s, burst 100).
	Rate  float64
	Burst float64
	// Queue is the writer queue depth (default 512). A full queue drops
	// the line; Record never waits.
	Queue int
	Now   func() time.Time
}

// Stats are the emitter's counters (published on /debug/vars).
type Stats struct {
	Emitted     int64 `json:"emitted"`
	Deduped     int64 `json:"deduped"`
	RateLimited int64 `json:"rate_limited"`
	QueueDrops  int64 `json:"queue_drops"`
	SinkErrors  int64 `json:"sink_errors"`
}

type dedupeKey struct {
	session, host string
	port          int
}

type dedupeEntry struct {
	start      time.Time
	suppressed int
}

// Emitter applies the dedupe window and the rate limit, then hands the
// line to a bounded queue drained by Run. Record never blocks and never
// fails: a slow, failing or absent sink costs dropped audit lines
// (counted), never tool-call latency.
type Emitter struct {
	cfg Config

	mu     sync.Mutex
	keys   map[dedupeKey]*dedupeEntry
	tokens float64
	last   time.Time

	queue chan []byte

	emitted, deduped, rateLimited, queueDrops, sinkErrors atomic.Int64
}

// NewEmitter builds an emitter; call Run to start the writer.
func NewEmitter(cfg Config) *Emitter {
	if cfg.Window <= 0 {
		cfg.Window = 60 * time.Second
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = 4096
	}
	if cfg.Rate <= 0 {
		cfg.Rate = 20
	}
	if cfg.Burst <= 0 {
		cfg.Burst = 100
	}
	if cfg.Queue <= 0 {
		cfg.Queue = 512
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Emitter{cfg: cfg, keys: map[dedupeKey]*dedupeEntry{}, tokens: cfg.Burst, queue: make(chan []byte, cfg.Queue)}
}

// Record renders and admits one call. Safe for concurrent use; O(1)
// amortized; never blocks.
func (e *Emitter) Record(c Call) {
	if e == nil {
		return
	}
	for _, ev := range Events(c) {
		e.admit(ev)
	}
}

func (e *Emitter) admit(ev Event) {
	now := e.cfg.Now()
	e.mu.Lock()
	k := dedupeKey{session: ev.HarnessSessionID, host: ev.Host, port: ev.Port}
	if k.session == "" {
		k.session = ev.Session
	}
	if ent, ok := e.keys[k]; ok && now.Sub(ent.start) < e.cfg.Window {
		ent.suppressed++
		e.mu.Unlock()
		e.deduped.Add(1)
		return
	}
	// Token bucket across all keys.
	if !e.last.IsZero() {
		e.tokens += now.Sub(e.last).Seconds() * e.cfg.Rate
		if e.tokens > e.cfg.Burst {
			e.tokens = e.cfg.Burst
		}
	}
	e.last = now
	if e.tokens < 1 {
		e.mu.Unlock()
		e.rateLimited.Add(1)
		return
	}
	e.tokens--
	if ent, ok := e.keys[k]; ok {
		ev.Suppressed = ent.suppressed
		ent.start, ent.suppressed = now, 0
	} else {
		e.evictLocked(now)
		e.keys[k] = &dedupeEntry{start: now}
	}
	e.mu.Unlock()

	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	select {
	case e.queue <- append(b, '\n'):
	default:
		e.queueDrops.Add(1)
	}
}

// evictLocked keeps the dedupe table bounded: expired entries first,
// then arbitrary ones.
func (e *Emitter) evictLocked(now time.Time) {
	if len(e.keys) < e.cfg.MaxKeys {
		return
	}
	for k, ent := range e.keys {
		if now.Sub(ent.start) >= e.cfg.Window {
			delete(e.keys, k)
		}
	}
	for k := range e.keys {
		if len(e.keys) < e.cfg.MaxKeys {
			break
		}
		delete(e.keys, k)
	}
}

// Run drains the queue into the sink until ctx ends. A sink error or
// panic is counted and the line dropped; the loop keeps going.
func (e *Emitter) Run(ctx context.Context) {
	if e == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-e.queue:
			e.write(b)
		}
	}
}

func (e *Emitter) write(b []byte) {
	defer func() {
		if r := recover(); r != nil {
			e.sinkErrors.Add(1)
		}
	}()
	if e.cfg.Sink == nil {
		e.sinkErrors.Add(1)
		return
	}
	if _, err := e.cfg.Sink.Write(b); err != nil {
		e.sinkErrors.Add(1)
		return
	}
	e.emitted.Add(1)
}

// Stats snapshots the counters.
func (e *Emitter) Stats() Stats {
	if e == nil {
		return Stats{}
	}
	return Stats{
		Emitted: e.emitted.Load(), Deduped: e.deduped.Load(), RateLimited: e.rateLimited.Load(),
		QueueDrops: e.queueDrops.Load(), SinkErrors: e.sinkErrors.Load(),
	}
}
