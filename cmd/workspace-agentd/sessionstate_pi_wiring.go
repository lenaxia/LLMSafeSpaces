// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_pi_wiring.go — #2165/#2164 scope 1: the PI leg of the
// session-state authority (design 0055, Epic 69 US-69.2's harness
// branch). The authority itself (cmd/workspace-agentd/sessionstate) is
// dialect-free machinery with injected seams; the opencode
// implementations live in sessionstate_wiring.go — THIS file is their
// pi twins, constructed at the ONE harness-selection point the sidecar
// boot already has (sidecar_mode.go's pi branch), the
// AgentConfigWriter ruling (pkg/agent/agentconfig.go) applied to the
// authority seam:
//
//	Parser   → pi.EventTranslator over the pump-fed raw records
//	Store    → the bridge surface (file-scan list + transcript reads),
//	           live-busy from the supervise-pi harness-status store
//	Admitter → the pi adapter's Send (settle-gated, text-idempotent)
//	Actor    → the pi adapter's typed verbs (abort dance, sessions)
//
// Everything durable — the WAL delivery ledger, (entryID, attempt)
// dedupe, boot replay, the durable seq cursor, per-session
// single-flight, the reconcile sweep — is the authority's OWN
// machinery, shared verbatim with the opencode leg (the "ledger
// discipline inherited, not re-implemented" ruling from #2164's
// adversarial review, §4).
//
// The event source: opencode's sidecar feeds Ingest off the opencode
// SSE tracker; a pi pod's children speak per-session JSONL through the
// supervise-pi bridge, so runPiEventPump subscribes one SSE per
// session-dir row and feeds the records (with the session id injected,
// the documented transport annotation) into Ingest.
//
// [Am. 12, review §4] mounted-but-degraded is LOUD: a store reader
// that fails (corrupt session file, bridge unreachable mid-boot)
// flips piStoreHealth, which (a) renders a statusz warning line and
// (b) gates the mounted ABI surface with a typed 503 — never the
// silent-absence posture (sidecar_mode.go's former "nil-safe by
// design" = the 404 class this epic exists to kill).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/version"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// piAuthoritySeam bundles the pi wire discipline the authority's seams
// share: one loopback transport (the bridge on the harness port), one
// adapter over it, the live-busy injection (the harness-status store),
// and the [Am. 12] store health tracker. Constructed ONCE per boot by
// newPiAuthoritySeam; every seam implementation below holds it by
// reference so the health and busy truths stay shared.
//
// bootstrapFeed (the 2026-12-07 first-turn fix) is the admission path's
// pre-prompt arm: it guarantees the session's event feed is subscribed
// (the pump) and the emission phrase is warm (the short-id replica)
// BEFORE the first records flow. nil (tests, degraded construction) is
// skipped — the pre-fix discovery-cadence shape, never worse.
type piAuthoritySeam struct {
	transport pi.Transport
	adapter   *pi.Adapter
	busy      func(ctx context.Context) map[string]string
	health    *piStoreHealth
	// log is the sidecar boot's logger — the admitter's dedup-drop
	// line (#2257: one logged drop per resolved redelivery) rides it.
	// nil (degraded/test construction) skips the line, never blocks.
	log *zap.Logger
	// bootstrapFeed arms one session's fold inputs before its turn.
	bootstrapFeed func(ctx context.Context, sessionID string)
	// deliveries is the #2273 delivery-metadata ledger: the durable
	// keyed-dedupe channel (pi.WithDeliveryKey's replacement — the
	// delivery key rides these JSONL records' fields, never the
	// prompt text). One append per admission's post-prompt
	// correlation; the admitter's oracle scans it keyed, unwindowed.
	// nil/empty-dir degrades to the windowed text scan (pass 2) —
	// the metadata arm is additive, never load-bearing alone.
	deliveries *pi.DeliveryLedger
	// notice429 (provider-429 retry visibility, 2026-12-13 incident):
	// the late-bound publisher the adapter's notice sink fans out to —
	// installed by newPiStateAuthority AFTER the authority exists (the
	// sink is constructed before it). Nil = unwired — the retry still
	// runs, the notice is dropped (inert, never blocking).
	notice429 func(sessionID string, p *abiv1.Part)
}

// envPiStopEscalate configures the stop escalation's bound in seconds
// (unset, malformed or non-positive: pi.DefaultStopEscalateAfter).
const envPiStopEscalate = "LLMSAFESPACES_PI_STOP_ESCALATE_SECONDS"

func piStopEscalateAfter() time.Duration {
	v := strings.TrimSpace(os.Getenv(envPiStopEscalate))
	if v == "" {
		return pi.DefaultStopEscalateAfter
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		return pi.DefaultStopEscalateAfter
	}
	return time.Duration(secs) * time.Second
}

// newPiAuthoritySeam builds the seam against the pod's bridge
// (getAgentAddr() — :4096, the supervise-pi process) with the §D1
// workspace password. busy may be nil (no live-busy evidence — the
// reader's seeds stay idle-biased, the honest no-evidence shape); the
// busy source rides the reader's context (a dialing read honors the
// caller's cancellation — the bounded-read posture every bridge
// client keeps).
// platformDir is the PVC-backed durable dir the #2273 delivery
// metadata ledger writes under (pi-delivery/<session>.jsonl — the
// same durability plane as the WAL ledger and the seq cursor; it
// survives the agentd restarts the delivery ladder exists for).
func newPiAuthoritySeam(password string, busy func(ctx context.Context) map[string]string, platformDir string) *piAuthoritySeam {
	t := pi.NewLoopbackTransport(getAgentAddr(), password)
	var seam *piAuthoritySeam
	seam = &piAuthoritySeam{
		transport: t,
		adapter: pi.NewAdapter(t, log,
			// The provider-429 first line of defense (2026-12-13
			// incident): the env-resolved default policy, and the notice
			// sink fanned out through the late-bound publisher (the
			// authority's PublishNotice — installed below, after the
			// authority exists). The normalized notice part rides the
			// live stream: the bounded wait is visible and intentional
			// on the session surface, never a silent hang.
			pi.With429NoticeSink(func(sessionID string, p session.Part) {
				if seam.notice429 == nil || p.Text == "" {
					return
				}
				seam.notice429(sessionID, &abiv1.Part{
					Id:      p.ID,
					Type:    abiv1.PartType_PART_TYPE_TEXT,
					Payload: &abiv1.Part_Text{Text: p.Text},
				})
			}),
			// The stop escalation's bound (tsk-ember-pelican-supports):
			// a child that has not completed the abort by then is
			// killed.
			pi.WithStopEscalation(piStopEscalateAfter())),
		busy:       busy,
		health:     &piStoreHealth{},
		log:        log,
		deliveries: pi.NewDeliveryLedger(platformDir),
	}
	return seam
}

// --- [Am. 12] the mounted-but-degraded tracker ----------------------------

// piStoreHealth tracks the store reader's viability: degraded means
// the LAST read failed and no read has succeeded since. The fresh-boot
// state (no read yet) is NOT degraded — the boot reseed's retry loop
// is the expected window; degradation begins when a read that should
// answer errors instead.
type piStoreHealth struct {
	mu      sync.Mutex
	lastErr error
	failing bool
}

// record folds one store-read outcome in.
func (h *piStoreHealth) record(err error) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastErr = err
	h.failing = err != nil
}

// degraded reports the loud-degradation verdict and its reason.
func (h *piStoreHealth) degraded() (bool, string) {
	if h == nil {
		return false, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failing && h.lastErr != nil {
		return true, h.lastErr.Error()
	}
	return false, ""
}

// statuszWarning renders the [Am. 12] statusz line: empty when healthy
// (or unprobed), the degradation reason otherwise.
func (h *piStoreHealth) statuszWarning() string {
	bad, reason := h.degraded()
	if !bad {
		return ""
	}
	return "session-state authority: mounted but degraded — store reader failing: " + reason
}

// authorityDegradedGate wraps the mounted ABI surface [Am. 12]: a
// degraded authority answers every op with the typed 503
// ({"code":"unavailable"}) instead of serving a projection whose store
// evidence is failing. The outbox's terminus maps any non-2xx here to
// a retryable outcome (its 5xx posture) — the message STAYS queued,
// never silently accepted onto a dead store.
func authorityDegradedGate(next http.Handler, health *piStoreHealth) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bad, reason := health.degraded(); bad {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code":    "unavailable",
				"message": "pi session-state authority degraded (store reader failing): " + reason,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- the EventParser seam --------------------------------------------------

// piEventParser implements sessionstate.EventParser: one raw pi record
// (session-id-injected by the pump) → at most ONE ABI contract event.
// The translation is the pi package's own client-event machinery
// (stateful per session: message pseudo-ids and tool-part correlation
// survive across records); the ABI mapping rides the wiring layer's
// shared session→ABI converters. Multi-event records (the compaction
// start/end pair) collapse to their LAST event — the MESSAGE_END the
// projection upserts; compaction busy-marking belongs to
// compaction_start's SESSION_STATUS record, never a stale start.
//
// Records with no session attribution carry nothing projectable (the
// EventParser contract's ok=false — dropped, counted by the authority
// the same way unknown pi event types are).
type piEventParser struct {
	tr *pi.EventTranslator
}

func newPiEventParser() *piEventParser {
	return &piEventParser{tr: pi.NewEventTranslator()}
}

func (p *piEventParser) Parse(raw []byte) (*abiv1.Event, bool, error) {
	sid := pi.RecordSessionID(raw)
	if sid == "" {
		return nil, false, nil
	}
	evs := p.tr.Events(raw, sid)
	if len(evs) == 0 {
		return nil, false, nil
	}
	evt := contractEventToABI(evs[len(evs)-1])
	if evt == nil {
		return nil, false, nil
	}
	return evt, true, nil
}

// contractEventToABI maps one platform contract event onto the ABI
// event the sessionstate projection consumes. The converters are
// sessionstate_wiring.go's (one session↔ABI mapping per process, both
// harness legs). nil for contract event types pi never emits
// (input.request / input.resolved — §1.5: no ask surface).
func contractEventToABI(e session.Event) *abiv1.Event {
	out := &abiv1.Event{
		SessionId: e.SessionID,
		Timestamp: timestamppb.New(e.Timestamp),
	}
	switch e.Type {
	case session.EventSessionStatus:
		out.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		out.Status = sessionStatusToABI(e.Status)
	case session.EventSessionUpdated:
		out.Type = abiv1.EventType_EVENT_TYPE_SESSION_UPDATED
		out.Session = sessionToABI(e.Session)
	case session.EventMessageStart:
		out.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		out.MessageId = e.MessageID
		out.Message = messageToABI(e.Message)
	case session.EventMessageEnd:
		out.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_END
		out.MessageId = e.MessageID
		out.Message = messageToABI(e.Message)
	case session.EventPartStart:
		out.Type = abiv1.EventType_EVENT_TYPE_PART_START
		out.PartId = e.PartID
		if e.Part != nil {
			out.Part = partToABI(*e.Part)
		}
	case session.EventPartDelta:
		out.Type = abiv1.EventType_EVENT_TYPE_PART_DELTA
		out.PartId = e.PartID
		out.Delta = e.Delta
	case session.EventPartEnd:
		out.Type = abiv1.EventType_EVENT_TYPE_PART_END
		out.PartId = e.PartID
		if e.Part != nil {
			out.Part = partToABI(*e.Part)
		}
	case session.EventError:
		out.Type = abiv1.EventType_EVENT_TYPE_ERROR
		if e.Error != nil {
			out.Error = &abiv1.Error{Code: e.Error.Code, Message: e.Error.Message}
		}
	default:
		return nil
	}
	return out
}

// --- the StoreReader seam ----------------------------------------------------

// piStoreReader implements sessionstate.StoreReader over the bridge
// surface: the session list is the file scan (works while pi is down —
// the dir IS the store, scoping §1.4), the transcript reads answer
// MessagePresence / SessionPresenceTail from the persisted entries, and
// PendingInputs is an authoritative empty (§1.5: pi has no in-band
// question/permission surface — nil error, never an unknown-set
// signal). Every read records into the [Am. 12] health tracker.
//
// THE F4 RULING (the 2026-12-19 rev-2 real-LLM verification): every
// read here is FILE-SCAN — the transcript reads ride
// Adapter.GetHistoryFromFile (the persisted .jsonl, same active-branch
// translation), never the attach-on-demand GetHistory. The pre-fix
// GetHistory reads attached children at evidence time and competed with
// the delivery fleet for the C1 cap slots: under saturation the attach
// refused, the read failed, the [Am. 12] health gate closed the WHOLE
// ABI surface (Deliver and GetSnapshot 503'd — "pi session-state
// authority degraded (store reader failing): pi fleet cap reached",
// b7/busy-samples.log), and the delivery ladder's evidence reads stalled
// its rows at ADMITTED. A read path that costs the truth surface its
// availability under load is a design defect, not a load shape; the
// read never competes now. THE OPEN DESIGN QUESTION this ruling leaves:
// the C1 cap's SCOPE — today every transport.Session attach (suite
// drivers, MCP tools, the admitter's own Send) shares one fleet budget;
// if a future consumer needs attach-class reads under saturation, the
// cap needs a reserved/secondary pool, not a read-path bypass (the
// bypass here is possible because the bytes live on the PVC — an
// attach-class read has no such escape and must budget for refusal).
type piStoreReader struct {
	seam *piAuthoritySeam
}

// SessionStates maps the file-scan list onto seeds. Live-busy comes
// from the injected harness-status store (the supervise-pi
// aggregator's truth over the control socket — the same source
// statusz reads); the list's own status is idle-biased by pi's nature
// (records survive turns), so busy sessions keep the store's verdict
// as LiveBusy and seed BUSY status (the status field only — the seed
// path never latches the busy flag, design 0055's I3/I4 rule).
func (r piStoreReader) SessionStates(ctx context.Context) (map[string]sessionstate.SessionSeed, error) {
	sessions, err := r.seam.adapter.ListSessions(ctx, "", "")
	if err != nil {
		r.seam.health.record(err)
		return nil, err
	}
	var busy map[string]string
	if r.seam.busy != nil {
		busy = r.seam.busy(ctx)
	}
	out := make(map[string]sessionstate.SessionSeed, len(sessions)+len(busy))
	for _, s := range sessions {
		seed := sessionstate.SessionSeed{
			// #2495: the scan's title rides the seed — ListSessions
			// already assigned it (adapter.go's sum.title()), the seed
			// was the drop point (the title-less record shape's fix,
			// mirrored on both legs).
			Status: abiv1.SessionStatus_SESSION_STATUS_IDLE,
			Title:  s.Title,
		}
		if sessionStatusSaysBusy(busy[s.ID]) {
			seed.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
			seed.LiveBusy = true
		}
		out[s.ID] = seed
	}
	// Busy sessions the file scan has not surfaced yet (a turn opened
	// between the scan and the status read) still seed — the live
	// registry is the fresher evidence for exactly the busy class.
	for id, st := range busy {
		if _, listed := out[id]; listed || !sessionStatusSaysBusy(st) {
			continue
		}
		out[id] = sessionstate.SessionSeed{
			Status:   abiv1.SessionStatus_SESSION_STATUS_BUSY,
			LiveBusy: true,
		}
	}
	r.seam.health.record(nil)
	return out, nil
}

// MessagePresence answers which of the given message IDs the persisted
// transcript holds — the #1311 promotion evidence. pi's durable ENTRY
// ids are the message ids (translate.go's ruling), so the answer is a
// real membership scan, definitive both ways (the file is the store).
// A transport error is an error — never absence (the StoreReader
// contract).
func (r piStoreReader) MessagePresence(ctx context.Context, sessionID string, messageIDs []string) (map[string]bool, error) {
	present := make(map[string]bool, len(messageIDs))
	if len(messageIDs) == 0 {
		return present, nil
	}
	for _, id := range messageIDs {
		present[id] = false
	}
	// F4: the file-scan read — never the attach-on-demand GetHistory
	// (the ruling rides the piStoreReader head comment).
	msgs, err := r.seam.adapter.GetHistoryFromFile(ctx, "", "", sessionID)
	if err != nil {
		r.seam.health.record(err)
		return nil, err
	}
	want := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		want[id] = struct{}{}
	}
	for _, m := range msgs {
		if _, ok := want[m.ID]; ok {
			present[m.ID] = true
		}
	}
	r.seam.health.record(nil)
	return present, nil
}

// SessionPresenceTail is the sessionstate PresenceTailReader (design
// 0073 §3.4; tsk-windy-magnet-pearls): the newest limit messages of the
// persisted transcript, metadata only, through the F4 file-scan read.
// THE PI PATH, DELIBERATELY CHANGED: pi rows stay diagnostic-class
// (every authority consult filters harness='opencode'), but the fold
// that publishes them is the same Authority, so their ordinals follow
// the same timestamp/Lamport rule as opencode's — one ordinal
// definition per fold, never a harness-conditional count.
func (r piStoreReader) SessionPresenceTail(ctx context.Context, sessionID string, limit int) (sessionstate.PresenceTail, error) {
	// F4: the file-scan read — never the attach-on-demand GetHistory
	// (the ruling rides the piStoreReader head comment).
	msgs, err := r.seam.adapter.GetHistoryFromFile(ctx, "", "", sessionID)
	if err != nil {
		r.seam.health.record(err)
		if errors.Is(err, agent.ErrSessionNotFound) || errors.Is(err, os.ErrNotExist) {
			return sessionstate.PresenceTail{}, fmt.Errorf("pi presence tail: %w: %w", sessionstate.ErrPresenceSessionGone, err)
		}
		return sessionstate.PresenceTail{}, err
	}
	r.seam.health.record(nil)
	return presenceTailFromMessages(msgs, limit), nil
}

// PendingInputs is the §1.5 authoritative empty: pi has no ask
// registries at all, so the empty set is a clean read — the "endpoint
// not implemented" contract case, nil error.
func (r piStoreReader) PendingInputs(ctx context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil
}

// --- the Admitter seam --------------------------------------------------------

// piAdmitter implements sessionstate.Admitter: the pi adapter's Send
// (model set → prompt → settle wait → authoritative final message).
// The messageID key the ledger derives ("msg_" + entryID) has no pi
// analog (pi mints its own entry ids; there is no keyed upsert — and
// #2273: the key must NOT ride the prompt text), so idempotence
// across the crash/timeout window rides two metadata passes —
// piResolveAdmittedEntry: the KEYED scan over the delivery-metadata
// ledger (the durable per-session records the admitter itself writes
// at admission time, deliverykey.go — exact and unique per entry,
// unwindowed), then the entry-keyed windowed text scan (pi's own
// VerifyDelivery discipline: the newest user entry carrying this
// exact text at/after the entry's first ledger stamp). Present ⇒ the
// admission already landed and the entry id is returned WITHOUT a
// second prompt (at-most-once per entry), absent ⇒ the prompt runs.
// The returned id is a durable entry id the reconcile sweep's
// MessagePresence promotes on — promotion on pi is store-evidence-
// driven (the projection's stream events carry pseudo ids by pi's
// own wire nature, so the ledger's message-id arm rests and the
// #1311 evidence arm is the correlation path).
type piAdmitter struct {
	seam *piAuthoritySeam
}

// Admission429Budget reports the pi adapter's provider-429 retry wait
// reserve (the sessionstate.Admission429Budgeter seam): the delivery
// driver widens the DEFAULT admission budget by it so an instructed
// wait (the incident's "Try again in 300 seconds") fits INSIDE the
// admission's deadline — the pi leg's Admit reaches the retry loop
// through adapter.Send (SendWith429Retry) under the SAME ctx, so the
// wait must fit the window that ctx carries (PR #2314 review r3).
func (a piAdmitter) Admission429Budget() time.Duration {
	if a.seam == nil || a.seam.adapter == nil {
		return 0 // degraded/test construction: no retry loop reachable
	}
	return a.seam.adapter.Admission429Budget()
}

func (a piAdmitter) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	if text == "" {
		return "", errors.New("pi admit: empty text")
	}
	// #2273: the delivery key (harnessMessageID, "msg_"+entryID —
	// immutable across every attempt of this entry's ladders, the
	// seam the #2257 fix threaded) rides the DELIVERY'S metadata — the
	// ledger row it keys plus the durable DeliveryLedger record this
	// admission writes after the prompt (recordDeliveryMetadata
	// below) —
	// never the prompt text. The #2257 fix embedded the key as a
	// trailing [lls-delivery-id: …] marker line (pi has no keyed
	// upsert, so the prompt text was the only channel a redelivery's
	// prior write
	// could be recognized by); that line cost the model tokens on
	// every replay, leaked into the chat body, and broke the
	// frontend's optimistic match — the persisted body no longer
	// equaled the text the user sent, so the optimistic bubble and
	// the annotated persisted one rendered side by side. The prompt
	// pi receives (and persists verbatim as the user entry, replays
	// into model context, and serves back in history) is the
	// delivery's bare text, byte-exact.
	base := withDiskNotice(text)
	started := time.Now().UTC()
	// Idempotence pre-check (the keyed metadata pass plus the
	// windowed text-scan fallback — see piResolveAdmittedEntry).
	// FAILS CLOSED
	// on an unverifiable read (#2257's mint window was this read
	// failing open: the 120s-capped get_entries against a mid-limbo
	// child returned an error, the pre-check returned "", and the
	// ladder's re-drive prompted a second turn for a message pi had
	// already delivered-and-answered). An error here hands the
	// attempt back to the retry ladder — at-most-once prompting per
	// entry, at-least-once delivery via the ladder + terminus re-arm.
	id, rerr := piResolveAdmittedEntry(ctx, a.seam.adapter, a.seam.deliveries, sessionID, messageID, base, since)
	if rerr != nil {
		return "", rerr
	}
	if id != "" {
		// The dedup-drop: the task contract's countable signal — one
		// line per resolved redelivery (the retry saw the message
		// already delivered-and-answered and dropped it; nothing is
		// re-enqueued into pi).
		if a.seam.log != nil {
			a.seam.log.Info("sessionstate: pi admit dedup — redelivery dropped (already delivered-and-answered)",
				zap.String("session", sessionID),
				zap.String("message", messageID),
				zap.String("entry", id))
		}
		return id, nil
	}
	// THE 2026-12-13 FIX (one send → one transcript entry): the
	// delivery key rides the send's DEDUP KEY (#2257's boundary seam,
	// design 0076 §7.1 — the key the bridge's session-message
	// admission consults). The oracle above reads the TRANSCRIPT, and
	// pi persists a queued prompt's user entry only at DELIVERY (the
	// next turn boundary — "Message is delivered only when agent
	// stops", rpc-commands.md), so a re-drive that arrives while the
	// message sits queued in the child finds NOTHING in the transcript
	// and re-prompts — the incident's 6-arrivals class (the ladder's
	// 5 attempts × the terminus's re-arms each minted another queued
	// prompt; the readLoop processed the backlog in one batch at turn
	// end and pi delivered every copy as its own turn). The bridge's
	// key ledger closes that window at the FORWARD seam: a repeat of
	// an already-forwarded key no-ops with the synthetic "handled"
	// disposition — the admitter returns without prompting and the
	// row resolves ADMITTED, exactly one prompt in the child. The key
	// is the ledger's own stable identity (harnessMessageID —
	// immutable across every attempt of this entry's ladders and the
	// terminus's re-arms), and the bridge scopes its retention to the
	// child's live generation (pi_bridge.go) so a prompt that dies
	// queued with its child re-prompts, never silently drops.
	opts := session.SendOpts{DedupKey: messageID}
	if m := piModelRefFromString(model); m != nil {
		opts.Model = m
	}
	// The first-turn arm (2026-12-07): pi writes the session file AT
	// the prompt, so the pump's dir-scan cadence cannot subscribe
	// before a NEW session's records — the fold ate agent_start and
	// the user's message records (the chat's ordering input). Arm the
	// feed (and the emission phrase) before the prompt; best-effort,
	// bounded, never blocks the admission on a miss.
	if a.seam.bootstrapFeed != nil {
		a.seam.bootstrapFeed(ctx, sessionID)
	}
	msg, disposition, err := a.seam.adapter.SendForDelivery(ctx, "", "", sessionID, base, opts)
	if err != nil {
		// Send failed — but the record is written EITHER WAY (the
		// uniform discipline: a record is evidence the admission RAN,
		// never proof a prompt was issued or landed — the oracle
		// resolves landings against the transcript; when the failure
		// was pre-issue (dial/auth/model-resolution, no prompt ever
		// existed) there is no landing and the re-drive re-prompts,
		// correct). A record that cannot be written degrades to the
		// windowed text scan (pass 2).
		a.recordDeliveryMetadata(sessionID, messageID, base, started)
		if piDeliveryHeldInMemory(disposition) {
			// pi took the prompt into its queue and the settle wait ran
			// out: the message is held, not failed.
			return "", fmt.Errorf("%w (pi %s, then: %v)", sessionstate.ErrAdmissionHeld, disposition, err)
		}
		if piDeliveryAccepted(disposition) {
			// tsk-rested-sodium-pricks: pi accepted the prompt and started
			// a run with it (the user entry is persisted at run start).
			// The error is the SETTLE wait's — the turn outlived the
			// admission deadline, it did not fail. That is a delivery:
			// admit now. Failing here re-drove the row while the turn ran
			// (each re-drive's oracle read queues behind the busy child
			// and fails closed), the ladder exhausted, the row went
			// FAILED, and the live turn dropped out of the ledger's
			// tracking while the outbox entry read "failed".
			return a.admitAcceptedPastSettle(ctx, sessionID, messageID, base, since, disposition, err), nil
		}
		return "", err
	}
	// The same record on the settled path (uniform shape, one
	// discipline): the durable keyed record is what a re-drive
	// resolves by when the WAL's own markAdmitted append is lost
	// (agentd death in that window — the metadata arm is additive
	// evidence; the windowed scan alone remains the fallback). A
	// deduped answer issued no prompt, so it writes no record (a held
	// row re-drives often; its record must keep naming the prompt that
	// was actually issued).
	if disposition != pi.DeliveryDeduped && disposition != pi.DeliveryDedupedStarted {
		a.recordDeliveryMetadata(sessionID, messageID, base, started)
	}
	if piDeliveryHeldInMemory(disposition) {
		// tsk-level-seasoning-seizes: a queued (or bridge-deduped)
		// prompt is durable only once pi writes its user entry. The
		// settle that ended the wait may be an ABORT's, with this
		// message still in pi's queue (the abort-racing-send window),
		// and a deduped answer proves nothing at all. Admit only on
		// the entry; otherwise the row stays ledgered (held) and the
		// outbox keeps its entry.
		id, rerr := piResolveAdmittedEntry(ctx, a.seam.adapter, a.seam.deliveries, sessionID, messageID, base, since)
		if rerr == nil && id != "" {
			return id, nil
		}
		if rerr != nil {
			return "", fmt.Errorf("%w (pi %s; entry check: %v)", sessionstate.ErrAdmissionHeld, disposition, rerr)
		}
		return "", fmt.Errorf("%w (pi %s; no user entry yet)", sessionstate.ErrAdmissionHeld, disposition)
	}
	if msg == nil || msg.ID == "" || disposition == pi.DeliveryDedupedStarted {
		// handled: an extension consumed it; deduped-started: the key's
		// first forward started a run, so the entry was persisted then.
		// Admitted without a correlation id.
		return "", nil
	}
	return msg.ID, nil
}

// piDeliveryHeldInMemory reports the dispositions that leave a message
// only in pi's in-memory queue (or prove nothing, for the bridge's
// dedupe answer): neither may admit a row without the persisted entry.
func piDeliveryHeldInMemory(d pi.DeliveryDisposition) bool {
	return d == pi.DeliveryQueued || d == pi.DeliveryDeduped
}

// piDeliveryAccepted reports the dispositions under which pi has taken
// the prompt into a run and persisted its user entry: the delivery
// happened, whatever the settle wait that follows reports.
func piDeliveryAccepted(d pi.DeliveryDisposition) bool {
	return d == pi.DeliveryStarted || d == pi.DeliveryDedupedStarted
}

// piAcceptedEntryReadBudget bounds the correlation-id read of an
// admission whose settle wait outlived the admission deadline (that
// deadline has already expired; the read gets its own budget).
const piAcceptedEntryReadBudget = 10 * time.Second

// admitAcceptedPastSettle resolves the admission of a prompt pi
// accepted whose settle wait failed (the turn is still running, or the
// post-settle read failed). The correlation id is read from the
// session FILE (the store-evidence read the promotion sweep uses), not
// the RPC get_entries, which pi answers only after the in-flight turn.
// A miss admits without a correlation id: pi's own disposition is the
// proof of delivery, and the row is promoted or turn-ended by the
// session's own events and sweeps.
func (a piAdmitter) admitAcceptedPastSettle(admitCtx context.Context, sessionID, messageID, text string, since time.Time, disposition pi.DeliveryDisposition, settleErr error) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(admitCtx), piAcceptedEntryReadBudget)
	defer cancel()
	id := ""
	if msgs, err := a.seam.adapter.GetHistoryFromFile(ctx, "", "", sessionID); err == nil {
		id = piMatchAdmittedEntry(msgs, a.seam.deliveries, sessionID, messageID, text, since)
	} else if a.seam.log != nil {
		a.seam.log.Warn("sessionstate: pi admit — session file read failed; admitting the accepted prompt without a correlation id",
			zap.String("session", sessionID), zap.String("message", messageID), zap.Error(err))
	}
	if a.seam.log != nil {
		a.seam.log.Info("sessionstate: pi admit — prompt accepted, the turn outlived the admission deadline; admitted (the turn stays tracked and stoppable)",
			zap.String("session", sessionID),
			zap.String("message", messageID),
			zap.String("disposition", string(disposition)),
			zap.String("entry", id),
			zap.NamedError("settle", settleErr))
	}
	return id
}

// errPiAdmitUnverifiable is the admitter's fail-closed verdict for an
// oracle read that is neither a healthy transcript nor a gone session
// (#2257): the admission returns it to the ladder instead of
// prompting — the pre-fix contract failed open here and every
// re-drive inside the blind window minted another prompt. Wrapped
// errors keep the cause in the message; errors.Is identifies the
// class.
var errPiAdmitUnverifiable = errors.New("pi admit: transcript read unverifiable")

// recordDeliveryMetadata is the #2273 metadata write: after a
// prompt for this key was issued (Send returned, either way),
// append the keyed delivery record {deliveryKey, text, at} the
// re-drive's oracle resolves by. WRITE-ONLY by design — the record
// carries the delivery's own truth (the bare text prompted, the
// admission's start) and defers ALL transcript correlation to the
// oracle's read (the one read the admission path already spends):
// no wire round trip is added, so the admission's read budget (the
// #2257 fail-closed ladder) is untouched. Best-effort: a ledger
// that cannot be written degrades to the windowed text scan —
// never blocks, never errors the admission, never touches the
// prompt text.
func (a piAdmitter) recordDeliveryMetadata(sessionID, messageID, text string, started time.Time) {
	if a.seam == nil || a.seam.deliveries == nil || messageID == "" {
		return // degraded construction: the metadata arm rests
	}
	if err := a.seam.deliveries.Record(sessionID, messageID, text, started); err != nil {
		if a.seam.log != nil {
			a.seam.log.Warn("sessionstate: pi delivery metadata record failed — windowed scan remains the fallback",
				zap.String("session", sessionID), zap.String("message", messageID), zap.Error(err))
		}
	}
}

// piResolveAdmittedEntry is the idempotence oracle: does THIS
// delivery's message already sit in the session transcript? The
// delivery's identity is its METADATA — the ledger's stable key
// (messageID) — and pass 1 anchors on exactly that: the durable
// DeliveryLedger record this key's own admissions wrote
// (recordDeliveryMetadata), resolved against the transcript THIS
// read fetched. UNWINDOWED (the record can only exist because an
// admission for THIS key already issued a prompt, so any landing
// it resolves is this row's prior write, however old) and
// collision-free (one entry's key never consults another entry's
// record — the scan takes the FIRST user entry carrying the
// record's text at/after the record's admission-start: the
// per-session single-flight serializes admissions, so a later
// same-text landing is another delivery's, never mistaken for this
// row's).
//
// Pass 2 is the windowed text scan (the fallback and the
// pre-#2273-write discipline): the newest user entry carrying the
// delivery's bare text at/after the entry-scoped floor is this
// row's own prior landing (pi persists the prompt text verbatim as
// the user entry, and #2273 keeps that text the bare delivery text
// — byte-exact, never marker-annotated, so the equality is exact);
// an OLDER same-text write falls before the floor and misses: a
// prior delivery's entry, not this row's re-drive — a legitimately
// repeated message prompts its own turn. since is the ENTRY's first
// ledger stamp — IMMUTABLE across the row's transitions (review r3:
// a FAILED re-arm's floor must stay at the entry's first Deliver,
// not slide to the fail stamp) — widened by piAdmitOracleSkew's 5s
// kernel-clock bound (not the verify scan's 2-minute API-plane
// constant).
//
// #2273 (the keyed marker's retirement): the #2257 fix recognized
// the prior write by a marker line embedded in the prompt text;
// that channel is closed (token cost, UX leak, the optimistic-match
// break — issue #2273). pi's pinned wire has no client metadata
// field the key could ride onto the persisted entry (prompt =
// {type, message} + streamingBehavior/images only — the drift-gate
// manifest, pkg/agent/pi/testdata/rpc_surface.json), so the keyed
// identity rides the delivery plane instead: the WAL ledger row (the
// cross-attempt dedup, admittedAnywhere — every retry whose prior
// attempt RETURNED) and the DeliveryLedger record (THIS scan's pass
// 1 — the lost-ack window: the attempt that never returned still
// left the keyed record its post-prompt correlation wrote). The
// read's fail-closed posture below (the real #2257 fix) covers the
// blind window. The residual exposure is the seconds-scale skew (a
// repeat delivered within piAdmitOracleSkew of a prior same-text
// turn's completion) — bounded, pod-local-clock-shaped, and the
// honest cost of the crash-window guarantee (the outbox's
// per-session delivery lock serializes everything coarser out of
// existence; a windowless scan would silently drop every repeat).
//
// The read's own verdict is #2257's fix: a GetHistory error that is
// NOT a gone session is UNVERIFIABLE, and unverifiable fails CLOSED
// (the typed error) — the caller retries the check, never prompts
// blind. A gone session (agent.ErrSessionNotFound) is a definitive
// absence (VerifyDelivery's posture): a first admission into a
// session pi has not created yet must still prompt.
func piResolveAdmittedEntry(ctx context.Context, a *pi.Adapter, deliveries *pi.DeliveryLedger, sessionID, messageID, text string, since time.Time) (string, error) {
	msgs, err := a.GetHistory(ctx, "", "", sessionID)
	if err != nil {
		if errors.Is(err, agent.ErrSessionNotFound) {
			return "", nil // gone session: definitive absence — the prompt creates it
		}
		return "", fmt.Errorf("%w (%s)", errPiAdmitUnverifiable, err)
	}
	return piMatchAdmittedEntry(msgs, deliveries, sessionID, messageID, text, since), nil
}

// piMatchAdmittedEntry is the oracle's match over one transcript read
// (both passes; see piResolveAdmittedEntry). "" is a miss.
func piMatchAdmittedEntry(msgs []session.Message, deliveries *pi.DeliveryLedger, sessionID, messageID, text string, since time.Time) string {
	// Pass 1 — the keyed delivery metadata (#2273): the durable
	// record this key's own admissions wrote, resolved against the
	// transcript this same healthy read fetched — the FIRST user
	// entry carrying the record's own text at/after the record's
	// admission-start (the floor is the record's stamp, not the
	// ledger row's — the record names the attempt that wrote it,
	// and its landing can only be at/after its prompt). A miss (no
	// record, a prompt that never landed, a session whose transcript
	// no longer holds the landing) falls to pass 2; a nil/degraded
	// ledger misses here identically.
	if rec, ok := deliveries.Lookup(sessionID, messageID); ok {
		floor := rec.At.Add(-piAdmitOracleSkew)
		for i := 0; i < len(msgs); i++ {
			if msgs[i].Type == session.MessageUser && msgs[i].Text == rec.Text && !msgs[i].CreatedAt.Before(floor) {
				return msgs[i].ID // the keyed hit: this entry's own prior landing
			}
		}
	}
	// Pass 2 — the windowed text scan (the fallback): THIS entry's own
	// prior attempt that already landed the user message (ctx expiry
	// mid-turn, agentd death between prompt and markAdmitted, or a
	// metadata record that could not be written) resolves here — the
	// retry ladder cannot manufacture a second turn for the same
	// entry.
	floor := since.Add(-piAdmitOracleSkew)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Type == session.MessageUser && msgs[i].Text == text {
			if !msgs[i].CreatedAt.Before(floor) {
				return msgs[i].ID
			}
			return "" // older than the window: a prior delivery's entry, not this row's re-drive
		}
	}
	return ""
}

// piAdmitOracleSkew is the text-scan window's clock-skew bound:
// agentd's ledger clock (the sidecar) and pi's entry timestamps (the
// main container) share one kernel clock, so seconds cover it — NOT
// VerifyDelivery's 2-minute API↔pod bound (a different clock plane;
// riding it here re-opened the r2 silent-loss window for every fast
// same-text repeat).
const piAdmitOracleSkew = 5 * time.Second

// piModelRefFromString splits the ledger's "provider/id" model ref
// (empty provider → bare id — pi's set_model needs both fields, so a
// provider-less ref fails the admission loudly, the fail-closed
// posture the opencode admitter pins).
func piModelRefFromString(model string) *session.ModelRef {
	if model == "" {
		return nil
	}
	if prov, id, ok := strings.Cut(model, "/"); ok && id != "" {
		return &session.ModelRef{Provider: prov, ID: id}
	}
	return &session.ModelRef{ID: model}
}

// --- the Actor seam -------------------------------------------------------------

// piActor implements sessionstate.Actor over the pi adapter's typed
// verbs. Interrupt is the adapter's abort dance (clear_queue → abort →
// requeue — the queued-input-survives contract); the sessions verbs
// mint ids and drive the bridge exactly as the API-side adapter does;
// Compact routes the ONE mechanism (compactSession, compact.go)
// through the seam client's pi arm — the #2222 compact-verb closure,
// the same route the opencode actor rides. The ask/permission verbs
// carry pi's typed not-supported (§1.5): no silent no-ops.
type piActor struct {
	seam *piAuthoritySeam
	// password is the workspace's bridge Basic credential — the seam
	// client the Compact arm routes through is constructed by the ONE
	// selection point (seamClientWithPassword), which needs it.
	password string
}

// piActionSurface reports the actor's declared action set (the
// capability report's SupportedActions): the verbs whose pi routes
// are regression-pinned. Deliberately absent: ANSWER_QUESTION /
// SWITCH_AGENT (no pi surface, §1.5). COMPACT is declared — pi's
// compact RPC command is a real manual compaction verb on the pinned
// binary (rpc-commands.md #compact; the "pi compacts automatically —
// no manual command" read of the audit was wrong, closed by #2222).
func piActionSurface() []abiv1.ActionType {
	return []abiv1.ActionType{
		abiv1.ActionType_ACTION_TYPE_INTERRUPT,
		abiv1.ActionType_ACTION_TYPE_SWITCH_MODEL,
		abiv1.ActionType_ACTION_TYPE_CREATE_SESSION,
		abiv1.ActionType_ACTION_TYPE_SEND,
		abiv1.ActionType_ACTION_TYPE_DELETE_SESSION,
		abiv1.ActionType_ACTION_TYPE_RENAME_SESSION,
		abiv1.ActionType_ACTION_TYPE_COMPACT,
	}
}

func (o piActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	switch act := req.GetAction().(type) {
	case *abiv1.ActionRequest_Interrupt:
		// I7 non-destructive: the abort dance mutates turn state only;
		// ledger/entry state is never touched here. A child that does
		// not complete the abort within the stop bound — or any child,
		// on a forced stop — is killed (pi.AbortEscalating; the
		// transcript file survives and the next send starts a fresh
		// child). Every interrupt rides this arm: the user's Stop and
		// Force Stop, a latched stop, the admin force-abort, and the
		// in-flight stall watchdog's ladder (one kill escalation).
		outcome, err := o.seam.adapter.AbortEscalating(ctx, "", "", sessionID, act.Interrupt.GetForce())
		if err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{
			Outcome: piInterruptOutcome(outcome),
		}}}, nil
	case *abiv1.ActionRequest_SwitchModel:
		if err := o.seam.adapter.SetSessionModel(ctx, "", "", sessionID, modelRefFromABI(act.SwitchModel.GetModel())); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_SwitchModel{SwitchModel: &abiv1.SwitchModelResult{Model: act.SwitchModel.GetModel()}}}, nil
	case *abiv1.ActionRequest_CreateSession:
		s, err := o.seam.adapter.CreateSession(ctx, "", "", act.CreateSession.GetTitle())
		if err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_CreateSession{
			CreateSession: &abiv1.CreateSessionResult{Session: sessionToABI(s)},
		}}, nil
	case *abiv1.ActionRequest_Send:
		// The production V1-synchronous route (actSend → the ABI Act
		// op → here) bypasses the ledger/admitter — the FIRST-TURN
		// bootstrap must arm this path too, or a new session's first
		// records (agent_start + the user's message) are lost exactly
		// as before the admitter-side fix (live evidence on v0.44.29:
		// the fold opened 2.3s into the turn, zero USER frames).
		if o.seam.bootstrapFeed != nil {
			o.seam.bootstrapFeed(ctx, sessionID)
		}
		m, err := o.seam.adapter.Send(ctx, "", "", sessionID, withDiskNotice(act.Send.GetText()), session.SendOpts{
			Model: modelRefFromABI(act.Send.GetModel()),
		})
		if err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Send{
			Send: &abiv1.SendResult{Message: messageToABI(m)},
		}}, nil
	case *abiv1.ActionRequest_DeleteSession:
		if err := o.seam.adapter.DeleteSession(ctx, "", "", sessionID); err != nil {
			return nil, err
		}
		// #2273: the deleted session's delivery-metadata records go
		// with it (pi unlinks the .jsonl; the keyed records keyed by
		// that session's landings are dead weight otherwise — and the
		// forget is best-effort: a leftover record is inert, session
		// ids are never reused).
		o.seam.deliveries.Forget(sessionID)
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_DeleteSession{
			DeleteSession: &abiv1.DeleteSessionResult{},
		}}, nil
	case *abiv1.ActionRequest_RenameSession:
		if err := o.seam.adapter.RenameSession(ctx, "", "", sessionID, act.RenameSession.GetTitle()); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_RenameSession{
			RenameSession: &abiv1.RenameSessionResult{},
		}}, nil
	case *abiv1.ActionRequest_Compact:
		// #2222 compact-verb closure: the ONE mechanism (compactSession,
		// compact.go) through the seam client's pi arm — pi's compact
		// RPC command. Same shape as the opencode arm
		// (sessionstate_wiring.go's Compact): empty model (the union
		// member carries none), not-found typed, the frozen empty
		// result. The busy verdict now matches by route AND by harness
		// truth: both arms answer "scheduled" — opencode's summarize
		// queues server-side, pi's boundary watcher
		// (compact_pi_boundary.go) owns the wait — and this arm answers
		// the frozen empty CompactResult either way (the observable
		// compaction is the harness write + the compaction events the
		// stream emits).
		if _, err := compactSession(ctx, seamClientWithPassword(o.password), sessionID, ""); err != nil {
			if isSessionNotFoundErr(err) {
				return nil, connect.NewError(connect.CodeNotFound, err)
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Compact{
			Compact: &abiv1.CompactResult{},
		}}, nil
	default:
		return nil, connect.NewError(connect.CodeUnimplemented, errPiActionUnsupported(req))
	}
}

// piInterruptOutcome maps the adapter's abort outcome onto the ABI.
func piInterruptOutcome(o pi.AbortOutcome) abiv1.InterruptOutcome {
	if o == pi.AbortOutcomeKilled {
		return abiv1.InterruptOutcome_INTERRUPT_OUTCOME_KILLED
	}
	return abiv1.InterruptOutcome_INTERRUPT_OUTCOME_ABORTED
}

// errPiActionUnsupported renders the typed verdict for the frozen-union
// verbs pi does not carry.
func errPiActionUnsupported(req *abiv1.ActionRequest) error {
	kind := "action"
	switch req.GetAction().(type) {
	case *abiv1.ActionRequest_AnswerQuestion:
		kind = "answer_question"
	case *abiv1.ActionRequest_SwitchAgent:
		kind = "switch_agent"
	}
	return piActionUnsupportedError{kind: kind}
}

type piActionUnsupportedError struct{ kind string }

func (e piActionUnsupportedError) Error() string {
	return "pi: no harness surface for " + e.kind + " (permission-less harness; sandbox is the boundary)"
}

// --- the interrupter ([Am. 2a]) ---------------------------------------------------

// newPiSessionInterrupter builds the #1342 force-path interrupt through
// the PI authority's actor — the same seam shape as
// newSessionInterrupter, harness-correct: on a pi pod the opencode
// actor's abort POSTs the bridge's /v1/pi/*-only mux and 404s, so the
// relay-kill leg, the resync apply, and the admission-watch restarts
// (the #2165 pi branch's consumers) must dispatch through the actor
// whose abort is the pi dance. I7 by construction: the abort mutates
// turn state only.
func newPiSessionInterrupter(actor piActor) sessionInterrupter {
	return func(ctx context.Context, sessionID string) error {
		_, err := actor.Act(ctx, sessionID, &abiv1.ActionRequest{
			SessionId: sessionID,
			Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{}},
		})
		return err
	}
}

// --- construction -------------------------------------------------------------------

// piCapabilityReport is the static boot report (US-69.4): provenance
// from the overlay anchor, text delivery parts (D3 — pi prompts are
// text; images ride the adapter path's command field). Static per
// boot: no harness calls on hot paths (M3.1).
func piCapabilityReport(actions []abiv1.ActionType) *abiv1.CapabilityReport {
	provenance := abiv1.Provenance_PROVENANCE_PLATFORM_PINNED
	if os.Getenv("AGENTD_IMAGE_VOLUME") != "1" {
		provenance = abiv1.Provenance_PROVENANCE_UNPINNED
	}
	return &abiv1.CapabilityReport{
		Provenance:             provenance,
		Harness:                "pi",
		AgentdVersion:          version.Version,
		SupportedActions:       actions,
		SupportedDeliveryParts: []abiv1.DeliveryPartKind{abiv1.DeliveryPartKind_DELIVERY_PART_KIND_TEXT},
		AbiVersion:             "1",
	}
}

// piAdmitterTimeoutBudget is the pi admitter's turn bound (0 ⇒ the
// sessionstate default, 3 minutes — the #1313 V1-is-synchronous
// posture). A package var so the WAL-replay pin can drive the
// admission-blocked window without wall-clock waits (the
// AdmitterTimeout injectability discipline, #1315).
var piAdmitterTimeoutBudget time.Duration

// newPiStateAuthority builds the pi leg's authority: the dialect-free
// machinery with the pi seam implementations, the same durable-cursor
// and degraded-mode posture newStateAuthority runs, and the board
// seams (#2061/#2064 turn-end probe, #2127 worker scoping, 0073
// presence with the PI diagnostic class per §3.4). busy is the
// harness-status live-busy source; nil degrades to no-evidence.
//
// The returned health feeds the [Am. 12] statusz line and the mounted
// ABI surface's degraded gate (nil when construction failed).
func newPiStateAuthority(seam *piAuthoritySeam, password, controlPlanePassword string) (*sessionstate.Authority, *piStoreHealth) {
	var authority *sessionstate.Authority
	actor := piActor{seam: seam, password: password}
	cfg := sessionstate.Config{
		PlatformDir:     platformDirFromEnv(),
		Parser:          newPiEventParser(),
		Store:           piStoreReader{seam: seam},
		Admitter:        piAdmitter{seam: seam},
		Actor:           actor,
		AdmitterTimeout: piAdmitterTimeoutBudget,
		Capabilities:    piCapabilityReport(piActionSurface()),
		Wake: func(ctx context.Context, sessionID string) error {
			if authority == nil {
				return nil
			}
			log.Info("sessionstate: pi stall wake — reseeding from the store", zap.String("session", sessionID))
			return authority.Reseed(ctx, sessionstate.ReseedReasonStallWake)
		},
		// D6.1 pair: accept either credential across mixed-generation
		// windows (same posture as the opencode leg).
		Passwords: []string{controlPlanePassword, password},
		Logger:    log,
		// F3: the Deliver path registers the delivery-addressed session
		// in the projection's set (bridge-minted sessions never enter it
		// from the file-scan reseed or the pump's event fold — no
		// transcript file until the first prompt).
		RegisterDeliverySession: func(sessionID string) {
			if authority == nil {
				return
			}
			authority.RegisterDeliverySession(sessionID)
		},
		// #1817/#1821 piece 1: contract frames leave keyed by the
		// phrase — the same emission translator, both legs.
		IDTranslator: emissionIDTranslator,
		// #2061/#2064 story 1: the board turn-end probe seam — the
		// authority's busy→idle fold is now the pi STREAM-side
		// emission site (the opencode leg's applyHarnessEventLocked
		// twin); the supervisor's journal stays the cross-process
		// artifact (pi_board_turnend.go — two artifact surfaces, not a
		// double emission onto one).
		BoardTurnEndProbe:   boardTurnEmitterInst().facts,
		BoardTurnEndUngated: boardTransportV2Enabled(),
		// #2127: the deny bound's worker scope (same posture as the
		// opencode leg). The bound itself resolves once at the authority
		// construction entry (#2191 — sessionstate.New, the single site
		// both harness legs consume); the pi harness is permission-less
		// (no answer_question surface), so the arm stays inert on this
		// leg by construction — the scope gate stays wired so the
		// posture holds should the pi harness ever grow asks.
		BoardWorkers: boardWorkerSessions.isWorker,
		// Design 0073 lane 1: the presence publisher with the PI
		// diagnostic class (§3.4 — never authority rows; the fold is
		// the authority's projection, the single source [Am. 2c]).
		// Flag-gated like the opencode leg (newBoardPresenceSinkFor-
		// Authority's discipline: flag-off constructs a nil sink and
		// the whole lane stays inert).
		PresenceSink:    newPiBoardPresenceSink(),
		PresenceHarness: sessionstate.PresenceHarnessPi,
	}
	a, err := sessionstate.New(cfg)
	if err != nil {
		// Degraded mode: durable cursor unavailable (staged rollout —
		// the newStateAuthority posture verbatim: visible, loud, never
		// fatal).
		log.Warn("sessionstate: pi authority durable cursor unavailable — running with non-durable seq (staged rollout?)",
			zap.String("dir", cfg.PlatformDir), zap.Error(err))
		cfg.PlatformDir = os.TempDir() + "/llmsafespaces-sessionstate-cursor-pi"
		a, err = sessionstate.New(cfg)
		if err != nil {
			log.Error("sessionstate: pi authority construction failed — ABI surface stays unmounted for this boot", zap.Error(err))
			return nil, seam.health
		}
	}
	authority = a
	// The provider-429 notice publisher (2026-12-13 incident): the
	// adapter's retry-notice sink (constructed with the seam, before
	// this point) fans out through the authority's PublishNotice now
	// that the authority exists — every bounded retry's wait lands as
	// a live part frame on the session surface.
	seam.notice429 = a.PublishNotice
	// #2469: the compaction surface's publisher — the pi boundary
	// watcher's fire (and compactSessionPi's idle branch) publishes its
	// start/completion/failure typed onto the session surface through
	// the same late-bound posture as the opencode leg's wiring. The
	// ATOMIC seat (the #2515 review-r1 follow-up): race-clean against
	// the leaked prior fires' reads.
	fn := a.PublishNotice
	compactNoticePublisherPtr.Store(&fn)
	return a, seam.health
}

// newPiBoardPresenceSink resolves the pi leg's presence sink at
// authority construction: the flag gates it (default OFF — the §11
// rollout ruling), and unresolvable automation deps degrade to nil
// (unwired — the flag-off shape, loudly once). Rows carry the PI
// diagnostic class.
func newPiBoardPresenceSink() sessionstate.PresenceSink {
	if !boardPresencePublisherEnabled() {
		return nil
	}
	return newPlatformPresenceSink(sessionstate.PresenceHarnessPi)
}

// --- the event pump -------------------------------------------------------------------

// piEventPumpTick is the pump's subscription-discovery cadence: how
// often the session dir is re-scanned for rows without a live SSE feed.
// The records themselves stream push-wise; the tick only reconciles
// subscriptions (new sessions, dead connections).
const piEventPumpTick = 2 * time.Second

// piEventPumpMaxSubs bounds concurrent per-session subscriptions — a
// guard against a pathological session-dir size flooding the bridge
// with connections; beyond the bound the tick logs and skips (the next
// pass re-evaluates; nothing is lost permanently while sessions churn).
const piEventPumpMaxSubs = 256

// piEventPumpEnsureBound caps how long an admission's feed bootstrap
// waits for the session's subscription to go live. The subscription is
// one HTTP round trip once the pump wakes; the bound covers the
// worst-case wake (the ensure channel rides the pump's select loop)
// and degrades — a bootstrap that expires prompts anyway, exactly the
// pre-bootstrap shape (the records before the subscription are lost).
const piEventPumpEnsureBound = 3 * time.Second

// piPhraseWarmBound caps the emission-phrase warm leg of the bootstrap
// (one registry pull): the phrase lands or the turn proceeds on the
// harness-keyed heal window — never blocked longer than this.
const piPhraseWarmBound = 2 * time.Second

// piPhraseWarmFloor bounds consecutive bootstrap pulls: new sessions
// admitted faster than the floor share one pull's outcome (the warm
// worker's own batch discipline — a failing registry is not re-hit per
// admission).
var piPhraseWarmFloor = time.Second

// piPhraseWarmMu guards the floor's last-pull stamp.
var piPhraseWarmMu sync.Mutex

// piPhraseWarmLast is the last bootstrap pull's stamp (zero = due).
var piPhraseWarmLast time.Time

// bootstrapSessionFeed is the admission path's pre-prompt arm (the
// 2026-12-07 first-turn incident fix, live evidence on workspace
// 08d4585f):
//
//   - the FEED leg: the pump's subscription for the session must be
//     live before the prompt — pi writes the session file at the first
//     prompt, so the 2s dir-scan can NEVER win that race for a new
//     session (the fold ate agent_start + the user's message records;
//     the chat's ordering and the busy mark never crossed the ABI
//     stream).
//   - the PHRASE leg: the emission translator resolves the session's
//     phrase from the local short-id replica, which the async warm
//     worker fills within ~1s of the first fold — a race the first
//     turn's frames lose (they left harness-keyed and the chat dropped
//     them as another session's noise). Warming the replica BEFORE the
//     prompt makes every frame of the turn phrase-keyed.
//
// Both legs are best-effort and bounded: a miss degrades to the
// pre-fix shape (discovery cadence + the harness-keyed heal window),
// never worse, never blocking the admission beyond the bounds.
func bootstrapSessionFeed(ctx context.Context, pump *piEventPump, sessionID string) {
	if pump != nil {
		pump.ensureSubscribed(ctx, sessionID)
	}
	warmEmissionPhrase(ctx, sessionID)
}

// piPullSessionShortIDs is the registry pull seam the warm leg rides
// (the piAdmitterTimeoutBudget injectability discipline — the pins
// drive the warm without a platform client). Production binds
// pullSessionShortIDs; tests inject a recorder that populates the
// replica directly.
var piPullSessionShortIDs = pullSessionShortIDs

// warmEmissionPhrase fills the short-id replica for one session's
// emission before its first frames fold: skipped when the replica
// already resolves the session (the steady state), floored so a burst
// of new sessions shares pulls, bounded so the admission never waits
// on a slow registry.
func warmEmissionPhrase(ctx context.Context, sessionID string) {
	if sessionID == "" || currentSessionShortIDs().shortIDFor(sessionID) != "" {
		return
	}
	piPhraseWarmMu.Lock()
	due := time.Since(piPhraseWarmLast) >= piPhraseWarmFloor
	if due {
		piPhraseWarmLast = time.Now()
	}
	// The pull fn is read under the same mutex: tests swap it (the
	// injectability seam) while the ledger's admission goroutine may
	// still be inside this call — an unsynchronized read/write pair
	// there is a data race the CI detector catches.
	pull := piPullSessionShortIDs
	piPhraseWarmMu.Unlock()
	if !due {
		return
	}
	warmCtx, cancel := context.WithTimeout(ctx, piPhraseWarmBound)
	defer cancel()
	// The pull merges the registry into the replica (upsert); a failure
	// returns false — the async warm worker keeps retrying on its own
	// cadence.
	_ = pull(warmCtx)
}

// piEventPump feeds the authority's Ingest from the bridge's
// per-session SSE records — the pi pod's answer to the opencode leg's
// SSE-tracker hook. One subscription per session-dir row, the session
// id injected into every record (the documented transport annotation
// the parser reads back); dead streams resubscribe on the next tick.
//
// #2165 review finding pi-event-pump-attach-spawn: subscriptions are
// NO-ATTACH (`?attach=0` — the bridge's pump surface): the pump never
// spawns children. A session's records exist only while a turn runs,
// and the turn's own admission path attaches the child — the pump's
// open SSE receives them the moment the hub does, so proactive attach
// would buy nothing while holding one ~79 MiB child per persisted row.
//
// The pump is the SOLE Ingest feeder on a pi pod, so the authority's
// ordered stream has exactly one source — the [Am. 2c] single
// projection the presence fold and every other consumer read.
//
// The first-turn race (2026-12-07 incident, live evidence on workspace
// 08d4585f): pi writes the session file AT the first prompt, so the
// dir-scan cadence can never subscribe before a NEW session's first
// records — the fold ate agent_start and the user's message records
// (the chat's ordering input). ensureSubscribed is the admission
// path's bootstrap: the admitter arms the session's feed BEFORE the
// prompt, so the turn's records flow from the first line.
type piEventPump struct {
	authority *sessionstate.Authority
	bridgeURL string
	password  string
	logger    *zap.Logger
	state     *piEventPumpState
	// maxSubs is the subscription cap (the LRU relief valve's bound).
	// Zero = piEventPumpMaxSubs (the production default 256); the pins
	// drive it small so the drain-order geometry is observable.
	maxSubs int
	// ensure wakes the loop for one session's immediate subscription
	// (the admission bootstrap's arm leg).
	ensure chan string
	// wg tracks EVERY goroutine the pump launches — the loop AND each
	// per-session reader. Written once at start (before any launch),
	// read after; nil only in the never-started construction-failure
	// shape. The gated join (PR #1986's deflake pattern, the class the
	// r2 review traced): a pumpSession parked inside Ingest's WAL
	// write must be joined by the caller's Wait BEFORE t.TempDir
	// removal, or "unlinkat: directory not empty" redds the pin family
	// spuriously.
	wg *sync.WaitGroup
}

// newPiEventPump constructs the pump (no loop yet — start binds the
// authority and launches). Constructed BEFORE the authority so the
// admitter's bootstrap seam can hold it.
func newPiEventPump(bridgeURL, password string, logger *zap.Logger) *piEventPump {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &piEventPump{
		bridgeURL: bridgeURL,
		password:  password,
		logger:    logger,
		state:     &piEventPumpState{subs: map[string]struct{}{}, liveSub: map[string]struct{}{}, lastEvent: map[string]time.Time{}, cancel: map[string]context.CancelFunc{}},
		ensure:    make(chan string, 16),
	}
}

// start binds the authority and launches the discovery loop. No-op
// without an authority or bridge (the unwired shape — the boot's
// construction-failure path).
func (p *piEventPump) start(ctx context.Context, wg *sync.WaitGroup, authority *sessionstate.Authority) {
	if p == nil || authority == nil || p.bridgeURL == "" || wg == nil {
		return
	}
	p.authority = authority
	p.wg = wg
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(piEventPumpTick)
		defer tick.Stop()
		p.scan(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case sid := <-p.ensure:
				p.subscribeOne(ctx, sid)
			case <-tick.C:
				p.scan(ctx)
			}
		}
	}()
}

// ensureSubscribed arms (or confirms) the session's feed and waits —
// bounded — for the SSE subscription to go live. The admission path's
// arm: called before the prompt so the turn's records flow from the
// first line. Idempotent and cheap for already-live sessions; a miss
// (empty id, cap, expiry) degrades to the discovery-cadence shape.
func (p *piEventPump) ensureSubscribed(ctx context.Context, sessionID string) bool {
	if p == nil || sessionID == "" || !bridgeSessionIDRe.MatchString(sessionID) {
		return false
	}
	if p.state.live(sessionID) {
		return true
	}
	select {
	case p.ensure <- sessionID:
	default: // the loop is busy — the wait bound below still covers the tick
	}
	deadline := time.Now().Add(piEventPumpEnsureBound)
	for !p.state.live(sessionID) {
		if err := ctx.Err(); err != nil {
			return false
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// subscribeOne arms one session's subscription immediately (the ensure
// leg): the add/cap/launch shape of scan's per-row branch, minus
// the dir listing.
func (p *piEventPump) maxSubsOrDefault() int {
	if p.maxSubs > 0 {
		return p.maxSubs
	}
	return piEventPumpMaxSubs
}

func (p *piEventPump) subscribeOne(ctx context.Context, sid string) {
	if sid == "" {
		return
	}
	if p.state.count() >= p.maxSubsOrDefault() {
		// THE ENSURE LEG'S RELIEF VALVE (the 2026-12-20 storm's owner
		// directive): an actively admitted session must NOT be refused
		// while idle historical streams hold the cap — evict the
		// least-recently-active subscription (the pi fleet's own
		// evict-idle-child discipline mirrored) and arm the ensured
		// session. A refused ensure = the turn's deltas and folds never
		// stream = the busy latch + the dead streaming the storm shipped.
		evicted := p.state.evictOldest()
		if evicted == "" {
			p.logger.Warn("pi event pump: ensure hit the subscription cap — nothing evictable, the session streams on churn",
				zap.String("session", sid), zap.Int("cap", piEventPumpMaxSubs))
			return
		}
		p.logger.Warn("pi event pump: ensure evicted the idlest subscription for the admitted session",
			zap.String("session", sid), zap.String("evicted", evicted))
	}
	if !p.state.add(sid) {
		return
	}
	p.spawnSession(ctx, sid)
}

// spawnSession launches one per-session reader under the pump's
// WaitGroup (the gated-join discipline — see the wg field's doc).
func (p *piEventPump) spawnSession(ctx context.Context, sid string) {
	if p.wg != nil {
		p.wg.Add(1)
	}
	// The per-subscription dial context: the eviction's kill switch —
	// a removed subscription's reader exits on its ctx.Err() at the
	// next frame boundary (the LRU's own discipline).
	subCtx, cancel := context.WithCancel(ctx)
	p.state.setCancel(sid, cancel)
	go func() {
		if p.wg != nil {
			defer p.wg.Done()
		}
		defer p.state.remove(sid)
		pumpSession(subCtx, p.state, p.authority, p.bridgeURL, p.password, sid, p.logger)
	}()
}

// piEventPumpState tracks live subscriptions (id → subscribed) and the
// subset whose SSE response is established (liveSubs — the ensure
// waiter's confirmation; a reserved-but-not-yet-live subscription is
// still racing the dial).
type piEventPumpState struct {
	mu      sync.Mutex
	subs    map[string]struct{}
	liveSub map[string]struct{}
	// lastEvent tracks each subscription's freshest event receipt — the
	// LRU's recency (the eviction's victim: the idlest subscription, the
	// one whose session has streamed nothing for the longest).
	lastEvent map[string]time.Time
	// cancel carries each subscription's dial-cancellation — the
	// eviction's kill switch (a removed subscription's reader exits on
	// its ctx.Err() at the next frame boundary).
	cancel map[string]context.CancelFunc
}

// setCancel stores a subscription's dial-cancellation (the eviction's
// kill switch — spawnSession's per-sub context).
func (s *piEventPumpState) setCancel(id string, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel[id] = cancel
}

func (s *piEventPumpState) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs)
}

func (s *piEventPumpState) add(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[id]; ok {
		return false
	}
	s.subs[id] = struct{}{}
	return true
}

// touch records an event receipt for the LRU's recency (the active
// session's freshest stream keeps it out of the eviction's crosshairs).
func (s *piEventPumpState) touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[id]; ok {
		s.lastEvent[id] = time.Now()
	}
}

// has reports the subscription's membership — the reader's own exit
// check (an evicted subscription's reader observes its removal and
// exits at the next frame boundary).
func (s *piEventPumpState) has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.subs[id]
	return ok
}

// evictOldest removes the LEAST-recently-active subscription (the
// idlest stream — the one whose session has streamed nothing for the
// longest) and cancels its dial. Returns the evicted id, or "" when
// there is nothing to evict. The ensure leg's relief valve: an actively
// used session's admission outranks an idle historical stream (the
// pi fleet's own LRU discipline — evict-idle-child — mirrored).
func (s *piEventPumpState) evictOldest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	victim := ""
	var oldest time.Time
	for id := range s.subs {
		at, ok := s.lastEvent[id]
		if !ok {
			at = time.Time{} // never touched: the stalest candidate
		}
		if victim == "" || at.Before(oldest) {
			victim, oldest = id, at
		}
	}
	if victim == "" {
		return ""
	}
	delete(s.subs, victim)
	delete(s.liveSub, victim)
	delete(s.lastEvent, victim)
	if cancel := s.cancel[victim]; cancel != nil {
		cancel()
	}
	delete(s.cancel, victim)
	return victim
}

// markLive records an established subscription (the SSE response
// returned a viable status — the hub now delivers to this feed).
func (s *piEventPumpState) markLive(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.liveSub[id] = struct{}{}
}

func (s *piEventPumpState) live(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.liveSub[id]
	return ok
}

func (s *piEventPumpState) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, id)
	delete(s.liveSub, id)
	delete(s.lastEvent, id)
	if cancel := s.cancel[id]; cancel != nil {
		cancel()
	}
	delete(s.cancel, id)
}

// scan runs one discovery pass: list the session dir over the bridge
// (the list endpoint never attaches), subscribe every row without a
// live feed. The LIST call is bounded tighter than the loop's cadence —
// an unbounded (client-timeout: 30s) list would hold the select loop
// and starve the ensure channel (the admission bootstrap's arm leg).
// The subscriptions it spawns ride the LOOP's long-lived ctx and the
// pump's WaitGroup (the gated-join discipline).
func (p *piEventPump) scan(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, piEventPumpTick)
	defer cancel()
	ids, err := piBridgeSessionList(listCtx, p.bridgeURL, p.password)
	if err != nil {
		// The store reader's own health tracking carries the loud
		// signal ([Am. 12]); the pump just retries next tick.
		p.logger.Debug("pi event pump: session list failed", zap.Error(err))
		return
	}
	capped := false
	for _, id := range ids {
		if id == "" {
			continue
		}
		if p.state.count() >= p.maxSubsOrDefault() {
			capped = true
			break
		}
		if !p.state.add(id) {
			continue
		}
		p.spawnSession(ctx, id)
	}
	if capped {
		p.logger.Warn("pi event pump: subscription cap reached — sessions beyond the cap stream on the next churn",
			zap.Int("cap", p.maxSubsOrDefault()))
	}
}

// piBridgeSessionList lists the session ids over the bridge's list
// endpoint (the dir scan the store reader also reads — no attach).
func piBridgeSessionList(ctx context.Context, bridgeURL, password string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(bridgeURL, "/")+"/v1/pi/sessions", nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth("opencode", password)
	resp, err := piPumpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("pi pump list: status %d", resp.StatusCode)
	}
	var out struct {
		Sessions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"sessions"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Sessions))
	for _, s := range out.Sessions {
		id := s.ID
		if id == "" {
			id = piSessionIDFromName(s.Name)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// piPumpClient is the pump's HTTP client for ordinary calls; the SSE
// subscription rides its own client (a subscription lives as long as
// its context — the podtransport stance).
var piPumpClient = &http.Client{
	Timeout: 30 * time.Second,
}

// piPumpStreamClient carries no timeout: the SSE subscription outlives
// request-scoped deadlines by design.
var piPumpStreamClient = &http.Client{
	Transport: &http.Transport{MaxIdleConnsPerHost: 16},
}

// pumpSession holds ONE session's SSE subscription (no attach): records
// are session-id-injected and Ingested; a dead stream (bridge hiccup,
// context end) drops the subscription for the next scan to re-arm.
// The SSE framing is the bridge's documented contract (one
// `data: <record>` event per stdout record; comments are keepalives).
func pumpSession(ctx context.Context, state *piEventPumpState, authority *sessionstate.Authority, bridgeURL, password, sessionID string, logger *zap.Logger) {
	defer state.remove(sessionID)
	url := strings.TrimRight(bridgeURL, "/") + "/v1/pi/sessions/" + sessionID + "/events?attach=0"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	req.SetBasicAuth("opencode", password)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := piPumpStreamClient.Do(req)
	if err != nil {
		logger.Debug("pi event pump: subscribe failed", zap.String("session", sessionID), zap.Error(err))
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		logger.Debug("pi event pump: subscribe refused", zap.String("session", sessionID), zap.String("status", resp.Status))
		return
	}
	// The hub registered this feed when it served the response: every
	// record published from here on reaches it (the ensure waiter's
	// confirmation).
	state.markLive(sessionID)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := scanner.Bytes()
		if len(line) == 0 || line[0] == ':' {
			continue // SSE comment/keepalive
		}
		const dataPrefix = "data: "
		if !bytes.HasPrefix(line, []byte(dataPrefix)) {
			continue
		}
		raw := bytes.TrimPrefix(line, []byte(dataPrefix))
		if len(raw) == 0 {
			continue
		}
		authority.Ingest(pi.InjectSessionID(append([]byte(nil), raw...), sessionID))
		// The LRU's recency touch: an active session's freshest stream
		// keeps it out of the eviction's crosshairs (the ensure leg's
		// relief valve evicts the IDLEST subscription — a busy session
		// never is).
		state.touch(sessionID)
	}
}

// piSessionIDFromName derives the session id from a persisted file
// name ("<ts>_<id>.jsonl" — the bridge's listing shape).
func piSessionIDFromName(name string) string {
	i := strings.Index(name, "_")
	if i < 0 {
		return ""
	}
	rest := name[i+1:]
	return strings.TrimSuffix(rest, ".jsonl")
}
