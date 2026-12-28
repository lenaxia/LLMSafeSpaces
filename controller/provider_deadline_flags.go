// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"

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

// config converts the parsed flags.
func (f *providerDeadlineFlags) config() workspace.ProviderDeadlineConfig {
	return workspace.ProviderDeadlineConfig{
		FirstTokenSeconds: workspace.ProviderDeadlineSeconds(f.firstToken),
		StallSeconds:      workspace.ProviderDeadlineSeconds(f.stall),
		RequestSeconds:    workspace.ProviderDeadlineSeconds(f.request),
	}
}
