// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// asks.go — design 0081 §3C: pending input survives restarts.
//
// A question or permission lives in the harness's MEMORY (opencode's ask
// registry); every harness restart (a deferred env/credential reload,
// OOM, drain/restartGeneration, a pod restart or Spot move) lost it, and
// the projection — rebuilt from the harness registry at reseed — lost it
// with it: the user's card vanished, and an answer to it found nothing
// (resolveByAbsence dropped it silently). spec/tla/SessionTurnLifecycle.tla
// (#2545) pins the fix as PendingInputNotLost: agentd persists every ask
// it projects; after a restart the ask is RE-SURFACED as recovered (still
// shown, still answerable), and answering it resumes the session through
// one idempotent resume prompt.
//
// Durability: one JSON file beside the seq cursor (PlatformDir, the
// workspace PVC), rewritten atomically (temp + rename) on every change.
// Asks are few and small; the write rides the fold under a.mu exactly as
// the cursor's does.
//
// Provenance rule (what deletes a durable ask): a HARNESS-attested
// resolution (an INPUT_RESOLVED folded at the harness boundary — the
// harness replied, canceled or expired it), agentd's own completed
// answer path, a user stop, agentd's own evidence at a reseed, or the
// recovered-ask TTL below. A
// SYNTHETIC absence-resolve (the lease diff, resolveByAbsence) never
// deletes it: "absent from the live registry" is exactly what a restart
// looks like. At the next reseed, an ask the registry no longer holds is
// recovered — unless the harness store shows its asking tool part
// COMPLETED (answered, its resolution event missed): agentd's own
// evidence (the model's M1: a revision alone cannot tell "answered"
// from "lost"). Verified on opencode v2.5.1 (2026-12-27): a SIGTERM or
// SIGKILL restart drops the form from the registry with NO resolution
// event (the asking tool part persists as error/aborted "Interaction
// canceled because the location shut down", or stays running) — so a
// restart never forgets the durable ask, and neither shape reads as
// answered. Re-check on each opencode bump.
//
// Bounded lifetime (tsk-granite-diagram-loses): a durable ask the harness
// no longer holds is re-surfaced for at most recoveredAskTTL after it was
// first asked. Past that it is retired — forgotten, never re-surfaced at a
// reseed, a restart or by the lost-input reaper, and a card already on
// screen is resolved. It is the backstop for every path that answers a
// recovered ask without reaching agentd (the API's inbox late answer
// before this fix; the inbox key itself expires, so the API's answered
// mark cannot be the only guard). A live ask never expires: the TTL
// applies only once the harness has lost it. An answered row whose
// resume is not yet admitted (AnswerText) never expires either — that is
// the user's committed answer (A2).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
)

// RecoveredMetadataKey marks a re-surfaced ask on the wire
// (InputRequest.metadata) so a client can say the question was asked
// before a restart; the value is the RFC3339 time it was first asked.
const RecoveredMetadataKey = "llmsafespaces.recovered"

// The interrupted turn's outcome rides the re-surfaced ask (design 0081
// §3B, the 2026-12-27 ruling): a recovered question ends its turn
// INTERRUPTED_AWAITING_INPUT — never ABORTED_SYSTEM, which would tell the
// user to retry; the client renders the recovered question card, whose
// answer resumes the turn. The detail says WHY the ask was recovered.
// Values mirror pkg/session's ErrCodeInterruptedAwaitingInput /
// DetailLostInputRecovered (#2558); kept as literals here so this PR does
// not depend on that one's merge order.
const (
	RecoveredOutcomeMetadataKey     = "llmsafespaces.recovered.outcome"
	RecoveredDetailMetadataKey      = "llmsafespaces.recovered.detail"
	OutcomeInterruptedAwaitingInput = "interrupted_awaiting_input"
	// RecoveredDetailLostInput: the lost-input reaper ended the BUSY turn
	// so the dropped question could be re-surfaced (TurnLifecycle A3).
	RecoveredDetailLostInput = "lost_input_recovered"
	// RecoveredDetailHarnessRestart: a harness or pod restart lost it.
	RecoveredDetailHarnessRestart = "harness_restart"
)

const durableAsksFile = "pending-asks.json"

// recoveredAskTTL is the fixed lifetime of a recovered ask, counted from
// when it was first asked (durableAsk.AskedAt). 24h matches the API
// inbox's record TTL (api/internal/services/inbox.TTL): a question older
// than the inbox's own memory of it is a day-old turn, and answering it
// would resume stale work. Deliberately not configurable.
const recoveredAskTTL = 24 * time.Hour

// askNow is the clock seam for the recovered-ask TTL (tests move it).
var askNow = time.Now

// expired reports whether a recovered ask is past recoveredAskTTL. An
// answered row (resume owed) never expires.
func (d durableAsk) expired(now time.Time) bool {
	return d.AnswerText == "" && !d.AskedAt.IsZero() && now.Sub(d.AskedAt) >= recoveredAskTTL
}

type durableAsk struct {
	SessionID string          `json:"sessionId"`
	Input     json.RawMessage `json:"input"` // protojson InputRequest
	AskedAt   time.Time       `json:"askedAt"`
	// AnswerText, when set, is a recovered ask's answer whose resume has
	// not yet been ADMITTED (TurnLifecycle.tla A2/G2): the row stays
	// durable until the harness admits the resume, and a reseed re-drives
	// it (the resume id is idempotent) — an agentd restart between the
	// answer and the admission never loses the answer.
	AnswerText string `json:"answerText,omitempty"`
}

type askStore struct {
	path string
	asks map[string]durableAsk // input id → ask
}

func openAskStore(dir string) (*askStore, error) {
	s := &askStore{path: filepath.Join(dir, durableAsksFile), asks: map[string]durableAsk{}}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		// Review r3: an unreadable file (EIO on the PVC, a directory at the
		// path) degrades exactly like a torn one — a functional empty store —
		// never a nil store that silently turns persistence, recovery and
		// the A1 double-resume guard off for the process lifetime.
		return s, fmt.Errorf("pending-asks file unreadable, starting empty: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.asks); err != nil {
		// A torn or foreign file must never wedge the authority's boot:
		// start empty (the pre-0081 behavior) and say so loudly.
		return &askStore{path: s.path, asks: map[string]durableAsk{}}, fmt.Errorf("pending-asks file unreadable, starting empty: %w", err)
	}
	return s, nil
}

// askSync is the fsync seam (tests count it; production syncs).
var askSync = func(f *os.File) error { return f.Sync() }

// persist writes the asks durably: file fsync before the rename, directory
// fsync after it (the cursor.go discipline in this same directory) — a node
// death before writeback must not lose the just-asked question.
func (s *askStore) persist() error {
	b, err := json.Marshal(s.asks)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	// pkg/agentd/sharedmode: born 0660, a stale temp from the other
	// mode's uid replaced rather than truncated (the flip-safe rule the
	// rest of platform/ follows).
	f, err := sharedmode.OpenFresh(tmp, os.O_WRONLY)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := askSync(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return askSync(d)
}

func (s *askStore) put(sid string, in *abiv1.InputRequest) error {
	if _, ok := s.asks[in.GetId()]; ok {
		return nil // idempotent: a lease re-appearance keeps the first ask time
	}
	b, err := protojson.Marshal(in)
	if err != nil {
		return err
	}
	s.asks[in.GetId()] = durableAsk{SessionID: sid, Input: b, AskedAt: askNow().UTC()}
	return s.persist()
}

func (s *askStore) forget(id string) error {
	if _, ok := s.asks[id]; !ok {
		return nil
	}
	delete(s.asks, id)
	return s.persist()
}

func (s *askStore) get(id string) (durableAsk, *abiv1.InputRequest, bool) {
	d, ok := s.asks[id]
	if !ok {
		return durableAsk{}, nil, false
	}
	var in abiv1.InputRequest
	if err := protojson.Unmarshal(d.Input, &in); err != nil {
		return durableAsk{}, nil, false
	}
	return d, &in, true
}

// markAnswered records a recovered ask's pending resume text (A2).
func (s *askStore) markAnswered(id, text string) error {
	d, ok := s.asks[id]
	if !ok {
		return nil
	}
	d.AnswerText = text
	s.asks[id] = d
	return s.persist()
}

// ids returns the stored ask ids in a stable order.
func (s *askStore) ids() []string {
	out := make([]string, 0, len(s.asks))
	for id := range s.asks {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// --- Authority hooks ----------------------------------------------------

// rememberAskLocked persists a projected ask. a.mu must be held.
func (a *Authority) rememberAskLocked(sid string, in *abiv1.InputRequest) {
	if a.asks == nil || in == nil || in.GetId() == "" {
		return
	}
	if err := a.asks.put(sid, in); err != nil {
		a.logger.Warn("sessionstate: pending ask not persisted — it will not survive a restart", zap.String("session", sid), zap.String("input", in.GetId()), zap.Error(err))
	}
}

// forgetAskLocked drops a durable ask on a real resolution. a.mu must be held.
func (a *Authority) forgetAskLocked(id string) {
	if a.asks == nil || id == "" {
		return
	}
	if err := a.asks.forget(id); err != nil {
		a.logger.Warn("sessionstate: resolved ask not removed from the durable store", zap.String("input", id), zap.Error(err))
	}
	for _, rec := range a.sessions {
		if rec != nil && rec.recovered != nil {
			delete(rec.recovered, id)
		}
	}
}

// recoveryCandidates returns the durable asks the fresh seeds do not hold
// (the harness lost them), filtered by agentd's own evidence: an ask whose
// asking tool part the harness store shows FINISHED was answered (its
// resolution event was missed) and is forgotten, never resurrected. The
// evidence read runs OUTSIDE a.mu (M3.1). A failed evidence read keeps
// the ask (fail toward re-showing a question, never toward losing one).
// An ask past recoveredAskTTL is retired (returned in answered).
func (a *Authority) recoveryCandidates(ctx context.Context, seeds map[string]SessionSeed) (keep map[string]*abiv1.InputRequest, answered []string) {
	a.mu.Lock()
	if a.asks == nil {
		a.mu.Unlock()
		return nil, nil
	}
	type cand struct {
		sid string
		in  *abiv1.InputRequest
	}
	var cands []cand
	var expired []string
	now := askNow()
	for _, id := range a.asks.ids() {
		d, in, ok := a.asks.get(id)
		if !ok {
			continue
		}
		if d.AnswerText != "" {
			continue // answered, resume not yet admitted: re-driven, not re-shown (A2)
		}
		live := false
		for _, p := range seeds[d.SessionID].PendingInputs {
			if p.GetId() == id {
				live = true
				break
			}
		}
		if live {
			continue
		}
		if d.expired(now) {
			expired = append(expired, id) // past recoveredAskTTL: retired, never re-surfaced
			continue
		}
		cands = append(cands, cand{d.SessionID, in})
	}
	a.asksExpired += int64(len(expired))
	a.mu.Unlock()
	answered = append(answered, expired...)
	keep = map[string]*abiv1.InputRequest{}
	for _, c := range cands {
		if _, sessionKnown := seeds[c.sid]; !sessionKnown {
			answered = append(answered, c.in.GetId()) // the session is gone: nothing to resume
			continue
		}
		if a.cfg.AskToolFinished != nil && c.in.GetTool() != nil {
			done, err := a.cfg.AskToolFinished(ctx, c.sid, c.in.GetTool())
			if err == nil && done {
				answered = append(answered, c.in.GetId())
				continue
			}
		}
		keep[c.in.GetId()] = c.in
	}
	return keep, answered
}

// resurfaceRecoveredLocked re-projects the kept asks as recovered pending
// inputs (seq-assigned INPUT_REQUEST events, fanned out — every client
// and every API replica renders the card again). a.mu must be held.
func (a *Authority) resurfaceRecoveredLocked(keep map[string]*abiv1.InputRequest, answered []string, detail string) {
	for _, id := range answered {
		a.forgetAskLocked(id)
	}
	ids := make([]string, 0, len(keep))
	for id := range keep {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		in := proto.Clone(keep[id]).(*abiv1.InputRequest)
		d, _, _ := a.asks.get(id)
		sid := d.SessionID
		rec := a.sessions[sid]
		if rec == nil {
			continue
		}
		if in.Metadata == nil {
			in.Metadata = map[string][]byte{}
		}
		in.Metadata[RecoveredMetadataKey] = []byte(d.AskedAt.Format(time.RFC3339))
		in.Metadata[RecoveredOutcomeMetadataKey] = []byte(OutcomeInterruptedAwaitingInput)
		in.Metadata[RecoveredDetailMetadataKey] = []byte(detail)
		if rec.recovered == nil {
			rec.recovered = map[string]bool{}
		}
		rec.recovered[id] = true
		a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, Input: in})
		a.asksRecovered++
	}
}

// recoveredAnswerText renders the resume prompt that carries a recovered
// ask's answer to the harness (the ask itself no longer exists there).
func recoveredAnswerText(in *abiv1.InputRequest, ans *abiv1.AnswerInputAction) string {
	var b strings.Builder
	b.WriteString("[auto-resume] A platform restart interrupted this session while it was waiting for the user's input (not a user action). ")
	if in.GetKind() == abiv1.InputKind_INPUT_KIND_PERMISSION {
		fmt.Fprintf(&b, "You had asked for permission: %q", in.GetPermission())
		if len(in.GetPatterns()) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(in.GetPatterns(), ", "))
		}
		fmt.Fprintf(&b, ". The user's decision: %s.", ans.GetReply())
	} else {
		q := in.GetQuestion()
		if h := in.GetHeader(); h != "" {
			q = h + ": " + q
		}
		fmt.Fprintf(&b, "You had asked: %q. ", q)
		parts := append([]string{}, ans.GetOptionIds()...)
		if t := ans.GetCustomText(); t != "" {
			parts = append(parts, t)
		}
		if ans.GetReply() == "reject" {
			b.WriteString("The user dismissed the question.")
		} else {
			fmt.Fprintf(&b, "The user answered: %s.", strings.Join(parts, "; "))
		}
	}
	b.WriteString(" Continue from where you left off with this answer in mind.")
	return b.String()
}

// RecoveredAnswerResumeID is the idempotent resume id for a recovered
// ask's answer: a re-driven answer (a retry, a second tab) re-POSTs the
// same id and the harness inbox dedupes it — one resume per ask.
func RecoveredAnswerResumeID(inputID string) string {
	return "msg_answer_" + strings.TrimPrefix(strings.TrimPrefix(inputID, "frm_"), "per_")
}

// answerRecovered delivers a recovered ask's answer as ONE idempotent
// resume prompt, then resolves the ask (projection + durable store).
func (a *Authority) answerRecovered(ctx context.Context, sid string, in *abiv1.InputRequest, ans *abiv1.AnswerInputAction) (*abiv1.ActionResult, error) {
	if a.cfg.AnswerResumer == nil {
		return nil, notSupported("abi.actions.answer_recovered", "no resume seam wired for recovered asks")
	}
	text := recoveredAnswerText(in, ans)
	// TurnLifecycle W1 (#2572, review r4): the resume ADMITS a turn, so it
	// takes the session admission lock (bounded by the answer budget) and
	// holds it through the resume. The lost-input reaper holds the same
	// lock from its re-check through its abort, so its abort can never
	// land on the turn this answer resumes. Past the bound the answer is
	// refused retryable and NOT recorded: the card stays answerable.
	lock := a.sessionLock(sid)
	if !lockWithin(lock, a.answerBudget()) {
		return nil, connect.NewError(connect.CodeUnavailable, errText("the session is being stopped or a turn is being admitted; retry the answer"))
	}
	defer lock.Unlock()
	// Review r5 (TurnLifecycle AnswerRecovered is enabled only while the
	// ask is durably recovered): the caller's read was taken BEFORE the
	// lock. A stop (force stops take no session lock), a harness
	// resolution, or a concurrent answer may have retired the row in the
	// window. Re-check under the lock: a retired or already-answered ask
	// never resumes the session.
	a.mu.Lock()
	d, _, live := a.asks.get(in.GetId())
	stillOpen := live && d.SessionID == sid && d.AnswerText == ""
	a.mu.Unlock()
	if !stillOpen {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errText("this question is no longer open (the turn was stopped or the question was already answered)"))
	}
	// A2: the answer is durable BEFORE the resume is attempted.
	a.mu.Lock()
	if err := a.asks.markAnswered(in.GetId(), text); err != nil {
		a.logger.Warn("sessionstate: recovered answer not persisted before its resume", zap.String("input", in.GetId()), zap.Error(err))
	}
	a.mu.Unlock()
	// Review r3: the resume rides the same deadline budget as the answer
	// forward — never the caller's unbounded context — and the expiry is
	// classified the same way (typed, retryable, counted).
	rctx, cancel := context.WithTimeout(ctx, a.answerBudget())
	defer cancel()
	if err := a.cfg.AnswerResumer(rctx, sid, RecoveredAnswerResumeID(in.GetId()), text); err != nil {
		// The row keeps the answer; the next reseed re-drives it.
		if ctx.Err() != nil {
			return nil, connect.NewError(connect.CodeCanceled, ctx.Err())
		}
		if rctx.Err() == context.DeadlineExceeded {
			a.mu.Lock()
			a.answerBudgetExceeded++
			a.mu.Unlock()
			return nil, connect.NewError(connect.CodeDeadlineExceeded, errText("recovered answer resume exceeded its deadline budget; the harness did not respond in time — retry"))
		}
		return nil, fmt.Errorf("recovered answer resume: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if rec := a.sessions[sid]; rec != nil {
		if _, projected := rec.pending[in.GetId()]; projected {
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, Input: &abiv1.InputRequest{Id: in.GetId()}})
		}
	}
	a.forgetAskLocked(in.GetId())
	a.asksAnsweredAfterRecovery++
	return &abiv1.ActionResult{
		SessionId: sid,
		Result:    &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: in.GetId()}},
	}, nil
}

// durableAskLocked returns the stored ask for id when it belongs to sid.
func (a *Authority) durableAskLocked(sid, id string) (*abiv1.InputRequest, bool) {
	if a.asks == nil {
		return nil, false
	}
	d, in, ok := a.asks.get(id)
	if !ok || d.SessionID != sid {
		return nil, false
	}
	return in, true
}

// forgetSessionAsks drops the session's OPEN durable asks (a user stop
// abandons them). An ANSWERED row whose resume was not yet admitted is
// kept (TurnLifecycle.tla UserKill preserves durable = "answered", and
// RecoveredInputProgress requires the owed resume to be delivered even
// across a stop): the user's committed answer is re-driven at the next
// reseed, never silently lost.
func (a *Authority) forgetSessionAsks(sid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asks == nil {
		return
	}
	for _, id := range a.asks.ids() {
		if d, _, ok := a.asks.get(id); ok && d.SessionID == sid && d.AnswerText == "" {
			a.forgetAskLocked(id)
		}
	}
}

// redriveAnsweredResumes re-delivers every answered-but-unadmitted
// recovered ask (TurnLifecycle.tla A2): the idempotent resume id makes
// a re-drive of an already-admitted resume a harness-side no-op. Runs
// OUTSIDE a.mu (the resume is harness I/O).
func (a *Authority) redriveAnsweredResumes(ctx context.Context) {
	if a.cfg.AnswerResumer == nil {
		return
	}
	type pend struct{ sid, id, text string }
	var todo []pend
	a.mu.Lock()
	if a.asks != nil {
		for _, id := range a.asks.ids() {
			if d, _, ok := a.asks.get(id); ok && d.AnswerText != "" {
				todo = append(todo, pend{d.SessionID, id, d.AnswerText})
			}
		}
	}
	a.mu.Unlock()
	for _, p := range todo {
		// W1: the re-driven resume admits a turn too — under the session
		// admission lock, skipped (re-driven at the next reseed) when the
		// session is held past the bound.
		lock := a.sessionLock(p.sid)
		if !lockWithin(lock, a.answerBudget()) {
			a.logger.Warn("sessionstate: recovered answer re-drive deferred — the session is held; retried at the next reseed", zap.String("input", p.id))
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, a.answerBudget())
		err := a.cfg.AnswerResumer(rctx, p.sid, RecoveredAnswerResumeID(p.id), p.text)
		cancel()
		lock.Unlock()
		if err != nil {
			a.logger.Warn("sessionstate: recovered answer re-drive failed — retried at the next reseed", zap.String("input", p.id), zap.Error(err))
			continue
		}
		a.mu.Lock()
		if rec := a.sessions[p.sid]; rec != nil {
			if _, projected := rec.pending[p.id]; projected {
				a.applyLocked(&abiv1.Event{SessionId: p.sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, Input: &abiv1.InputRequest{Id: p.id}})
			}
		}
		a.forgetAskLocked(p.id)
		a.asksAnsweredAfterRecovery++
		a.mu.Unlock()
	}
}

// HasDurableAsk reports whether the session holds an unresolved durable
// ask (pending, recovered, or answered with its resume not yet admitted).
// The #1732 infra-loss auto-resume consults it (TurnLifecycle.tla A1/G1):
// a turn that ended while waiting for the user's input is resumed by the
// ANSWER, never by a blind auto-resume — two resumes of one turn.
func (a *Authority) HasDurableAsk(sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asks == nil {
		return false
	}
	for _, id := range a.asks.ids() {
		if d, _, ok := a.asks.get(id); ok && d.SessionID == sessionID {
			return true
		}
	}
	return false
}

type askAbsence struct {
	first  time.Time
	sweeps int
}

func (a *Authority) lostAskBounds() (int, time.Duration, time.Duration) {
	n, span, grace := a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace
	if n <= 0 {
		n = 2
	}
	if span <= 0 {
		span = 10 * time.Second
	}
	if grace <= 0 {
		grace = 30 * time.Second
	}
	return n, span, grace
}

// reapLostAsks is the lost-input reaper (TurnLifecycle.tla A3 / design
// 0081 §3C C3): a durable ask that the live registry has NOT held across
// N consecutive gathers (spanning >= the confirm span), first asked at
// least the registration grace ago (the tail-part-age check — never a
// question still registering), whose asking tool part the harness store
// does not show COMPLETED, was dropped by the harness. agentd stops the
// stuck turn (its own SYSTEM_STUCK_INPUT interrupt, guarded by the
// revision it observed — I-A1) and re-surfaces the ask as recovered, so
// the session is no longer BUSY and the question is answerable (G3).
func (a *Authority) reapLostAsks(ctx context.Context, live map[string][]*abiv1.InputRequest) {
	n, span, grace := a.lostAskBounds()
	now := time.Now()
	ttlNow := askNow()
	type cand struct {
		sid   string
		in    *abiv1.InputRequest
		rev   uint64
		turn  int64
		epoch uint64
		busy  bool
	}
	var due []cand
	a.mu.Lock()
	if a.asks == nil {
		a.mu.Unlock()
		return
	}
	if a.askAbsence == nil {
		a.askAbsence = map[string]*askAbsence{}
	}
	seen := map[string]bool{}
	for _, id := range a.asks.ids() {
		d, in, ok := a.asks.get(id)
		if !ok || d.AnswerText != "" {
			continue
		}
		seen[id] = true
		rec := a.sessions[d.SessionID]
		if rec != nil && rec.recovered[id] && d.expired(ttlNow) {
			// A recovered card still on screen past recoveredAskTTL is
			// retired without waiting for the next reseed.
			a.retireExpiredAskLocked(d.SessionID, id)
			delete(a.askAbsence, id)
			continue
		}
		if rec == nil || rec.recovered[id] {
			delete(a.askAbsence, id)
			continue
		}
		isLive := false
		for _, p := range live[d.SessionID] {
			if p.GetId() == id {
				isLive = true
				break
			}
		}
		if isLive {
			delete(a.askAbsence, id)
			continue
		}
		ab := a.askAbsence[id]
		if ab == nil {
			ab = &askAbsence{first: now}
			a.askAbsence[id] = ab
		}
		ab.sweeps++
		if ab.sweeps >= n && now.Sub(ab.first) >= span && now.Sub(d.AskedAt) >= grace {
			due = append(due, cand{d.SessionID, in, rec.revision, rec.turnID, a.reseedEpoch, rec.busy})
		}
	}
	for id := range a.askAbsence {
		if !seen[id] {
			delete(a.askAbsence, id)
		}
	}
	a.mu.Unlock()

	for _, c := range due {
		if a.cfg.AskToolFinished != nil && c.in.GetTool() != nil {
			if done, err := a.cfg.AskToolFinished(ctx, c.sid, c.in.GetTool()); err == nil && done {
				a.mu.Lock()
				a.forgetAskLocked(c.in.GetId())
				delete(a.askAbsence, c.in.GetId())
				a.mu.Unlock()
				continue
			}
		}
		// TurnLifecycle.tla W1 (#2572): hold the session ADMISSION lock
		// from the re-check through the harness abort and the re-present,
		// so no lock-taking admission can start a turn in the window — the
		// recovered-answer resume and its re-drive take this lock (review
		// r4), so the abort never lands on the turn an answer resumed. A session mid-admission is skipped (next gather).
		lock := a.sessionLock(c.sid)
		if !lock.TryLock() {
			continue
		}
		if !a.reapStillValid(c.sid, c.in.GetId(), c.rev, c.turn, c.epoch) {
			lock.Unlock()
			continue // the session moved on (answer, new turn, reseed): never act on stale state
		}
		if c.busy && a.cfg.Actor != nil {
			rev := c.rev
			if _, err := a.cfg.Actor.Act(ctx, c.sid, &abiv1.ActionRequest{
				SessionId: c.sid,
				Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
					Reason: abiv1.InterruptReason_INTERRUPT_REASON_SYSTEM_STUCK_INPUT, IfRevision: &rev,
				}},
			}); err != nil {
				lock.Unlock()
				a.logger.Warn("sessionstate: lost-input reaper could not stop the stuck turn — retried next gather", zap.String("session", c.sid), zap.Error(err))
				continue
			}
		}
		a.mu.Lock()
		// W1: re-present only if no reseed recovered or resolved the ask
		// meanwhile and no new turn started (the restart-in-window trace:
		// a reconcile re-presents it, the user answers, the answer-resume
		// starts — a late re-present would bring back an answered ask).
		retired := false
		if a.reapStillValidLocked(c.sid, c.in.GetId(), c.turn, c.epoch) {
			delete(a.askAbsence, c.in.GetId())
			if d, _, ok := a.asks.get(c.in.GetId()); ok && d.expired(askNow()) {
				// Past recoveredAskTTL: the stuck turn is stopped above,
				// but the ask is retired, never re-surfaced.
				a.retireExpiredAskLocked(c.sid, c.in.GetId())
				retired = true
			} else {
				a.resurfaceRecoveredLocked(map[string]*abiv1.InputRequest{c.in.GetId(): c.in}, nil, RecoveredDetailLostInput)
				a.asksReaped++
			}
		}
		a.mu.Unlock()
		lock.Unlock()
		if retired {
			a.logger.Info("sessionstate: lost-input reaper retired an ask past its recovery TTL", zap.String("session", c.sid), zap.String("input", c.in.GetId()))
			continue
		}
		a.logger.Info("sessionstate: lost-input reaper re-surfaced an ask the harness dropped", zap.String("session", c.sid), zap.String("input", c.in.GetId()))
	}
}

// retireExpiredAskLocked retires a recovered ask past recoveredAskTTL: a
// projected card is resolved (a seq-assigned INPUT_RESOLVED clears every
// client) and the durable row is forgotten. a.mu must be held.
func (a *Authority) retireExpiredAskLocked(sid, id string) {
	if rec := a.sessions[sid]; rec != nil {
		if _, projected := rec.pending[id]; projected {
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, Input: &abiv1.InputRequest{Id: id}})
		}
	}
	a.forgetAskLocked(id)
	a.asksExpired++
}

// reapStillValid re-checks a reaper candidate under a.mu (W1).
func (a *Authority) reapStillValid(sid, id string, rev uint64, turn int64, epoch uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.sessions[sid]
	if rec == nil || rec.revision != rev {
		return false
	}
	return a.reapStillValidLocked(sid, id, turn, epoch)
}

// reapStillValidLocked: the ask is still durable, unanswered and not
// recovered, no reseed ran, and no new turn started since the check.
// a.mu must be held.
func (a *Authority) reapStillValidLocked(sid, id string, turn int64, epoch uint64) bool {
	rec := a.sessions[sid]
	if rec == nil || rec.recovered[id] || rec.turnID != turn || a.reseedEpoch != epoch {
		return false
	}
	d, _, ok := a.asks.get(id)
	return ok && d.AnswerText == "" && d.SessionID == sid
}

// answerBudget is the answer forward's deadline budget (AnswerTimeout, else
// answerForwardBudget), shared by the recovered-answer resume and redrive.
func (a *Authority) answerBudget() time.Duration {
	if a.cfg.AnswerTimeout > 0 {
		return a.cfg.AnswerTimeout
	}
	return answerForwardBudget
}
