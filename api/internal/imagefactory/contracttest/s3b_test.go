// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/githubrunner"
)

// Story S3b acceptance, end to end: buildsvc + the real github-runner
// provider + a scripted GitHub/ghcr over HTTP.

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

// S3b criterion 2 (golden): the workflow_dispatch body the core sends
// through github-runner asks for linux/amd64,linux/arm64. buildsvc.Start
// takes no architectures at all — the stored platform config cannot reach
// the payload (the handler-level test pins that an amd64-only stored
// config still dispatches both).
func TestGolden_DispatchPayloadAlwaysBothPlatforms(t *testing.T) {
	r := newRig(t)
	r.start(t)
	got := r.w.lastDispatch()
	if got == nil {
		t.Fatal("no workflow_dispatch was sent")
	}
	path := filepath.Join("testdata", "dispatch_body.golden.json")
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // fixed test fixture path
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("workflow_dispatch body drifted from the golden:\n got: %s\nwant: %s", got, want)
	}
	var payload struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal(got, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Inputs["architectures"] != "linux/amd64,linux/arm64" {
		t.Fatalf("architectures input = %q, want linux/amd64,linux/arm64", payload.Inputs["architectures"])
	}
}

// S3b criterion 1: a github-runner "succeeded" callback for a tag whose
// ghcr index lacks arm64 leaves the build failed/infra, image_ref NULL,
// and no known_failure row.
func TestGitHubRunner_SucceededCallbackIndexLacksArm64_FailsInfra(t *testing.T) {
	r := newRig(t)
	b := r.start(t)
	r.w.pushIndex(r.tag(b), "sha256:amd64-only-index", "linux/amd64")

	if err := r.svc.OnCallback(context.Background(), b.ID, r.callback(t, b, "succeeded", "sha256:amd64-only-index")); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := r.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != string(provider.ClassInfra) {
		t.Fatalf("build = %q/%q, want failed/infra", got.Status, got.FailureClass)
	}
	if got.ImageRef != "" || got.Digest != "" {
		t.Fatalf("image_ref = %q digest = %q: must stay NULL", got.ImageRef, got.Digest)
	}
	if r.store.kf != 0 || r.expl.calls != 0 {
		t.Fatalf("known_failure writes = %d, explainer calls = %d: want 0/0", r.store.kf, r.expl.calls)
	}
	if !strings.Contains(got.FailureReason, "missing linux/arm64") || got.Explanation != buildsvc.ExplanationIncompleteImage {
		t.Fatalf("failure_reason = %q explanation = %q", got.FailureReason, got.Explanation)
	}
	if r.store.configs[got.ConfigID] != imagefactory.StatusRejected {
		t.Fatalf("config = %q, want rejected", r.store.configs[got.ConfigID])
	}
}

// The complete index (plus the control: the same flow publishes).
func TestGitHubRunner_SucceededCallbackCompleteIndex_Publishes(t *testing.T) {
	r := newRig(t)
	b := r.start(t)
	r.w.pushIndex(r.tag(b), "sha256:full-index", "linux/amd64", "linux/arm64")
	if err := r.svc.OnCallback(context.Background(), b.ID, r.callback(t, b, "succeeded", "sha256:full-index")); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := r.store.build(b.ID)
	want := r.w.imageRepo() + ":" + r.tag(b)
	if got.Status != imagefactory.BuildSucceeded || got.ImageRef != want || got.Digest != "sha256:full-index" {
		t.Fatalf("build = %q ref %q digest %q, want succeeded %q", got.Status, got.ImageRef, got.Digest, want)
	}
}

// S3b criterion 3: a ghcr outage during verify leaves the row dispatched
// with verify_pending_since set; it succeeds on a later reconciler tick
// once ghcr returns.
func TestGitHubRunner_RegistryOutageDuringVerify_SucceedsOnLaterTick(t *testing.T) {
	r := newRig(t)
	b := r.start(t)
	r.w.pushIndex(r.tag(b), "sha256:full-index", "linux/amd64", "linux/arm64")
	r.w.setDown(true)
	if !r.rec.Active() {
		t.Fatal("the reconciler must be active for github-runner (45m deadline) — it retries pending verifications")
	}
	observed := r.clock.Now()
	if err := r.svc.OnCallback(context.Background(), b.ID, r.callback(t, b, "succeeded", "sha256:full-index")); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	assertPending(t, r, b.ID, observed)
	for i := 0; i < 4; i++ {
		r.clock.Advance(r.rec.Interval())
		if err := r.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		assertPending(t, r, b.ID, observed)
	}
	r.w.setDown(false)
	r.clock.Advance(r.rec.Interval())
	if err := r.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got := r.store.build(b.ID)
	if got.Status != imagefactory.BuildSucceeded || got.ImageRef != r.w.imageRepo()+":"+r.tag(b) || got.VerifyPendingSince != nil {
		t.Fatalf("after ghcr recovered: %q ref %q pending %v", got.Status, got.ImageRef, got.VerifyPendingSince)
	}
}

// …and times out at 45m if ghcr never returns. github-runner has no run
// id (workflow_dispatch returns none), so the deadline's Cancel makes no
// GitHub call.
func TestGitHubRunner_RegistryNeverReturns_TimesOutAt45m(t *testing.T) {
	r := newRig(t)
	start := r.clock.Now()
	b := r.start(t)
	if b.DeadlineAt == nil || !b.DeadlineAt.Equal(start.Add(githubrunner.MaxBuildDuration)) || githubrunner.MaxBuildDuration != 45*time.Minute {
		t.Fatalf("deadline_at = %v, want start + 45m", b.DeadlineAt)
	}
	r.w.pushIndex(r.tag(b), "sha256:full-index", "linux/amd64", "linux/arm64")
	r.w.setDown(true)
	if err := r.svc.OnCallback(context.Background(), b.ID, r.callback(t, b, "succeeded", "sha256:full-index")); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	deadline := start.Add(45 * time.Minute)
	for r.clock.Now().Add(r.rec.Interval()).Before(deadline) {
		r.clock.Advance(r.rec.Interval())
		if err := r.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		assertPending(t, r, b.ID, start)
	}
	r.clock.Advance(deadline.Sub(r.clock.Now()))
	if err := r.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got := r.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != string(provider.ClassTimeout) || got.ImageRef != "" {
		t.Fatalf("at 45m: %q/%q ref %q, want failed/timeout and nothing published", got.Status, got.FailureClass, got.ImageRef)
	}
	if r.w.cancels != 0 || r.store.kf != 0 {
		t.Fatalf("GitHub cancels = %d (no run id: none expected), known failures = %d", r.w.cancels, r.store.kf)
	}
}

func assertPending(t *testing.T, r *rig, id string, since time.Time) {
	t.Helper()
	got := r.store.build(id)
	if got.Status != imagefactory.BuildDispatched || got.VerifyPendingSince == nil || !got.VerifyPendingSince.Equal(since) {
		t.Fatalf("build = %q verify_pending_since = %v, want dispatched + %v", got.Status, got.VerifyPendingSince, since)
	}
	if got.ImageRef != "" {
		t.Fatalf("published while verifying: %q", got.ImageRef)
	}
}
