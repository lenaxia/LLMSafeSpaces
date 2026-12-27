// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"context"
	"net/http"
	"time"
	"unicode/utf8"
)

// ImageFactoryProvider owns everything provider-specific end to end: build
// dispatch, completion, cancel, logs, AND the registry (target naming,
// read auth, existence/digest, the pull ref). The core never sees a
// GitHub/AWS concept.
type ImageFactoryProvider interface {
	// Name is the registered provider name (lowercase-hyphenated).
	Name() string
	// Capabilities is static for the life of the instance.
	Capabilities() Capabilities

	// ── build side ───────────────────────────────────────────────

	// Dispatch starts exactly one build for req.BuildID. It MUST NOT
	// block on build completion and returns quickly with an opaque,
	// persistable BuildRef. Under IdempotencyStrict a repeated Dispatch
	// with the same BuildID returns the same Ref and starts no second
	// backend build; the same BuildID with different parameters returns
	// ErrConflict.
	Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error)

	// Status is the PULL completion path. Providers whose Completion
	// mode excludes CompletionPoll return ErrUnsupported.
	Status(ctx context.Context, b BuildHandle) (Observation, error)

	// VerifyCallback is the PUSH completion path. The core routes the
	// raw inbound request here; the provider authenticates it (token,
	// signature) and decodes it. Providers without CompletionPush return
	// ErrUnsupported (the core then 404s the route). A bad or missing
	// credential returns ErrCallbackRejected.
	VerifyCallback(ctx context.Context, b BuildHandle, r *http.Request) (Observation, error)

	// Cancel is idempotent and best-effort: canceling a terminal or
	// unknown build returns nil, and an empty Ref is a no-op that makes
	// no backend call.
	Cancel(ctx context.Context, b BuildHandle) error

	// ── registry side ────────────────────────────────────────────

	// ImageTarget is pure: the repository + tag this provider pushes a
	// given content address to. Equal keys give equal targets.
	ImageTarget(key BuildKey) ImageTarget

	// ResolveImage reads the tag's INDEX with the provider's own
	// registry-read credentials and returns its digest and per-platform
	// children, confirming each child manifest exists. It distinguishes
	// ErrImageNotFound from ErrRegistryUnavailable — never conflate the
	// two. A single-platform manifest is returned as-is (Platforms has
	// one entry); judging it is the core's job (VerifyMultiArch).
	ResolveImage(ctx context.Context, t ImageTarget) (ResolvedImage, error)

	// PullRef is the exact string written to image_factory_builds.image_ref
	// and handed (unchanged) to Workspace.spec.runtime. It MUST contain
	// '/' (controller/internal/workspace/runtime_resolver.go).
	PullRef(t ImageTarget, img ResolvedImage) string

	// Probe is a NON-fatal, networked readiness check run once after
	// startup (and on the admin health view). Never called by New.
	Probe(ctx context.Context) error
	// Close releases the instance's resources.
	Close() error
}

// BuildKey is the content address of a build (0046 #3).
type BuildKey struct{ Hash, BaseVersion string }

// DefaultTag is today's tag scheme: "<hash>-<baseVersion>".
func DefaultTag(k BuildKey) string { return k.Hash + "-" + k.BaseVersion }

// DispatchRequest is everything a provider needs to start one build.
type DispatchRequest struct {
	BuildID  string // API-generated UUID = the idempotency key
	Key      BuildKey
	BaseName string
	BaseRef  string // imagefactory.Base.Ref()
	// Architectures is ALWAYS RequiredPlatforms (the multi-arch
	// contract); the core never derives it from stored config.
	Architectures []string
	Dockerfile    string        // imagefactory.RenderDockerfile output — the ONE renderer
	Target        ImageTarget   // = ImageTarget(Key), passed back for convenience
	Callback      *CallbackSpec // non-nil only if Capabilities().Completion has CompletionPush
	Deadline      time.Time     // the core's absolute deadline (zero = none)
}

// CallbackSpec tells a push provider where its backend reports completion
// and the per-build token that authenticates the report.
type CallbackSpec struct{ URL, Token string }

// BuildRef is an opaque, provider-defined build handle, stored as text.
type BuildRef string

// BuildHandle is what the core hands back on Status/Cancel/VerifyCallback.
// Every field is rebuilt from persisted columns, so a provider must not
// rely on in-process state to serve it (API restart mid-build).
type BuildHandle struct {
	BuildID   string
	Ref       BuildRef
	Key       BuildKey
	Target    ImageTarget
	Secret    string // per-build callback token (push providers)
	StartedAt time.Time
}

// DispatchResult is the synchronous outcome of Dispatch.
type DispatchResult struct {
	Ref     BuildRef // may be "" if the backend returns no id (github-runner)
	LogsURL string   // admin-only; may be "" until known
}

// Phase is a provider's view of a build's lifecycle.
type Phase string

// Phases. Terminal phases are succeeded, failed, canceled and timed_out.
const (
	PhaseQueued    Phase = "queued"
	PhaseRunning   Phase = "running"
	PhaseSucceeded Phase = "succeeded"
	PhaseFailed    Phase = "failed"
	PhaseCancelled Phase = "cancelled" //nolint:misspell // design §3.2 wire value (also failure_class)
	PhaseTimedOut  Phase = "timed_out"
	PhaseUnknown   Phase = "unknown"
)

// FailureClass classifies a terminal non-success. Only ClassBuild (the
// selection's fault) reaches the LLM explainer and the known-failure
// table; the others get a fixed explanation.
type FailureClass string

// Failure classes.
const (
	ClassBuild     FailureClass = "build"
	ClassInfra     FailureClass = "infra"
	ClassTimeout   FailureClass = "timeout"
	ClassCancelled FailureClass = "cancelled" //nolint:misspell // design §3.2 wire value (also failure_class)
)

// MaxLogTail is the cap on Observation.LogTail (8 KiB).
const MaxLogTail = 8 << 10

// TruncateLogTail keeps the LAST MaxLogTail bytes of s (the end of a build
// log is where the error is), cut on a UTF-8 rune boundary.
func TruncateLogTail(s string) string {
	if len(s) <= MaxLogTail {
		return s
	}
	s = s[len(s)-MaxLogTail:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// Observation is one report of a build's state, from either completion
// path (push or poll). Both converge on the same core apply step.
type Observation struct {
	Phase   Phase
	Digest  string       // set on PhaseSucceeded (cross-checked; the registry is authoritative)
	Class   FailureClass // set on terminal non-success
	LogTail string       // failure only, ≤ MaxLogTail, provider-truncated
	LogsURL string
	At      time.Time
}

// Terminal reports whether the phase is succeeded, failed, canceled or
// timed_out.
func (o Observation) Terminal() bool {
	switch o.Phase {
	case PhaseSucceeded, PhaseFailed, PhaseCancelled, PhaseTimedOut:
		return true
	default:
		return false
	}
}

// CompletionMode is a bit set of the completion paths a provider offers.
type CompletionMode uint8

// Completion modes.
const (
	CompletionPush CompletionMode = 1 << iota
	CompletionPoll
)

// Has reports whether every bit of m2 is set in m.
func (m CompletionMode) Has(m2 CompletionMode) bool { return m2 != 0 && m&m2 == m2 }

// DispatchIdempotency is the provider's duplicate-dispatch guarantee.
type DispatchIdempotency uint8

// Idempotency regimes.
const (
	// IdempotencyStrict: same BuildID ⇒ same Ref, one backend build.
	IdempotencyStrict DispatchIdempotency = iota
	// IdempotencyOutcomeOnly: may start >1 backend run; the outcome
	// converges because tags are content-addressed and terminal
	// transitions are guarded.
	IdempotencyOutcomeOnly
)

// Capabilities is a provider's static contract with the core.
type Capabilities struct {
	Completion       CompletionMode
	PollInterval     time.Duration // reconciler cadence for this provider (Poll only)
	MaxBuildDuration time.Duration // core deadline; 0 = core enforces none
	Idempotency      DispatchIdempotency
	DispatchRetries  int  // core may retry Dispatch on ErrTransient with the SAME BuildID (Strict only)
	AdoptExisting    bool // core calls ResolveImage before Dispatch; found ⇒ success without a build
	MaxContextBytes  int  // 0 = no core cap on Dockerfile size
	// Architectures MUST include every RequiredPlatforms entry, or New
	// fails with ErrConfig.
	Architectures []string
}

// ImageTarget is where a build's image lives. Repository includes the
// registry host.
type ImageTarget struct{ Repository, Tag string }

// String is "repository:tag".
func (t ImageTarget) String() string { return t.Repository + ":" + t.Tag }

// ResolvedImage is what the registry holds at a tag.
type ResolvedImage struct {
	Digest    string // the INDEX digest (what PullRef pins)
	MediaType string // must be an OCI index or Docker manifest list
	// Platforms maps "os/arch" (or "os/arch/variant") → child manifest
	// digest. Attestation entries (unknown/unknown, or annotated
	// vnd.docker.reference.type=attestation-manifest) are excluded. A
	// platform the index lists but whose child manifest the registry
	// does not have is recorded with an EMPTY digest, so VerifyMultiArch
	// can name it.
	Platforms map[string]string
}
