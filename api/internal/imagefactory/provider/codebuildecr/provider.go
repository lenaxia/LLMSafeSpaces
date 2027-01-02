// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package codebuildecr is the image factory provider "codebuild-ecr"
// (design §5): one AWS CodeBuild batch build per image — native linux/amd64
// and linux/arm64 tasks, then a merge task that writes the manifest list —
// pushed to one ECR repository, completion learned by polling.
//
// It has zero GitHub dependency (owner ruling 1): every call is signed by
// the API pod's IRSA web identity, the build pushes with its own CodeBuild
// service role, and nothing calls back into the API. The buildspec is
// CDK-owned (story S6) and never sent by the API; contract.go holds the
// constants both repositories share.
//
//	Dispatch  s3:PutObject contexts/<BuildID>-<fingerprint>.zip (the Dockerfile only)
//	          codebuild:StartBuildBatch(idempotencyToken=<BuildID>) → the batch id is the BuildRef
//	Status    codebuild:BatchGetBuildBatches [+ BatchGetBuilds, logs:GetLogEvents]
//	Cancel    codebuild:StopBuildBatch
//	Resolve   ecr:DescribeImages + ecr:BatchGetImage (the index and each child)
//	Probe     sts:GetCallerIdentity + codebuild:BatchGetProjects
package codebuildecr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// Name is the registered provider name.
const Name = "codebuild-ecr"

// Meta is what the package registers. There are no secret environment
// variables: every credential is IRSA (design §3.7, §8 "Secrets: none").
var Meta = provider.Meta{Name: Name}

func init() { provider.Register(Meta, New) }

// Capabilities constants (design §5.3, §5.6).
const (
	// PollInterval is the reconciler cadence; the core backs off on
	// ErrTransient.
	PollInterval = 20 * time.Second
	// MaxBuildDuration is the core's backstop deadline, longer than the
	// project's own buildBatchConfig.timeoutInMins (120) so CodeBuild's
	// terminal state normally wins.
	MaxBuildDuration = 150 * time.Minute
	// DispatchRetries: up to 2 retries with the same idempotency token.
	DispatchRetries = 2
	// MaxContextBytes caps the rendered Dockerfile (1 MiB).
	MaxContextBytes = 1 << 20
	// idempotencyWindow is how long CodeBuild honors an idempotencyToken
	// (5 minutes, StartBuildBatch API reference). The provider remembers
	// its own dispatches at least that long.
	idempotencyWindow = 10 * time.Minute
)

// ContextPrefix is the S3 key prefix of build contexts. IAM allows the API
// s3:PutObject only below it, and CodeBuild only sources below it
// (OnlyFactoryContexts); a 14-day lifecycle rule reaps it.
const ContextPrefix = "contexts/"

// Provider is the codebuild-ecr provider.
type Provider struct {
	cfg    config
	aws    clients
	now    func() time.Time
	logger pkginterfaces.LoggerInterface

	mu         sync.Mutex
	dispatched map[string]dispatchMemo // BuildID → what this process dispatched
}

type dispatchMemo struct {
	fingerprint string
	ref         provider.BuildRef
	at          time.Time
}

var _ provider.ImageFactoryProvider = (*Provider)(nil)

// New is the provider.Factory: it decodes and validates raw (the
// imageFactory.providers.codebuild-ecr subtree) and builds the AWS
// clients. It performs no network I/O.
func New(deps provider.Deps, raw map[string]any) (provider.ImageFactoryProvider, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := newAWSClients(cfg, deps)
	if err != nil {
		return nil, fail(provider.ErrConfig, "", fmt.Errorf("aws config: %w", err))
	}
	return newProvider(cfg, c, deps), nil
}

// parseConfig decodes and validates raw as an *provider.Error of kind
// ErrConfig.
func parseConfig(raw map[string]any) (config, error) {
	cfg, err := decodeConfig(raw)
	if err == nil {
		err = cfg.validate()
	}
	if err != nil {
		return config{}, fail(provider.ErrConfig, "", err)
	}
	return cfg, nil
}

func newProvider(cfg config, c clients, deps provider.Deps) *Provider {
	p := &Provider{cfg: cfg, aws: c, now: deps.Now, logger: deps.Logger, dispatched: map[string]dispatchMemo{}}
	if p.now == nil {
		p.now = time.Now
	}
	return p
}

// Name implements provider.ImageFactoryProvider.
func (p *Provider) Name() string { return Name }

// MaxInFlight is the configured concurrency cap (design §5.9).
func (p *Provider) MaxInFlight() int { return p.cfg.MaxInFlight }

// Capabilities reports poll completion every 20s, Strict idempotency (the
// BuildID is the StartBuildBatch idempotencyToken) with 2 retries, adopt
// an existing immutable tag, a 1 MiB context cap, a 150m backstop, and the
// fixed platform pair the build graph builds.
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Completion:       provider.CompletionPoll,
		PollInterval:     PollInterval,
		MaxBuildDuration: MaxBuildDuration,
		Idempotency:      provider.IdempotencyStrict,
		DispatchRetries:  DispatchRetries,
		AdoptExisting:    true,
		MaxContextBytes:  MaxContextBytes,
		Architectures:    provider.Platforms(),
	}
}

// buildIDPattern keeps the BuildID safe as an S3 key segment and as an
// idempotency token (the core sends UUIDs).
var buildIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

// fingerprint identifies a DispatchRequest's parameters: the same BuildID
// with another fingerprint is ErrConflict.
func fingerprint(req provider.DispatchRequest) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{req.Key, req.BaseName, req.BaseRef, req.Architectures, req.Dockerfile, req.Target})
	return hex.EncodeToString(h.Sum(nil))
}

// ContextKey is the S3 key of a build's context. The parameter
// fingerprint is part of the key, so a conflicting re-dispatch of a
// BuildID (a core bug) can never overwrite the context a running batch is
// about to download, and CodeBuild sees a different sourceLocation under
// the same idempotency token.
func ContextKey(buildID, fp string) string {
	return ContextPrefix + buildID + "-" + fp[:16] + ".zip"
}

// zipEpoch is the fixed modification time of the context zip entry, so a
// re-upload of the same request is byte-identical.
var zipEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// contextZip is the build context: a zip holding only Dockerfile.
func contextZip(dockerfile string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: "Dockerfile", Method: zip.Deflate, Modified: zipEpoch}
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write([]byte(dockerfile)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// validateRequest rejects what the CDK-owned project cannot build.
func (p *Provider) validateRequest(req provider.DispatchRequest) error {
	switch {
	case !buildIDPattern.MatchString(req.BuildID):
		return fmt.Errorf("buildID %q must be 1-64 letters, digits or '-'", req.BuildID)
	case !slices.Equal(req.Architectures, provider.Platforms()):
		return fmt.Errorf("architectures %v: the build graph builds exactly %v", req.Architectures, provider.Platforms())
	case strings.TrimSpace(req.Dockerfile) == "":
		return errors.New("empty Dockerfile")
	case len(req.Dockerfile) > MaxContextBytes:
		return fmt.Errorf("dockerfile is %d bytes, over the %d-byte context cap", len(req.Dockerfile), MaxContextBytes)
	case req.Target != p.ImageTarget(req.Key):
		return fmt.Errorf("target %s is not this provider's target for the key (%s)", req.Target, p.ImageTarget(req.Key))
	}
	return nil
}

// Dispatch uploads the context and starts one batch build. It is Strict:
// the BuildID is the idempotencyToken, so a retry within CodeBuild's
// 5-minute window returns the same batch; within this process a repeat
// returns the remembered batch without another call, and the same BuildID
// with different parameters is ErrConflict.
func (p *Provider) Dispatch(ctx context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
	const op = "Dispatch"
	if err := p.validateRequest(req); err != nil {
		return provider.DispatchResult{}, fail(provider.ErrInvalidRequest, op, err)
	}
	fp := fingerprint(req)
	if memo, ok := p.remembered(req.BuildID); ok {
		if memo.fingerprint != fp {
			return provider.DispatchResult{}, fail(provider.ErrConflict, op,
				fmt.Errorf("build %s was already dispatched with different parameters", req.BuildID))
		}
		return provider.DispatchResult{Ref: memo.ref}, nil
	}

	body, err := contextZip(req.Dockerfile)
	if err != nil {
		return provider.DispatchResult{}, fail(provider.ErrInvalidRequest, op, fmt.Errorf("context zip: %w", err))
	}
	key := ContextKey(req.BuildID, fp)
	if _, err := p.aws.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(p.cfg.ContextBucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(body),
		ContentLength: aws.Int64(int64(len(body))),
		ContentType:   aws.String("application/zip"),
	}); err != nil {
		return provider.DispatchResult{}, failAWS(op, fmt.Errorf("s3 put context: %w", err))
	}

	out, err := p.aws.codebuild.StartBuildBatch(ctx, p.startInput(req, key))
	if err != nil {
		kind := classifyAWS(err)
		if errorCode(err) == codeResourceNotFound {
			kind = provider.ErrUnauthorized // the configured project does not exist: a deploy defect
		}
		return provider.DispatchResult{}, fail(kind, op, fmt.Errorf("codebuild start batch: %w", err))
	}
	if out == nil || out.BuildBatch == nil || aws.ToString(out.BuildBatch.Id) == "" {
		return provider.DispatchResult{}, fail(provider.ErrTransient, op, errors.New("codebuild start batch: no batch id in the response"))
	}
	ref := provider.BuildRef(aws.ToString(out.BuildBatch.Id))
	p.remember(req.BuildID, dispatchMemo{fingerprint: fp, ref: ref, at: p.now()})
	return provider.DispatchResult{Ref: ref}, nil
}

// startInput is the StartBuildBatch request: the project, the S3 source
// override, the three contract variables and, when baseMirror covers the
// base, BASE_CONTEXT — nothing else. IAM denies
// every other override (buildspec, image, compute, privileged mode,
// service role, batch config; §5.10).
func (p *Provider) startInput(req provider.DispatchRequest, key string) *codebuild.StartBuildBatchInput {
	env := map[string]string{
		EnvBuildID:   req.BuildID,
		EnvImageRepo: req.Target.Repository,
		EnvImageTag:  req.Target.Tag,
	}
	vars := make([]cbtypes.EnvironmentVariable, 0, len(EnvNames)+len(OptionalEnvNames))
	for _, n := range EnvNames {
		vars = append(vars, cbtypes.EnvironmentVariable{Name: aws.String(n), Value: aws.String(env[n]), Type: cbtypes.EnvironmentVariableTypePlaintext})
	}
	// The base mirror changes only how the build resolves the FROM line,
	// never the Dockerfile: the context zip above is the same bytes with
	// and without it (mirror.go).
	if bc := p.cfg.baseContext(req.BaseRef); bc != "" {
		vars = append(vars, cbtypes.EnvironmentVariable{Name: aws.String(EnvBaseContext), Value: aws.String(bc), Type: cbtypes.EnvironmentVariableTypePlaintext})
	}
	return &codebuild.StartBuildBatchInput{
		ProjectName:                  aws.String(p.cfg.ProjectName),
		SourceTypeOverride:           cbtypes.SourceTypeS3,
		SourceLocationOverride:       aws.String(p.cfg.ContextBucket + "/" + key),
		EnvironmentVariablesOverride: vars,
		IdempotencyToken:             aws.String(req.BuildID),
	}
}

func (p *Provider) remembered(buildID string) (dispatchMemo, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for id, m := range p.dispatched {
		if now.Sub(m.at) > idempotencyWindow {
			delete(p.dispatched, id)
		}
	}
	m, ok := p.dispatched[buildID]
	return m, ok
}

func (p *Provider) remember(buildID string, m dispatchMemo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dispatched[buildID] = m
}

// VerifyCallback is unsupported: CodeBuild cannot reach the API (design
// hop 11); completion is polled.
func (p *Provider) VerifyCallback(context.Context, provider.BuildHandle, *http.Request) (provider.Observation, error) {
	return provider.Observation{}, fail(provider.ErrUnsupported, "VerifyCallback", errors.New("poll-only provider"))
}

// Cancel stops the batch. An empty Ref makes no call; a batch CodeBuild
// does not know (ResourceNotFoundException) or will not stop because it
// is already complete (InvalidInputException) is nil.
func (p *Provider) Cancel(ctx context.Context, b provider.BuildHandle) error {
	if b.Ref == "" {
		return nil
	}
	_, err := p.aws.codebuild.StopBuildBatch(ctx, &codebuild.StopBuildBatchInput{Id: aws.String(string(b.Ref))})
	if err == nil {
		return nil
	}
	switch errorCode(err) {
	case codeResourceNotFound, codeInvalidInput:
		return nil
	}
	return failAWS("Cancel", fmt.Errorf("codebuild stop batch: %w", err))
}

// ImageTarget is <repository>:<hash>-<baseVersion> (design §5.7a).
func (p *Provider) ImageTarget(k provider.BuildKey) provider.ImageTarget {
	return provider.ImageTarget{Repository: p.cfg.Repository, Tag: provider.DefaultTag(k)}
}

// PullRef pins the index digest: "<repo>:<tag>@<digest>". The tag is
// immutable in ECR anyway; the digest makes the workspace pull exactly the
// index the core verified.
func (p *Provider) PullRef(t provider.ImageTarget, img provider.ResolvedImage) string {
	if img.Digest == "" {
		return t.String()
	}
	return t.String() + "@" + img.Digest
}

// Probe checks the pod identity (sts:GetCallerIdentity) and that the
// project exists and is readable (codebuild:BatchGetProjects). Non-fatal.
func (p *Provider) Probe(ctx context.Context) error {
	const op = "Probe"
	if _, err := p.aws.sts.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err != nil {
		return failAWS(op, fmt.Errorf("sts get caller identity: %w", err))
	}
	out, err := p.aws.codebuild.BatchGetProjects(ctx, &codebuild.BatchGetProjectsInput{Names: []string{p.cfg.ProjectName}})
	if err != nil {
		return failAWS(op, fmt.Errorf("codebuild batch get projects: %w", err))
	}
	for _, pr := range out.Projects {
		if aws.ToString(pr.Name) == p.cfg.ProjectName {
			return nil
		}
	}
	return fail(provider.ErrConfig, op, fmt.Errorf("codebuild project %q not found", p.cfg.ProjectName))
}

// Close implements provider.ImageFactoryProvider.
func (p *Provider) Close() error { return nil }
