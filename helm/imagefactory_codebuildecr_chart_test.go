// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codebuild-ecr's two required settings (thread 149, 2027-01-01): prod
// turned the provider on without the API ServiceAccount's IRSA annotation
// (every AWS call failed) and without a webhooks.allowedImageRegistries
// entry for the ECR repository (the workspace webhook refused every built
// image). The chart now derives the allowlist entry and refuses to render
// without the annotation.

const (
	cbRepo   = "123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws"
	cbPrefix = "123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/"
	cbIRSA   = `
serviceAccount:
  api:
    annotations:
      eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/llmsafespaces-imagefactory-api
`
)

func codebuildECRValues(repositoryLine string) string {
	return `
imageFactory:
  provider: codebuild-ecr
  providers:
    codebuild-ecr:
      region: us-west-2
      projectName: llmsafespaces-imagefactory
      ` + repositoryLine + `
      contextBucket: llmsafespaces-imagefactory-contexts
`
}

// allowedRegistries returns the controller's --allowed-image-registries
// list, or nil when the flag is not rendered.
func allowedRegistries(t *testing.T, valuesYAML string) []string {
	t.Helper()
	for _, a := range findControllerArgs(t, helmTemplate(t, valuesYAML)) {
		if v, ok := strings.CutPrefix(a, "--allowed-image-registries="); ok {
			return strings.Split(v, ",")
		}
	}
	return nil
}

func TestCodeBuildECR_DerivesAllowedRegistry(t *testing.T) {
	got := allowedRegistries(t, codebuildECRValues("repository: "+cbRepo)+cbIRSA)
	assert.Equal(t, []string{"ghcr.io/lenaxia/", cbPrefix}, got,
		"the chart default is kept and the ECR repository's prefix is appended")

	// The prefix admits the provider's PullRef shape
	// (<repository>:<tag>@<digest>) under the webhook's "/"-boundary match.
	pull := cbRepo + ":s-abc-2026.12.1@sha256:" + strings.Repeat("0", 64)
	assert.True(t, strings.HasPrefix(pull, cbPrefix))

	t.Run("a single-segment repository derives the registry host", func(t *testing.T) {
		got := allowedRegistries(t, codebuildECRValues("repository: 123456789012.dkr.ecr.us-west-2.amazonaws.com/ws")+cbIRSA)
		assert.Equal(t, []string{"ghcr.io/lenaxia/", "123456789012.dkr.ecr.us-west-2.amazonaws.com/"}, got)
	})
	t.Run("the repository key matches case-insensitively, as the provider decodes it", func(t *testing.T) {
		got := allowedRegistries(t, codebuildECRValues("Repository: "+cbRepo)+cbIRSA)
		assert.Equal(t, []string{"ghcr.io/lenaxia/", cbPrefix}, got)
	})
	t.Run("an explicitly empty list still gets the derived entry", func(t *testing.T) {
		got := allowedRegistries(t, codebuildECRValues("repository: "+cbRepo)+cbIRSA+"webhooks:\n  allowedImageRegistries: []\n")
		assert.Equal(t, []string{cbPrefix}, got)
	})
}

func TestCodeBuildECR_MergesWithoutDuplicates(t *testing.T) {
	for name, tc := range map[string]struct {
		list string
		want []string
	}{
		"explicit list is merged": {
			list: "    - registry.k8s.io/\n    - ghcr.io/acme/\n",
			want: []string{"registry.k8s.io/", "ghcr.io/acme/", cbPrefix},
		},
		"entry already listed": {
			list: "    - ghcr.io/lenaxia/\n    - " + cbPrefix + "\n",
			want: []string{"ghcr.io/lenaxia/", cbPrefix},
		},
		"entry already listed without the trailing slash": {
			list: "    - " + strings.TrimSuffix(cbPrefix, "/") + "\n    - ghcr.io/lenaxia/\n",
			want: []string{strings.TrimSuffix(cbPrefix, "/"), "ghcr.io/lenaxia/"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			values := codebuildECRValues("repository: "+cbRepo) + cbIRSA + "webhooks:\n  allowedImageRegistries:\n" + tc.list
			assert.Equal(t, tc.want, allowedRegistries(t, values))
		})
	}
}

func TestCodeBuildECR_RequiresIRSAAnnotation(t *testing.T) {
	for name, values := range map[string]string{
		"no annotations": codebuildECRValues("repository: " + cbRepo),
		"other annotations only": codebuildECRValues("repository: "+cbRepo) + `
serviceAccount:
  api:
    annotations:
      example.com/owner: platform
`,
		"empty role ARN": codebuildECRValues("repository: "+cbRepo) + `
serviceAccount:
  api:
    annotations:
      eks.amazonaws.com/role-arn: ""
`,
	} {
		t.Run(name, func(t *testing.T) {
			err := helmTemplateErr(t, values)
			require.Error(t, err, "codebuild-ecr must not render without the API IRSA annotation")
			assert.Contains(t, err.Error(), `imageFactory.provider=codebuild-ecr needs IRSA: set serviceAccount.api.annotations."eks.amazonaws.com/role-arn"`)
		})
	}

	t.Run("an operator-managed ServiceAccount is not checked", func(t *testing.T) {
		values := codebuildECRValues("repository: "+cbRepo) + `
serviceAccount:
  api:
    create: false
    name: llmsafespaces-api-irsa
`
		assert.Equal(t, []string{"ghcr.io/lenaxia/", cbPrefix}, allowedRegistries(t, values))
	})
}

func TestCodeBuildECR_RequiresAnECRRepository(t *testing.T) {
	for name, tc := range map[string]struct{ line, want string }{
		"missing":       {"logGroup: /llmsafespaces/imagefactory", "imageFactory.provider=codebuild-ecr requires imageFactory.providers.codebuild-ecr.repository"},
		"unsubstituted": {`repository: "${IMAGE_FACTORY_ECR_REPO_URI}"`, "must be a private ECR repository URI"},
		"not ECR":       {"repository: ghcr.io/acme/ws", "must be a private ECR repository URI"},
		"carries a tag": {"repository: " + cbRepo + ":latest", "must be a private ECR repository URI"},
	} {
		t.Run(name, func(t *testing.T) {
			err := helmTemplateErr(t, codebuildECRValues(tc.line)+cbIRSA)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// Other providers (and the legacy keys) render the allowlist exactly as
// before and need no IRSA annotation — even with a codebuild-ecr subtree
// present but not selected.
func TestCodeBuildECR_OtherProvidersUnaffected(t *testing.T) {
	for name, values := range map[string]string{
		"chart defaults": "",
		"legacy keys":    legacyImageFactoryValues,
		"github-runner with a dormant codebuild-ecr subtree": `
imageFactory:
  provider: github-runner
  providers:
    github-runner:
      owner: lenaxia
      repo: llmsafespaces-images
      workflowId: image-build.yml
    codebuild-ecr:
      repository: ` + cbRepo + `
`,
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, helmTemplateErr(t, values), "no IRSA annotation is required")
			assert.Equal(t, []string{"ghcr.io/lenaxia/"}, allowedRegistries(t, values))
		})
	}
	t.Run("an explicit list passes through verbatim, duplicates included", func(t *testing.T) {
		values := "webhooks:\n  allowedImageRegistries:\n    - registry.k8s.io/\n    - registry.k8s.io/\n"
		assert.Equal(t, []string{"registry.k8s.io/", "registry.k8s.io/"}, allowedRegistries(t, values))
	})
	t.Run("an empty list still omits the flag", func(t *testing.T) {
		assert.Nil(t, allowedRegistries(t, "webhooks:\n  allowedImageRegistries: []\n"))
	})
}
