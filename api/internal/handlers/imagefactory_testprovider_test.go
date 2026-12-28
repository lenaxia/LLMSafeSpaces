// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// buildDispatcher is the test seam the handler tests script builds
// through (fakeDispatcher). It is the shape of the GitHub Actions
// dispatcher before image-factory story S3 moved it into
// provider/githubrunner; handlers no longer know it.
type buildDispatcher interface {
	Dispatch(ctx context.Context, req dispatchRequest) (ghRunID int64, err error)
	Cancel(ctx context.Context, ghRunID int64) error
}

// dispatchRequest is what fakeDispatcher records.
type dispatchRequest struct {
	BuildID       string
	CallbackURL   string
	CallbackToken string
	Hash          string
	BaseName      string
	BaseVersion   string
	Architectures []string
	Dockerfile    string
}

// legacyGHProvider is the handler tests' push provider: a test double
// with github-runner's capabilities and callback wire format over a
// scripted buildDispatcher, so the handler/buildsvc tests keep their
// assertions unchanged. The real provider (provider/githubrunner) is
// pinned by its own golden and conformance tests; handlers never import
// it (design §3.1).
type legacyGHProvider struct {
	dispatcher buildDispatcher // nil: Dispatch is unavailable (builds not configured)
	imageRepo  string
	// registry is the ghcr stand-in the core's verify gate reads (story
	// S3b). Unscripted, it models an honest runner: a "succeeded"
	// callback means the full linux/amd64 + linux/arm64 index was pushed
	// with the digest the runner reports. Tests script it to model a
	// one-arch push or an outage.
	registry *testRegistry
}

// testRegistry is the double's registry: tag reference → resolved image.
type testRegistry struct {
	mu       sync.Mutex
	scripted bool // true: callbacks push nothing; only put() lands images
	down     bool // true: every read is ErrRegistryUnavailable
	images   map[string]provider.ResolvedImage
	reads    int
}

func newTestRegistry() *testRegistry {
	return &testRegistry{images: map[string]provider.ResolvedImage{}}
}

// put scripts what the registry holds for ref; it also stops callbacks
// from pushing on their own.
func (r *testRegistry) put(ref string, img provider.ResolvedImage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scripted = true
	r.images[ref] = img
}

func (r *testRegistry) setDown(down bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.down = down
}

func (r *testRegistry) readCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// fullIndex is a complete two-platform OCI index with digest d.
func fullIndex(d string) provider.ResolvedImage {
	return provider.ResolvedImage{Digest: d, MediaType: provider.MediaTypeOCIIndex, Platforms: map[string]string{
		"linux/amd64": d + "-amd64", "linux/arm64": d + "-arm64",
	}}
}

// amd64OnlyIndex is an index the runner pushed with only linux/amd64.
func amd64OnlyIndex(d string) provider.ResolvedImage {
	return provider.ResolvedImage{Digest: d, MediaType: provider.MediaTypeOCIIndex, Platforms: map[string]string{
		"linux/amd64": d + "-amd64",
	}}
}

var _ provider.ImageFactoryProvider = (*legacyGHProvider)(nil)

// legacyProviderName is the name the S3 provider registers under, and
// migration 000071's provider column default.
const legacyProviderName = "github-runner"

func (p *legacyGHProvider) Name() string { return legacyProviderName }

// Capabilities: github-runner's — push completion only, no idempotency
// key (workflow_dispatch has none) and therefore no Dispatch retry, and
// the 45m core deadline story S3b added.
func (p *legacyGHProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Completion:       provider.CompletionPush,
		MaxBuildDuration: 45 * time.Minute,
		Idempotency:      provider.IdempotencyOutcomeOnly,
		Architectures:    provider.Platforms(),
	}
}

func (p *legacyGHProvider) fail(kind error, op string, err error) error {
	return provider.NewError(kind, legacyProviderName, op, err)
}

// Dispatch fires the workflow_dispatch with today's eight inputs. The
// Ref is the decimal run id the dispatcher returns ("0": the endpoint
// returns none).
func (p *legacyGHProvider) Dispatch(ctx context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
	if p.dispatcher == nil {
		return provider.DispatchResult{}, p.fail(provider.ErrUnsupported, "Dispatch", errors.New("image builds are not configured"))
	}
	dr := dispatchRequest{
		BuildID:       req.BuildID,
		Hash:          req.Key.Hash,
		BaseName:      req.BaseName,
		BaseVersion:   req.Key.BaseVersion,
		Architectures: req.Architectures,
		Dockerfile:    req.Dockerfile,
	}
	if req.Callback != nil {
		dr.CallbackURL, dr.CallbackToken = req.Callback.URL, req.Callback.Token
	}
	runID, err := p.dispatcher.Dispatch(ctx, dr)
	if err != nil {
		// Unclassified today (the dispatcher returns plain errors); the
		// core does not retry an OutcomeOnly provider either way. The
		// cause is kept verbatim for the operator log.
		return provider.DispatchResult{}, p.fail(provider.ErrTransient, "Dispatch", err)
	}
	return provider.DispatchResult{Ref: provider.BuildRef(strconv.FormatInt(runID, 10))}, nil
}

// Status: push-only.
func (p *legacyGHProvider) Status(context.Context, provider.BuildHandle) (provider.Observation, error) {
	return provider.Observation{}, p.fail(provider.ErrUnsupported, "Status", errors.New("push-only"))
}

// callbackRequest is the POST body the GH Actions workflow sends on build
// completion (design/0046 "Build dispatch contract").
type callbackRequest struct {
	Status        string `json:"status"         binding:"required"` // "succeeded" | "failed"
	Digest        string `json:"digest,omitempty"`
	FailureReason string `json:"failureReason,omitempty"`
}

// VerifyCallback is today's authentication and decoding, verbatim: the
// per-build token compared in constant time against the Authorization
// Bearer header, then {status, digest, failureReason}. Every failure is
// class 'build' — today's callback sends every failure to the explainer
// and the known-failure table.
func (p *legacyGHProvider) VerifyCallback(_ context.Context, b provider.BuildHandle, r *http.Request) (provider.Observation, error) {
	const op = "VerifyCallback"
	presented := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if presented == "" || b.Secret == "" {
		return provider.Observation{}, p.fail(provider.ErrCallbackRejected, op, errors.New("missing callback token"))
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(b.Secret)) != 1 {
		return provider.Observation{}, p.fail(provider.ErrCallbackRejected, op, errors.New("invalid callback token"))
	}
	var req callbackRequest
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&req) != nil || req.Status == "" {
		return provider.Observation{}, p.fail(provider.ErrInvalidRequest, op, errors.New("invalid callback body"))
	}
	switch req.Status {
	case "succeeded":
		p.honestPush(b.Target, req.Digest)
		return provider.Observation{Phase: provider.PhaseSucceeded, Digest: req.Digest}, nil
	case "failed":
		return provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassBuild, LogTail: req.FailureReason}, nil
	default:
		return provider.Observation{}, p.fail(provider.ErrInvalidRequest, op, errors.New("status must be 'succeeded' or 'failed'"))
	}
}

// Cancel forwards a parseable run id to the dispatcher (which no-ops on
// ids <= 0). An empty or non-numeric Ref makes no backend call.
func (p *legacyGHProvider) Cancel(ctx context.Context, b provider.BuildHandle) error {
	if p.dispatcher == nil || b.Ref == "" {
		return nil
	}
	runID, err := strconv.ParseInt(string(b.Ref), 10, 64)
	if err != nil {
		return nil
	}
	return p.dispatcher.Cancel(ctx, runID)
}

// ImageTarget is today's naming: <imageRepo>:<hash>-<baseVersion>.
func (p *legacyGHProvider) ImageTarget(k provider.BuildKey) provider.ImageTarget {
	return provider.ImageTarget{Repository: p.imageRepo, Tag: provider.DefaultTag(k)}
}

// honestPush models the unscripted registry: the runner that reports
// success pushed the full index with the digest it reports.
func (p *legacyGHProvider) honestPush(t provider.ImageTarget, digest string) {
	r := p.reg()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.scripted {
		return
	}
	if digest == "" {
		digest = "sha256:pushed"
	}
	r.images[t.String()] = fullIndex(digest)
}

func (p *legacyGHProvider) reg() *testRegistry {
	if p.registry == nil {
		p.registry = newTestRegistry()
	}
	return p.registry
}

// ResolveImage reads the double's registry with github-runner's error
// classification: an outage is ErrRegistryUnavailable, never "absent".
func (p *legacyGHProvider) ResolveImage(_ context.Context, t provider.ImageTarget) (provider.ResolvedImage, error) {
	r := p.reg()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if r.down {
		return provider.ResolvedImage{}, p.fail(provider.ErrRegistryUnavailable, "ResolveImage", errors.New("manifest get: status 503"))
	}
	img, ok := r.images[t.String()]
	if !ok {
		return provider.ResolvedImage{}, p.fail(provider.ErrImageNotFound, "ResolveImage", errors.New("manifest get: not found (status 404)"))
	}
	return img, nil
}

// PullRef is today's tag reference "<repo>:<tag>" (not digest-pinned).
func (p *legacyGHProvider) PullRef(t provider.ImageTarget, _ provider.ResolvedImage) string {
	return t.String()
}

func (p *legacyGHProvider) Probe(context.Context) error { return nil }
func (p *legacyGHProvider) Close() error                { return nil }

// newTestGHProvider is the double the handler tests install with
// SetProvider (disp may be nil: callback-only tests).
func newTestGHProvider(disp buildDispatcher, imageRepo string) *legacyGHProvider {
	return &legacyGHProvider{dispatcher: disp, imageRepo: imageRepo, registry: newTestRegistry()}
}

// setTestDispatcher is the pre-S3 SetDispatcher for tests: it installs
// the double over disp (a nil disp leaves builds unconfigured), keeping
// an image repository already set by setTestBuildStore.
func setTestDispatcher(h *ImageFactoryHandler, disp buildDispatcher) {
	if disp == nil {
		h.provider = nil
		return
	}
	repo := ""
	if p, ok := h.provider.(*legacyGHProvider); ok {
		repo = p.imageRepo
	}
	h.SetProvider(newTestGHProvider(disp, repo))
}

// setTestBuildStore is the pre-S3 SetBuildStore(bs, imageRepo,
// callbackURL) for tests: the image repository now belongs to the
// provider.
func setTestBuildStore(h *ImageFactoryHandler, bs buildStore, imageRepo, callbackURL string) {
	h.SetBuildStore(bs, callbackURL)
	if p, ok := h.provider.(*legacyGHProvider); ok {
		p.imageRepo = imageRepo
		return
	}
	h.SetProvider(newTestGHProvider(nil, imageRepo))
}
