// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_worker_comms_model_test.go — the #2307 APPLICATION lane's
// born-red re-entry pins (design 0077 §5.2 + §9 pin 11, the R4 claim
// amendment): the existing-session arms apply the story's resolved
// model to the held session BEFORE the re-entry delivery. The app
// concrete's comparison read is the DEDICATED SessionModelRef arm
// (the only honest model read); a DIFFERING (or nil) read fires the
// typed SwitchModelAction over the reference abiclient; SAME is a
// tested NO-OP (zero Act calls); any failure errors UP — the bounce
// falls back to the fresh-worker spawn, the resume skips (the story's
// model is the contract; a silent mismatch is what the amendment
// kills). The fresh-spawn fallback itself is pkg/board's consumption
// (stage.go) and rides the BoardSuite pin
// TestRedispatch_ModelSwitchFailureFallsBackToFreshSpawn (CI).

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	abiclient "github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	agentd "github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// fakeSessionModelReader is the dedicated-read fake (the narrow
// sessionModelReader seam).
type fakeSessionModelReader struct {
	ref   *session.ModelRef
	err   error
	asked []string // "userID|workspace|sessionID" per read
}

func (f *fakeSessionModelReader) SessionModelRef(ctx context.Context, userID, workspaceID, sessionID string) (*session.ModelRef, error) {
	f.asked = append(f.asked, userID+"|"+workspaceID+"|"+sessionID)
	return f.ref, f.err
}

// actRecorder is the Act seam fake: every ActionRequest lands here —
// the no-op pin counts ZERO.
type actRecorder struct {
	reqs []*abiv1.ActionRequest
	err  error
}

func (r *actRecorder) Act(ctx context.Context, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	r.reqs = append(r.reqs, req)
	return &abiv1.ActionResult{Result: &abiv1.ActionResult_SwitchModel{SwitchModel: &abiv1.SwitchModelResult{Model: req.GetSwitchModel().GetModel()}}}, r.err
}

// fakeRefResolver is the phrase→raw resolver fake (raw passes
// through; phrases map through the table).
type fakeRefResolver struct{ table map[string]string }

func (f fakeRefResolver) ResolveSessionRef(_ context.Context, _, ref string) (string, error) {
	if raw, ok := f.table[ref]; ok {
		return raw, nil
	}
	return ref, nil
}

// fakeScopeResolver answers the task's (owner, workspace).
func fakeScopeResolver(userID, workspaceID string) boardScopeResolver {
	return func(context.Context, string) (string, string, error) { return userID, workspaceID, nil }
}

// fakeEndpoint answers the pod's ABI endpoint.
func fakeEndpoint(base, pw string) func(context.Context, string) (string, string, error) {
	return func(context.Context, string) (string, string, error) { return base, pw, nil }
}

// modelSwitcherFixture builds the concrete under test with the fakes.
type modelSwitcherFixture struct {
	sw          *boardModelSwitcher
	reader      *fakeSessionModelReader
	act         *actRecorder
	story       *board.ModelRef // the resolveTask answer (nil = no chain level)
	resolveErr  error           // the resolveTask failure (the §5.2 error-up arm)
	resolveHits int             // how many resolves ran (the resolve-failure arm asserts zero downstream effects)
}

func newModelSwitcherFixture(story *board.ModelRef) *modelSwitcherFixture {
	f := &modelSwitcherFixture{
		reader: &fakeSessionModelReader{},
		act:    &actRecorder{},
		story:  story,
	}
	f.sw = &boardModelSwitcher{
		scope:      fakeScopeResolver("owner-1", "ws-1"),
		resolveRef: fakeRefResolver{table: map[string]string{"wrd-marble-opens": "ses_raw_9"}},
		readModel:  f.reader,
		resolveTask: func(context.Context, string) (*board.ModelRef, error) {
			f.resolveHits++
			if f.resolveErr != nil {
				return nil, f.resolveErr
			}
			return f.story, nil
		},
		endpoint: fakeEndpoint("http://10.42.0.9:4097", "pw-1"),
		newAct:   func(*http.Client, string) actSwitcher { return f.act },
	}
	return f
}

// TestRedispatch_SwitchesDifferingModel (§9 pin 11): the held session
// runs a DIFFERENT model ⇒ ONE typed SwitchModelAction fires (the
// exact wire proxy_actions.go forwards — SessionId + Model{Id,
// Provider}; the API never shapes opencode's wire — providerID-key
// shaping happens agentd-side) and the switch precedes the delivery
// (the concrete returns nil; the caller delivers after). Born-red
// pre-fix: the concrete does not exist.
func TestRedispatch_SwitchesDifferingModel(t *testing.T) {
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.reader.ref = &session.ModelRef{Provider: "openai", ID: "gpt-5.5"}

	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.NoError(t, err, "a differing model switches cleanly")
	require.Len(t, f.act.reqs, 1, "exactly ONE Act call fires")
	req := f.act.reqs[0]
	require.Equal(t, "ses_raw_1", req.GetSessionId(), "the caller's session id is authoritative")
	sm := req.GetSwitchModel()
	require.NotNil(t, sm, "the action is the typed SwitchModelAction")
	require.Equal(t, "glm-5.3", sm.GetModel().GetId())
	require.Equal(t, "thekaocloud", sm.GetModel().GetProvider())
	require.Len(t, f.reader.asked, 1, "the comparison read ran exactly once")
	require.Equal(t, "owner-1|ws-1|ses_raw_1", f.reader.asked[0],
		"the read is the dedicated SessionModelRef arm, owner+workspace keyed")
}

// TestRedispatch_SameModelNoAct (§9 pin 11): the held session already
// runs the story's model ⇒ ZERO Act calls — the tested no-op. Born-red
// pre-fix: the concrete does not exist.
func TestRedispatch_SameModelNoAct(t *testing.T) {
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.reader.ref = &session.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}

	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.NoError(t, err)
	require.Empty(t, f.act.reqs, "same-model is the tested NO-OP — zero Act calls")
}

// TestRedispatch_NilReadFiresSwitch pins the nil-read arm: a session
// genuinely carrying no model (the dedicated read's honest nil) plus a
// resolved story model ⇒ the switch FIRES — the story's model wins,
// never a silent mismatch (§5.2's exact wording).
func TestRedispatch_NilReadFiresSwitch(t *testing.T) {
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.reader.ref = nil

	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.NoError(t, err)
	require.Len(t, f.act.reqs, 1, "nil read + a resolved story model ⇒ the switch FIRES")
}

// TestRedispatch_SwitchFailureErrorsUp (§9 pin 11's app arm): ANY
// failure — the read or the Act — errors UP; the caller (pkg/board's
// bounce arm) falls back to the fresh-worker spawn on exactly this
// error (the BoardSuite pin TestRedispatch_ModelSwitchFailureFallsBackToFreshSpawn
// pins that consumption; the resume arm skips). Born-red pre-fix: the
// concrete does not exist.
func TestRedispatch_SwitchFailureErrorsUp(t *testing.T) {
	// The read fails: error up, no Act call.
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.reader.err = errors.New("pod suspended")
	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.Error(t, err, "a failed comparison read errors up — never a silent mismatch")
	require.Empty(t, f.act.reqs, "a failed read fires nothing")

	// The Act fails: error up (the fresh-worker fallback's key).
	f2 := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f2.reader.ref = &session.ModelRef{Provider: "openai", ID: "gpt-5.5"}
	f2.act.err = errors.New("connect: unavailable")
	err = f2.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.Error(t, err, "a failed switch errors up")
	require.Len(t, f2.act.reqs, 1, "the switch WAS attempted (the failure is the Act's, not the policy's)")
}

// TestRedispatch_NilModelRefIsNoOp pins the no-level arm: no model
// level in the chain (or the §6 stale fallback — the fresh-catalog
// miss) ⇒ NO switch, NO error — the workspace default applies (the
// session keeps its model; the story's model is not in force).
func TestRedispatch_NilModelRefIsNoOp(t *testing.T) {
	f := newModelSwitcherFixture(nil)
	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.NoError(t, err)
	require.Empty(t, f.act.reqs, "no model level ⇒ no switch (the workspace default applies)")
	require.Empty(t, f.reader.asked, "no model level ⇒ no comparison read either")
}

// TestRedispatch_PhraseRefResolvesBeforeSwitch pins the resume arm's
// stored-ref shape: the assignee may be a PHRASE (#1850 durable
// identity) — the switch keys on the RAW harness id (the Act's
// SessionId and the comparison read both ride the resolution).
func TestRedispatch_PhraseRefResolvesBeforeSwitch(t *testing.T) {
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.reader.ref = &session.ModelRef{Provider: "openai", ID: "gpt-5.5"}

	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "wrd-marble-opens", "tsk-1")
	require.NoError(t, err)
	require.Len(t, f.act.reqs, 1)
	require.Equal(t, "ses_raw_9", f.act.reqs[0].GetSessionId(),
		"the switch keys on the RAW harness id — a phrase-addressed Act would 404 silently")
	require.Equal(t, "owner-1|ws-1|ses_raw_9", f.reader.asked[0],
		"the comparison read resolves the phrase too")
}

// TestReentry_ResolveFailureErrorsUp (the round-0 review's finding 3):
// a task the board service CANNOT resolve is not the no-chain-level
// no-op — the resolve seam ERRORS UP, the switch fires nothing, and
// NO downstream effect happens (zero reads, zero Act calls): the
// caller (the bounce arm) falls back to the fresh-worker spawn, the
// resume skips. A transient resolve failure must never deliver a
// re-entry turn without the story's model.
func TestReentry_ResolveFailureErrorsUp(t *testing.T) {
	f := newModelSwitcherFixture(&board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"})
	f.resolveErr = errors.New("board: task resolve failed (transient)")

	err := f.sw.SwitchBeforeDelivery(context.Background(), "ws-1", "ses_raw_1", "tsk-1")
	require.Error(t, err, "a resolve failure errors up — never a silent no-model delivery")
	require.Contains(t, err.Error(), "board model switch: story model resolve",
		"the error names the resolve arm for the ladder's observability: %v", err)
	require.Empty(t, f.act.reqs, "zero Act calls on a resolve failure")
	require.Empty(t, f.reader.asked, "the comparison read never fires either")
	require.Equal(t, 1, f.resolveHits, "the resolve ran exactly once")
}

// TestRedispatch_SwitchUsesReferenceAbiclient pins the production
// constructor: the switch leg rides the REFERENCE abiclient (the same
// newUsageStreamClient/newCanaryService pattern — abiclient.New over a
// §D1 Basic-auth transport; there is NO NewAbiClient(baseURL, pw) on
// this seam, that helper is the canary package's own) and the local
// transport twin stamps agentd.AuthUsername (the §D1 contract).
func TestRedispatch_SwitchUsesReferenceAbiclient(t *testing.T) {
	// The twin stamps the §D1 Basic credential on every request it
	// forwards (the inner RoundTripper records the stamped header).
	var seen string
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("Authorization")
		return nil, errors.New("recorded")
	})
	hc := &http.Client{Transport: &boardModelAuthTransport{password: "pw-1", inner: inner}}
	req, _ := http.NewRequest(http.MethodPost, "http://10.42.0.9:4097/x", nil)
	_, _ = hc.Transport.RoundTrip(req)
	user, pw, ok := parseAuthHeaderForTest(seen)
	require.True(t, ok, "the twin stamps the Basic credential")
	require.Equal(t, agentd.AuthUsername, user, "the §D1 AuthUsername rides the switch leg")
	require.Equal(t, "pw-1", pw, "the pod password rides the switch leg")

	// The production newAct IS the reference abiclient: abiclient.New
	// satisfies the narrow Act seam (compile-time identity).
	var cl actSwitcher = abiclient.New(hc, "http://10.42.0.9:4097")
	require.NotNil(t, cl)
}

// roundTripFunc is a one-function RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// parseAuthHeaderForTest decodes a Basic Authorization header.
func parseAuthHeaderForTest(v string) (user, pw string, ok bool) {
	const prefix = "Basic "
	if !strings.HasPrefix(v, prefix) {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(prefix):])
	if err != nil {
		return "", "", false
	}
	i := bytes.IndexByte(raw, ':')
	if i < 0 {
		return "", "", false
	}
	return string(raw[:i]), string(raw[i+1:]), true
}
