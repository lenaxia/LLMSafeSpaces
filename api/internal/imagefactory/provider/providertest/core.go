// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package providertest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// The reference core: an in-memory stand-in for buildsvc that implements
// the TLA+ model's core actions (spec/tla/ImageBuildLifecycle.tla) with
// the model's guards. State mapping (design §3.8): verifying = dispatched
// + verify_pending_since; canceled/timed_out = failed + failure_class.

type coreState string

const (
	stDispatched coreState = "dispatched"
	stVerifying  coreState = "verifying"
	stSucceeded  coreState = "succeeded"
	stFailed     coreState = "failed"
	stCancelled  coreState = "cancelled" //nolint:misspell // design §3.2 wire value (also failure_class)
	stTimedOut   coreState = "timed_out"
)

func (s coreState) open() bool { return s == stDispatched || s == stVerifying }

// row is one image_factory_builds row. Only handle and the scheduling
// columns survive a restart; nothing else of the provider is kept.
type row struct {
	handle   provider.BuildHandle
	state    coreState
	imageRef string
	class    provider.FailureClass
	reason   error // the verify / infra error that failed the row
	obs      provider.Observation
	// transitions counts terminal writes; the guarded UPDATE keeps it ≤ 1.
	transitions int
	deadline    time.Time
	nextPoll    time.Time
	misses      int
	cancelCalls int // provider.Cancel calls made by the core for this row
}

// clock is the suite's fake clock, shared by core and provider.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// maxStatusMisses is the design's "ErrBuildNotFound 3× in a row → infra".
const maxStatusMisses = 3

// settleRounds bounds how many reconciler ticks settle drives.
const settleRounds = 20

type core struct {
	t     *testing.T
	h     Harness
	b     FakeBackend
	clock *clock
	p     provider.ImageFactoryProvider
	caps  provider.Capabilities
	rows  map[string]*row
	seq   int
	// reqs records every DispatchRequest the core sent.
	reqs []provider.DispatchRequest
	// secrets are values that must never appear in an error string:
	// the harness Env plus every per-build callback token.
	secrets []string
}

func newCore(t *testing.T, h Harness) *core {
	t.Helper()
	c := &core{t: t, h: h, clock: newClock(), rows: map[string]*row{}}
	c.b = h.NewBackend(t)
	c.p = h.New(t, c.b, c.clock.Now)
	c.caps = c.p.Capabilities()
	for _, v := range h.Env {
		if v != "" {
			c.secrets = append(c.secrets, v)
		}
	}
	t.Cleanup(func() { _ = c.p.Close() })
	return c
}

func (c *core) ctx() context.Context { return c.t.Context() }

func (c *core) push() bool { return c.caps.Completion.Has(provider.CompletionPush) }
func (c *core) poll() bool { return c.caps.Completion.Has(provider.CompletionPoll) }

// newKey returns a content address unique within this core.
func (c *core) newKey() provider.BuildKey {
	c.seq++
	return provider.BuildKey{Hash: fmt.Sprintf("s-%016x", c.seq), BaseVersion: "1.4.0"}
}

func randomToken(t *testing.T) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("token: %v", err)
	}
	return hex.EncodeToString(b)
}

// request builds the DispatchRequest the core would send for key. The
// architectures are ALWAYS the contract's, never stored config.
func (c *core) request(key provider.BuildKey) provider.DispatchRequest {
	c.seq++
	req := provider.DispatchRequest{
		BuildID:       fmt.Sprintf("00000000-0000-4000-8000-%012d", c.seq),
		Key:           key,
		BaseName:      "base",
		BaseRef:       "ghcr.io/lenaxia/llmsafespaces/base:1.4.0",
		Architectures: slices.Clone(provider.RequiredPlatforms),
		Dockerfile:    "FROM ghcr.io/lenaxia/llmsafespaces/base:1.4.0\nRUN true\n",
		Target:        c.p.ImageTarget(key),
	}
	if c.push() {
		tok := randomToken(c.t)
		c.secrets = append(c.secrets, tok)
		req.Callback = &provider.CallbackSpec{
			URL:   "https://api.example.invalid/internal/image-factory/builds/" + req.BuildID + "/callback",
			Token: tok,
		}
	}
	if c.caps.MaxBuildDuration > 0 {
		req.Deadline = c.clock.Now().Add(c.caps.MaxBuildDuration)
	}
	return req
}

// dispatch is the save request's provider call (dispatch-before-commit):
// Strict providers are retried on ErrTransient with the SAME BuildID.
func (c *core) dispatch(req provider.DispatchRequest) (provider.DispatchResult, error) {
	attempts := 1
	if c.caps.Idempotency == provider.IdempotencyStrict {
		attempts += c.caps.DispatchRetries
	}
	var (
		res provider.DispatchResult
		err error
	)
	for i := 0; i < attempts; i++ {
		c.reqs = append(c.reqs, req)
		res, err = c.p.Dispatch(c.ctx(), req)
		if err == nil || !errors.Is(err, provider.ErrTransient) {
			break
		}
	}
	return res, err
}

// commit writes the row for a dispatched build.
func (c *core) commit(req provider.DispatchRequest, res provider.DispatchResult) *row {
	r := &row{
		handle: provider.BuildHandle{
			BuildID: req.BuildID, Ref: res.Ref, Key: req.Key, Target: req.Target, StartedAt: c.clock.Now(),
		},
		state:    stDispatched,
		deadline: req.Deadline,
		nextPoll: c.clock.Now().Add(c.caps.PollInterval),
	}
	if req.Callback != nil {
		r.handle.Secret = req.Callback.Token
	}
	c.rows[req.BuildID] = r
	return r
}

// start is StartDispatch → DispatchCall → Commit. A Dispatch error
// abandons the request: no row is written.
func (c *core) start() (*row, error) {
	req := c.request(c.newKey())
	res, err := c.dispatch(req)
	if err != nil {
		return nil, err
	}
	return c.commit(req, res), nil
}

func (c *core) mustStart() *row {
	c.t.Helper()
	r, err := c.start()
	if err != nil {
		c.t.Fatalf("Dispatch: %v", err)
	}
	return r
}

// terminal is the guarded terminal UPDATE … WHERE status IN (open).
func (c *core) terminal(r *row, s coreState, class provider.FailureClass, reason error) {
	if !r.state.open() {
		return
	}
	r.state, r.class, r.reason = s, class, reason
	r.transitions++
}

// observe is buildsvc.apply: only a dispatched row accepts an
// observation, only a terminal one changes it, and success goes through
// the verify gate.
func (c *core) observe(r *row, obs provider.Observation) {
	if r.state != stDispatched || !obs.Terminal() {
		return
	}
	r.obs = obs
	switch obs.Phase {
	case provider.PhaseSucceeded:
		r.state = stVerifying
		c.verify(r)
	case provider.PhaseFailed:
		class := obs.Class
		if class == "" {
			class = provider.ClassInfra
		}
		c.terminal(r, stFailed, class, nil)
	case provider.PhaseCancelled:
		c.terminal(r, stCancelled, provider.ClassCancelled, nil)
	case provider.PhaseTimedOut:
		c.terminal(r, stTimedOut, provider.ClassTimeout, nil)
	}
}

// verify is the §3.11 gate: ResolveImage + VerifyMultiArch. The registry
// is authoritative; ErrRegistryUnavailable (or any unclassified error)
// leaves the row verifying for a later tick — never "absent".
func (c *core) verify(r *row) {
	if r.state != stVerifying {
		return
	}
	img, err := c.p.ResolveImage(c.ctx(), r.handle.Target)
	if err != nil {
		c.checkNoSecrets(err)
		if errors.Is(err, provider.ErrImageNotFound) {
			c.terminal(r, stFailed, provider.ClassInfra, err)
		}
		return
	}
	if err := provider.VerifyMultiArch(img); err != nil {
		c.terminal(r, stFailed, provider.ClassInfra, err)
		return
	}
	ref := c.p.PullRef(r.handle.Target, img)
	r.state, r.imageRef = stSucceeded, ref
	r.transitions++
}

// deliver is SendCallback → Deliver for a push provider: the backend's
// callback, authenticated with the row's token, through VerifyCallback.
// It reports whether a callback existed.
func (c *core) deliver(r *row) bool {
	if !c.push() {
		return false
	}
	req := c.b.Callback(r.handle.BuildID, r.handle.Secret)
	if req == nil {
		return false
	}
	obs, err := c.p.VerifyCallback(c.ctx(), r.handle, req)
	if err != nil {
		c.t.Fatalf("VerifyCallback with the build's own token: %v", err)
	}
	c.observe(r, obs)
	return true
}

// tick is one reconciler pass: deadlines, pending verifies, polls.
func (c *core) tick() {
	now := c.clock.Now()
	ids := make([]string, 0, len(c.rows))
	for id := range c.rows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := c.rows[id]
		if !r.state.open() {
			continue
		}
		if !r.deadline.IsZero() && !now.Before(r.deadline) {
			r.cancelCalls++
			if err := c.p.Cancel(c.ctx(), r.handle); err != nil {
				c.t.Errorf("Cancel on deadline: %v", err)
			}
			c.terminal(r, stTimedOut, provider.ClassTimeout, nil)
			continue
		}
		if r.state == stVerifying {
			c.verify(r)
			continue
		}
		if c.poll() && !now.Before(r.nextPoll) {
			c.pollRow(r, now)
		}
	}
}

func (c *core) pollRow(r *row, now time.Time) {
	r.nextPoll = now.Add(c.caps.PollInterval)
	obs, err := c.p.Status(c.ctx(), r.handle)
	switch {
	case err == nil:
		r.misses = 0
		c.observe(r, obs)
	case errors.Is(err, provider.ErrBuildNotFound):
		r.misses++
		if r.misses >= maxStatusMisses {
			c.terminal(r, stFailed, provider.ClassInfra, err)
		}
	default:
		c.checkNoSecrets(err)
	}
}

// settle drives r toward completion the way production would: the push
// callback (if any), then reconciler ticks one PollInterval apart.
func (c *core) settle(r *row) {
	c.deliver(r)
	step := c.caps.PollInterval
	if step <= 0 {
		step = time.Second
	}
	for i := 0; i < settleRounds && r.state.open(); i++ {
		c.clock.Advance(step)
		c.tick()
	}
}

// cancel is the core's Cancel: the guarded transition first, then the
// best-effort provider call.
func (c *core) cancel(r *row) {
	if !r.state.open() {
		return
	}
	c.terminal(r, stCancelled, provider.ClassCancelled, nil)
	r.cancelCalls++
	if err := c.p.Cancel(c.ctx(), r.handle); err != nil {
		c.t.Errorf("Cancel: %v", err)
	}
}

// restart is Crash → Recover: the provider instance is dropped and
// rebuilt; rows survive with only their persisted columns.
func (c *core) restart() {
	_ = c.p.Close()
	c.p = c.h.New(c.t, c.b, c.clock.Now)
	for _, r := range c.rows {
		h := r.handle
		r.handle = provider.BuildHandle{
			BuildID: h.BuildID, Ref: provider.BuildRef(string(h.Ref)), Key: h.Key,
			Target: h.Target, Secret: h.Secret, StartedAt: h.StartedAt,
		}
	}
}

// published is every image_ref the core wrote.
func (c *core) published() []string {
	var out []string
	for _, r := range c.rows {
		if r.imageRef != "" {
			out = append(out, r.imageRef)
		}
	}
	return out
}

// checkNoSecrets fails the case if err's message contains a secret.
func (c *core) checkNoSecrets(err error) {
	c.t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	for _, s := range c.secrets {
		if len(s) >= 4 && containsFold(msg, s) {
			c.t.Errorf("error string leaks a secret value: %q", redact(msg, s))
		}
	}
}
