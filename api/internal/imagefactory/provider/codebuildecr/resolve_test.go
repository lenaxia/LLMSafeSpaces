// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/smithy-go"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

func TestPlatformKey(t *testing.T) {
	cases := map[[3]string]string{
		{"linux", "amd64", ""}:     "linux/amd64",
		{"linux", "arm64", ""}:     "linux/arm64",
		{"linux", "arm64", "v8"}:   "linux/arm64",
		{"linux", "arm64", "8"}:    "linux/arm64",
		{"linux", "arm", "v7"}:     "linux/arm/v7",
		{"linux", "arm64", "v9"}:   "linux/arm64/v9",
		{"unknown", "unknown", ""}: provider.AttestationPlatform,
	}
	for in, want := range cases {
		if got := platformKey(in[0], in[1], in[2]); got != want {
			t.Errorf("platformKey%v = %q, want %q", in, got, want)
		}
	}
}

// pushRaw stores a hand-written index at the batch's target tag.
func (w *world) pushRaw(t *testing.T, tag, digest string, manifests []indexEntry, children map[string]bool) provider.ImageTarget {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": provider.MediaTypeDockerManifestList, "manifests": manifests})
	if err != nil {
		t.Fatal(err)
	}
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	w.f.images[digest] = fakeImage{mediaType: provider.MediaTypeDockerManifestList, manifest: string(raw)}
	for d, ok := range children {
		if ok {
			w.f.images[d] = fakeImage{mediaType: mediaTypeDockerManifest, manifest: "{}"}
		}
	}
	w.f.tags[fakeRepo+":"+tag] = digest
	return provider.ImageTarget{Repository: fakeRepo, Tag: tag}
}

func TestResolveImage_ManifestList(t *testing.T) {
	w := newWorld(t)
	amd, arm, att := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64), "sha256:"+strings.Repeat("3", 64)
	idx := "sha256:" + strings.Repeat("9", 64)
	tgt := w.pushRaw(t, "s-abc-1", idx, []indexEntry{
		{MediaType: mediaTypeDockerManifest, Digest: amd, Platform: map[string]string{"os": "linux", "architecture": "amd64"}},
		{MediaType: mediaTypeDockerManifest, Digest: arm, Platform: map[string]string{"os": "linux", "architecture": "arm64", "variant": "v8"}},
		// an attestation identified ONLY by its annotation
		{MediaType: mediaTypeOCIManifest, Digest: att, Platform: map[string]string{"os": "linux", "architecture": "amd64"},
			Annotations: map[string]string{attestationAnnotation: "attestation-manifest"}},
	}, map[string]bool{amd: true, arm: true})
	img, err := w.p.ResolveImage(t.Context(), tgt)
	if err != nil {
		t.Fatal(err)
	}
	if img.Digest != idx || img.MediaType != provider.MediaTypeDockerManifestList || len(img.Platforms) != 2 ||
		img.Platforms["linux/amd64"] != amd || img.Platforms["linux/arm64"] != arm {
		t.Fatalf("resolved %+v", img)
	}
	if err := provider.VerifyMultiArch(img); err != nil {
		t.Fatalf("VerifyMultiArch: %v", err)
	}
}

func TestResolveImage_ChildMissingAndFailures(t *testing.T) {
	w := newWorld(t)
	amd, arm := "sha256:"+strings.Repeat("4", 64), "sha256:"+strings.Repeat("5", 64)
	tgt := w.pushRaw(t, "s-def-1", "sha256:"+strings.Repeat("8", 64), []indexEntry{
		{Digest: amd, Platform: map[string]string{"os": "linux", "architecture": "amd64"}},
		{Digest: arm, Platform: map[string]string{"os": "linux", "architecture": "arm64"}},
	}, map[string]bool{amd: true})
	img, err := w.p.ResolveImage(t.Context(), tgt)
	if err != nil {
		t.Fatal(err)
	}
	if img.Platforms["linux/arm64"] != "" || img.Platforms["linux/amd64"] != amd {
		t.Fatalf("a missing child must be listed with an empty digest: %+v", img.Platforms)
	}
	if err := provider.VerifyMultiArch(img); !errors.Is(err, provider.ErrIncompleteImage) {
		t.Fatalf("VerifyMultiArch: %v", err)
	}

	// A child read that fails for another reason is unavailable, not
	// "missing".
	w.f.mu.Lock()
	w.f.images[arm] = fakeImage{mediaType: "application/vnd.oci.image.index.v1+json", manifest: "{}"} // unsupported as a child
	w.f.mu.Unlock()
	if _, err := w.p.ResolveImage(t.Context(), tgt); !errors.Is(err, provider.ErrRegistryUnavailable) {
		t.Fatalf("child UnsupportedImageType: %v, want ErrRegistryUnavailable", err)
	}

	// The index read itself throttled → unavailable.
	w.f.injectOnce("BatchGetImage", apiErr("ThrottlingException", smithy.FaultClient))
	if _, err := w.p.ResolveImage(t.Context(), tgt); !errors.Is(err, provider.ErrRegistryUnavailable) {
		t.Fatalf("index read throttled: %v", err)
	}
}

func TestResolveImage_IndexVanishedBetweenCalls(t *testing.T) {
	w := newWorld(t)
	f := &vanishing{fakeAWS: w.f}
	c := w.f.clients()
	c.ecr = f
	p := newProvider(mustConfig(t, testConfig()), c, provider.Deps{})
	idx := "sha256:" + strings.Repeat("7", 64)
	tgt := w.pushRaw(t, "s-ghi-1", idx, nil, nil)
	if _, err := p.ResolveImage(t.Context(), tgt); !errors.Is(err, provider.ErrImageNotFound) {
		t.Fatalf("%v, want ErrImageNotFound", err)
	}
}

// vanishing deletes every image after DescribeImages answers.
type vanishing struct{ *fakeAWS }

func (v *vanishing) BatchGetImage(ctx context.Context, in *ecr.BatchGetImageInput, opts ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	v.mu.Lock()
	v.images = map[string]fakeImage{}
	v.mu.Unlock()
	return v.fakeAWS.BatchGetImage(ctx, in, opts...)
}

func TestResolveImage_Requests(t *testing.T) {
	w := newWorld(t)
	if _, err := w.p.ResolveImage(t.Context(), provider.ImageTarget{Repository: "ghcr.io/x/y", Tag: "t"}); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("foreign repository: %v", err)
	}
	if _, err := w.p.ResolveImage(t.Context(), provider.ImageTarget{Repository: fakeRepo}); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("empty tag: %v", err)
	}
	// The fake rejects any registry id / repository name but the
	// configured ones (RepositoryNotFoundException), so a pass proves
	// both were derived from the repository URI.
	req, _ := w.dispatch()
	w.f.Complete(req.BuildID, "sha256:"+strings.Repeat("e", 64))
	if _, err := w.p.ResolveImage(t.Context(), req.Target); err != nil {
		t.Fatalf("ResolveImage: %v", err)
	}
}
