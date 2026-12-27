// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// legacyGHProvider adapts today's GitHub Actions build path — the
// buildDispatcher (imagefactory_dispatcher.go), the configured image
// repository and the callback wire format — to provider.ImageFactoryProvider
// so the provider-agnostic core (buildsvc) drives it.
//
// TRANSITIONAL (image-factory story S2): it exists so S2 moves the
// orchestration into buildsvc with no behavior change while the
// dispatcher still lives in this package. Story S3 moves it, the
// dispatcher and the ghcr resolver verbatim into
// provider/githubrunner, registers it, and deletes this file. It is not
// registered and never reaches provider.New.
type legacyGHProvider struct {
	dispatcher buildDispatcher // nil: Dispatch is unavailable (builds not configured)
	imageRepo  string
}

var _ provider.ImageFactoryProvider = (*legacyGHProvider)(nil)

// legacyProviderName is the name the S3 provider registers under, and
// migration 000071's provider column default.
const legacyProviderName = "github-runner"

func (p *legacyGHProvider) Name() string { return legacyProviderName }

// Capabilities: push completion only, no core deadline, no idempotency
// key (workflow_dispatch has none) and therefore no Dispatch retry —
// exactly today's behavior.
func (p *legacyGHProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Completion:    provider.CompletionPush,
		Idempotency:   provider.IdempotencyOutcomeOnly,
		Architectures: slices.Clone(provider.RequiredPlatforms),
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

// ResolveImage: the ghcr resolver moves in with the provider (S3); the
// verify gate that calls it is S3b. Nothing calls this in S2.
func (p *legacyGHProvider) ResolveImage(context.Context, provider.ImageTarget) (provider.ResolvedImage, error) {
	return provider.ResolvedImage{}, p.fail(provider.ErrUnsupported, "ResolveImage", errors.New("not wired before story S3"))
}

// PullRef is today's tag reference "<repo>:<tag>" (not digest-pinned).
func (p *legacyGHProvider) PullRef(t provider.ImageTarget, _ provider.ResolvedImage) string {
	return t.String()
}

func (p *legacyGHProvider) Probe(context.Context) error { return nil }
func (p *legacyGHProvider) Close() error                { return nil }
