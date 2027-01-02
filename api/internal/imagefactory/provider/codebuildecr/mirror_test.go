// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/distribution/reference"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

const (
	upstreamBase = "ghcr.io/lenaxia/llmsafespaces/base"
	fakeMirror   = fakeAccount + ".dkr.ecr." + fakeRegion + ".amazonaws.com/llmsafespaces/base"
	testDigest   = "sha256:5384028726679b59385975109f359ed253c970f4c3da1e52b008bd6fa412233f"
)

// mirrorConfig is testConfig plus the S7 baseMirror list, in the shape
// Viper hands the provider (a []any of lower-cased maps).
func mirrorConfig() map[string]any {
	return withConfig("baseMirror", []any{map[string]any{"upstream": upstreamBase, "mirror": fakeMirror}})
}

func TestBaseMirror_ConfigValid(t *testing.T) {
	for name, raw := range map[string]map[string]any{
		"viper shape":            mirrorConfig(),
		"lower-cased keys":       withConfig("basemirror", []any{map[string]any{"UPSTREAM": upstreamBase, "Mirror": fakeMirror}}),
		"typed list":             withConfig("baseMirror", []map[string]any{{"upstream": upstreamBase, "mirror": fakeMirror}}),
		"empty list (disabled)":  withConfig("baseMirror", []any{}),
		"registry with port":     withConfig("baseMirror", []any{map[string]any{"upstream": "registry.example.com:5000/base", "mirror": fakeMirror}}),
		"two upstreams, one ECR": withConfig("baseMirror", []any{map[string]any{"upstream": upstreamBase, "mirror": fakeMirror}, map[string]any{"upstream": "ghcr.io/lenaxia/llmsafespaces/base-trixie", "mirror": fakeMirror + "-trixie"}}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseConfig(raw); err != nil {
				t.Fatalf("parseConfig: %v", err)
			}
		})
	}
	if cfg := mustConfig(t, testConfig()); len(cfg.BaseMirror) != 0 {
		t.Fatalf("baseMirror defaults to %v, want none", cfg.BaseMirror)
	}
}

func TestBaseMirror_ConfigInvalid(t *testing.T) {
	rule := func(up, mirror string) map[string]any {
		return withConfig("baseMirror", []any{map[string]any{"upstream": up, "mirror": mirror}})
	}
	for name, raw := range map[string]map[string]any{
		"a map (Viper would split the dotted host)": withConfig("baseMirror", map[string]any{"ghcr": map[string]any{"io/lenaxia/llmsafespaces/base": fakeMirror}}),
		"entry not a map":                  withConfig("baseMirror", []any{"ghcr.io/lenaxia/llmsafespaces/base=" + fakeMirror}),
		"unknown entry key":                withConfig("baseMirror", []any{map[string]any{"upstream": upstreamBase, "mirror": fakeMirror, "tag": "x"}}),
		"value not a string":               withConfig("baseMirror", []any{map[string]any{"upstream": upstreamBase, "mirror": 5}}),
		"missing upstream":                 rule("", fakeMirror),
		"missing mirror":                   rule(upstreamBase, ""),
		"upstream with a tag":              rule(upstreamBase+":2026.09.0", fakeMirror),
		"upstream with a digest":           rule(upstreamBase+"@"+testDigest, fakeMirror),
		"upstream with a scheme":           rule("https://"+upstreamBase, fakeMirror),
		"upstream a Docker Hub short name": rule("library/debian", fakeMirror),
		"upstream upper case":              rule("ghcr.io/Lenaxia/base", fakeMirror),
		"mirror not ECR":                   rule(upstreamBase, "ghcr.io/lenaxia/mirror"),
		"mirror with a tag":                rule(upstreamBase, fakeMirror+":2026.09.0"),
		"mirror in another account":        rule(upstreamBase, "210987654321.dkr.ecr."+fakeRegion+".amazonaws.com/llmsafespaces/base"),
		"mirror in another region":         rule(upstreamBase, fakeAccount+".dkr.ecr.eu-west-1.amazonaws.com/llmsafespaces/base"),
		"mirror is the output repository":  rule(upstreamBase, fakeRepo),
		"duplicate upstream":               withConfig("baseMirror", []any{map[string]any{"upstream": upstreamBase, "mirror": fakeMirror}, map[string]any{"upstream": upstreamBase, "mirror": fakeMirror + "2"}}),
		"unsubstituted Flux variable":      rule(upstreamBase, "${IMAGE_FACTORY_BASE_MIRROR_REPO_URI}"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig(raw)
			if !errors.Is(err, provider.ErrConfig) || !strings.HasPrefix(err.Error(), Name+": ") || !strings.Contains(err.Error(), "baseMirror") {
				t.Fatalf("parseConfig: %v, want a provider-prefixed baseMirror ErrConfig", err)
			}
		})
	}
}

func TestBaseContext(t *testing.T) {
	cfg := mustConfig(t, mirrorConfig())
	for ref, want := range map[string]string{
		upstreamBase + ":2026.09.0":               upstreamBase + ":2026.09.0=docker-image://" + fakeMirror + ":2026.09.0",
		upstreamBase + "@" + testDigest:           upstreamBase + "@" + testDigest + "=docker-image://" + fakeMirror + "@" + testDigest,
		upstreamBase + ":2026.09.0@" + testDigest: upstreamBase + ":2026.09.0@" + testDigest + "=docker-image://" + fakeMirror + ":2026.09.0@" + testDigest,
		upstreamBase:                                  "", // bare: never rendered, never mirrored
		upstreamBase + "-trixie:2026.09.0":            "", // a prefix of another repository is not a match
		upstreamBase + "/sub:1":                       "",
		"ghcr.io/lenaxia/other:1":                     "",
		"docker.io/library/debian:bookworm":           "",
		upstreamBase + ":bad tag":                     "",
		upstreamBase + ":x=docker-image://evil:1":     "", // no smuggled second mapping
		upstreamBase + "@sha256:abc":                  "",
		upstreamBase + ":" + strings.Repeat("a", 129): "",
	} {
		if got := cfg.baseContext(ref); got != want {
			t.Errorf("baseContext(%q) = %q, want %q", ref, got, want)
		}
	}
	none := mustConfig(t, testConfig())
	if got := none.baseContext(upstreamBase + ":2026.09.0"); got != "" {
		t.Errorf("no baseMirror: baseContext = %q, want none", got)
	}
}

// The [verify] item of design §5.8: the override must replace exactly the
// rendered FROM line. buildx keys --build-context values by
// TrimSuffix(FamiliarString(ParseNormalizedNamed(name)), ":latest")
// (util/buildflags ParseContextNames); the Dockerfile frontend looks up a
// stage's base under the same normalization (frontend/dockerui
// NamedContext). Both are reproduced here with the same library and
// applied to the real renderer's output, for tag- and digest-pinned bases.
func TestBaseContext_MatchesTheRenderedFromLine(t *testing.T) {
	cfg := mustConfig(t, mirrorConfig())
	buildkitKey := func(name string) string {
		t.Helper()
		named, err := reference.ParseNormalizedNamed(name)
		if err != nil {
			t.Fatalf("ParseNormalizedNamed(%q): %v", name, err)
		}
		return strings.TrimSuffix(reference.FamiliarString(named), ":latest")
	}
	rv := imagefactory.ResolvedValues{}
	for _, base := range []imagefactory.Base{
		{Name: "bookworm", Version: "2026.09.0", Image: upstreamBase, Tag: "2026.09.0"},
		{Name: "bookworm", Version: "2026.09.0", Image: upstreamBase, Tag: "2026.09.0", Digest: testDigest},
	} {
		df, err := imagefactory.RenderDockerfile(rv, base)
		if err != nil {
			t.Fatalf("RenderDockerfile: %v", err)
		}
		var from string
		for _, line := range strings.Split(df, "\n") {
			if f, ok := strings.CutPrefix(line, "FROM "); ok {
				from = f
				break
			}
		}
		bc := cfg.baseContext(base.Ref())
		name, value, ok := strings.Cut(bc, "=")
		if !ok {
			t.Fatalf("base %s: no BASE_CONTEXT", base.Ref())
		}
		if buildkitKey(name) != buildkitKey(from) {
			t.Fatalf("context key %q does not match FROM %q (key %q)", buildkitKey(name), from, buildkitKey(from))
		}
		// The value is a docker-image:// reference buildkit resolves as
		// written (TagNameOnly keeps a tag or digest), in the mirror, with
		// the base's own tag/digest.
		ref, ok := strings.CutPrefix(value, "docker-image://")
		if !ok {
			t.Fatalf("value %q is not docker-image://", value)
		}
		named, err := reference.ParseNormalizedNamed(ref)
		if err != nil {
			t.Fatalf("mirror ref %q: %v", ref, err)
		}
		if named.Name() != fakeMirror || reference.TagNameOnly(named).String() != ref {
			t.Fatalf("mirror ref %q parses as %q", ref, reference.TagNameOnly(named).String())
		}
		if d, ok := named.(reference.Digested); base.Digest != "" && (!ok || d.Digest().String() != base.Digest) {
			t.Fatalf("mirror ref %q lost the pinned digest %s", ref, base.Digest)
		}
	}
}

// Acceptance criterion 2 of story S7: the rendered Dockerfile is
// byte-identical with and without the mirror. The provider never touches
// it: the same request uploads the same context object (same key, same
// zip bytes, same Dockerfile) either way; only BASE_CONTEXT differs.
func TestDispatch_BaseMirrorLeavesTheDockerfileByteIdentical(t *testing.T) {
	for _, base := range []string{upstreamBase + ":2026.09.0", upstreamBase + "@" + testDigest} {
		t.Run(base, func(t *testing.T) {
			plain, mirrored := newWorld(t), newWorld(t)
			mirrored.p = newProvider(mustConfig(t, mirrorConfig()), mirrored.f.clients(), provider.Deps{Now: func() time.Time { return mirrored.now }})

			req := plain.request()
			req.BaseRef = base
			req.Dockerfile = "# schematic: base=bookworm@2026.09.0\nFROM " + base + "\nUSER root\n\nUSER sandbox\nWORKDIR /workspace\n"
			if _, err := plain.p.Dispatch(t.Context(), req); err != nil {
				t.Fatalf("Dispatch without mirror: %v", err)
			}
			if _, err := mirrored.p.Dispatch(t.Context(), req); err != nil {
				t.Fatalf("Dispatch with mirror: %v", err)
			}

			locP, locM := aws.ToString(plain.f.lastStart.SourceLocationOverride), aws.ToString(mirrored.f.lastStart.SourceLocationOverride)
			if locP != locM {
				t.Fatalf("context location differs: %q vs %q", locP, locM)
			}
			zipP, zipM := plain.f.objects[locP], mirrored.f.objects[locM]
			if len(zipP) == 0 || !bytes.Equal(zipP, zipM) {
				t.Fatalf("context zip differs with the mirror (%d vs %d bytes)", len(zipP), len(zipM))
			}
			dfP, errP := plain.f.dockerfileAt(locP)
			dfM, errM := mirrored.f.dockerfileAt(locM)
			if errP != nil || errM != nil || dfP != req.Dockerfile || dfM != req.Dockerfile {
				t.Fatalf("Dockerfile changed: %v %v\n%q\n%q", errP, errM, dfP, dfM)
			}

			envP, envM := envOf(plain.f.lastStart.EnvironmentVariablesOverride), envOf(mirrored.f.lastStart.EnvironmentVariablesOverride)
			if _, ok := envP[EnvBaseContext]; ok {
				t.Fatalf("no mirror, yet BASE_CONTEXT=%q", envP[EnvBaseContext])
			}
			suffix := strings.TrimPrefix(base, upstreamBase)
			if want := base + "=docker-image://" + fakeMirror + suffix; envM[EnvBaseContext] != want {
				t.Fatalf("BASE_CONTEXT %q, want %q", envM[EnvBaseContext], want)
			}
			delete(envM, EnvBaseContext)
			if len(envM) != len(envP) {
				t.Fatalf("env differs beyond BASE_CONTEXT: %v vs %v", envP, envM)
			}
			for k, v := range envP {
				if envM[k] != v {
					t.Fatalf("env %s differs: %q vs %q", k, v, envM[k])
				}
			}
		})
	}
}

// A base the mirror list does not cover dispatches exactly as without
// the mirror: the three contract variables, nothing else.
func TestDispatch_BaseMirrorUncoveredBase(t *testing.T) {
	w := newWorld(t)
	w.p = newProvider(mustConfig(t, mirrorConfig()), w.f.clients(), provider.Deps{Now: func() time.Time { return w.now }})
	req := w.request()
	req.BaseRef = "ghcr.io/lenaxia/llmsafespaces/other:1.0.0"
	if _, err := w.p.Dispatch(t.Context(), req); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if env := envOf(w.f.lastStart.EnvironmentVariablesOverride); len(env) != len(EnvNames) {
		t.Fatalf("env %v: want exactly %v", env, EnvNames)
	}
}

// baseMirror set in Helm but the stack deployed without the mirror: IAM
// denies BASE_CONTEXT, which surfaces as a deploy defect (ErrUnauthorized,
// alert grade, not retried), never a silent upstream build.
func TestDispatch_BaseMirrorWithoutTheMirrorStack(t *testing.T) {
	w := newWorld(t)
	w.f.noMirrorStack = true
	w.p = newProvider(mustConfig(t, mirrorConfig()), w.f.clients(), provider.Deps{Now: func() time.Time { return w.now }})
	if _, err := w.p.Dispatch(t.Context(), w.request()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("Dispatch: %v, want ErrUnauthorized", err)
	}
	// Without baseMirror the same stack dispatches fine.
	plain := newWorld(t)
	plain.f.noMirrorStack = true
	if _, err := plain.p.Dispatch(t.Context(), plain.request()); err != nil {
		t.Fatalf("Dispatch without baseMirror: %v", err)
	}
}

func envOf(vars []cbtypes.EnvironmentVariable) map[string]string {
	out := map[string]string{}
	for _, v := range vars {
		out[aws.ToString(v.Name)] = aws.ToString(v.Value)
	}
	return out
}
