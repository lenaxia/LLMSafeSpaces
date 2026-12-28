// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// TransitionStore is the build-completion surface (push callback,
// apply, the verify gate). Satisfied by *database.Service. Every write is
// guarded: it returns imagefactory.ErrBuildNotOpen when the build already
// left the state the action requires, with no side effect.
type TransitionStore interface {
	GetBuild(ctx context.Context, id string) (imagefactory.Build, error)
	TransitionBuildSucceeded(ctx context.Context, buildID, configID, imageRef, digest string) error
	// TransitionBuildFailed is the class-'build' failure: it also records
	// the known_failure row.
	TransitionBuildFailed(ctx context.Context, buildID, configID string, kf imagefactory.KnownFailure) error
	// ClassedFailureStore records the non-build failures; the verify gate
	// needs it on every success path (a one-arch "success" fails as infra).
	ClassedFailureStore
	// VerifyStore records the model's `verifying` state.
	VerifyStore
}

// ClassedFailureStore records a NON-build failure (infra, timeout,
// canceled): build failed + config rejected, and no known_failure row.
type ClassedFailureStore interface {
	TransitionBuildFailedClass(ctx context.Context, buildID, configID, class, failureReason, explanation string) error
}

// VerifyStore records the model's Observe(succeeded) under the verify
// gate: status stays 'dispatched', verify_pending_since = at, and
// next_poll_at = nextCheckAt so the reconciler retries the verification.
// Guarded on status = 'dispatched' AND verify_pending_since IS NULL.
type VerifyStore interface {
	MarkBuildVerifyPending(ctx context.Context, buildID string, at, nextCheckAt time.Time) error
}

// CommitStore is the save path's commit (dispatch-before-commit, 0046 #17).
type CommitStore interface {
	CreateConfigAndBuild(ctx context.Context, c *imagefactory.Config, b *imagefactory.Build) error
}

// Explainer is the LLM failure-explanation seam (handlers.NewLLMExplainer).
type Explainer interface {
	Explain(ctx context.Context, logTail string, rv imagefactory.ResolvedValues) (explanation string, attributedExtensionID string, err error)
}

// ExtensionReviewer flags an extension for admin review when the explainer
// attributes a build failure to it.
type ExtensionReviewer interface {
	SetExtensionReviewRequested(ctx context.Context, id string, v bool) error
}

// FallbackExplanation is the explanation recorded for a class-'build'
// failure when the explainer is absent or fails.
const FallbackExplanation = "this combination failed to build; contact your administrator for details"

// Fixed explanations for the non-build classes: they never reach the LLM
// and never flag an extension (design §3.5 step 5).
const (
	ExplanationInfra    = "the build failed for an infrastructure reason unrelated to this selection; save the config again to retry"
	ExplanationTimeout  = "the build did not finish before its deadline; save the config again to retry"
	ExplanationCanceled = "the build was canceled"
)

// Options wires a Service. Provider is required; every other field is
// optional (a nil store disables the path that needs it).
type Options struct {
	Provider provider.ImageFactoryProvider
	// Builds serves OnCallback and apply.
	Builds TransitionStore
	// Commits serves Start.
	Commits   CommitStore
	Explainer Explainer
	Reviewer  ExtensionReviewer
	Logger    pkginterfaces.LoggerInterface
	// CallbackURL is the configured completion endpoint handed to a push
	// provider verbatim (CallbackSpec.URL).
	CallbackURL string
	// Test seams; nil = production defaults.
	Now      func() time.Time
	NewID    func() string
	NewToken func() (string, error)
}

// Service is the build core. It is cheap to construct and holds no
// per-build state: everything it needs is on the build row.
type Service struct {
	p           provider.ImageFactoryProvider
	builds      TransitionStore
	commits     CommitStore
	explainer   Explainer
	reviewer    ExtensionReviewer
	logger      pkginterfaces.LoggerInterface
	callbackURL string
	now         func() time.Time
	newID       func() string
	newToken    func() (string, error)
}

// New builds a Service. It panics on a nil Provider (a wiring bug).
func New(o Options) *Service {
	if o.Provider == nil {
		panic("buildsvc: nil provider")
	}
	s := &Service{
		p: o.Provider, builds: o.Builds, commits: o.Commits,
		explainer: o.Explainer, reviewer: o.Reviewer, logger: o.Logger,
		callbackURL: o.CallbackURL, now: o.Now, newID: o.NewID, newToken: o.NewToken,
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.newID == nil {
		s.newID = NewUUID
	}
	if s.newToken == nil {
		s.newToken = NewCallbackToken
	}
	return s
}

// Provider returns the active provider.
func (s *Service) Provider() provider.ImageFactoryProvider { return s.p }

// Handle rebuilds a provider.BuildHandle from persisted columns only, so
// Status/VerifyCallback/Cancel work across an API restart.
func (s *Service) Handle(b imagefactory.Build) provider.BuildHandle {
	key := provider.BuildKey{Hash: b.Hash, BaseVersion: b.BaseVersion}
	return provider.BuildHandle{
		BuildID:   b.ID,
		Ref:       provider.BuildRef(b.ProviderRef),
		Key:       key,
		Target:    s.p.ImageTarget(key),
		Secret:    b.CallbackToken,
		StartedAt: b.StartedAt,
	}
}

// Stage names the step of Start or OnCallback that failed, so the HTTP
// layer can keep today's status codes and messages.
type Stage string

// Stages.
const (
	StageToken       Stage = "token"       // callback token generation (500)
	StageRender      Stage = "render"      // Dockerfile render (500)
	StageInvalid     Stage = "invalid"     // request rejected before dispatch (422)
	StageDispatch    Stage = "dispatch"    // provider Dispatch (503)
	StageConflict    Stage = "conflict"    // scoped-name conflict at commit (409)
	StageCommit      Stage = "commit"      // config+build commit (500)
	StageLoad        Stage = "load"        // build row read (404 / 500)
	StageCallback    Stage = "callback"    // provider VerifyCallback (403 / 400 / 404)
	StageSucceeded   Stage = "succeeded"   // success transition (500)
	StageFailed      Stage = "failed"      // failure transition (500)
	StageUnsupported Stage = "unsupported" // completion path not offered (404)
)

// Error is a Start / OnCallback failure tagged with its Stage.
type Error struct {
	Stage Stage
	Err   error
}

func (e *Error) Error() string { return "buildsvc: " + string(e.Stage) + ": " + e.Err.Error() }

// Unwrap exposes the cause (a *provider.Error, a store error, …).
func (e *Error) Unwrap() error { return e.Err }

func stageErr(s Stage, err error) error { return &Error{Stage: s, Err: err} }

// StageOf returns err's Stage, or "" when err is not a *Error.
func StageOf(err error) Stage {
	var e *Error
	if errors.As(err, &e) {
		return e.Stage
	}
	return ""
}

// NewCallbackToken produces a 32-byte hex per-build callback token
// (design/0046 #18), compared in constant time by the push provider.
func NewCallbackToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// NewUUID generates a UUID v4 string: one BuildID per dispatch attempt,
// the provider's idempotency key.
func NewUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
