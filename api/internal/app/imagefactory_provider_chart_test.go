// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/githubrunner"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
)

// Chart → boot (image-factory story S3, design §3.6): the API config the
// chart renders from imageFactory values is loaded exactly as the pod
// loads it (config.Load on the ConfigMap's config.yaml), and then boots
// (New) or selects the provider on it.

const testSyntheticPin = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// renderAPIConfig runs `helm template` on the repo chart with valuesYAML
// and writes the API ConfigMap's config.yaml to a temp file.
func renderAPIConfig(t *testing.T, valuesYAML string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH; skipping chart → boot test")
	}
	_, thisFile, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "helm")
	dir := t.TempDir()
	values := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte(valuesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("helm", "template", "test-release", chart, "-n", "test-ns", "--kube-version", "1.35.0", "-f", values,
		"--set", "api.config.security.allowedOrigins[0]=https://chart-test.invalid",
		"--set", "controller.agentdDelivery.image=ghcr.io/lenaxia/llmsafespaces/agentd"+testSyntheticPin,
		"--set", "controller.opencodeDelivery.image=ghcr.io/lenaxia/llmsafespaces/opencode"+testSyntheticPin,
		"--set", "controller.piDelivery.image=ghcr.io/lenaxia/llmsafespaces/pi"+testSyntheticPin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	for _, doc := range strings.Split(stdout.String(), "\n---") {
		var m struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		}
		if yaml.Unmarshal([]byte(doc), &m) != nil || m.Kind != "ConfigMap" || !strings.HasSuffix(m.Metadata.Name, "-api-config") {
			continue
		}
		path := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(path, []byte(m.Data["config.yaml"]), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Fatal("api ConfigMap not rendered")
	return ""
}

func loadRendered(t *testing.T, valuesYAML string) *config.Config {
	t.Helper()
	cfg, err := config.Load(renderAPIConfig(t, valuesYAML))
	if err != nil {
		t.Fatalf("config.Load of the rendered config.yaml: %v", err)
	}
	return cfg
}

// The third chart criterion: an unknown provider name makes the API fail
// to boot with the registry's "registered:" message — before any
// infrastructure is touched.
func TestImageFactoryChart_UnknownProviderFailsBoot(t *testing.T) {
	t.Setenv("LLMSAFESPACES_MASTER_SECRET", "abcdefghijklmnopqrstuvwxyz012345")
	t.Setenv("LLMSAFESPACES_DEK_MASTER_KEY", "")
	t.Setenv(masterSecretFileEnv, "")
	cfg := loadRendered(t, "imageFactory:\n  provider: codebuld-ecr\n")
	if cfg.ImageFactory.Provider != "codebuld-ecr" {
		t.Fatalf("rendered config lost the provider: %q", cfg.ImageFactory.Provider)
	}
	log, _ := logger.NewObserved()
	_, err := New(cfg, log)
	if err == nil {
		t.Fatal("app.New booted with an unregistered imageFactory.provider")
	}
	want := `imageFactory.provider "codebuld-ecr" is not a registered provider (registered: codebuild-ecr, github-runner)`
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("boot error = %q, want it to contain %q", err, want)
	}
	if strings.Contains(err.Error(), "kubernetes") || strings.Contains(err.Error(), "kubeconfig") {
		t.Fatalf("selection must fail before infrastructure: %v", err)
	}
}

// An explicit provider with an invalid subtree is fatal too (design §3.6
// step 4), with the provider-prefixed field error.
func TestImageFactoryChart_InvalidProviderConfigFailsBoot(t *testing.T) {
	t.Setenv("LLMSAFESPACES_MASTER_SECRET", "abcdefghijklmnopqrstuvwxyz012345")
	t.Setenv("LLMSAFESPACES_DEK_MASTER_KEY", "")
	t.Setenv(masterSecretFileEnv, "")
	cfg := loadRendered(t, "imageFactory:\n  provider: github-runner\n  providers:\n    github-runner:\n      repo: images\n      workflowId: image-build.yml\n")
	log, _ := logger.NewObserved()
	_, err := New(cfg, log)
	if err == nil || !strings.Contains(err.Error(), "github-runner: invalid config: owner is required") {
		t.Fatalf("boot error = %v, want the provider-prefixed owner error", err)
	}
}

// The passthrough reaches the provider: the rendered providers subtree
// (Viper lower-cases its keys) builds github-runner with those values.
func TestImageFactoryChart_ProviderPassthroughSelects(t *testing.T) {
	t.Setenv(githubrunner.AppIDEnv, "12345")
	t.Setenv(githubrunner.PrivateKeyEnv, "pem-fixture-not-parsed-at-boot")
	cfg := loadRendered(t, `
imageFactory:
  provider: github-runner
  providers:
    github-runner:
      owner: acme
      repo: images
      workflowId: build.yml
      imageRepo: ghcr.io/acme/images/ws
`)
	log, _ := logger.NewObserved()
	sel, err := selectImageFactoryProvider(cfg, log)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if !sel.Explicit || sel.Provider == nil || sel.Provider.Name() != "github-runner" {
		t.Fatalf("selection = %+v, want explicit github-runner", sel)
	}
	if got := sel.Provider.ImageTarget(provider.BuildKey{Hash: "s-1", BaseVersion: "v"}).String(); got != "ghcr.io/acme/images/ws:s-1-v" {
		t.Fatalf("ImageTarget = %q: the passthrough imageRepo did not reach the provider", got)
	}
}

// testIRSAValues is the API ServiceAccount's IRSA annotation: the chart
// refuses to render codebuild-ecr without it (thread 149).
const testIRSAValues = `
serviceAccount:
  api:
    annotations:
      eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/llmsafespaces-imagefactory-api
`

// The S9 HelmRelease shape (design §5.10) renders through the chart and
// Viper (lower-cased keys, a YAML integer maxInFlight) and selects
// codebuild-ecr with no secret and no network I/O at boot.
func TestImageFactoryChart_CodeBuildECRSelects(t *testing.T) {
	cfg := loadRendered(t, `
imageFactory:
  provider: codebuild-ecr
  providers:
    codebuild-ecr:
      region: us-west-2
      projectName: llmsafespaces-imagefactory
      repository: 123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws
      contextBucket: llmsafespaces-imagefactory-contexts
      logGroup: /llmsafespaces/imagefactory
      maxInFlight: 10
`+testIRSAValues)
	log, _ := logger.NewObserved()
	sel, err := selectImageFactoryProvider(cfg, log)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if !sel.Explicit || sel.Provider == nil || sel.Provider.Name() != "codebuild-ecr" {
		t.Fatalf("selection = %+v, want explicit codebuild-ecr", sel)
	}
	want := "123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws:s-1-v"
	if got := sel.Provider.ImageTarget(provider.BuildKey{Hash: "s-1", BaseVersion: "v"}).String(); got != want {
		t.Fatalf("ImageTarget = %q, want %q", got, want)
	}
}

// Story S7: the optional baseMirror list survives the chart passthrough
// and Viper (a list of maps — a registry host cannot be a Viper map key),
// and a mirror outside the factory's registry fails boot like any other
// invalid provider config.
func TestImageFactoryChart_CodeBuildECRBaseMirror(t *testing.T) {
	values := func(mirror string) string {
		return `
imageFactory:
  provider: codebuild-ecr
  providers:
    codebuild-ecr:
      region: us-west-2
      projectName: llmsafespaces-imagefactory
      repository: 123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws
      contextBucket: llmsafespaces-imagefactory-contexts
      baseMirror:
        - upstream: ghcr.io/lenaxia/llmsafespaces/base
          mirror: ` + mirror + `
` + testIRSAValues
	}
	log, _ := logger.NewObserved()
	sel, err := selectImageFactoryProvider(loadRendered(t, values("123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/base")), log)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if sel.Provider == nil || sel.Provider.Name() != "codebuild-ecr" {
		t.Fatalf("selection = %+v, want codebuild-ecr", sel)
	}
	_, err = selectImageFactoryProvider(loadRendered(t, values("210987654321.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/base")), log)
	if err == nil || !strings.Contains(err.Error(), "baseMirror[0].mirror") {
		t.Fatalf("select with a foreign mirror: %v, want a baseMirror boot error", err)
	}
}

// Legacy-only values keep today's gate: no App credentials → builds
// disabled (never a boot failure); with them → github-runner from the
// legacy keys.
func TestImageFactoryChart_LegacySelection(t *testing.T) {
	values := `
imageFactory:
  imageRepo: ghcr.io/acme/images/ws
  ghDispatcher:
    owner: acme
    repo: images
    appCredentials:
      secretName: if-gh-app
`
	log, _ := logger.NewObserved()

	t.Setenv(githubrunner.AppIDEnv, "")
	t.Setenv(githubrunner.PrivateKeyEnv, "")
	sel, err := selectImageFactoryProvider(loadRendered(t, values), log)
	if err != nil || sel.Provider != nil || sel.Disabled == nil {
		t.Fatalf("without credentials: sel=%+v err=%v, want builds disabled and no boot error", sel, err)
	}

	t.Setenv(githubrunner.AppIDEnv, "12345")
	t.Setenv(githubrunner.PrivateKeyEnv, "pem-fixture-not-parsed-at-boot")
	cfg := loadRendered(t, values)
	sel, err = selectImageFactoryProvider(cfg, log)
	if err != nil || sel.Provider == nil || sel.Explicit {
		t.Fatalf("with credentials: sel=%+v err=%v, want legacy github-runner", sel, err)
	}
	if got := sel.Provider.ImageTarget(provider.BuildKey{Hash: "s-1", BaseVersion: "v"}).String(); got != "ghcr.io/acme/images/ws:s-1-v" {
		t.Fatalf("legacy imageRepo not synthesized: %q", got)
	}
	if got := imageFactoryCallbackURL(cfg); got != "/internal/image-factory" {
		t.Fatalf("core callback URL = %q, want today's default", got)
	}
}
