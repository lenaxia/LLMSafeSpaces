// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	_ "github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/all" // registers every provider
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// legacyImageFactoryProvider is the provider the legacy keys
// (imageFactory.imageRepo, callbackURL, ghDispatcher.*) configure when
// imageFactory.provider is unset (design §3.6 step 1).
const legacyImageFactoryProvider = "github-runner"

// defaultImageFactoryCallbackURL is the callback base URL when
// imageFactory.callbackURL is unset (today's default).
const defaultImageFactoryCallbackURL = "/internal/image-factory"

// imageFactorySelection is the startup outcome of provider selection.
type imageFactorySelection struct {
	// Provider is nil when image builds are disabled.
	Provider provider.ImageFactoryProvider
	// Explicit is true when imageFactory.provider named the provider.
	Explicit bool
	// Disabled explains why builds are off (legacy path only).
	Disabled error
	// Health is the admin health view's probe cache (image-factory S5);
	// nil until the image-factory handlers are wired.
	Health *handlers.ImageFactoryHealth
}

// selectImageFactoryProvider applies design §3.6:
//
//  1. imageFactory.provider set → provider.New(name, providers[name]).
//     An unregistered name or an invalid config is FATAL: the error is
//     returned and the API does not boot.
//  2. imageFactory.provider unset → the legacy path: github-runner with a
//     config synthesized from the legacy keys. It never fails boot: if
//     the provider cannot be built (no GitHub App credentials — today's
//     gate — or an incomplete legacy config), builds are disabled and
//     POST /configs returns 503, exactly as today.
//
// It performs no network I/O (factories must not).
func selectImageFactoryProvider(cfg *config.Config, log pkginterfaces.LoggerInterface) (imageFactorySelection, error) {
	deps := provider.Deps{Logger: log, Getenv: os.Getenv, Now: time.Now}
	name := strings.TrimSpace(cfg.ImageFactory.Provider)
	if name != "" {
		p, err := provider.New(name, deps, cfg.ImageFactory.Providers[name])
		if err != nil {
			return imageFactorySelection{}, fmt.Errorf("image factory: %w", err)
		}
		return imageFactorySelection{Provider: p, Explicit: true}, nil
	}
	p, err := provider.New(legacyImageFactoryProvider, deps, legacyGitHubRunnerConfig(cfg))
	if err != nil {
		return imageFactorySelection{Disabled: err}, nil
	}
	return imageFactorySelection{Provider: p}, nil
}

// wireImageFactoryHealth builds the provider probe cache from the startup
// selection, records it on sel (the boot probe feeds it through
// sel.Health.RecordProbe) and hands the SAME instance to the member
// handler, so a failed probe turns into catalog buildsEnabled=false and
// the create 503's reason. It returns the cache for the admin health view.
// Without the member wiring a failed probe would leave builds "enabled"
// and members back at the reason-less dispatch failure
// (TestWireImageFactoryHealth_MemberGateSharesProbeCache pins it).
func wireImageFactoryHealth(sel *imageFactorySelection, member *handlers.ImageFactoryHandler) *handlers.ImageFactoryHealth {
	sel.Health = handlers.NewImageFactoryHealth(sel.Provider, sel.Explicit, sel.Disabled)
	member.SetHealth(sel.Health)
	return sel.Health
}

// legacyGitHubRunnerConfig synthesizes the github-runner subtree from the
// legacy keys. Empty keys are omitted so the provider's defaults (today's
// defaults) apply.
func legacyGitHubRunnerConfig(cfg *config.Config) map[string]any {
	f := cfg.ImageFactory
	raw := map[string]any{}
	for k, v := range map[string]string{
		"owner":       f.GHDispatcher.Owner,
		"repo":        f.GHDispatcher.Repo,
		"workflowId":  f.GHDispatcher.WorkflowID,
		"ref":         f.GHDispatcher.Ref,
		"imageRepo":   f.ImageRepo,
		"callbackURL": f.CallbackURL,
	} {
		if strings.TrimSpace(v) != "" {
			raw[k] = v
		}
	}
	return raw
}

// imageFactoryCallbackURL is the core's callback base URL handed to a push
// provider (imageFactory.callbackURL, default /internal/image-factory).
func imageFactoryCallbackURL(cfg *config.Config) string {
	if u := cfg.ImageFactory.CallbackURL; u != "" {
		return u
	}
	return defaultImageFactoryCallbackURL
}

// probeImageFactoryProvider runs the provider's non-fatal readiness check
// once (design §3.6 step 5), logs the outcome, and hands it to record
// (the admin health view's cache, image-factory S5) when non-nil.
func probeImageFactoryProvider(ctx context.Context, p provider.ImageFactoryProvider, log pkginterfaces.LoggerInterface, record func(error)) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := p.Probe(ctx)
	if record != nil {
		record(err)
	}
	if err != nil {
		log.Error("image factory provider probe failed", err, "provider", p.Name(), "probe", "failed")
		return
	}
	log.Info("image factory provider probe ok", "provider", p.Name(), "probe", "ok")
}
