// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"errors"
	"strings"
	"testing"
)

const (
	dAMD = "sha256:aaaa"
	dARM = "sha256:bbbb"
	dIdx = "sha256:1111"
)

func TestVerifyMultiArch(t *testing.T) {
	cases := []struct {
		name    string
		img     ResolvedImage
		wantErr string // "" = passes; otherwise a substring of the message
	}{
		{
			name: "OCI index with both platforms passes",
			img:  ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": dARM}},
		},
		{
			name: "Docker manifest list with both platforms passes",
			img:  ResolvedImage{Digest: dIdx, MediaType: MediaTypeDockerManifestList, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": dARM}},
		},
		{
			name: "extra platforms are allowed",
			img:  ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": dARM, "linux/s390x": "sha256:cccc"}},
		},
		{
			name: "attestation entries are ignored",
			img: ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{
				"linux/amd64": dAMD, "linux/arm64": dARM, AttestationPlatform: "",
			}},
		},
		{
			name: "a variant key satisfies its os/arch",
			img:  ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64/v8": dARM}},
		},
		{
			name:    "amd64 only fails, naming arm64",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD}},
			wantErr: "multi-arch contract: missing linux/arm64",
		},
		{
			name:    "arm64 only fails, naming amd64",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/arm64": dARM}},
			wantErr: "missing linux/amd64",
		},
		{
			name:    "an index of attestations only fails, naming both",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{AttestationPlatform: dAMD}},
			wantErr: "missing linux/amd64, linux/arm64",
		},
		{
			name:    "an empty index fails",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex},
			wantErr: "missing linux/amd64, linux/arm64",
		},
		{
			name:    "a plain OCI manifest fails even if its one platform is required",
			img:     ResolvedImage{Digest: dAMD, MediaType: "application/vnd.oci.image.manifest.v1+json", Platforms: map[string]string{"linux/amd64": dAMD}},
			wantErr: "application/vnd.oci.image.manifest.v1+json is not an image index",
		},
		{
			name:    "a plain Docker v2 manifest fails",
			img:     ResolvedImage{Digest: dAMD, MediaType: "application/vnd.docker.distribution.manifest.v2+json", Platforms: map[string]string{"linux/amd64": dAMD}},
			wantErr: "is not an image index",
		},
		{
			name:    "an unknown media type fails",
			img:     ResolvedImage{Digest: dIdx, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": dARM}},
			wantErr: "an unknown media type is not an image index",
		},
		{
			name:    "a missing arm64 child manifest fails",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": ""}},
			wantErr: "child manifest missing for linux/arm64",
		},
		{
			name:    "a missing child under a variant key fails",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64/v8": ""}},
			wantErr: "child manifest missing for linux/arm64",
		},
		{
			name:    "missing platform and missing child are both reported",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": ""}},
			wantErr: "missing linux/arm64; child manifest missing for linux/amd64",
		},
		{
			name:    "no index digest fails",
			img:     ResolvedImage{MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm64": dARM}},
			wantErr: "no digest",
		},
		{
			name:    "the zero value fails",
			wantErr: "no digest",
		},
		{
			name:    "a near-miss key (linux/arm) does not satisfy linux/arm64",
			img:     ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD, "linux/arm": dARM, "linux/arm64x": dARM}},
			wantErr: "missing linux/arm64",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyMultiArch(tc.img)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("VerifyMultiArch: unexpected error %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("VerifyMultiArch passed; want ErrIncompleteImage containing %q", tc.wantErr)
			}
			if !errors.Is(err, ErrIncompleteImage) {
				t.Fatalf("error %v is not ErrIncompleteImage", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Op != "VerifyMultiArch" || pe.Provider != "" {
				t.Fatalf("error %#v: want *Error{Op: VerifyMultiArch, Provider: \"\"}", err)
			}
		})
	}
}

// A caller mutating the exported slice must not weaken the core's check.
func TestVerifyMultiArch_ExportedSliceMutationDoesNotWeakenContract(t *testing.T) {
	saved := append([]string(nil), RequiredPlatforms...)
	t.Cleanup(func() { RequiredPlatforms = saved })
	RequiredPlatforms[1] = "linux/amd64"
	RequiredPlatforms = RequiredPlatforms[:1]

	err := VerifyMultiArch(ResolvedImage{Digest: dIdx, MediaType: MediaTypeOCIIndex, Platforms: map[string]string{"linux/amd64": dAMD}})
	if !errors.Is(err, ErrIncompleteImage) {
		t.Fatalf("after mutating RequiredPlatforms, an amd64-only index passed: %v", err)
	}
	if got := missingRequired([]string{"linux/amd64"}); len(got) != 1 || got[0] != "linux/arm64" {
		t.Fatalf("missingRequired after mutation = %v, want [linux/arm64]", got)
	}
}

func TestRequiredPlatforms_IsTheOwnerRuling(t *testing.T) {
	want := []string{"linux/amd64", "linux/arm64"}
	if len(RequiredPlatforms) != len(want) || RequiredPlatforms[0] != want[0] || RequiredPlatforms[1] != want[1] {
		t.Fatalf("RequiredPlatforms = %v, want %v", RequiredPlatforms, want)
	}
}

func TestMissingRequired(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"linux/amd64", "linux/arm64"}, ""},
		{[]string{"linux/arm64", "linux/amd64", "linux/riscv64"}, ""},
		{[]string{"linux/amd64"}, "linux/arm64"},
		{nil, "linux/amd64,linux/arm64"},
		{[]string{"linux/arm64/v8", "linux/amd64"}, "linux/arm64"}, // capabilities name platforms exactly
	}
	for _, tc := range cases {
		if got := strings.Join(missingRequired(tc.in), ","); got != tc.want {
			t.Errorf("missingRequired(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsIndexMediaType(t *testing.T) {
	for mt, want := range map[string]bool{
		MediaTypeOCIIndex:                                      true,
		MediaTypeDockerManifestList:                            true,
		"application/vnd.oci.image.manifest.v1+json":           false,
		"application/vnd.docker.distribution.manifest.v2+json": false,
		"": false,
	} {
		if got := IsIndexMediaType(mt); got != want {
			t.Errorf("IsIndexMediaType(%q) = %v, want %v", mt, got, want)
		}
	}
}

// Platforms (what buildsvc.Start dispatches) and MissingRequiredPlatforms
// (the admin platform-config check) are built from the internal copy: a
// caller mutating RequiredPlatforms cannot narrow either, and Platforms
// hands out a fresh slice each time.
func TestPlatformsAndMissingRequired_UseTheInternalCopy(t *testing.T) {
	saved := append([]string(nil), RequiredPlatforms...)
	t.Cleanup(func() { RequiredPlatforms = saved })
	RequiredPlatforms = []string{"linux/amd64"}

	p := Platforms()
	if strings.Join(p, ",") != "linux/amd64,linux/arm64" {
		t.Fatalf("Platforms() = %v after mutating RequiredPlatforms", p)
	}
	p[0] = "x"
	if Platforms()[0] != "linux/amd64" {
		t.Fatal("Platforms() must return a fresh copy")
	}
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"linux/amd64"}, "linux/arm64"},
		{nil, "linux/amd64,linux/arm64"},
		{[]string{"linux/arm64", "linux/riscv64", "linux/amd64"}, ""},
	} {
		if got := strings.Join(MissingRequiredPlatforms(tc.in), ","); got != tc.want {
			t.Errorf("MissingRequiredPlatforms(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
