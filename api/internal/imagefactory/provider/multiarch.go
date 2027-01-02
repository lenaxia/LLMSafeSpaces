// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"fmt"
	"strings"
)

// Media types of a multi-platform image.
const (
	MediaTypeOCIIndex           = "application/vnd.oci.image.index.v1+json"
	MediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
	// AttestationPlatform is the platform buildx gives attestation
	// manifests inside an index. It is never a real platform.
	AttestationPlatform = "unknown/unknown"
)

// requiredPlatforms is the core's own copy of the contract, so a caller
// mutating the exported RequiredPlatforms slice cannot weaken
// VerifyMultiArch or New's capability check.
var requiredPlatforms = [...]string{"linux/amd64", "linux/arm64"}

// RequiredPlatforms is the multi-arch contract (owner ruling 2026-12-27):
// every image the factory produces, through any provider, is an index
// holding at least these platforms. Core-owned and not configurable. The
// core sends exactly this list in DispatchRequest.Architectures. Treat it
// as read-only; the core's checks use an internal copy.
var RequiredPlatforms = append([]string(nil), requiredPlatforms[:]...)

// Platforms returns a fresh copy of the contract's platform list, built
// from the core's internal copy: what buildsvc.Start sends in every
// DispatchRequest.Architectures, unaffected by a caller that mutated the
// exported RequiredPlatforms slice.
func Platforms() []string { return append([]string(nil), requiredPlatforms[:]...) }

// IsIndexMediaType reports whether mt is an OCI image index or a Docker
// manifest list.
func IsIndexMediaType(mt string) bool {
	return mt == MediaTypeOCIIndex || mt == MediaTypeDockerManifestList
}

// VerifyMultiArch is the ONE implementation of the multi-arch contract
// check, called by the core on every success path (callback, poll,
// AdoptExisting). Providers do not reimplement it. It returns an *Error of
// kind ErrIncompleteImage when the image is not an index, when a required
// platform is absent, or when a required platform's child manifest is
// missing (an empty digest in Platforms). Attestation entries are
// ignored, and a variant ("linux/arm64/v8") satisfies its os/arch.
func VerifyMultiArch(img ResolvedImage) error {
	if img.Digest == "" {
		return incomplete("the resolved image has no digest")
	}
	if !IsIndexMediaType(img.MediaType) {
		mt := img.MediaType
		if mt == "" {
			mt = "an unknown media type"
		}
		return incomplete(fmt.Sprintf("%s is not an image index", mt))
	}
	var missing, noChild []string
	for _, want := range requiredPlatforms {
		switch platformState(img.Platforms, want) {
		case platformAbsent:
			missing = append(missing, want)
		case platformNoChild:
			noChild = append(noChild, want)
		}
	}
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "missing "+strings.Join(missing, ", "))
	}
	if len(noChild) > 0 {
		problems = append(problems, "child manifest missing for "+strings.Join(noChild, ", "))
	}
	if len(problems) > 0 {
		return incomplete(strings.Join(problems, "; "))
	}
	return nil
}

func incomplete(msg string) error {
	return Errorf(ErrIncompleteImage, "", "VerifyMultiArch", "multi-arch contract: %s", msg)
}

type platformPresence int

const (
	platformAbsent platformPresence = iota
	platformNoChild
	platformPresent
)

// platformState finds want ("os/arch") in platforms, accepting an exact
// key or a variant key ("os/arch/<variant>"). A present child beats a
// listed-but-missing one.
func platformState(platforms map[string]string, want string) platformPresence {
	state := platformAbsent
	for key, digest := range platforms {
		if key == AttestationPlatform {
			continue
		}
		if key != want && !strings.HasPrefix(key, want+"/") {
			continue
		}
		if digest != "" {
			return platformPresent
		}
		state = platformNoChild
	}
	return state
}

// MissingRequiredPlatforms reports which RequiredPlatforms entries archs
// lacks (nil when archs is a superset). It is the one superset check the
// core applies to provider capabilities (New) and to the admin platform
// config (handlers' SetPlatformConfig, design §3.11 "Input").
func MissingRequiredPlatforms(archs []string) []string { return missingRequired(archs) }

// missingRequired reports which RequiredPlatforms entries archs lacks.
func missingRequired(archs []string) []string {
	have := make(map[string]bool, len(archs))
	for _, a := range archs {
		have[a] = true
	}
	var missing []string
	for _, want := range requiredPlatforms {
		if !have[want] {
			missing = append(missing, want)
		}
	}
	return missing
}
