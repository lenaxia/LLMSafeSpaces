// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"fmt"
	"regexp"
	"strings"
)

// The base mirror (design §5.8, story S7). The rendered Dockerfile layers
// onto the operator-approved base, today "FROM ghcr.io/lenaxia/llmsafespaces/base:<tag>".
// With baseMirror configured, the provider asks the build to resolve that
// exact FROM reference from an ECR copy instead, through buildx's named
// build-context override:
//
//	docker buildx build --build-context '<FROM ref>=docker-image://<mirror repo><same :tag or @digest>' .
//
// so a ghcr.io outage cannot fail a factory build, and the Dockerfile — and
// therefore the context zip, the content address and the build's
// fingerprint — is byte-identical with and without the mirror. The mirror
// is CDK-owned (llmsafespaces-aws-cdk ImageFactoryStack, base mirror
// project): a scheduled CodeBuild job copies the upstream base index into
// ECR with `docker buildx imagetools create`, which preserves the index
// digest, so digest-pinned bases resolve from the mirror too.
//
// How the override matches the FROM line (verified against the sources,
// recorded in the S7 PR): buildx keys --build-context by
// strings.TrimSuffix(reference.FamiliarString(ParseNormalizedNamed(name)), ":latest")
// (docker/buildx util/buildflags/context.go ParseContextNames), and the
// Dockerfile frontend looks a FROM up under the same normalization of the
// stage's base name (moby/buildkit frontend/dockerui (*Client).NamedContext,
// called from dockerfile2llb with d.stage.BaseName before any registry
// resolve). The provider sends the base reference verbatim as the context
// name, so both sides normalize the same string and always agree.
//
// The buildspec owns the fallback: it uses the override only when the
// mirror reference resolves to an index holding the task's platform, and
// otherwise logs a miss and builds from the upstream base exactly as
// without the mirror. A mirror miss is therefore never a new failure mode.

// mirrorRule maps one upstream base repository to its ECR mirror.
type mirrorRule struct {
	Upstream string // e.g. ghcr.io/lenaxia/llmsafespaces/base (no tag or digest)
	Mirror   string // e.g. <acct>.dkr.ecr.<region>.amazonaws.com/llmsafespaces/base
}

var (
	// upstreamRepoPattern is a registry-qualified repository: a host with
	// a dot (so it is never a Docker Hub short name, which buildx would
	// normalize to docker.io/library/...), then a lower-case path; no tag,
	// no digest.
	upstreamRepoPattern = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*\.[a-z0-9]+(?::[0-9]{1,5})?/[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	// refSuffixPattern is what may follow the repository in a base
	// reference: a tag, a sha256 digest, or both.
	refSuffixPattern = regexp.MustCompile(`^(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$`)
)

// decodeBaseMirror decodes the baseMirror list. Viper splits map keys on
// '.', so a registry host cannot be a map key; the value is a list of
// {upstream, mirror} entries instead.
func decodeBaseMirror(v any) ([]mirrorRule, error) {
	var list []any
	switch l := v.(type) {
	case []any:
		list = l
	case []map[string]any:
		for _, e := range l {
			list = append(list, e)
		}
	default:
		return nil, fmt.Errorf("want a list of {upstream, mirror}, got %T", v)
	}
	rules := make([]mirrorRule, 0, len(list))
	for i, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("[%d]: want {upstream, mirror}, got %T", i, e)
		}
		var r mirrorRule
		for k, val := range m {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("[%d].%s: want a string, got %T", i, k, val)
			}
			switch strings.ToLower(k) {
			case "upstream":
				r.Upstream = strings.TrimSpace(s)
			case "mirror":
				r.Mirror = strings.TrimSpace(s)
			default:
				return nil, fmt.Errorf("[%d]: unknown key %q", i, k)
			}
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// validateBaseMirror checks each rule against the provider's own
// repository: the mirror must be a private ECR repository in the same
// account and region, because the build tasks log in to exactly that
// registry (the buildspec's pre_build) and the build role may pull only
// from the CDK-owned mirror repository.
func (c *config) validateBaseMirror() error {
	seen := map[string]bool{}
	for i, r := range c.BaseMirror {
		switch {
		case r.Upstream == "":
			return fmt.Errorf("baseMirror[%d].upstream is required", i)
		case !upstreamRepoPattern.MatchString(r.Upstream):
			return fmt.Errorf("baseMirror[%d].upstream %q must be a registry-qualified repository (host/path), without scheme, tag or digest", i, r.Upstream)
		case r.Mirror == "":
			return fmt.Errorf("baseMirror[%d].mirror is required", i)
		case seen[r.Upstream]:
			return fmt.Errorf("baseMirror[%d].upstream %q is listed twice", i, r.Upstream)
		}
		seen[r.Upstream] = true
		m := ecrRepoPattern.FindStringSubmatch(r.Mirror)
		if m == nil {
			return fmt.Errorf("baseMirror[%d].mirror %q must be a private ECR repository URI <account>.dkr.ecr.<region>.amazonaws.com/<name>, without scheme, tag or digest", i, r.Mirror)
		}
		if m[1] != c.registryID || m[2] != c.Region {
			return fmt.Errorf("baseMirror[%d].mirror %q must be in the factory repository's registry (account %s, region %s)", i, r.Mirror, c.registryID, c.Region)
		}
		if m[3] == c.repositoryName {
			return fmt.Errorf("baseMirror[%d].mirror %q is the factory's own output repository", i, r.Mirror)
		}
	}
	return nil
}

// baseContext returns the BASE_CONTEXT value for a base reference, or ""
// when no rule covers it: "<baseRef>=docker-image://<mirror><suffix>", where
// suffix is the reference's own ":tag" and/or "@sha256:…". A reference
// without a tag or digest is never mirrored (buildx would resolve it as
// :latest on both sides, which the factory never renders).
func (c *config) baseContext(baseRef string) string {
	for _, r := range c.BaseMirror {
		suffix, ok := strings.CutPrefix(baseRef, r.Upstream)
		if !ok || suffix == "" || (suffix[0] != ':' && suffix[0] != '@') || !refSuffixPattern.MatchString(suffix) {
			continue
		}
		return baseRef + "=docker-image://" + r.Mirror + suffix
	}
	return ""
}
