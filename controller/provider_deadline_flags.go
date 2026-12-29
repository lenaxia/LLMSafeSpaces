// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"fmt"

	"github.com/lenaxia/llmsafespaces/controller/internal/workspace"
)

// providerDeadlineFlags are the #2585 provider-deadline flags (Helm
// controller.providerDeadlines). -1 (the default) injects nothing, so
// agentd's shipped defaults apply; 0 disables the bound.
type providerDeadlineFlags struct {
	firstToken, stall, request int
}

func registerProviderDeadlineFlagsInto(fs *flag.FlagSet) *providerDeadlineFlags {
	var f providerDeadlineFlags
	fs.IntVar(&f.firstToken, "provider-first-token-timeout-seconds", -1,
		"#2585: seconds a provider may take to start responding (opencode headerTimeout) before the "+
			"harness ends the request as provider_timeout. -1 = agentd's default (300); 0 disables.")
	fs.IntVar(&f.stall, "provider-stall-timeout-seconds", -1,
		"#2585: seconds a provider stream may go without a chunk (opencode chunkTimeout). "+
			"-1 = agentd's default (300); 0 disables.")
	fs.IntVar(&f.request, "provider-request-timeout-seconds", -1,
		"#2585: total seconds for one provider request (opencode timeout). -1 = agentd's default (3600); 0 disables.")
	return &f
}

// validate refuses a bound above workspace.MaxProviderDeadlineSeconds
// (#2631 review r1): the value would reach agentd, which treats it as
// malformed and falls back to its default, so the operator's setting would
// be silently ignored. Refusing startup puts the typo in front of the
// operator instead. -1 (unset) and 0 (disabled) are valid.
func (f *providerDeadlineFlags) validate() error {
	for _, b := range []struct {
		flag string
		v    int
	}{
		{"provider-first-token-timeout-seconds", f.firstToken},
		{"provider-stall-timeout-seconds", f.stall},
		{"provider-request-timeout-seconds", f.request},
	} {
		if int64(b.v) > workspace.MaxProviderDeadlineSeconds {
			return fmt.Errorf("--%s=%d exceeds the maximum %d seconds (about 24.8 days); use 0 to disable the bound",
				b.flag, b.v, workspace.MaxProviderDeadlineSeconds)
		}
	}
	return nil
}

// firstStartupFlagError returns the first non-nil startup flag validation
// error, in argument order (keeps main's refuse-startup checks in one place).
func firstStartupFlagError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// config converts the parsed flags.
func (f *providerDeadlineFlags) config() workspace.ProviderDeadlineConfig {
	return workspace.ProviderDeadlineConfig{
		FirstTokenSeconds: workspace.ProviderDeadlineSeconds(f.firstToken),
		StallSeconds:      workspace.ProviderDeadlineSeconds(f.stall),
		RequestSeconds:    workspace.ProviderDeadlineSeconds(f.request),
	}
}
