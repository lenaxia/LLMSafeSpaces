// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"slices"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// contract is THE LITERAL LIST mirrored from llmsafespaces-aws-cdk
// test/image-factory.test.ts (`const CONTRACT`, story S6, merged in
// lenaxia/llmsafespaces-aws-cdk#30) and lib/image-factory-buildspec.ts.
// Change both repositories together or neither (design §5.4).
var contract = struct {
	envNames          []string
	optionalEnvNames  []string // OPTIONAL_CONTRACT_ENV_NAMES (story S7, IAM-allowed only with the base mirror)
	exportedDigestVar string
	stagingTagPrefix  string
	platforms         []string
	tasks             []string // build-graph identifiers: TASK_AMD64, TASK_ARM64, TASK_MERGE
	contextPrefix     string   // CONTEXT_PREFIX (lib/image-factory-stack.ts)
	projectName       string   // IMAGE_FACTORY_PROJECT_NAME
	logGroup          string   // IMAGE_FACTORY_LOG_GROUP_NAME
}{
	envNames:          []string{"BUILD_ID", "IMAGE_REPO", "IMAGE_TAG"},
	optionalEnvNames:  []string{"BASE_CONTEXT"},
	exportedDigestVar: "IMAGE_DIGEST",
	stagingTagPrefix:  "staging-",
	platforms:         []string{"linux/amd64", "linux/arm64"},
	tasks:             []string{"amd64", "arm64", "merge"},
	contextPrefix:     "contexts/",
	projectName:       "llmsafespaces-imagefactory",
	logGroup:          "/llmsafespaces/imagefactory",
}

func TestBuildspecContract(t *testing.T) {
	if !slices.Equal(EnvNames, contract.envNames) {
		t.Errorf("EnvNames %v, contract %v", EnvNames, contract.envNames)
	}
	if !slices.Equal(OptionalEnvNames, contract.optionalEnvNames) {
		t.Errorf("OptionalEnvNames %v, contract %v", OptionalEnvNames, contract.optionalEnvNames)
	}
	if ExportedDigest != contract.exportedDigestVar {
		t.Errorf("ExportedDigest %q, contract %q", ExportedDigest, contract.exportedDigestVar)
	}
	if StagingTagPrefix != contract.stagingTagPrefix {
		t.Errorf("StagingTagPrefix %q, contract %q", StagingTagPrefix, contract.stagingTagPrefix)
	}
	if got := []string{TaskAmd64, TaskArm64, TaskMerge}; !slices.Equal(got, contract.tasks) {
		t.Errorf("tasks %v, contract %v", got, contract.tasks)
	}
	if ContextPrefix != contract.contextPrefix {
		t.Errorf("ContextPrefix %q, contract %q", ContextPrefix, contract.contextPrefix)
	}
	// The platform pair is the core's multi-arch contract, and each arch
	// task builds exactly its half of it.
	if !slices.Equal(provider.Platforms(), contract.platforms) {
		t.Errorf("provider.Platforms() %v, contract %v", provider.Platforms(), contract.platforms)
	}
	if got := []string{TaskPlatform(TaskAmd64), TaskPlatform(TaskArm64)}; !slices.Equal(got, contract.platforms) {
		t.Errorf("task platforms %v, contract %v", got, contract.platforms)
	}
	if TaskPlatform(TaskMerge) != "" {
		t.Errorf("the merge task builds no platform")
	}
	// The test world uses the CDK's names, so the fakes model the real
	// project.
	if fakeProject != contract.projectName || fakeLogGroup != contract.logGroup {
		t.Errorf("fake project/log group %q %q, CDK %q %q", fakeProject, fakeLogGroup, contract.projectName, contract.logGroup)
	}
}
