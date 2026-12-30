// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

// StartRequest is a validated, novel (not coalesced) save: the config to
// commit and what to build for it.
type StartRequest struct {
	// Config is the config row to commit. Start sets Status (building)
	// and, through the store, ID.
	Config imagefactory.Config
	// Base is the resolved catalog base the Dockerfile renders FROM.
	Base imagefactory.Base
	// There is deliberately no architectures field: every build targets
	// exactly provider.RequiredPlatforms (the multi-arch contract, design
	// §3.11). The stored platform config is informational and is never
	// consulted here.
}

// Start is the save request's build half (moved from
// handlers/imagefactory_create.go): render → Dispatch → commit config +
// build in one transaction → on a scoped-name conflict, Cancel the
// already-dispatched build. Dispatch happens BEFORE the commit (0046 #17,
// the model's DispatchCall → Commit): a failed Dispatch writes no row,
// and a commit failure after a successful Dispatch leaves at most an
// orphan backend run that is never published (no row can observe it).
//
// Strict providers are retried on ErrTransient up to DispatchRetries
// times with the SAME BuildID (the idempotency key); OutcomeOnly
// providers are never retried.
func (s *Service) Start(ctx context.Context, req StartRequest) (imagefactory.Config, error) {
	caps := s.p.Capabilities()
	cfg := req.Config
	cfg.Status = imagefactory.StatusBuilding

	var callbackToken string
	if caps.Completion.Has(provider.CompletionPush) {
		tok, err := s.newToken()
		if err != nil {
			return cfg, stageErr(StageToken, err)
		}
		callbackToken = tok
	}

	buildID := s.newID()
	dockerfile, err := imagefactory.RenderDockerfile(cfg.ResolvedValues, req.Base)
	if err != nil {
		return cfg, stageErr(StageRender, err)
	}
	if caps.MaxContextBytes > 0 && len(dockerfile) > caps.MaxContextBytes {
		return cfg, stageErr(StageInvalid, provider.Errorf(provider.ErrInvalidRequest, s.p.Name(), "Dispatch",
			"build context is %d bytes; the provider accepts at most %d", len(dockerfile), caps.MaxContextBytes))
	}

	key := provider.BuildKey{Hash: cfg.Hash, BaseVersion: cfg.BaseVersion}
	archs := provider.Platforms()
	now := s.now()
	dreq := provider.DispatchRequest{
		BuildID:       buildID,
		Key:           key,
		BaseName:      cfg.BaseName,
		BaseRef:       req.Base.Ref(),
		Architectures: archs,
		Dockerfile:    dockerfile,
		Target:        s.p.ImageTarget(key),
	}
	if callbackToken != "" {
		dreq.Callback = &provider.CallbackSpec{URL: s.callbackURL, Token: callbackToken}
	}
	if caps.MaxBuildDuration > 0 {
		dreq.Deadline = now.Add(caps.MaxBuildDuration)
	}

	res, err := s.dispatch(ctx, caps, dreq)
	if err != nil {
		return cfg, stageErr(StageDispatch, err)
	}

	build := imagefactory.Build{
		ID:             buildID,
		Hash:           cfg.Hash,
		BaseName:       cfg.BaseName,
		BaseVersion:    cfg.BaseVersion,
		ResolvedValues: cfg.ResolvedValues,
		Architectures:  slices.Clone(archs),
		Status:         imagefactory.BuildDispatched,
		GHRunID:        legacyRunID(res.Ref),
		CallbackToken:  callbackToken,
		TriggeredBy:    cfg.OwnerID,
		Scope:          cfg.Scope,
		OrgID:          cfg.OrgID,
		Provider:       s.p.Name(),
		ProviderRef:    string(res.Ref),
		LogsURL:        res.LogsURL,
		// StartedAt is the column default (the DB clock), as before.
	}
	if !dreq.Deadline.IsZero() {
		d := dreq.Deadline
		build.DeadlineAt = &d
	}
	if caps.Completion.Has(provider.CompletionPoll) {
		next := now.Add(caps.PollInterval)
		build.NextPollAt = &next
	}

	if s.commits == nil {
		return cfg, stageErr(StageCommit, errors.New("no commit store wired"))
	}
	if err := s.commits.CreateConfigAndBuild(ctx, &cfg, &build); err != nil {
		if errors.Is(err, database.ErrConflict) {
			// #936: the dispatch already fired (dispatch-before-commit, by
			// design) — a colliding name must cancel the build so the
			// conflict leaves no orphan churning. Best-effort: Cancel is
			// idempotent and a provider with no backend id no-ops.
			if cerr := s.p.Cancel(ctx, s.Handle(build)); cerr != nil && s.logger != nil {
				s.logger.Warn("image-factory: conflict cleanup — cancel dispatched run failed", "error", cerr.Error())
			}
			return cfg, stageErr(StageConflict, err)
		}
		return cfg, stageErr(StageCommit, err)
	}
	return cfg, nil
}

// dispatch calls the provider, retrying ErrTransient with the same
// BuildID only under IdempotencyStrict.
func (s *Service) dispatch(ctx context.Context, caps provider.Capabilities, req provider.DispatchRequest) (provider.DispatchResult, error) {
	attempts := 1
	if caps.Idempotency == provider.IdempotencyStrict && caps.DispatchRetries > 0 {
		attempts += caps.DispatchRetries
	}
	var (
		res provider.DispatchResult
		err error
	)
	for i := 0; i < attempts; i++ {
		res, err = s.p.Dispatch(ctx, req)
		if err == nil || !errors.Is(err, provider.ErrTransient) || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return res, fmt.Errorf("dispatch build %s: %w", req.BuildID, err)
	}
	return res, nil
}

// legacyRunID mirrors a decimal BuildRef into the legacy gh_run_id column
// (design §3.8: kept and still written, so the build JSON is unchanged).
// A non-numeric ref (an ARN) leaves it NULL. Remove with the column.
func legacyRunID(ref provider.BuildRef) *int64 {
	n, err := strconv.ParseInt(string(ref), 10, 64)
	if err != nil {
		return nil
	}
	return &n
}
