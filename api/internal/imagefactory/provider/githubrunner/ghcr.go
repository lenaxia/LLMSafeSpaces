// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// ghcrResolver reads image indexes from an OCI Distribution registry
// (ghcr shape: anonymous pull token, then the manifest). Moved from
// imagefactory/registry.go (HTTPManifestResolver), whose token flow and
// Accept headers it keeps. Two changes, both required by the provider
// contract (design §3.2, §3.11):
//
//   - it GETs the tag's manifest (was a HEAD) and parses the index's
//     platforms, then HEADs each platform's child manifest;
//   - its errors are classified: ErrImageNotFound only when the registry
//     confirms the tag is absent, ErrRegistryUnavailable for everything
//     else (token refused, 5xx, network). It never conflates the two.
//
// In story S3 nothing on the production success path calls it (success
// is applied from the callback, as today); story S3b puts it behind the
// core's verify gate.
type ghcrResolver struct {
	// Base is the registry API origin used when the image ref names no
	// host, e.g. "https://ghcr.io".
	Base string
	// Client is the HTTP client; a default with a 15s timeout is used
	// when nil.
	Client *http.Client
}

type registryToken struct {
	Token string `json:"token"`
}

// manifestAccept is the Accept list the resolver has always sent: index
// and list first, then single-platform manifests.
var manifestAccept = strings.Join([]string{
	provider.MediaTypeOCIIndex,
	provider.MediaTypeDockerManifestList,
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// maxManifestBytes caps a manifest body read (an index is a few KiB).
const maxManifestBytes = 4 << 20

// errAbsent marks a registry answer that confirms the tag is absent.
var errAbsent = errors.New("not found")

// splitImage derives the registry origin and bare repository from an image
// reference whose first path segment is a registry host
// ("ghcr.io/acme/base"). A bare repo ("acme/base") uses r.Base (ghcr.io
// by default).
func (r *ghcrResolver) splitImage(image string) (base, repo string) {
	base, repo = r.Base, image
	if first := strings.SplitN(image, "/", 2); len(first) == 2 &&
		(strings.Contains(first[0], ".") || strings.Contains(first[0], ":")) {
		base = "https://" + first[0]
		repo = first[1]
	}
	if base == "" {
		base = "https://ghcr.io"
	}
	return base, repo
}

func (r *ghcrResolver) client() *http.Client {
	if r.Client == nil {
		return &http.Client{Timeout: 15 * time.Second}
	}
	return r.Client
}

// token fetches an anonymous pull token for repo. Any failure is the
// registry being unreadable, never the image being absent.
func (r *ghcrResolver) token(ctx context.Context, base, repo string) (string, error) {
	tokenURL := fmt.Sprintf("%s/token?scope=repository:%s:pull", base, repo)
	treq, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", fmt.Errorf("registry token request: %w", err)
	}
	tresp, err := r.client().Do(treq)
	if err != nil {
		return "", fmt.Errorf("registry token fetch: %w", err)
	}
	defer func() { _ = tresp.Body.Close() }()
	if tresp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry token fetch: status %d", tresp.StatusCode)
	}
	var tok registryToken
	if err := json.NewDecoder(tresp.Body).Decode(&tok); err != nil {
		return "", fmt.Errorf("registry token decode: %w", err)
	}
	if tok.Token == "" {
		return "", fmt.Errorf("registry token decode: empty token")
	}
	return tok.Token, nil
}

// manifest requests /v2/<repo>/manifests/<ref>. A 404 is errAbsent; any
// other non-200 status is an unavailable registry. The caller closes the
// body.
func (r *ghcrResolver) manifest(ctx context.Context, method, base, repo, ref, token string) (*http.Response, error) {
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", base, repo, ref)
	mreq, err := http.NewRequestWithContext(ctx, method, manifestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("manifest request: %w", err)
	}
	mreq.Header.Set("Authorization", "Bearer "+token)
	mreq.Header.Set("Accept", manifestAccept)
	mresp, err := r.client().Do(mreq)
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", strings.ToLower(method), err)
	}
	if mresp.StatusCode == http.StatusOK {
		return mresp, nil
	}
	_ = mresp.Body.Close()
	if mresp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("manifest %s %s: %w (status 404)", strings.ToLower(method), ref, errAbsent)
	}
	return nil, fmt.Errorf("manifest %s %s: status %d", strings.ToLower(method), ref, mresp.StatusCode)
}

// ociIndex is the subset of an OCI image index / Docker manifest list the
// resolver reads.
type ociIndex struct {
	MediaType string `json:"mediaType"`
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

// attestationAnnotation marks a buildx attestation manifest in an index.
const attestationAnnotation = "vnd.docker.reference.type"

// resolve reads image:tag and returns the index digest, its media type and
// its platforms ("os/arch[/variant]" → child digest, attestation entries
// excluded). A listed child the registry does not have is recorded with an
// empty digest. A single-platform manifest is returned with no platforms;
// VerifyMultiArch rejects it on its media type.
//
// Errors wrap errAbsent only when the registry confirmed the TAG is absent.
func (r *ghcrResolver) resolve(ctx context.Context, image, tag string) (provider.ResolvedImage, error) {
	base, repo := r.splitImage(image)
	token, err := r.token(ctx, base, repo)
	if err != nil {
		return provider.ResolvedImage{}, err
	}
	mresp, err := r.manifest(ctx, http.MethodGet, base, repo, tag, token)
	if err != nil {
		return provider.ResolvedImage{}, err
	}
	defer func() { _ = mresp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(mresp.Body, maxManifestBytes))
	if err != nil {
		return provider.ResolvedImage{}, fmt.Errorf("manifest read: %w", err)
	}
	digest := mresp.Header.Get("Docker-Content-Digest")
	if digest == "" {
		return provider.ResolvedImage{}, fmt.Errorf("manifest get: no docker-content-digest header")
	}
	var idx ociIndex
	if err := json.Unmarshal(body, &idx); err != nil {
		return provider.ResolvedImage{}, fmt.Errorf("manifest decode: %w", err)
	}
	mediaType := idx.MediaType
	if mediaType == "" {
		mediaType = strings.TrimSpace(strings.Split(mresp.Header.Get("Content-Type"), ";")[0])
	}
	img := provider.ResolvedImage{Digest: digest, MediaType: mediaType, Platforms: map[string]string{}}
	if !provider.IsIndexMediaType(mediaType) {
		return img, nil
	}
	for _, m := range idx.Manifests {
		if m.Platform == nil || m.Annotations[attestationAnnotation] == "attestation-manifest" {
			continue
		}
		key := m.Platform.OS + "/" + m.Platform.Architecture
		if m.Platform.Variant != "" {
			key += "/" + m.Platform.Variant
		}
		if key == provider.AttestationPlatform {
			continue
		}
		child, err := r.manifest(ctx, http.MethodHead, base, repo, m.Digest, token)
		switch {
		case err == nil:
			_ = child.Body.Close()
			img.Platforms[key] = m.Digest
		case errors.Is(err, errAbsent):
			img.Platforms[key] = "" // listed, but the child manifest is missing
		default:
			return provider.ResolvedImage{}, err
		}
	}
	return img, nil
}
