// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package githubrunner is the image factory provider "github-runner": a
// GitHub Actions workflow_dispatch builds the image on a GitHub-hosted
// runner, pushes it to ghcr, and reports completion by POSTing to the
// API's callback route.
//
// It is today's build path moved behind provider.ImageFactoryProvider
// (image-factory design §4, story S3): the same workflow_dispatch request
// (pinned by a golden test), the same GitHub App token flow, the same
// callback authentication and body, the same image naming. Story S3b then
// applied the owner-mandated multi-arch contract on purpose: a callback
// "succeeded" no longer marks the build Ready on its own — the core's
// verify gate reads the tag's ghcr index (ResolveImage) and requires both
// linux/amd64 and linux/arm64 — every dispatch asks for both platforms,
// and the core enforces a 45m deadline. It is NOT part of the ECR path,
// which has no GitHub dependency (design owner ruling 1).
package githubrunner

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Name is the registered provider name, and migration 000071's
// image_factory_builds.provider default.
const Name = "github-runner"

// Meta is what the package registers.
var Meta = provider.Meta{Name: Name, SecretEnv: []string{AppIDEnv, PrivateKeyEnv}}

func init() { provider.Register(Meta, New) }

// Provider is the github-runner provider.
type Provider struct {
	cfg        config
	dispatcher *ghActionsDispatcher
	registry   *ghcrResolver
}

var _ provider.ImageFactoryProvider = (*Provider)(nil)

// New is the provider.Factory: it decodes and validates raw (the
// imageFactory.providers.github-runner subtree) and reads the App
// credentials through deps.Getenv. It performs no network I/O.
func New(deps provider.Deps, raw map[string]any) (provider.ImageFactoryProvider, error) {
	cfg, err := decodeConfig(raw)
	if err != nil {
		return nil, provider.NewError(provider.ErrConfig, Name, "", err)
	}
	cfg.applyDefaults()
	if deps.Getenv != nil {
		cfg.appID = strings.TrimSpace(deps.Getenv(AppIDEnv))
		cfg.privateKey = deps.Getenv(PrivateKeyEnv)
	}
	if err := cfg.validate(); err != nil {
		return nil, provider.NewError(provider.ErrConfig, Name, "", err)
	}
	return &Provider{
		cfg: cfg,
		dispatcher: newGHActionsDispatcher(cfg.appID, cfg.privateKey, cfg.Owner, cfg.Repo, cfg.WorkflowID, cfg.Ref,
			cfg.APIBaseURL, deps.HTTPClient, deps.Now),
		registry: &ghcrResolver{Client: deps.HTTPClient},
	}, nil
}

// Name implements provider.ImageFactoryProvider.
func (p *Provider) Name() string { return Name }

// MaxBuildDuration is github-runner's core deadline (story S3b, design §4
// follow-up (b)). A push-only provider needs one for liveness: a lost
// callback otherwise strands the build in 'dispatched' forever (the TLA+
// counterexample NEG_PushNoDeadline, EveryBuildTerminates), and a
// verification the registry never lets finish needs the same bound. At
// the deadline the reconciler cancels the run and fails the build
// timed_out.
const MaxBuildDuration = 45 * time.Minute

// Capabilities reports push completion only, no idempotency key
// (workflow_dispatch has none) and therefore no Dispatch retry, and the
// 45m core deadline (design §4, story S3b).
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Completion:       provider.CompletionPush,
		MaxBuildDuration: MaxBuildDuration,
		Idempotency:      provider.IdempotencyOutcomeOnly,
		Architectures:    provider.Platforms(),
	}
}

func fail(kind error, op string, err error) error { return provider.NewError(kind, Name, op, err) }

// Dispatch fires the workflow_dispatch with today's eight inputs. The Ref
// is the decimal run id the dispatcher returns: "0", because the endpoint
// returns none (it is mirrored into gh_run_id, as today).
func (p *Provider) Dispatch(ctx context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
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
	if p.cfg.CallbackURL != "" {
		dr.CallbackURL = p.cfg.CallbackURL
	}
	runID, err := p.dispatcher.Dispatch(ctx, dr)
	if err != nil {
		// The cause is kept verbatim for the operator log
		// ("gh dispatch: unexpected status 403: …").
		return provider.DispatchResult{}, fail(classifyGitHub(err), "Dispatch", err)
	}
	return provider.DispatchResult{Ref: provider.BuildRef(strconv.FormatInt(runID, 10))}, nil
}

// classifyGitHub maps a dispatcher error to the taxonomy (design §3.3):
//
//   - 403/429 with X-RateLimit-Remaining: 0 → ErrQuotaExceeded (the
//     installation's primary rate limit is spent until its reset);
//   - 403/429 otherwise rate-limited (Retry-After, or a "rate limit"
//     message: GitHub's secondary limits) → ErrTransient;
//   - 401, other 403s, 404 (App not installed / no access) and an
//     unparseable private key → ErrUnauthorized (a deploy defect);
//   - 422 (the workflow rejected the inputs) → ErrInvalidRequest;
//   - 5xx, network and everything else → ErrTransient.
func classifyGitHub(err error) error {
	var se *statusError
	if !errors.As(err, &se) {
		if strings.Contains(err.Error(), "parse private key") {
			return provider.ErrUnauthorized
		}
		return provider.ErrTransient
	}
	switch se.code {
	case http.StatusForbidden, http.StatusTooManyRequests:
		switch {
		case se.header.Get("X-RateLimit-Remaining") == "0":
			return provider.ErrQuotaExceeded
		case se.header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(se.body), "rate limit"):
			return provider.ErrTransient
		case se.code == http.StatusTooManyRequests:
			return provider.ErrTransient
		default:
			return provider.ErrUnauthorized
		}
	case http.StatusUnauthorized, http.StatusNotFound:
		return provider.ErrUnauthorized
	case http.StatusUnprocessableEntity:
		return provider.ErrInvalidRequest
	default:
		return provider.ErrTransient
	}
}

// Status is unsupported: the provider is push-only.
func (p *Provider) Status(context.Context, provider.BuildHandle) (provider.Observation, error) {
	return provider.Observation{}, fail(provider.ErrUnsupported, "Status", errors.New("push-only"))
}

// callbackRequest is the POST body the GH Actions workflow sends on build
// completion (design/0046 "Build dispatch contract").
type callbackRequest struct {
	Status        string `json:"status"` // "succeeded" | "failed"
	Digest        string `json:"digest,omitempty"`
	FailureReason string `json:"failureReason,omitempty"`
	// FailureClass is optional: "" or "build" (today's workflow sends
	// none: every failure is the selection's) | "infra" (the runner
	// failed for a reason unrelated to the selection).
	FailureClass string `json:"failureClass,omitempty"`
}

// VerifyCallback is today's authentication and decoding: the per-build
// token compared in constant time against the Authorization Bearer
// header, then {status, digest, failureReason}. A failure without a
// failureClass is class 'build', as today. The failure reason is kept
// to its last provider.MaxLogTail bytes.
func (p *Provider) VerifyCallback(_ context.Context, b provider.BuildHandle, r *http.Request) (provider.Observation, error) {
	const op = "VerifyCallback"
	presented := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if presented == "" || b.Secret == "" {
		return provider.Observation{}, fail(provider.ErrCallbackRejected, op, errors.New("missing callback token"))
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(b.Secret)) != 1 {
		return provider.Observation{}, fail(provider.ErrCallbackRejected, op, errors.New("invalid callback token"))
	}
	var req callbackRequest
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&req) != nil || req.Status == "" {
		return provider.Observation{}, fail(provider.ErrInvalidRequest, op, errors.New("invalid callback body"))
	}
	switch req.Status {
	case "succeeded":
		return provider.Observation{Phase: provider.PhaseSucceeded, Digest: req.Digest}, nil
	case "failed":
		class := provider.ClassBuild
		switch req.FailureClass {
		case "", string(provider.ClassBuild):
		case string(provider.ClassInfra):
			class = provider.ClassInfra
		default:
			return provider.Observation{}, fail(provider.ErrInvalidRequest, op, errors.New("failureClass must be 'build' or 'infra'"))
		}
		return provider.Observation{Phase: provider.PhaseFailed, Class: class, LogTail: provider.TruncateLogTail(req.FailureReason)}, nil
	default:
		return provider.Observation{}, fail(provider.ErrInvalidRequest, op, errors.New("status must be 'succeeded' or 'failed'"))
	}
}

// Cancel forwards a parseable run id to the dispatcher, which no-ops on
// ids <= 0 (today's "0": no run id is known). An empty or non-numeric
// Ref makes no backend call. Best-effort: errors are returned for the
// caller to log.
func (p *Provider) Cancel(ctx context.Context, b provider.BuildHandle) error {
	if b.Ref == "" {
		return nil
	}
	runID, err := strconv.ParseInt(string(b.Ref), 10, 64)
	if err != nil {
		return nil
	}
	if err := p.dispatcher.Cancel(ctx, runID); err != nil {
		return fail(classifyGitHub(err), "Cancel", err)
	}
	return nil
}

// ImageTarget is today's naming: <imageRepo>:<hash>-<baseVersion>.
func (p *Provider) ImageTarget(k provider.BuildKey) provider.ImageTarget {
	return provider.ImageTarget{Repository: p.cfg.ImageRepo, Tag: provider.DefaultTag(k)}
}

// ResolveImage reads the tag's index from ghcr with an anonymous pull
// token: a GET of the tag's manifest, its platforms parsed, each child
// HEADed. It is on the success path (story S3b): the core's verify gate
// calls it after every "succeeded" callback.
func (p *Provider) ResolveImage(ctx context.Context, t provider.ImageTarget) (provider.ResolvedImage, error) {
	img, err := p.registry.resolve(ctx, t.Repository, t.Tag)
	if err == nil {
		return img, nil
	}
	if errors.Is(err, errAbsent) {
		return provider.ResolvedImage{}, fail(provider.ErrImageNotFound, "ResolveImage", err)
	}
	return provider.ResolvedImage{}, fail(provider.ErrRegistryUnavailable, "ResolveImage", err)
}

// PullRef is today's tag reference "<repo>:<tag>" (not digest-pinned).
func (p *Provider) PullRef(t provider.ImageTarget, _ provider.ResolvedImage) string {
	return t.String()
}

// Probe mints an installation token: it proves the App credentials, the
// installation on owner/repo and the API's reachability. Non-fatal.
func (p *Provider) Probe(ctx context.Context) error {
	if _, err := p.dispatcher.getInstallationToken(ctx); err != nil {
		return fail(classifyGitHub(err), "Probe", err)
	}
	return nil
}

// Close implements provider.ImageFactoryProvider.
func (p *Provider) Close() error { return nil }
