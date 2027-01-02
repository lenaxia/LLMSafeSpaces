// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// tool_net_audit.go — the agent tool-call network audit
// (tsk-leisure-cyclone-sings). One structured line per network-capable
// tool call (web fetch / search / browser navigation, MCP tools given a
// URL or host, shell commands running curl/wget/nc/…) on stdout, where
// Vector picks it up for the Loki stream {app="agentd",
// stream="tool-net"}; docs/operator/tool-network-audit.md.
//
// Architecture: a sibling in-process consumer of Authority.Stream (the
// session notifier's seam), so both harnesses (opencode and pi) are
// covered by one observer of the ONE contract vocabulary — a tool
// part's terminal PART_END. It is off the tool-call path by
// construction: the authority fans out without waiting (a slow consumer
// is dropped and resubscribes), and the emitter never blocks (bounded
// queue, dedupe window, rate limit). A frame missed across a slow-
// consumer drop is not replayed: the audit is best-effort telemetry,
// and its counters on /debug/vars (tool_net_audit) say what it dropped.

import (
	"context"
	"expvar"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/toolnet"
)

// toolNetAuditEnv disables the audit when set to "off" / "false" / "0"
// (default on).
const toolNetAuditEnv = "AGENTD_TOOL_NET_AUDIT"

// toolNetSeenCap bounds the finished-call id set (a call's terminal
// part can be re-delivered; it is audited once).
const toolNetSeenCap = 4096

type toolNetAuditor struct {
	stream      func(ctx context.Context) (<-chan *abiv1.StreamFrame, func(), error)
	emitter     *toolnet.Emitter
	workspaceID string
	phrase      func(harnessID string) string
	task        func(harnessID string) string
	now         func() time.Time

	// Stream lifecycle counters (/debug/vars tool_net_audit.stream): a
	// slow-consumer drop is otherwise invisible, since the emitter's
	// stats count only sink-side losses.
	subscribes      atomic.Int64
	streamDrops     atomic.Int64
	subscribeErrors atomic.Int64

	mu       sync.Mutex
	seen     map[string]struct{}
	seenRing []string
	seenNext int
}

func newToolNetAuditor(stream func(ctx context.Context) (<-chan *abiv1.StreamFrame, func(), error), sink io.Writer, getenv func(string) string) *toolNetAuditor {
	return &toolNetAuditor{
		stream:      stream,
		emitter:     toolnet.NewEmitter(toolnet.Config{Sink: sink}),
		workspaceID: strings.TrimSpace(getenv("WORKSPACE_ID")),
		phrase:      func(id string) string { return currentSessionShortIDs().shortIDFor(id) },
		task:        boardWorkerSessions.taskFor,
		now:         time.Now,
		seen:        map[string]struct{}{},
		seenRing:    make([]string, toolNetSeenCap),
	}
}

var toolNetAuditVar = expvar.NewMap("tool_net_audit")

// startToolNetAudit wires the audit onto the authority stream in both
// topologies (main.go single-container, sidecar_mode.go). A nil
// authority (degraded boot) or the env switch leaves it off.
func startToolNetAudit(ctx context.Context, wg *sync.WaitGroup, authority *sessionstate.Authority, getenv func(string) string) *toolNetAuditor {
	if authority == nil || toolNetAuditDisabled(getenv(toolNetAuditEnv)) {
		return nil
	}
	a := newToolNetAuditor(authority.Stream, os.Stdout, getenv)
	a.start(ctx, wg)
	return a
}

func toolNetAuditDisabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false", "0", "no", "disabled":
		return true
	}
	return false
}

func (a *toolNetAuditor) start(ctx context.Context, wg *sync.WaitGroup) {
	toolNetAuditVar.Set("stats", expvar.Func(func() any { return a.emitter.Stats() }))
	toolNetAuditVar.Set("stream", expvar.Func(func() any { return a.streamStats() }))
	wg.Add(2)
	go func() {
		defer wg.Done()
		a.emitter.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		a.run(ctx)
	}()
}

// run consumes the stream, resubscribing after a slow-consumer drop.
func (a *toolNetAuditor) run(ctx context.Context) {
	for ctx.Err() == nil {
		frames, stop, err := a.stream(ctx)
		if err != nil {
			a.subscribeErrors.Add(1)
			if !notifySleep(ctx, notifyResubscribeBackoff) {
				return
			}
			continue
		}
		a.subscribes.Add(1)
		drained := false
		for !drained {
			select {
			case f, ok := <-frames:
				if !ok {
					drained = true
					continue
				}
				a.handleFrame(f)
			case <-ctx.Done():
				stop()
				return
			}
		}
		stop()
		if ctx.Err() != nil {
			return
		}
		// The authority closed the stream under us (a slow-consumer
		// drop): frames in the gap are lost; count it and resubscribe.
		a.streamDrops.Add(1)
		if !notifySleep(ctx, notifyResubscribeBackoff) {
			return
		}
	}
}

// toolNetStreamStats is the auditor's stream lifecycle on /debug/vars.
type toolNetStreamStats struct {
	Subscribes      int64 `json:"subscribes"`
	StreamDrops     int64 `json:"stream_drops"`
	SubscribeErrors int64 `json:"subscribe_errors"`
}

func (a *toolNetAuditor) streamStats() toolNetStreamStats {
	return toolNetStreamStats{
		Subscribes: a.subscribes.Load(), StreamDrops: a.streamDrops.Load(), SubscribeErrors: a.subscribeErrors.Load(),
	}
}

// handleFrame audits a finished tool part. Snapshot and reseed frames
// are state, not calls, and are ignored.
func (a *toolNetAuditor) handleFrame(f *abiv1.StreamFrame) {
	evt := f.GetEvent().GetEvent()
	if evt == nil || evt.GetType() != abiv1.EventType_EVENT_TYPE_PART_END {
		return
	}
	tp, ok := evt.GetPart().GetPayload().(*abiv1.Part_Tool)
	if !ok || tp.Tool == nil {
		return
	}
	tool := tp.Tool
	var failed bool
	switch tool.GetState().GetStatus() {
	case abiv1.ToolStatus_TOOL_STATUS_COMPLETED:
	case abiv1.ToolStatus_TOOL_STATUS_ERROR:
		failed = true
	default:
		return // pending / running: audited once, when it finishes
	}
	sid := canonicalFrameSessionID(evt.GetSessionId(), evt.GetInternalSessionId())
	callKey := sid + "\x00" + tool.GetCallId()
	if tool.GetCallId() == "" {
		callKey = sid + "\x00part:" + evt.GetPart().GetId()
	}
	if !a.firstSighting(callKey) {
		return
	}
	cls := toolnet.Classify(tool.GetName(), tool.GetInput())
	if !cls.Network {
		return
	}
	at := a.now()
	if ts := evt.GetTimestamp(); ts != nil && ts.IsValid() {
		at = ts.AsTime()
	}
	session := a.phrase(sid)
	if session == "" {
		session = sid // cold replica: the harness id still identifies the session
	}
	a.emitter.Record(toolnet.Call{
		At:               at,
		WorkspaceID:      a.workspaceID,
		Session:          session,
		HarnessSessionID: sid,
		TaskID:           a.task(sid),
		Tool:             tool.GetName(),
		CallID:           tool.GetCallId(),
		Failed:           failed,
		Class:            cls,
	})
}

// firstSighting records a finished call key in a bounded ring.
func (a *toolNetAuditor) firstSighting(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.seen[key]; ok {
		return false
	}
	if old := a.seenRing[a.seenNext]; old != "" {
		delete(a.seen, old)
	}
	a.seenRing[a.seenNext] = key
	a.seenNext = (a.seenNext + 1) % len(a.seenRing)
	a.seen[key] = struct{}{}
	return true
}
