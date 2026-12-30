// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

func withConfig(kv ...any) map[string]any {
	raw := testConfig()
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		if kv[i+1] == nil {
			delete(raw, k)
			continue
		}
		raw[k] = kv[i+1]
	}
	return raw
}

func TestConfig_Valid(t *testing.T) {
	cfg := mustConfig(t, testConfig())
	if cfg.registryID != fakeAccount || cfg.repositoryName != fakeRepoName || cfg.MaxInFlight != 10 {
		t.Fatalf("derived %+v", cfg)
	}
	// Viper lower-cases keys; maxInFlight arrives in every YAML number shape.
	for _, raw := range []map[string]any{
		{"region": fakeRegion, "projectname": fakeProject, "repository": fakeRepo, "contextbucket": fakeBucket},
		withConfig("maxInFlight", float64(3)),
		withConfig("maxInFlight", "3"),
		withConfig("maxInFlight", int64(3)),
		withConfig("logGroup", nil, "maxInFlight", nil),
		withConfig("roleArn", "arn:aws:iam::123456789012:role/ImageFactoryApiRole"),
	} {
		if _, err := parseConfig(raw); err != nil {
			t.Errorf("parseConfig(%v): %v", raw, err)
		}
	}
	if cfg := mustConfig(t, withConfig("maxInFlight", nil)); cfg.MaxInFlight != DefaultMaxInFlight {
		t.Fatalf("maxInFlight default %d", cfg.MaxInFlight)
	}
}

func TestConfig_Invalid(t *testing.T) {
	cases := map[string]map[string]any{
		"missing region":               withConfig("region", nil),
		"missing projectName":          withConfig("projectName", nil),
		"missing repository":           withConfig("repository", nil),
		"missing contextBucket":        withConfig("contextBucket", nil),
		"unsubstituted Flux variable":  withConfig("projectName", "${IMAGE_FACTORY_PROJECT_NAME}"),
		"bad region":                   withConfig("region", "US West 2"),
		"repository in another region": withConfig("repository", "123456789012.dkr.ecr.eu-west-1.amazonaws.com/llmsafespaces/ws"),
		"repository with a tag":        withConfig("repository", fakeRepo+":latest"),
		"repository with a scheme":     withConfig("repository", "https://"+fakeRepo),
		"repository on ghcr":           withConfig("repository", "ghcr.io/lenaxia/llmsafespaces-images/ws"),
		"public ECR":                   withConfig("repository", "public.ecr.aws/lenaxia/ws"),
		"repository without a name":    withConfig("repository", fakeAccount+".dkr.ecr."+fakeRegion+".amazonaws.com"),
		"bucket as s3 URL":             withConfig("contextBucket", "s3://"+fakeBucket),
		"bucket with a path":           withConfig("contextBucket", fakeBucket+"/contexts"),
		"bad logGroup":                 withConfig("logGroup", "has spaces"),
		"maxInFlight 0":                withConfig("maxInFlight", 0),
		"maxInFlight negative":         withConfig("maxInFlight", -1),
		"maxInFlight fraction":         withConfig("maxInFlight", 1.5),
		"maxInFlight bool":             withConfig("maxInFlight", true),
		"maxInFlight word":             withConfig("maxInFlight", "ten"),
		"region not a string":          withConfig("region", 5),
		"bad roleArn":                  withConfig("roleArn", "ImageFactoryApiRole"),
		"unknown key":                  withConfig("buildspec", "version: 0.2"),
		"ghDispatcher key":             withConfig("owner", "lenaxia"),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig(raw)
			if !errors.Is(err, provider.ErrConfig) {
				t.Fatalf("parseConfig: %v, want ErrConfig", err)
			}
			if !strings.HasPrefix(err.Error(), Name+": ") {
				t.Fatalf("error %q is not provider-prefixed", err)
			}
			// The factory rejects it the same way (fatal boot, §3.6).
			if _, err := New(provider.Deps{}, raw); !errors.Is(err, provider.ErrConfig) {
				t.Fatalf("New: %v, want ErrConfig", err)
			}
		})
	}
}

// The provider is registered under its name with no secret env.
func TestRegistered(t *testing.T) {
	if !slices.Contains(provider.Names(), Name) {
		t.Fatalf("%q is not registered: %v", Name, provider.Names())
	}
	if len(Meta.SecretEnv) != 0 {
		t.Fatalf("SecretEnv %v: the ECR path has no secrets (IRSA only)", Meta.SecretEnv)
	}
}
