// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	agentd "github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// Handler returns the ABI surface: the generated connect service behind
// Basic auth (I8 — every route authenticated, zero exceptions). The
// returned mount path is the connect procedure root; agentd's user mux
// serves it as-is.
func (a *Authority) Handler() (string, http.Handler) {
	path, svc := abiconnect.NewHarnessABIServiceHandler(a)
	return path, a.auth(svc)
}

// auth enforces the design-0051 §D1 Basic gate with constant-time
// comparison for every configured password (the D6.1 mixed-generation
// pair {agentdPassword, workspacePassword} in production wiring).
func (a *Authority) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		match := false
		for _, pw := range a.cfg.Passwords {
			if pw == "" {
				continue
			}
			expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(agentd.AuthUsername+":"+pw))
			if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1 {
				match = true // keep comparing: uniform work regardless of position
			}
		}
		if !match {
			w.Header().Set("WWW-Authenticate", `Basic realm="agentd"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- ABI service implementation (US-69.2 stage) -------------------------
//
// Events is live now (the fanout machinery is this story's deliverable).
// The four mutating/reading ops return NotSupported until US-69.4 wires
// their endpoint semantics — the surface EXISTS and is authenticated +
// rate-limited, which is what I8's "every route" audit requires.

// Events serves op 1 in two connection modes (design 0069 amending the
// 0055 M1 snapshot-only protocol):
//
//   - EventsRequest.since ABSENT: exactly the 0055 behavior — the
//     stream opens with a stamped snapshot frame, then ordered live
//     events (I2 ordering).
//
//   - since PRESENT: resume attempt. A cursor in the ring's servable
//     range — low-water <= since <= the current seq — replays the
//     retained frames with seq > since first (no snapshot frame),
//     then live, gapless by construction (StreamSince's one-lock
//     registration). Outside that range — below low-water (an empty
//     ring floors low-water AT the current seq, so after a process
//     restart only a caught-up cursor stays servable) or client-ahead
//     of the current seq — ⇒ the honest fallback: today's
//     snapshot-first stream. The first frame on
//     the wire disambiguates for the client — SnapshotFrame means
//     "resume not honored, apply the stamp's discard rule"; anything
//     else means "replaying from your cursor".
func (a *Authority) Events(ctx context.Context, req *connect.Request[abiv1.EventsRequest], stream *connect.ServerStream[abiv1.StreamFrame]) error {
	// Lane identity at open (lane_tear.go — the 2026-12-14 incident:
	// the pod that owns the stream must never be blind to its own lane
	// tears again).
	lane := a.newLane(req)
	var frames <-chan *abiv1.StreamFrame
	var cancel func()
	var resumed bool
	if since := req.Msg.Since; since != nil {
		f, r, c, err := a.StreamSince(ctx, *since)
		if err != nil {
			return connect.NewError(connect.CodeInternal, err)
		}
		frames, resumed, cancel = f, r, c
	} else {
		f, c, err := a.Stream(ctx)
		if err != nil {
			return connect.NewError(connect.CodeInternal, err)
		}
		frames, cancel = f, c
	}
	defer cancel()
	// The re-establishment leg's pairing check (the actual reconnect
	// outcome — resume honored / snapshot-first fallback / fresh
	// subscribe — is known the moment the subscription exists).
	a.laneOpened(lane, resumed)
	for {
		select {
		case <-ctx.Done():
			// The vanished peer (or server shutdown): the server-side
			// end of the wire's "protocol error: incomplete envelope:
			// unexpected EOF" tear — logged verbatim by the pod that
			// owns the connection, paired to the reconnect by the
			// minted lane_event_id.
			lane.tear(a, ctx.Err().Error())
			return nil
		case f, ok := <-frames:
			if !ok {
				// The authority dropped this lane's subscriber (fanout
				// backpressure) — the stream ends mid-lane.
				lane.tear(a, "lane subscriber dropped by the authority (fanout backpressure)")
				return nil
			}
			if err := stream.Send(f); err != nil {
				// The write against a vanished peer: the Send error IS
				// the server's protocol error — logged verbatim.
				lane.tear(a, err.Error())
				return err
			}
			lane.delivered(f)
		}
	}
}

func (a *Authority) GetSnapshot(ctx context.Context, req *connect.Request[abiv1.GetSnapshotRequest]) (*connect.Response[abiv1.SessionSnapshot], error) {
	// Reads are NOT rate-limited (I8 bounds deliveries/actions — the
	// mutating ops; the comparator polls snapshots legitimately).
	sid := req.Msg.GetSessionId()
	if sid == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errText("session_id is required"))
	}
	// #1310 slice B: a serve is a lease refresh (browser refresh is
	// exactly when humans notice staleness). One gather, pod-local;
	// failure serves the projection degraded.
	a.refreshSessionLeaseOnServe(ctx, sid)
	a.mu.Lock()
	rec := a.sessions[sid]
	var snap *abiv1.SessionSnapshot
	if rec != nil {
		snap = a.sessionSnapshotLocked(sid, rec)
	}
	stamp := a.seq
	a.mu.Unlock()
	if snap == nil {
		return nil, connect.NewError(connect.CodeNotFound, errText("unknown session: "+sid))
	}
	_ = stamp
	return connect.NewResponse(snap), nil
}

func (a *Authority) Deliver(ctx context.Context, req *connect.Request[abiv1.DeliveryRequest]) (*connect.Response[abiv1.DeliveryAck], error) {
	m := req.Msg
	if err := a.limiter.allow(m.GetSessionId()); err != nil {
		return nil, err
	}
	if a.deliver == nil {
		return nil, notSupported("abi.deliver", "delivery ledger not wired on this authority")
	}
	if m.GetEntryId() == "" || m.GetAttempt() == 0 || len(m.GetParts()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errText("entry_id, attempt >= 1, and at least one part are required"))
	}
	var texts []string
	for _, p := range m.GetParts() {
		if f := p.GetFile(); f != nil {
			return nil, notSupported("delivery.file_parts", "file path "+f.GetPath())
		}
		if p.GetText() != "" {
			texts = append(texts, p.GetText())
		}
	}
	if len(texts) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errText("at least one non-empty text part is required"))
	}
	// #1292b: the model ref crosses the ledger as "provider/id" (empty
	// provider → bare id) — the admitter re-splits before the
	// session-model POST. The provider is load-bearing: 1.18.15's model
	// endpoint wants the object form, and id-only refs resolve against
	// whatever provider happens to own the id.
	modelRef := m.GetModel().GetId()
	if prov := m.GetModel().GetProvider(); prov != "" {
		modelRef = prov + "/" + modelRef
	}
	// tsk-spatial-coach-picnics: a NEW entry (never ledgered — not a
	// retry or re-arm of one from before the stop) is the user sending
	// again: it clears the session's latched/recent stop. Cleared before
	// the ledger write so the entry's own turn can never meet the latch.
	if a.deliver.ledger.entrySince(m.GetEntryId()).IsZero() {
		a.clearStopIntent(m.GetSessionId())
	}
	rec, _, err := a.deliver.deliver(ctx, m.GetSessionId(), m.GetEntryId(), m.GetAttempt(), texts, modelRef)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&abiv1.DeliveryAck{
		EntryId: rec.EntryID,
		Attempt: rec.Attempt,
		State:   rec.State.proto(),
	}), nil
}

func (a *Authority) GetDeliveryStatus(ctx context.Context, req *connect.Request[abiv1.GetDeliveryStatusRequest]) (*connect.Response[abiv1.DeliveryStatus], error) {
	if a.ledger == nil {
		return nil, notSupported("abi.delivery_status", "delivery ledger not wired on this authority")
	}
	m := req.Msg
	if m.GetEntryId() == "" || m.GetAttempt() == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errText("entry_id and attempt are required"))
	}
	rec, ok := a.ledger.status(m.GetEntryId(), m.GetAttempt())
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errText("no ledger row for (entry, attempt)"))
	}
	_ = rec
	out := &abiv1.DeliveryStatus{
		EntryId:       rec.EntryID,
		Attempt:       rec.Attempt,
		State:         rec.State.proto(),
		FailureReason: rec.Failure,
	}
	return connect.NewResponse(out), nil
}

func (a *Authority) Act(ctx context.Context, req *connect.Request[abiv1.ActionRequest]) (*connect.Response[abiv1.ActionResult], error) {
	// The limiter keys per session; create_session has no session yet
	// (#1372) — the pod-wide create bucket matches its "" session-lock
	// serialization (creates are rare, and a shared bucket bounds spam).
	key := req.Msg.GetSessionId()
	if key == "" && req.Msg.GetCreateSession() != nil {
		key = "action.create_session"
	}
	if err := a.limiter.allow(key); err != nil {
		return nil, err
	}
	res, err := a.act(ctx, req.Msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(res), nil
}

func notSupported(capability, detail string) error {
	err := connect.NewError(connect.CodeUnimplemented, errText(detail))
	d, derr := connect.NewErrorDetail(&abiv1.NotSupported{Capability: capability, Detail: detail})
	if derr == nil {
		err.AddDetail(d)
	}
	return err
}

type errText string

func (e errText) Error() string { return string(e) }

// --- per-session rate limiter (I8) ---------------------------------------

type sessionLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	burst   int
	refill  float64 // tokens per second
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newSessionLimiter(cfg RateLimitConfig) *sessionLimiter {
	return &sessionLimiter{
		buckets: map[string]*bucket{},
		burst:   cfg.Burst,
		refill:  cfg.RefillPerSec,
	}
}

// allow consumes one token for the session; a denied call returns a
// connect ResourceExhausted error (HTTP 429 on the connect protocol).
func (l *sessionLimiter) allow(sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return connect.NewError(connect.CodeInvalidArgument, errText("session_id is required"))
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[sessionID]
	if !ok {
		b = &bucket{tokens: float64(l.burst), last: now}
		l.buckets[sessionID] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.refill
	if b.tokens > float64(l.burst) {
		b.tokens = float64(l.burst)
	}
	b.last = now
	if b.tokens < 1 {
		return connect.NewError(connect.CodeResourceExhausted, errText("per-session rate limit exceeded"))
	}
	b.tokens--
	// Opportunistic pruning keeps the map bounded by ACTIVE sessions.
	if len(l.buckets) > 4096 {
		for id, bb := range l.buckets {
			if now.Sub(bb.last) > 10*time.Minute {
				delete(l.buckets, id)
			}
		}
	}
	return nil
}
