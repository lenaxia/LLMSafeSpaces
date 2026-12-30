// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Child manifest media types ResolveImage accepts when confirming an
// index's children exist.
const (
	mediaTypeOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// attestationAnnotation marks a buildx attestation manifest in an index.
const attestationAnnotation = "vnd.docker.reference.type"

// ociIndex is the subset of an OCI image index / Docker manifest list
// ResolveImage reads.
type ociIndex struct {
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform *struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
		Annotations map[string]string `json:"annotations"`
	} `json:"manifests"`
}

// platformKey is "os/arch[/variant]", normalized as containerd matches
// platforms: arm64's default variant v8 is dropped, so an index written
// with "linux/arm64/v8" reports the contract's "linux/arm64".
func platformKey(os, arch, variant string) string {
	if arch == "arm64" && (variant == "v8" || variant == "8") {
		variant = ""
	}
	key := os + "/" + arch
	if variant != "" {
		key += "/" + variant
	}
	return key
}

// ResolveImage reads the tag through the ECR API (design §5.7b), SigV4
// signed by the pod identity — no registry token, no Basic auth:
//
//  1. ecr:DescribeImages(tag) → the index digest and media type;
//  2. ecr:BatchGetImage(digest, index media types) → the index, whose
//     platforms are parsed (attestation entries excluded);
//  3. ecr:BatchGetImage(child digests) → each child manifest must exist;
//     a listed child ECR does not have is recorded with an empty digest.
//
// ImageNotFoundException (the tag is absent) is ErrImageNotFound; every
// other failure — auth, throttling, 5xx, network, a missing repository — is
// ErrRegistryUnavailable, never "absent". A single-platform manifest is
// returned with no platforms; VerifyMultiArch rejects it on its media type.
func (p *Provider) ResolveImage(ctx context.Context, t provider.ImageTarget) (provider.ResolvedImage, error) {
	const op = "ResolveImage"
	if t.Repository != p.cfg.Repository || t.Tag == "" {
		return provider.ResolvedImage{}, fail(provider.ErrInvalidRequest, op,
			fmt.Errorf("target %s is not in this provider's repository %s", t, p.cfg.Repository))
	}
	unavailable := func(what string, err error) error {
		return fail(provider.ErrRegistryUnavailable, op, fmt.Errorf("%s: %w", what, err))
	}

	desc, err := p.aws.ecr.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RegistryId:     aws.String(p.cfg.registryID),
		RepositoryName: aws.String(p.cfg.repositoryName),
		ImageIds:       []ecrtypes.ImageIdentifier{{ImageTag: aws.String(t.Tag)}},
	})
	if err != nil {
		if errorCode(err) == codeImageNotFound {
			return provider.ResolvedImage{}, fail(provider.ErrImageNotFound, op, fmt.Errorf("ecr describe images %s: %w", t.Tag, err))
		}
		return provider.ResolvedImage{}, unavailable("ecr describe images", err)
	}
	if len(desc.ImageDetails) == 0 || aws.ToString(desc.ImageDetails[0].ImageDigest) == "" {
		return provider.ResolvedImage{}, fail(provider.ErrImageNotFound, op, fmt.Errorf("ecr describe images %s: no image", t.Tag))
	}
	detail := desc.ImageDetails[0]
	img := provider.ResolvedImage{
		Digest:    aws.ToString(detail.ImageDigest),
		MediaType: aws.ToString(detail.ImageManifestMediaType),
		Platforms: map[string]string{},
	}
	if !provider.IsIndexMediaType(img.MediaType) {
		return img, nil
	}

	got, err := p.aws.ecr.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId:         aws.String(p.cfg.registryID),
		RepositoryName:     aws.String(p.cfg.repositoryName),
		ImageIds:           []ecrtypes.ImageIdentifier{{ImageDigest: aws.String(img.Digest)}},
		AcceptedMediaTypes: []string{provider.MediaTypeOCIIndex, provider.MediaTypeDockerManifestList},
	})
	if err != nil {
		return provider.ResolvedImage{}, unavailable("ecr batch get image (index)", err)
	}
	if len(got.Failures) > 0 {
		f := got.Failures[0]
		if f.FailureCode == ecrtypes.ImageFailureCodeImageNotFound {
			return provider.ResolvedImage{}, fail(provider.ErrImageNotFound, op, fmt.Errorf("index %s vanished: %s", img.Digest, aws.ToString(f.FailureReason)))
		}
		return provider.ResolvedImage{}, unavailable("ecr batch get image (index)", fmt.Errorf("%s: %s", f.FailureCode, aws.ToString(f.FailureReason)))
	}
	if len(got.Images) == 0 {
		return provider.ResolvedImage{}, unavailable("ecr batch get image (index)", errors.New("no image returned"))
	}
	var idx ociIndex
	if err := json.Unmarshal([]byte(aws.ToString(got.Images[0].ImageManifest)), &idx); err != nil {
		return provider.ResolvedImage{}, unavailable("decode index", err)
	}

	platforms, err := p.confirmChildren(ctx, idx)
	if err != nil {
		return provider.ResolvedImage{}, fail(provider.ErrRegistryUnavailable, op, err)
	}
	img.Platforms = platforms
	return img, nil
}

// confirmChildren lists the index's platforms (attestation entries
// excluded) and confirms each child manifest exists in the repository
// with one ecr:BatchGetImage. A child ECR reports ImageNotFound for is
// recorded with an empty digest; any other failure is returned.
func (p *Provider) confirmChildren(ctx context.Context, idx ociIndex) (map[string]string, error) {
	platforms := map[string]string{}
	children := map[string][]string{} // child digest → platform keys
	var ids []ecrtypes.ImageIdentifier
	for _, m := range idx.Manifests {
		if m.Platform == nil || m.Annotations[attestationAnnotation] == "attestation-manifest" {
			continue
		}
		key := platformKey(m.Platform.OS, m.Platform.Architecture, m.Platform.Variant)
		if key == provider.AttestationPlatform {
			continue
		}
		platforms[key] = ""
		if _, seen := children[m.Digest]; !seen {
			ids = append(ids, ecrtypes.ImageIdentifier{ImageDigest: aws.String(m.Digest)})
		}
		children[m.Digest] = append(children[m.Digest], key)
	}
	if len(ids) == 0 {
		return platforms, nil
	}
	kids, err := p.aws.ecr.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId:         aws.String(p.cfg.registryID),
		RepositoryName:     aws.String(p.cfg.repositoryName),
		ImageIds:           ids,
		AcceptedMediaTypes: []string{mediaTypeOCIManifest, mediaTypeDockerManifest},
	})
	if err != nil {
		return nil, fmt.Errorf("ecr batch get image (children): %w", err)
	}
	for _, f := range kids.Failures {
		if f.FailureCode != ecrtypes.ImageFailureCodeImageNotFound {
			return nil, fmt.Errorf("ecr batch get image (children): %s: %s", f.FailureCode, aws.ToString(f.FailureReason))
		}
	}
	for _, im := range kids.Images {
		if im.ImageId == nil {
			continue
		}
		d := aws.ToString(im.ImageId.ImageDigest)
		for _, key := range children[d] {
			platforms[key] = d
		}
	}
	return platforms, nil
}
