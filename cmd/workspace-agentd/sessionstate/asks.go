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
// harness replied, cancelled or expired it), agentd's own completed
// answer path, a user stop, or agentd's own evidence at a reseed. A
// SYNTHETIC absence-resolve (the lease diff, resolveByAbsence) never
// deletes it: "absent from the live registry" is exactly what a restart
// looks like. At the next reseed, an ask the registry no longer holds is
// recovered — unless the harness store shows its asking tool part
// COMPLETED (answered, its resolution event missed): agentd's own
// evidence (the model's M1: a revision alone cannot tell "answered"
// from "lost"). Residual (documented): a harness that CANCELS its forms
// on the way down would defeat recovery for that ask; opencode 2.5.1's
// shutdown behavior is to be verified live.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// RecoveredMetadataKey marks a re-surfaced ask on the wire
// (InputRequest.metadata) so a client can say the question was asked
// before a restart; the value is the RFC3339 time it was first asked.
const RecoveredMetadataKey = "llmsafespaces.recovered"

const durableAsksFile = "pending-asks.json"

type durableAsk struct {
	SessionID string          `json:"sessionId"`
	Input     json.RawMessage `json:"input"` // protojson InputRequest
	AskedAt   time.Time       `json:"askedAt"`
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
		return nil, err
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

func (s *askStore) persist() error {
	b, err := json.Marshal(s.asks)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *askStore) put(sid string, in *abiv1.InputRequest) error {
	if _, ok := s.asks[in.GetId()]; ok {
		return nil // idempotent: a lease re-appearance keeps the first ask time
	}
	b, err := protojson.Marshal(in)
	if err != nil {
		return err
	}
	s.asks[in.GetId()] = durableAsk{SessionID: sid, Input: b, AskedAt: time.Now().UTC()}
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
	for _, id := range a.asks.ids() {
		d, in, ok := a.asks.get(id)
		if !ok {
			continue
		}
		live := false
		for _, p := range seeds[d.SessionID].PendingInputs {
			if p.GetId() == id {
				live = true
				break
			}
		}
		if !live {
			cands = append(cands, cand{d.SessionID, in})
		}
	}
	a.mu.Unlock()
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
func (a *Authority) resurfaceRecoveredLocked(keep map[string]*abiv1.InputRequest, answered []string) {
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
	if err := a.cfg.AnswerResumer(ctx, sid, RecoveredAnswerResumeID(in.GetId()), recoveredAnswerText(in, ans)); err != nil {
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

// forgetSessionAsks drops every durable ask of a session (a user stop
// abandons them).
func (a *Authority) forgetSessionAsks(sid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asks == nil {
		return
	}
	for _, id := range a.asks.ids() {
		if d, _, ok := a.asks.get(id); ok && d.SessionID == sid {
			a.forgetAskLocked(id)
		}
	}
}
