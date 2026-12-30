// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package providertest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// ── helpers ────────────────────────────────────────────────────────────

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func redact(msg, secret string) string {
	return strings.ReplaceAll(msg, secret, "[REDACTED]")
}

// failureLog is a build log larger than the tail cap whose last line is
// the actionable error.
const failureLogEnd = "E: Unable to locate package does-not-exist-arm64"

func failureLog() string {
	return strings.Repeat("#12 [linux/arm64 3/7] RUN apt-get install -y …\n", 600) + failureLogEnd
}

func wantState(t *testing.T, r *row, want coreState) {
	t.Helper()
	if r.state != want {
		t.Fatalf("build %s: core state %q, want %q (reason: %v, obs: %+v)", r.handle.BuildID, r.state, want, r.reason, r.obs)
	}
}

// wantNotPublished asserts the model's CancelledNeverPublishes /
// PublishedIsMultiArch consequence: no image_ref, at most one transition.
func wantNotPublished(t *testing.T, r *row) {
	t.Helper()
	if r.imageRef != "" {
		t.Fatalf("build %s in state %q published image_ref %q", r.handle.BuildID, r.state, r.imageRef)
	}
	if r.transitions > 1 {
		t.Fatalf("build %s: %d terminal transitions, want ≤ 1", r.handle.BuildID, r.transitions)
	}
}

func wantKind(t *testing.T, what string, err, kind error) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("%s: err = %v, want %v", what, err, kind)
	}
}

// wantProviderError asserts err is a *provider.Error naming this provider.
func wantProviderError(t *testing.T, c *core, what string, err error) {
	t.Helper()
	var pe *provider.Error
	if !errors.As(err, &pe) {
		t.Fatalf("%s: %T %v is not a *provider.Error", what, err, err)
	}
	if pe.Provider != c.p.Name() {
		t.Fatalf("%s: Error.Provider = %q, want %q", what, pe.Provider, c.p.Name())
	}
	c.checkNoSecrets(err)
}

// parsePullRef splits "repo:tag" or "repo:tag@digest".
func parsePullRef(ref string) (repo, tag, digest string, ok bool) {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref, digest = ref[:i], ref[i+1:]
	}
	i := strings.LastIndex(ref, ":")
	if i <= 0 || strings.Contains(ref[i+1:], "/") {
		return "", "", "", false
	}
	return ref[:i], ref[i+1:], digest, true
}

func requiredPresent(t *testing.T, img provider.ResolvedImage) {
	t.Helper()
	for _, p := range provider.RequiredPlatforms {
		if img.Platforms[p] == "" {
			t.Fatalf("the provider's own successful build lacks %s: resolved %+v (a provider must build every RequiredPlatforms entry and push one index)", p, img)
		}
	}
}

// ── §3.9 cases ─────────────────────────────────────────────────────────

func caseHappyPath(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	if c.poll() && r.handle.Ref == "" {
		t.Fatal("a Poll provider returned an empty BuildRef: Status could never find the build")
	}
	digest := digestOf("happy " + r.handle.BuildID)
	c.b.Complete(r.handle.BuildID, digest)
	c.settle(r)

	wantState(t, r, stSucceeded)
	if r.obs.Phase != provider.PhaseSucceeded || r.obs.Digest == "" {
		t.Fatalf("success observation %+v: want PhaseSucceeded with a digest", r.obs)
	}
	img, err := c.p.ResolveImage(c.ctx(), c.p.ImageTarget(r.handle.Key))
	if err != nil {
		t.Fatalf("ResolveImage after success: %v", err)
	}
	if img.Digest != r.obs.Digest {
		t.Fatalf("registry digest %q != observed digest %q", img.Digest, r.obs.Digest)
	}
	if r.imageRef != c.p.PullRef(r.handle.Target, img) {
		t.Fatalf("image_ref %q != PullRef", r.imageRef)
	}
	if !strings.Contains(r.imageRef, "/") {
		t.Fatalf("PullRef %q has no '/' (runtime_resolver rejects it)", r.imageRef)
	}
	repo, tag, pinned, ok := parsePullRef(r.imageRef)
	if !ok || repo != r.handle.Target.Repository || tag != r.handle.Target.Tag {
		t.Fatalf("PullRef %q does not parse as %s", r.imageRef, r.handle.Target)
	}
	if pinned != "" && pinned != img.Digest {
		t.Fatalf("PullRef pins %q, registry index digest is %q", pinned, img.Digest)
	}
	if r.transitions != 1 {
		t.Fatalf("%d terminal transitions, want 1", r.transitions)
	}

	k := r.handle.Key
	if a, b := c.p.ImageTarget(k), c.p.ImageTarget(provider.BuildKey{Hash: k.Hash, BaseVersion: k.BaseVersion}); a != b {
		t.Fatalf("ImageTarget is not deterministic: %v vs %v", a, b)
	}
	if other := c.p.ImageTarget(c.newKey()); other == r.handle.Target {
		t.Fatalf("distinct content keys share target %v", other)
	}
	if !strings.Contains(r.handle.Target.Repository, "/") || r.handle.Target.Tag == "" {
		t.Fatalf("ImageTarget %+v: want a repository with a host/path and a tag", r.handle.Target)
	}
}

func caseBackendFails(t *testing.T, h Harness) {
	for _, class := range []provider.FailureClass{provider.ClassBuild, provider.ClassInfra} {
		t.Run(string(class), func(t *testing.T) {
			c := newCore(t, h)
			r := c.mustStart()
			c.b.Fail(r.handle.BuildID, class, failureLog())
			c.settle(r)
			wantState(t, r, stFailed)
			wantNotPublished(t, r)
			if r.class != class || r.obs.Class != class || r.obs.Phase != provider.PhaseFailed {
				t.Fatalf("observation %+v / row class %q: want PhaseFailed, class %q", r.obs, r.class, class)
			}
			if r.obs.LogTail == "" || len(r.obs.LogTail) > provider.MaxLogTail {
				t.Fatalf("LogTail length %d: want 1..%d", len(r.obs.LogTail), provider.MaxLogTail)
			}
			if !strings.Contains(r.obs.LogTail, failureLogEnd) {
				t.Fatalf("LogTail lost the log's last line %q (truncate from the head, keep the tail)", failureLogEnd)
			}
		})
	}
}

// baselineCancelStops cancels a fresh hung build before anything else
// happens and returns the backend stops that produced: the provider's own
// answer to "does Cancel reach the backend for a live build?". A provider
// whose BuildRef carries no backend id (github-runner's "0":
// workflow_dispatch returns no run id) stops nothing; one with a real id
// stops exactly that build.
func baselineCancelStops(t *testing.T, c *core) []string {
	t.Helper()
	r := c.mustStart()
	c.b.Hang(r.handle.BuildID)
	before := len(c.b.Stops())
	c.cancel(r)
	stops := c.b.Stops()[before:]
	if len(stops) > 1 || (len(stops) == 1 && stops[0] != r.handle.BuildID) {
		t.Fatalf("Cancel of one live build stopped %v, want at most [%s]", stops, r.handle.BuildID)
	}
	if r.handle.Ref == "" && len(stops) != 0 {
		t.Fatalf("Cancel with an empty Ref reached the backend: %v", stops)
	}
	return stops
}

// wantStopsLikeBaseline asserts a later Cancel of build id (after a
// deadline or a restart) reaches the backend exactly as the baseline did.
func wantStopsLikeBaseline(t *testing.T, what string, baseline, got []string, id string) {
	t.Helper()
	if len(baseline) == 0 {
		if len(got) != 0 {
			t.Fatalf("%s: backend stops %v, but a direct Cancel of a live build stops nothing for this provider", what, got)
		}
		return
	}
	if len(got) != 1 || got[0] != id {
		t.Fatalf("%s: backend stops %v, want exactly [%s]", what, got, id)
	}
}

func caseHangThenDeadline(t *testing.T, h Harness) {
	c := newCore(t, h)
	if c.caps.MaxBuildDuration == 0 {
		t.Skip("MaxBuildDuration = 0: the core enforces no deadline (push-only: see TestTrace_PushNoDeadlineStaysOpen)")
	}
	baseline := baselineCancelStops(t, c)
	r := c.mustStart()
	c.b.Hang(r.handle.BuildID)
	stopsBefore := len(c.b.Stops())

	c.clock.Advance(c.caps.MaxBuildDuration - time.Second)
	c.deliver(r)
	c.tick()
	wantState(t, r, stDispatched)

	c.clock.Advance(2 * time.Second)
	c.tick()
	wantState(t, r, stTimedOut)
	wantNotPublished(t, r)
	if r.class != provider.ClassTimeout || r.cancelCalls != 1 {
		t.Fatalf("class %q, Cancel calls %d: want timeout and exactly one Cancel", r.class, r.cancelCalls)
	}
	c.clock.Advance(time.Hour)
	c.tick()
	if r.cancelCalls != 1 {
		t.Fatalf("Cancel called again after timing out (%d calls)", r.cancelCalls)
	}
	wantStopsLikeBaseline(t, "after the deadline", baseline, c.b.Stops()[stopsBefore:], r.handle.BuildID)
}

func casePushNoDeadlineStaysOpen(t *testing.T, h Harness) {
	c := newCore(t, h)
	if c.poll() || c.caps.MaxBuildDuration > 0 {
		t.Skip("only a push-only provider with MaxBuildDuration = 0 has the NEG_PushNoDeadline gap")
	}
	// Documents the gap (model: NEG_PushNoDeadline): without a deadline a
	// hung push-only build is never terminated by the core.
	r := c.mustStart()
	c.b.Hang(r.handle.BuildID)
	for i := 0; i < 5; i++ {
		c.clock.Advance(24 * time.Hour)
		c.tick()
	}
	wantState(t, r, stDispatched)
	if r.cancelCalls != 0 {
		t.Fatalf("core canceled a build with no deadline")
	}
}

func caseCancelWhileRunning(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	c.b.Hang(r.handle.BuildID)
	c.cancel(r)
	wantState(t, r, stCancelled)
	wantNotPublished(t, r)
	if c.poll() && r.handle.Ref != "" {
		obs, err := c.p.Status(c.ctx(), r.handle)
		if err != nil || obs.Phase != provider.PhaseCancelled {
			t.Fatalf("Status after Cancel = %+v, %v: want PhaseCancelled", obs, err)
		}
	}

	{ // terminal build
		done := c.mustStart()
		c.b.Complete(done.handle.BuildID, digestOf(done.handle.BuildID))
		c.settle(done)
		wantState(t, done, stSucceeded)
		if err := c.p.Cancel(c.ctx(), done.handle); err != nil {
			t.Fatalf("Cancel on a terminal build: %v", err)
		}
		c.cancel(done)
		wantState(t, done, stSucceeded)
	}
	{ // unknown ref
		hd := provider.BuildHandle{BuildID: "00000000-0000-4000-8000-999999999999", Ref: "no-such-build", Target: r.handle.Target}
		if err := c.p.Cancel(c.ctx(), hd); err != nil {
			t.Fatalf("Cancel on an unknown ref: %v", err)
		}
	}
	{ // empty ref makes no backend call
		before := len(c.b.Stops())
		hd := provider.BuildHandle{BuildID: "00000000-0000-4000-8000-999999999998", Target: r.handle.Target}
		if err := c.p.Cancel(c.ctx(), hd); err != nil {
			t.Fatalf("Cancel with an empty ref: %v", err)
		}
		if after := len(c.b.Stops()); after != before {
			t.Fatalf("Cancel with an empty ref reached the backend (%d → %d stops)", before, after)
		}
	}
}

func caseDuplicateDispatch(t *testing.T, h Harness) {
	c := newCore(t, h)
	req := c.request(c.newKey())
	r1, err1 := c.p.Dispatch(c.ctx(), req)
	r2, err2 := c.p.Dispatch(c.ctx(), req)
	if err1 != nil || err2 != nil {
		t.Fatalf("Dispatch twice: %v / %v", err1, err2)
	}
	starts := c.b.StartCount(req.BuildID)
	if c.caps.Idempotency == provider.IdempotencyStrict {
		if r1.Ref != r2.Ref || starts != 1 {
			t.Fatalf("Strict: refs %q/%q, %d backend builds: want the same ref and 1 build", r1.Ref, r2.Ref, starts)
		}
		changed := req
		changed.Dockerfile += "RUN echo changed\n"
		_, err := c.p.Dispatch(c.ctx(), changed)
		wantKind(t, "Strict re-dispatch with changed params", err, provider.ErrConflict)
		wantProviderError(t, c, "ErrConflict", err)
		if n := c.b.StartCount(req.BuildID); n != 1 {
			t.Fatalf("a conflicting re-dispatch started a backend build (%d)", n)
		}
	} else if starts < 1 || starts > 2 {
		t.Fatalf("OutcomeOnly: %d backend builds, want 1..2", starts)
	}

	// Exactly one terminal transition, however many completions arrive.
	r := c.commit(req, r1)
	c.b.Complete(req.BuildID, digestOf(req.BuildID))
	c.settle(r)
	c.settle(r)
	c.deliver(r)
	wantState(t, r, stSucceeded)
	if r.transitions != 1 {
		t.Fatalf("%d terminal transitions, want exactly 1", r.transitions)
	}
}

func caseLostCompletion(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
	c.b.DropCompletion(r.handle.BuildID)
	if c.push() && c.b.Callback(r.handle.BuildID, r.handle.Secret) != nil {
		t.Fatal("DropCompletion did not lose the callback")
	}
	if c.poll() {
		c.settle(r)
		wantState(t, r, stSucceeded) // recovered by the next Status
		return
	}
	// Push-only: only the deadline ends it.
	c.settle(r)
	wantState(t, r, stDispatched)
	if c.caps.MaxBuildDuration == 0 {
		c.clock.Advance(1000 * time.Hour)
		c.tick()
		wantState(t, r, stDispatched) // documented gap (NEG_PushNoDeadline)
		return
	}
	c.clock.Advance(c.caps.MaxBuildDuration)
	c.tick()
	wantState(t, r, stTimedOut)
	wantNotPublished(t, r)
}

func caseRegistryDownDuringVerify(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
	for _, st := range []RegistryState{RegistryUnavailableAuth, RegistryUnavailable5xx} {
		c.b.SetRegistry(st)
		_, err := c.p.ResolveImage(c.ctx(), r.handle.Target)
		wantKind(t, "ResolveImage with the registry unavailable", err, provider.ErrRegistryUnavailable)
		if errors.Is(err, provider.ErrImageNotFound) {
			t.Fatalf("an unavailable registry was reported as not-found: %v", err)
		}
		wantProviderError(t, c, "ResolveImage unavailable", err)
	}
	c.settle(r)
	wantState(t, r, stVerifying) // dispatched + verify_pending_since
	wantNotPublished(t, r)
	c.clock.Advance(time.Minute)
	c.tick()
	wantState(t, r, stVerifying)

	c.b.SetRegistry(RegistryOK)
	c.tick()
	wantState(t, r, stSucceeded)

	{ // not found is distinct and fails infra
		r := c.mustStart()
		c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
		c.b.SetRegistry(RegistryNotFound)
		_, err := c.p.ResolveImage(c.ctx(), r.handle.Target)
		wantKind(t, "ResolveImage with the tag absent", err, provider.ErrImageNotFound)
		if errors.Is(err, provider.ErrRegistryUnavailable) {
			t.Fatalf("not-found was reported as unavailable: %v", err)
		}
		wantProviderError(t, c, "ResolveImage not found", err)
		c.settle(r)
		c.b.SetRegistry(RegistryOK)
		wantState(t, r, stFailed)
		wantNotPublished(t, r)
		if r.class != provider.ClassInfra {
			t.Fatalf("class %q, want infra (built but not in registry)", r.class)
		}
	}
}

func caseOneArchSuccessRejected(t *testing.T, h Harness) {
	// The provider's own success must be a complete index. A provider
	// that builds or pushes one arch fails here.
	t.Run("provider build is multi-arch", func(t *testing.T) {
		c := newCore(t, h)
		r := c.mustStart()
		c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
		img, err := c.p.ResolveImage(c.ctx(), r.handle.Target)
		if err != nil {
			t.Fatalf("ResolveImage after Complete: %v", err)
		}
		if !provider.IsIndexMediaType(img.MediaType) {
			t.Fatalf("the provider's own build pushed %q, not an index", img.MediaType)
		}
		requiredPresent(t, img)
		if err := provider.VerifyMultiArch(img); err != nil {
			t.Fatalf("the provider's own successful build violates the multi-arch contract: %v", err)
		}
		c.settle(r)
		wantState(t, r, stSucceeded)
	})

	// The core gate: a lying backend's "success" is never published.
	partial := []struct {
		name     string
		script   func(b FakeBackend, id, d string)
		wantKind error
	}{
		{"amd64 only", func(b FakeBackend, id, d string) { b.PushOnly(id, d, "linux/amd64") }, provider.ErrIncompleteImage},
		{"arm64 only", func(b FakeBackend, id, d string) { b.PushOnly(id, d, "linux/arm64") }, provider.ErrIncompleteImage},
		{"plain manifest", func(b FakeBackend, id, d string) { b.PushSingleManifest(id, d) }, provider.ErrIncompleteImage},
		{"missing arm64 child", func(b FakeBackend, id, d string) { b.PushMissingChild(id, d, "linux/arm64") }, provider.ErrIncompleteImage},
		{"missing amd64 child", func(b FakeBackend, id, d string) { b.PushMissingChild(id, d, "linux/amd64") }, provider.ErrIncompleteImage},
		{"nothing pushed", func(b FakeBackend, id, d string) { b.PushOnly(id, d) }, provider.ErrImageNotFound},
	}
	for _, tc := range partial {
		t.Run(tc.name, func(t *testing.T) {
			c := newCore(t, h)
			r := c.mustStart()
			tc.script(c.b, r.handle.BuildID, digestOf(r.handle.BuildID))
			c.settle(r)
			wantState(t, r, stFailed)
			wantNotPublished(t, r)
			if r.class != provider.ClassInfra {
				t.Fatalf("class %q: a missing arch is the provider's fault (infra), never build", r.class)
			}
			wantKind(t, "verify reason", r.reason, tc.wantKind)
			if len(c.published()) != 0 {
				t.Fatalf("published %v", c.published())
			}
		})
	}
}

func caseMultiArchAttestations(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	c.b.CompleteWithAttestations(r.handle.BuildID, digestOf(r.handle.BuildID))
	img, err := c.p.ResolveImage(c.ctx(), r.handle.Target)
	if err != nil {
		t.Fatalf("ResolveImage: %v", err)
	}
	requiredPresent(t, img)
	if len(img.Platforms) != len(provider.RequiredPlatforms) {
		t.Fatalf("Platforms = %v: attestation entries must be excluded", img.Platforms)
	}
	if _, ok := img.Platforms[provider.AttestationPlatform]; ok {
		t.Fatalf("Platforms contains %s", provider.AttestationPlatform)
	}
	c.settle(r)
	wantState(t, r, stSucceeded)
}

func caseMultiArchCapability(t *testing.T, h Harness) {
	c := newCore(t, h)
	have := map[string]bool{}
	for _, a := range c.caps.Architectures {
		have[a] = true
	}
	for _, want := range provider.RequiredPlatforms {
		if !have[want] {
			t.Fatalf("Capabilities().Architectures = %v lacks %s", c.caps.Architectures, want)
		}
	}
	c.mustStart()
	for _, req := range c.reqs {
		if strings.Join(req.Architectures, ",") != strings.Join(provider.RequiredPlatforms, ",") {
			t.Fatalf("Dispatch received Architectures %v, want exactly %v", req.Architectures, provider.RequiredPlatforms)
		}
	}
}

func caseCancelThenLateSuccess(t *testing.T, h Harness) {
	t.Run("success lands, then cancel, then completion delivered", func(t *testing.T) {
		c := newCore(t, h)
		r := c.mustStart()
		c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
		c.cancel(r)
		c.settle(r)
		c.deliver(r)
		wantState(t, r, stCancelled)
		wantNotPublished(t, r)
	})
	t.Run("cancel returns, then the backend reports success", func(t *testing.T) {
		c := newCore(t, h)
		r := c.mustStart()
		c.b.Hang(r.handle.BuildID)
		c.cancel(r)
		c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
		c.settle(r)
		c.deliver(r)
		wantState(t, r, stCancelled)
		wantNotPublished(t, r)
	})
}

func caseRestartMidBuild(t *testing.T, h Harness) {
	c := newCore(t, h)
	baseline := baselineCancelStops(t, c)
	done := c.mustStart()
	canceled := c.mustStart()
	c.b.Hang(canceled.handle.BuildID)
	c.restart()

	c.b.Complete(done.handle.BuildID, digestOf(done.handle.BuildID))
	c.settle(done)
	wantState(t, done, stSucceeded)

	stopsBefore := len(c.b.Stops())
	c.cancel(canceled)
	wantState(t, canceled, stCancelled)
	wantStopsLikeBaseline(t, "Cancel after restart", baseline, c.b.Stops()[stopsBefore:], canceled.handle.BuildID)
}

func caseCrashBetweenDispatchAndCommit(t *testing.T, h Harness) {
	c := newCore(t, h)
	req := c.request(c.newKey())
	if _, err := c.dispatch(req); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	c.restart() // the save request dies before Commit: no row
	if n := c.b.StartCount(req.BuildID); n != 1 {
		t.Fatalf("orphan run: %d backend builds, want 1", n)
	}
	c.b.Complete(req.BuildID, digestOf(req.BuildID))
	for i := 0; i < settleRounds; i++ {
		c.clock.Advance(time.Minute)
		c.tick()
	}
	if _, ok := c.rows[req.BuildID]; ok || len(c.published()) != 0 {
		t.Fatalf("an abandoned dispatch was committed or published: %v", c.published())
	}
}

func caseDispatchErrorAbandons(t *testing.T, h Harness) {
	for _, kind := range []error{provider.ErrTransient, provider.ErrQuotaExceeded, provider.ErrUnauthorized} {
		t.Run(kind.Error(), func(t *testing.T) {
			c := newCore(t, h)
			c.b.SetDispatchError(kind)
			req := c.request(c.newKey())
			_, err := c.p.Dispatch(c.ctx(), req)
			wantKind(t, "Dispatch", err, kind)
			wantProviderError(t, c, "Dispatch", err)

			r, err := c.start()
			wantKind(t, "core start", err, kind)
			if r != nil || len(c.rows) != 0 {
				t.Fatalf("a failed dispatch committed a row")
			}
			for _, sent := range c.reqs {
				if n := c.b.StartCount(sent.BuildID); n != 0 {
					t.Fatalf("a rejected Dispatch started %d backend builds", n)
				}
			}
			c.b.SetDispatchError(nil)
			if _, err := c.start(); err != nil {
				t.Fatalf("Dispatch after clearing the error: %v", err)
			}
		})
	}
}

func caseReplayAfterTerminal(t *testing.T, h Harness) {
	c := newCore(t, h)
	if !c.push() {
		t.Skip("push auth applies to push providers only")
	}
	r := c.mustStart()
	other := c.mustStart()
	c.b.Complete(r.handle.BuildID, digestOf(r.handle.BuildID))
	for name, tok := range map[string]string{"wrong": "not-the-token", "empty": "", "other build's": other.handle.Secret} {
		req := c.b.Callback(r.handle.BuildID, tok)
		if req == nil {
			t.Fatal("no callback after Complete")
		}
		_, err := c.p.VerifyCallback(c.ctx(), r.handle, req)
		wantKind(t, name+" token", err, provider.ErrCallbackRejected)
		wantProviderError(t, c, name+" token", err)
	}
	wantState(t, r, stDispatched)

	c.settle(r)
	wantState(t, r, stSucceeded)
	ref := r.imageRef
	for i := 0; i < 3; i++ {
		if !c.deliver(r) {
			t.Fatal("the replayed callback vanished")
		}
	}
	if r.transitions != 1 || r.imageRef != ref {
		t.Fatalf("replay after terminal: %d transitions, image_ref %q → %q", r.transitions, ref, r.imageRef)
	}
}

func caseUnsupportedPaths(t *testing.T, h Harness) {
	c := newCore(t, h)
	r := c.mustStart()
	if !c.poll() {
		_, err := c.p.Status(c.ctx(), r.handle)
		wantKind(t, "Status on a push-only provider", err, provider.ErrUnsupported)
	}
	if !c.push() {
		req, err := http.NewRequestWithContext(c.ctx(), http.MethodPost, "https://api.example.invalid/callback", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.p.VerifyCallback(c.ctx(), r.handle, req)
		wantKind(t, "VerifyCallback on a poll-only provider", err, provider.ErrUnsupported)
	}
	if c.poll() && c.push() {
		t.Log("provider offers both completion paths; nothing is unsupported")
	}
}

// dialGuard is an http.RoundTripper that records any use: Factory must
// not do network I/O.
type dialGuard struct {
	mu    sync.Mutex
	calls []string
}

func (g *dialGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Redacted())
	g.mu.Unlock()
	return nil, &url.Error{Op: r.Method, URL: r.URL.Redacted(), Err: errors.New("providertest: network I/O during Factory")}
}

type recordingEnv struct {
	mu    sync.Mutex
	env   map[string]string
	asked []string
}

func (e *recordingEnv) Getenv(k string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked = append(e.asked, k)
	return e.env[k]
}

func factoryDeps(h Harness) (provider.Deps, *dialGuard, *recordingEnv) {
	g := &dialGuard{}
	env := &recordingEnv{env: h.Env}
	return provider.Deps{
		HTTPClient: &http.Client{Transport: g},
		Getenv:     env.Getenv,
		Now:        newClock().Now,
	}, g, env
}

func copyConfig(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func caseConfig(t *testing.T, h Harness) {
	secrets := func(err error) {
		t.Helper()
		for _, s := range h.Env {
			if len(s) >= 4 && err != nil && containsFold(err.Error(), s) {
				t.Errorf("config error leaks a secret: %q", redact(err.Error(), s))
			}
		}
	}
	deps, guard, _ := factoryDeps(h)
	p, err := h.Factory(deps, copyConfig(h.Config))
	if err != nil {
		t.Fatalf("Factory with the valid config: %v", err)
	}
	if p.Name() != h.Meta.Name {
		t.Fatalf("Factory built %q, registered as %q", p.Name(), h.Meta.Name)
	}
	_ = p.Close()
	if len(guard.calls) > 0 {
		t.Fatalf("Factory performed network I/O: %v (networked checks belong in Probe)", guard.calls)
	}

	for _, key := range h.RequiredConfig {
		t.Run("missing "+key, func(t *testing.T) {
			raw := copyConfig(h.Config)
			if _, ok := raw[key]; !ok {
				t.Fatalf("harness: RequiredConfig key %q is not in Config", key)
			}
			delete(raw, key)
			deps, _, _ := factoryDeps(h)
			_, err := h.Factory(deps, raw)
			wantKind(t, "Factory without "+key, err, provider.ErrConfig)
			secrets(err)
		})
	}
	t.Run("unknown key", func(t *testing.T) {
		raw := copyConfig(h.Config)
		raw["providertestUnknownKey"] = "x"
		deps, _, _ := factoryDeps(h)
		_, err := h.Factory(deps, raw)
		wantKind(t, "Factory with an unknown key", err, provider.ErrConfig)
		secrets(err)
	})
	for _, name := range h.Meta.SecretEnv {
		t.Run("missing secret "+name, func(t *testing.T) {
			hh := h
			hh.Env = map[string]string{}
			for k, v := range h.Env {
				if k != name {
					hh.Env[k] = v
				}
			}
			deps, _, _ := factoryDeps(hh)
			p, err := h.Factory(deps, copyConfig(h.Config))
			if err != nil {
				wantKind(t, "Factory without secret "+name, err, provider.ErrConfig)
				secrets(err)
				return
			}
			_ = p.Close() // an optional secret is fine; only the error kind is pinned
		})
	}
}

func caseIsolation(t *testing.T, h Harness) {
	deps, _, env := factoryDeps(h)
	p, err := h.Factory(deps, copyConfig(h.Config))
	if err != nil {
		t.Fatalf("Factory: %v", err)
	}
	_ = p.Close()
	declared := map[string]bool{}
	for _, n := range h.Meta.SecretEnv {
		declared[n] = true
	}
	for _, k := range env.asked {
		if !declared[k] {
			t.Errorf("Factory read env %q, which is not in Meta.SecretEnv %v", k, h.Meta.SecretEnv)
		}
	}
	for _, n := range h.Meta.SecretEnv {
		if _, ok := h.Env[n]; !ok {
			t.Errorf("harness: Env has no value for declared SecretEnv %q", n)
		}
	}
}
