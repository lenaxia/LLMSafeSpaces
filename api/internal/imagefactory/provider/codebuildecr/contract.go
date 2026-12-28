// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

// The buildspec contract (design §5.4). The buildspec is CDK-owned
// (llmsafespaces-aws-cdk lib/image-factory-buildspec.ts, story S6) and
// inline in the CodeBuild project; this provider never sends one (IAM
// denies codebuild:source.buildspec). These constants are the whole
// interface between the two repositories, and both repositories test
// against the same list (contract_test.go here, test/image-factory.test.ts
// there).
const (
	// EnvBuildID is the API's BuildID; the build tasks tag their staging
	// pushes with it.
	EnvBuildID = "BUILD_ID"
	// EnvImageRepo is the ECR repository URI the batch pushes to
	// ("<acct>.dkr.ecr.<region>.amazonaws.com/llmsafespaces/ws").
	EnvImageRepo = "IMAGE_REPO"
	// EnvImageTag is the final, immutable content tag; only the merge
	// task writes it, and only after both platforms are pushed.
	EnvImageTag = "IMAGE_TAG"

	// ExportedDigest is the variable the merge task exports: the index
	// digest it pushed. The core cross-checks it against the registry,
	// which stays authoritative (§3.11).
	ExportedDigest = "IMAGE_DIGEST"

	// StagingTagPrefix prefixes the per-arch staging tags
	// ("staging-<BuildID>-amd64"). The repository's tag immutability
	// excludes it, and a lifecycle rule reaps it after 3 days (§5.7).
	StagingTagPrefix = "staging-"

	// Build-graph task identifiers.
	TaskAmd64 = "amd64"
	TaskArm64 = "arm64"
	TaskMerge = "merge"
)

// EnvNames is every environment variable the provider overrides on
// StartBuildBatch, in the order it sends them. IAM denies any other name
// (§5.10, OnlyContractEnvNames). There is no ARCHS variable: the graph
// always builds both platforms.
var EnvNames = []string{EnvBuildID, EnvImageRepo, EnvImageTag}

// taskPlatforms maps a build task identifier to the platform it builds
// natively (LINUX_CONTAINER = x86_64, ARM_CONTAINER = Graviton). It is
// the fixed linux/amd64 + linux/arm64 pair of the multi-arch contract.
var taskPlatforms = map[string]string{
	TaskAmd64: "linux/amd64",
	TaskArm64: "linux/arm64",
}

// TaskPlatform reports the platform a build-graph task builds, or "" for
// the merge task (and anything unknown).
func TaskPlatform(identifier string) string { return taskPlatforms[identifier] }
