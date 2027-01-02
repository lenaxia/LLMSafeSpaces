// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build imagefactory_live

// The codebuild-ecr live test (design §8 story S4, third criterion). It
// runs the real provider against the real S6 stack (ImageFactoryStack:
// the llmsafespaces-imagefactory CodeBuild project, the context bucket,
// the llmsafespaces/ws ECR repository, the /llmsafespaces/imagefactory
// log group) and resolves the design's [verify] spike items. It is never
// part of CI: it costs real build minutes (~$0.15–0.25 per build, §5.9)
// and needs AWS credentials for ImageFactoryApiRole.
//
// Run it (see README.md, "Live test", for the full procedure):
//
//	IMAGEFACTORY_LIVE_REPOSITORY=<acct>.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws \
//	IMAGEFACTORY_LIVE_BUCKET=<context bucket> \
//	IMAGEFACTORY_LIVE_ROLE_ARN=<ImageFactoryApiRole ARN> \
//	go test -tags imagefactory_live -run TestLive -v -timeout 90m \
//	  ./api/internal/imagefactory/provider/codebuildecr/
package codebuildecr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// liveEnv reads the live test's configuration; it skips when the
// required values are absent.
func liveEnv(t *testing.T) (raw map[string]any, timeout time.Duration) {
	t.Helper()
	get := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	repo, bucket := get("IMAGEFACTORY_LIVE_REPOSITORY", ""), get("IMAGEFACTORY_LIVE_BUCKET", "")
	if repo == "" || bucket == "" {
		t.Skip("set IMAGEFACTORY_LIVE_REPOSITORY and IMAGEFACTORY_LIVE_BUCKET (the S6 stack's IMAGE_FACTORY_ECR_REPO_URI and IMAGE_FACTORY_CONTEXT_BUCKET) to run the live test")
	}
	raw = map[string]any{
		"region":        get("IMAGEFACTORY_LIVE_REGION", "us-west-2"),
		"projectName":   get("IMAGEFACTORY_LIVE_PROJECT", "llmsafespaces-imagefactory"),
		"repository":    repo,
		"contextBucket": bucket,
		"logGroup":      get("IMAGEFACTORY_LIVE_LOG_GROUP", "/llmsafespaces/imagefactory"),
	}
	if role := get("IMAGEFACTORY_LIVE_ROLE_ARN", ""); role != "" {
		raw["roleArn"] = role
	}
	timeout, err := time.ParseDuration(get("IMAGEFACTORY_LIVE_TIMEOUT", "60m"))
	if err != nil {
		t.Fatalf("IMAGEFACTORY_LIVE_TIMEOUT: %v", err)
	}
	return raw, timeout
}

// live is one live session: the provider exactly as app.go builds it,
// plus a raw CodeBuild client (same credentials) for inspecting batches.
type live struct {
	t       *testing.T
	p       provider.ImageFactoryProvider
	cb      codeBuildAPI
	timeout time.Duration
}

func newLive(t *testing.T) *live {
	t.Helper()
	raw, timeout := liveEnv(t)
	p, err := provider.New(Name, provider.Deps{}, raw)
	if err != nil {
		t.Fatalf("provider.New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	cfg := mustConfig(t, raw)
	c, err := newAWSClients(cfg, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	return &live{t: t, p: p, cb: c.codebuild, timeout: timeout}
}

// liveBase is the catalog's default base (the seed's bookworm).
func liveBase(t *testing.T) (imagefactory.Base, map[string]imagefactory.Extension) {
	t.Helper()
	seed, err := imagefactory.LoadSeed()
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	exts := map[string]imagefactory.Extension{}
	for _, e := range seed.Extensions {
		exts[e.ID] = e.ToExtension()
	}
	for _, b := range seed.Bases {
		if b.IsDefault {
			return b, exts
		}
	}
	t.Fatal("the seed has no default base")
	return imagefactory.Base{}, nil
}

// request renders rv through the ONE renderer and addresses it with a
// unique, run-scoped tag (final tags are immutable, so every run needs a
// fresh content key).
func (l *live) request(rv imagefactory.ResolvedValues, base imagefactory.Base, label string) provider.DispatchRequest {
	l.t.Helper()
	df, err := imagefactory.RenderDockerfile(rv, base)
	if err != nil {
		l.t.Fatalf("RenderDockerfile: %v", err)
	}
	now := time.Now().UTC()
	key := provider.BuildKey{Hash: fmt.Sprintf("s-live%s%x", label, now.UnixNano()&0xffffffffff), BaseVersion: base.Version}
	return provider.DispatchRequest{
		BuildID:       fmt.Sprintf("%08x-0000-4000-8000-%012x", uint32(now.Unix()), now.UnixNano()&0xffffffffffff),
		Key:           key,
		BaseName:      base.Name,
		BaseRef:       base.Ref(),
		Architectures: provider.Platforms(),
		Dockerfile:    df,
		Target:        l.p.ImageTarget(key),
	}
}

// run dispatches req and polls Status at the provider's cadence until a
// terminal phase (transient poll errors are tolerated, as the reconciler
// does). On timeout it stops the batch, as the core's deadline would.
func (l *live) run(req provider.DispatchRequest) (provider.BuildHandle, provider.Observation) {
	l.t.Helper()
	ctx := l.t.Context()
	res, err := l.p.Dispatch(ctx, req)
	if err != nil {
		l.t.Fatalf("Dispatch: %v", err)
	}
	h := provider.BuildHandle{BuildID: req.BuildID, Ref: res.Ref, Key: req.Key, Target: req.Target, StartedAt: time.Now()}
	l.t.Logf("dispatched build %s → batch %s (target %s)", req.BuildID, res.Ref, req.Target)
	deadline := time.Now().Add(l.timeout)
	last := provider.Phase("")
	for time.Now().Before(deadline) {
		obs, err := l.p.Status(ctx, h)
		switch {
		case err != nil && errors.Is(err, provider.ErrTransient):
			l.t.Logf("poll: transient: %v", err)
		case err != nil:
			l.t.Fatalf("Status: %v", err)
		case obs.Terminal():
			l.t.Logf("terminal: phase=%s class=%s digest=%s logs=%s", obs.Phase, obs.Class, obs.Digest, obs.LogsURL)
			return h, obs
		case obs.Phase != last:
			l.t.Logf("phase %s", obs.Phase)
			last = obs.Phase
		}
		select {
		case <-ctx.Done():
			l.t.Fatal(ctx.Err())
		case <-time.After(l.p.Capabilities().PollInterval):
		}
	}
	_ = l.p.Cancel(context.Background(), h)
	l.t.Fatalf("batch %s did not finish within %s (stopped)", h.Ref, l.timeout)
	return h, provider.Observation{}
}

// batch reads the batch's task groups directly.
func (l *live) batch(ref provider.BuildRef) cbtypes.BuildBatch {
	l.t.Helper()
	out, err := l.cb.BatchGetBuildBatches(l.t.Context(), &codebuild.BatchGetBuildBatchesInput{Ids: []string{string(ref)}})
	if err != nil || len(out.BuildBatches) != 1 {
		l.t.Fatalf("BatchGetBuildBatches(%s): %v (%d)", ref, err, len(out.BuildBatches))
	}
	return out.BuildBatches[0]
}

// taskBuild reads a task group's current build directly.
func (l *live) taskBuild(g *cbtypes.BuildGroup) cbtypes.Build {
	l.t.Helper()
	if g == nil || g.CurrentBuildSummary == nil {
		l.t.Fatal("task group has no build")
	}
	id := buildID(aws.ToString(g.CurrentBuildSummary.Arn))
	out, err := l.cb.BatchGetBuilds(l.t.Context(), &codebuild.BatchGetBuildsInput{Ids: []string{id}})
	if err != nil || len(out.Builds) != 1 {
		l.t.Fatalf("BatchGetBuilds(%s): %v (%d)", id, err, len(out.Builds))
	}
	return out.Builds[0]
}

func phaseList(b cbtypes.Build) []string {
	var out []string
	for _, ph := range b.Phases {
		out = append(out, string(ph.PhaseType)+"/"+string(ph.PhaseStatus))
	}
	return out
}

func groupStatus(b cbtypes.BuildBatch) map[string]string {
	out := map[string]string{}
	for _, g := range b.BuildGroups {
		s := "NOT_STARTED"
		if g.CurrentBuildSummary != nil {
			s = string(g.CurrentBuildSummary.BuildStatus)
		}
		out[aws.ToString(g.Identifier)] = s
	}
	return out
}

func TestLive_Probe(t *testing.T) {
	l := newLive(t)
	if err := l.p.Probe(t.Context()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
}

// Criterion: a 2-extension config builds to an ECR index holding both
// linux/amd64 and linux/arm64, through the core's own verify gate.
//
// Spike items it resolves (record the log lines in the PR):
//   - the curated x86_64 and aarch64 images ship docker with the buildx
//     plugin (both build tasks run `docker buildx build`; merge runs
//     `docker buildx imagetools`) — else the merge falls back to
//     `docker manifest` (design §5.4);
//   - jq is present in the x86_64 image (the merge task's contract check);
//   - the buildspec's bash constructs run in every batch task
//     (`set -o pipefail`, `${PLATFORM#linux/}`; env.shell: bash);
//   - environmentVariablesOverride reaches every build-graph task (merge
//     found both staging-$BUILD_ID-<arch> children and wrote IMAGE_TAG,
//     which ResolveImage then reads at the provider's target);
//   - the batch's BuildGroups identifiers include amd64/arm64/merge
//     (the provider's failure classification keys on them; CodeBuild
//     also reports a DOWNLOAD_SOURCE group, which the provider ignores —
//     see recorded_batch_test.go);
//   - `codebuild:source.location` matches `<bucket>/contexts/*` in the
//     OnlyFactoryContexts Deny for the S3 location format the provider
//     sends (the dispatch is not denied; TestLive_IAMDenies is the
//     negative half);
//   - the merge task's exported IMAGE_DIGEST equals the ECR index digest.
func TestLive_TwoExtensionsBuildBothPlatforms(t *testing.T) {
	l := newLive(t)
	base, exts := liveBase(t)
	sel := imagefactory.Selection{"poppler-utils", "python-3.12"}
	rv, err := imagefactory.ResolveSelection(sel, exts, base.Name)
	if err != nil {
		t.Fatalf("ResolveSelection(%v): %v", sel, err)
	}
	req := l.request(rv, base, "ok")
	h, obs := l.run(req)
	b := l.batch(h.Ref)
	groups := groupStatus(b)
	t.Logf("SPIKE batch groups: %v", groups)
	if obs.Phase != provider.PhaseSucceeded {
		t.Fatalf("build ended %s/%s, want succeeded; log tail:\n%s", obs.Phase, obs.Class, obs.LogTail)
	}
	for _, task := range []string{TaskAmd64, TaskArm64, TaskMerge} {
		if groups[task] != string(cbtypes.StatusTypeSucceeded) {
			t.Errorf("task %s: %s, want SUCCEEDED (identifiers %v)", task, groups[task], groups)
		}
	}

	img, err := l.p.ResolveImage(t.Context(), h.Target)
	if err != nil {
		t.Fatalf("ResolveImage: %v", err)
	}
	t.Logf("SPIKE index %s (%s) platforms %v", img.Digest, img.MediaType, img.Platforms)
	if err := provider.VerifyMultiArch(img); err != nil {
		t.Fatalf("VerifyMultiArch: %v", err)
	}
	if obs.Digest == "" || obs.Digest != img.Digest {
		t.Errorf("exported IMAGE_DIGEST %q != ECR index digest %q", obs.Digest, img.Digest)
	}
	ref := l.p.PullRef(h.Target, img)
	if !strings.HasSuffix(ref, "@"+img.Digest) || !strings.HasPrefix(ref, h.Target.String()) {
		t.Errorf("PullRef %q", ref)
	}
	t.Logf("SPIKE resolved: buildx (x86_64 + aarch64 images), jq (x86_64), bash constructs, env overrides in every task, identifiers %v, source.location format accepted; image_ref would be %s", groups, ref)
}

// Criterion: one arch forced to fail. libc6-i386 exists in Debian
// bookworm for amd64 only, so `apt-get install` fails on the arm64 task.
// The build must end failed/build with the arm64 log tail, and the final
// tag must not exist in ECR.
//
// Spike item it resolves: `fast-fail: true` stops the sibling task, and
// merge never runs, in a batch build graph when one arch fails (design
// §9). amd64 STOPPED proves the stop; amd64 SUCCEEDED means it finished
// before arm64 failed (record which, and rerun if so).
//
// CodeBuild pre-creates the merge build when the batch is submitted, so on
// a fast-fail the merge group is STOPPED, not absent (observed live,
// 2026-12-27: merge STOPPED before PROVISIONING, no log stream). Merge is
// accepted NOT_STARTED (no build) or STOPPED, and a STOPPED merge build
// must never have reached PROVISIONING nor have a log stream
// (mergeNeverRan).
func TestLive_ArmOnlyPackageFailsWithNoFinalTag(t *testing.T) {
	l := newLive(t)
	base, exts := liveBase(t)
	rv, err := imagefactory.ResolveSelection(imagefactory.Selection{"poppler-utils"}, exts, base.Name)
	if err != nil {
		t.Fatal(err)
	}
	rv["live-amd64-only"] = imagefactory.ResolvedValue{Type: imagefactory.ExtensionTypeApt, Value: "libc6-i386"}
	req := l.request(rv, base, "fail")
	h, obs := l.run(req)
	batch := l.batch(h.Ref)
	groups := groupStatus(batch)
	t.Logf("SPIKE fast-fail: batch groups %v", groups)
	if obs.Phase != provider.PhaseFailed || obs.Class != provider.ClassBuild {
		t.Fatalf("build ended %s/%s, want failed/build; log tail:\n%s", obs.Phase, obs.Class, obs.LogTail)
	}
	if !strings.HasPrefix(obs.LogTail, "linux/arm64 (task arm64) failed in phase BUILD") || !strings.Contains(obs.LogTail, "libc6-i386") {
		t.Errorf("log tail does not name the arm64 failure:\n%s", obs.LogTail)
	}
	if groups[TaskArm64] != string(cbtypes.StatusTypeFailed) {
		t.Errorf("arm64 task %s, want FAILED", groups[TaskArm64])
	}
	switch s := groups[TaskMerge]; s {
	case "NOT_STARTED":
	case string(cbtypes.StatusTypeStopped):
		m := l.taskBuild(group(batch.BuildGroups, TaskMerge))
		t.Logf("SPIKE merge pre-created and stopped: phases %v, logs %+v", phaseList(m), m.Logs)
		if err := mergeNeverRan(m); err != nil {
			t.Errorf("merge task ran: %v", err)
		}
	default:
		t.Errorf("merge task %s, want NOT_STARTED or STOPPED", s)
	}
	switch groups[TaskAmd64] {
	case string(cbtypes.StatusTypeStopped):
		t.Log("SPIKE resolved: fast-fail stopped the amd64 sibling; merge never ran")
	case string(cbtypes.StatusTypeSucceeded):
		t.Log("SPIKE inconclusive: amd64 finished before arm64 failed (merge still never ran); rerun to observe the stop")
	default:
		t.Errorf("amd64 task %s, want STOPPED (or SUCCEEDED if it finished first)", groups[TaskAmd64])
	}
	if _, err := l.p.ResolveImage(t.Context(), h.Target); !errors.Is(err, provider.ErrImageNotFound) {
		t.Fatalf("ResolveImage of the failed build's final tag: %v, want ErrImageNotFound (nothing published)", err)
	}
}

// The ImageFactoryApiRole Deny statements, exercised with the provider's
// credentials (set IMAGEFACTORY_LIVE_ROLE_ARN, or run in the API pod):
// every forbidden StartBuildBatch shape is AccessDenied. A request that is
// NOT denied is stopped at once and fails the test.
func TestLive_IAMDenies(t *testing.T) {
	l := newLive(t)
	raw, _ := liveEnv(t)
	cfg := mustConfig(t, raw)
	okVars := []cbtypes.EnvironmentVariable{
		{Name: aws.String(EnvBuildID), Value: aws.String("live-iam-probe"), Type: cbtypes.EnvironmentVariableTypePlaintext},
		{Name: aws.String(EnvImageRepo), Value: aws.String(cfg.Repository), Type: cbtypes.EnvironmentVariableTypePlaintext},
		{Name: aws.String(EnvImageTag), Value: aws.String("live-iam-probe"), Type: cbtypes.EnvironmentVariableTypePlaintext},
	}
	base := func() *codebuild.StartBuildBatchInput {
		return &codebuild.StartBuildBatchInput{
			ProjectName:                  aws.String(cfg.ProjectName),
			SourceTypeOverride:           cbtypes.SourceTypeS3,
			SourceLocationOverride:       aws.String(cfg.ContextBucket + "/" + ContextPrefix + "live-iam-probe.zip"),
			EnvironmentVariablesOverride: okVars,
		}
	}
	cases := map[string]func(in *codebuild.StartBuildBatchInput){
		"source outside contexts/ (OnlyFactoryContexts)": func(in *codebuild.StartBuildBatchInput) {
			in.SourceLocationOverride = aws.String(cfg.ContextBucket + "/elsewhere/x.zip")
		},
		"extra env name ARCHS (OnlyContractEnvNames)": func(in *codebuild.StartBuildBatchInput) {
			in.EnvironmentVariablesOverride = append(okVars, cbtypes.EnvironmentVariable{Name: aws.String("ARCHS"), Value: aws.String("linux/amd64")})
		},
		"buildspec override":  func(in *codebuild.StartBuildBatchInput) { in.BuildspecOverride = aws.String("version: 0.2") },
		"privileged override": func(in *codebuild.StartBuildBatchInput) { in.PrivilegedModeOverride = aws.Bool(true) },
		"image override": func(in *codebuild.StartBuildBatchInput) {
			in.ImageOverride = aws.String("public.ecr.aws/docker/library/alpine:3")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := base()
			mutate(in)
			out, err := l.cb.StartBuildBatch(t.Context(), in)
			if err == nil {
				if out.BuildBatch != nil {
					_, _ = l.cb.StopBuildBatch(context.Background(), &codebuild.StopBuildBatchInput{Id: out.BuildBatch.Id})
				}
				t.Fatalf("StartBuildBatch was NOT denied (batch stopped): the IAM Deny for %q is missing or its condition format is wrong", name)
			}
			if classifyAWS(err) != provider.ErrUnauthorized {
				t.Fatalf("StartBuildBatch: %v, want AccessDenied", err)
			}
			t.Logf("SPIKE denied as expected: %s", errorCode(err))
		})
	}
}

// Story S7, criterion 1: a build with ghcr unreachable still succeeds.
// It runs against the S7 test project (CDK context
// imageFactoryBaseMirrorTestProject=true): the factory project whose build
// tasks first point ghcr.io and its blob CDN at 0.0.0.0 (shared with
// buildkitd through host networking), prove both are unreachable, and
// REQUIRE a base-mirror hit. The default base is rendered verbatim
// (FROM ghcr.io/lenaxia/llmsafespaces/base:<tag>); only BASE_CONTEXT
// redirects it to the ECR mirror. Run the copy project
// (llmsafespaces-imagefactory-basemirror) once first.
//
//	IMAGEFACTORY_LIVE_BASE_MIRROR=<acct>.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/base \
//	IMAGEFACTORY_LIVE_PROJECT=llmsafespaces-imagefactory-mirrortest  (plus the usual variables)
//	go test -tags imagefactory_live -run TestLive_BaseMirror -v -timeout 90m ./api/internal/imagefactory/provider/codebuildecr/
//
// Criterion 2 (the Dockerfile is byte-identical with and without the
// mirror) is asserted here on the live request too, and in unit tests
// (mirror_test.go) on the uploaded context zip.
func TestLive_BaseMirrorGhcrUnreachable(t *testing.T) {
	mirror := strings.TrimSpace(os.Getenv("IMAGEFACTORY_LIVE_BASE_MIRROR"))
	if mirror == "" {
		t.Skip("set IMAGEFACTORY_LIVE_BASE_MIRROR (IMAGE_FACTORY_BASE_MIRROR_REPO_URI) and IMAGEFACTORY_LIVE_PROJECT=llmsafespaces-imagefactory-mirrortest")
	}
	raw, timeout := liveEnv(t)
	plainReq := func() provider.DispatchRequest { // the same request without the mirror, for criterion 2
		l := newLive(t)
		base, exts := liveBase(t)
		rv, err := imagefactory.ResolveSelection(imagefactory.Selection{"poppler-utils"}, exts, base.Name)
		if err != nil {
			t.Fatal(err)
		}
		return l.request(rv, base, "mirror")
	}()
	defaultBase, _ := liveBase(t)
	raw["baseMirror"] = []any{map[string]any{"upstream": defaultBase.Image, "mirror": mirror}}
	p, err := provider.New(Name, provider.Deps{}, raw)
	if err != nil {
		t.Fatalf("provider.New with baseMirror: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	cfg := mustConfig(t, raw)
	c, err := newAWSClients(cfg, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, p: p, cb: c.codebuild, timeout: timeout}
	base, exts := liveBase(t)
	rv, err := imagefactory.ResolveSelection(imagefactory.Selection{"poppler-utils"}, exts, base.Name)
	if err != nil {
		t.Fatal(err)
	}
	req := l.request(rv, base, "mirror")
	if req.Dockerfile != plainReq.Dockerfile {
		t.Fatalf("criterion 2: the rendered Dockerfile differs with the mirror:\n%q\n%q", plainReq.Dockerfile, req.Dockerfile)
	}
	if bc := cfg.baseContext(req.BaseRef); bc == "" {
		t.Fatalf("baseMirror does not cover the default base %s", req.BaseRef)
	} else {
		t.Logf("BASE_CONTEXT=%s", bc)
	}

	h, obs := l.run(req)
	b := l.batch(h.Ref)
	t.Logf("batch groups: %v", groupStatus(b))
	if obs.Phase != provider.PhaseSucceeded {
		t.Fatalf("criterion 1: with ghcr.io DNS-denied the build ended %s/%s, want succeeded; log tail:\n%s", obs.Phase, obs.Class, obs.LogTail)
	}
	img, err := l.p.ResolveImage(t.Context(), h.Target)
	if err != nil {
		t.Fatalf("ResolveImage: %v", err)
	}
	if err := provider.VerifyMultiArch(img); err != nil {
		t.Fatalf("VerifyMultiArch: %v", err)
	}
	// Each arch task logged the deny proof and a mirror hit.
	for _, g := range b.BuildGroups {
		id := aws.ToString(g.Identifier)
		if TaskPlatform(id) == "" || g.CurrentBuildSummary == nil {
			continue
		}
		out, err := l.cb.BatchGetBuilds(t.Context(), &codebuild.BatchGetBuildsInput{Ids: []string{aws.ToString(g.CurrentBuildSummary.Arn)}})
		if err != nil || len(out.Builds) != 1 || out.Builds[0].Logs == nil {
			t.Fatalf("BatchGetBuilds(%s): %v", id, err)
		}
		lg := out.Builds[0].Logs
		ev, err := c.logs.GetLogEvents(t.Context(), &cloudwatchlogs.GetLogEventsInput{
			LogGroupName: lg.GroupName, LogStreamName: lg.StreamName, StartFromHead: aws.Bool(true), Limit: aws.Int32(10000),
		})
		if err != nil {
			t.Fatalf("GetLogEvents(%s): %v", id, err)
		}
		var text strings.Builder
		for _, e := range ev.Events {
			text.WriteString(aws.ToString(e.Message))
		}
		for _, want := range []string{"S7 upstream deny: ghcr.io pkg-containers.githubusercontent.com unreachable", "base mirror: hit " + mirror} {
			if !strings.Contains(text.String(), want) {
				t.Errorf("task %s log lacks %q", id, want)
			}
		}
	}
	t.Logf("S7 criterion 1 resolved: ghcr.io unreachable, build succeeded, index %s platforms %v", img.Digest, img.Platforms)
}
