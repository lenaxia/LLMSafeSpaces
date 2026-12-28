// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/smithy-go"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// ── pure mapping: buildBatchStatus ─────────────────────────────────────

// Every buildBatchStatus value the SDK knows maps per design §5.6.
func TestBatchVerdict_EveryStatus(t *testing.T) {
	want := map[cbtypes.StatusType]verdict{
		cbtypes.StatusTypeInProgress: {phase: provider.PhaseRunning},
		cbtypes.StatusTypeSucceeded:  {phase: provider.PhaseSucceeded},
		cbtypes.StatusTypeFailed:     {phase: provider.PhaseFailed, class: provider.ClassInfra}, // refined by the failed task
		cbtypes.StatusTypeFault:      {phase: provider.PhaseFailed, class: provider.ClassInfra},
		cbtypes.StatusTypeTimedOut:   {phase: provider.PhaseTimedOut, class: provider.ClassTimeout},
		cbtypes.StatusTypeStopped:    {phase: provider.PhaseCancelled, class: provider.ClassCancelled},
	}
	for _, s := range cbtypes.StatusType("").Values() {
		w, ok := want[s]
		if !ok {
			t.Fatalf("SDK status %q has no expected mapping: extend the design §5.6 table and this test", s)
		}
		if got := batchVerdict(s); got != w {
			t.Errorf("batchVerdict(%s) = %+v, want %+v", s, got, w)
		}
	}
	if len(want) != len(cbtypes.StatusType("").Values()) {
		t.Fatalf("expected table has %d statuses, the SDK %d", len(want), len(cbtypes.StatusType("").Values()))
	}
	for _, s := range []cbtypes.StatusType{"", "STOPPING", "PENDING"} {
		if got := batchVerdict(s); got.phase != provider.PhaseUnknown {
			t.Errorf("batchVerdict(%q) = %+v, want unknown (non-terminal)", s, got)
		}
	}
}

// ── pure mapping: failed task × failed phase ───────────────────────────

func taskBuild(status cbtypes.StatusType, failed cbtypes.BuildPhaseType, phaseStatus cbtypes.StatusType) cbtypes.Build {
	b := cbtypes.Build{BuildStatus: status}
	for _, ph := range cbtypes.BuildPhaseType("").Values() {
		if ph == failed {
			b.Phases = append(b.Phases, cbtypes.BuildPhase{PhaseType: ph, PhaseStatus: phaseStatus})
			break
		}
		b.Phases = append(b.Phases, cbtypes.BuildPhase{PhaseType: ph, PhaseStatus: cbtypes.StatusTypeSucceeded})
	}
	return b
}

// Every task × phase × phase-status combination of a FAILED task (design
// §5.4 failure table, §5.6 "Failure class"): only an arch build task
// failing in BUILD is the selection's fault.
func TestTaskVerdict_EveryFailedPhase(t *testing.T) {
	build := verdict{phase: provider.PhaseFailed, class: provider.ClassBuild}
	infra := verdict{phase: provider.PhaseFailed, class: provider.ClassInfra}
	timeout := verdict{phase: provider.PhaseTimedOut, class: provider.ClassTimeout}
	phaseStatuses := []cbtypes.StatusType{cbtypes.StatusTypeFailed, cbtypes.StatusTypeFault, cbtypes.StatusTypeTimedOut, cbtypes.StatusTypeStopped, "CLIENT_ERROR"}
	n := 0
	for _, task := range []string{TaskAmd64, TaskArm64, TaskMerge, "DOWNLOAD_SOURCE"} {
		for _, ph := range cbtypes.BuildPhaseType("").Values() {
			for _, ps := range phaseStatuses {
				want := infra
				switch {
				case ps == cbtypes.StatusTypeTimedOut:
					want = timeout
				case ps == cbtypes.StatusTypeFault:
					want = infra
				case ph == cbtypes.BuildPhaseTypeBuild && (task == TaskAmd64 || task == TaskArm64):
					want = build
				}
				got := taskVerdict(task, taskBuild(cbtypes.StatusTypeFailed, ph, ps))
				if got != want {
					t.Errorf("task %s failed in %s (%s): %+v, want %+v", task, ph, ps, got, want)
				}
				n++
			}
		}
	}
	if n != 4*11*5 {
		t.Fatalf("covered %d combinations, want %d (every phase type × status × task)", n, 4*11*5)
	}

	// The design's named rows, literally.
	rows := []struct {
		name string
		task string
		b    cbtypes.Build
		want verdict
	}{
		{"arm64 apt missing (BUILD FAILED)", TaskArm64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed), build},
		{"amd64 BUILD FAILED", TaskAmd64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed), build},
		{"QUEUED", TaskArm64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeQueued, cbtypes.StatusTypeFailed), infra},
		{"PROVISIONING", TaskArm64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeProvisioning, cbtypes.StatusTypeFailed), infra},
		{"DOWNLOAD_SOURCE", TaskAmd64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeDownloadSource, cbtypes.StatusTypeFailed), infra},
		{"PRE_BUILD (ECR login)", TaskAmd64, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypePreBuild, cbtypes.StatusTypeFailed), infra},
		{"merge BUILD (imagetools / jq check)", TaskMerge, taskBuild(cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed), infra},
		{"task TIMED_OUT", TaskArm64, taskBuild(cbtypes.StatusTypeTimedOut, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeTimedOut), timeout},
		{"task TIMED_OUT, phase list empty", TaskArm64, cbtypes.Build{BuildStatus: cbtypes.StatusTypeTimedOut}, timeout},
		{"task FAULT in BUILD", TaskArm64, taskBuild(cbtypes.StatusTypeFault, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed), infra},
		{"FAILED, no failed phase recorded", TaskArm64, cbtypes.Build{BuildStatus: cbtypes.StatusTypeFailed}, infra},
		{"task not failed (STOPPED sibling)", TaskAmd64, taskBuild(cbtypes.StatusTypeStopped, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeStopped), infra},
		{"task SUCCEEDED", TaskAmd64, cbtypes.Build{BuildStatus: cbtypes.StatusTypeSucceeded}, infra},
		{"task IN_PROGRESS", TaskAmd64, cbtypes.Build{BuildStatus: cbtypes.StatusTypeInProgress}, infra},
	}
	for _, r := range rows {
		if got := taskVerdict(r.task, r.b); got != r.want {
			t.Errorf("%s: %+v, want %+v", r.name, got, r.want)
		}
	}
}

func groupOf(id string, status cbtypes.StatusType) cbtypes.BuildGroup {
	return cbtypes.BuildGroup{Identifier: aws.String(id), CurrentBuildSummary: &cbtypes.BuildSummary{Arn: aws.String("arn:aws:codebuild:r:1:build/p:" + id), BuildStatus: status}}
}

// The failed task is the one that FAILED, not the sibling fast-fail
// STOPPED; ties go by graph order.
func TestFailedTask(t *testing.T) {
	cases := []struct {
		name   string
		groups []cbtypes.BuildGroup
		want   string
	}{
		{"arm64 failed, amd64 stopped", []cbtypes.BuildGroup{groupOf(TaskAmd64, cbtypes.StatusTypeStopped), groupOf(TaskArm64, cbtypes.StatusTypeFailed), {Identifier: aws.String(TaskMerge)}}, TaskArm64},
		{"amd64 failed, arm64 stopped", []cbtypes.BuildGroup{groupOf(TaskArm64, cbtypes.StatusTypeStopped), groupOf(TaskAmd64, cbtypes.StatusTypeFailed)}, TaskAmd64},
		{"both failed: graph order", []cbtypes.BuildGroup{groupOf(TaskArm64, cbtypes.StatusTypeFailed), groupOf(TaskAmd64, cbtypes.StatusTypeFailed)}, TaskAmd64},
		{"FAILED beats TIMED_OUT beats FAULT", []cbtypes.BuildGroup{groupOf(TaskAmd64, cbtypes.StatusTypeFault), groupOf(TaskArm64, cbtypes.StatusTypeTimedOut), groupOf(TaskMerge, cbtypes.StatusTypeFailed)}, TaskMerge},
		{"TIMED_OUT beats FAULT", []cbtypes.BuildGroup{groupOf(TaskAmd64, cbtypes.StatusTypeFault), groupOf(TaskArm64, cbtypes.StatusTypeTimedOut)}, TaskArm64},
		{"merge failed", []cbtypes.BuildGroup{groupOf(TaskAmd64, cbtypes.StatusTypeSucceeded), groupOf(TaskArm64, cbtypes.StatusTypeSucceeded), groupOf(TaskMerge, cbtypes.StatusTypeFailed)}, TaskMerge},
		{"no task failed", []cbtypes.BuildGroup{groupOf(TaskAmd64, cbtypes.StatusTypeStopped), {Identifier: aws.String(TaskMerge)}}, ""},
	}
	for _, c := range cases {
		g := failedTask(c.groups)
		got := ""
		if g != nil {
			got = aws.ToString(g.Identifier)
		}
		if got != c.want {
			t.Errorf("%s: failed task %q, want %q", c.name, got, c.want)
		}
	}
}

// ── Status end to end against the fake CodeBuild ───────────────────────

// scenario rewrites a dispatched batch's state.
func (f *fakeAWS) scenario(buildID string, fn func(b *fakeBatch, task func(string) *cbtypes.Build)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.batchOf(buildID)
	if b == nil {
		f.t.Fatalf("no batch for %s", buildID)
	}
	fn(b, func(id string) *cbtypes.Build {
		if _, ok := b.tasks[id]; !ok {
			b.tasks[id] = f.newBuild(b, id, cbtypes.StatusTypeInProgress)
		}
		return f.builds[b.tasks[id]]
	})
}

func (f *fakeAWS) setLog(bl *cbtypes.Build, lines ...string) {
	f.logs[aws.ToString(bl.Logs.GroupName)+"/"+aws.ToString(bl.Logs.StreamName)] = lines
}

type world struct {
	t   *testing.T
	f   *fakeAWS
	p   *Provider
	now time.Time
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, f: newFakeAWS(t), now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	w.p = newTestProvider(t, w.f, func() time.Time { return w.now })
	return w
}

var reqSeq int

func (w *world) request() provider.DispatchRequest {
	reqSeq++
	key := provider.BuildKey{Hash: fmt.Sprintf("s-%016x", reqSeq), BaseVersion: "2026.09.0"}
	return provider.DispatchRequest{
		BuildID:       fmt.Sprintf("0b6f3c1e-0000-4000-8000-%012d", reqSeq),
		Key:           key,
		BaseName:      "bookworm",
		BaseRef:       "ghcr.io/lenaxia/llmsafespaces/base:2026.09.0",
		Architectures: provider.Platforms(),
		Dockerfile:    "FROM ghcr.io/lenaxia/llmsafespaces/base:2026.09.0\nUSER root\nRUN apt-get update && apt-get install -y poppler-utils\n",
		Target:        w.p.ImageTarget(key),
	}
}

func (w *world) dispatch() (provider.DispatchRequest, provider.BuildHandle) {
	w.t.Helper()
	req := w.request()
	res, err := w.p.Dispatch(w.t.Context(), req)
	if err != nil {
		w.t.Fatalf("Dispatch: %v", err)
	}
	return req, provider.BuildHandle{BuildID: req.BuildID, Ref: res.Ref, Key: req.Key, Target: req.Target}
}

func (w *world) status(h provider.BuildHandle) provider.Observation {
	w.t.Helper()
	obs, err := w.p.Status(w.t.Context(), h)
	if err != nil {
		w.t.Fatalf("Status: %v", err)
	}
	return obs
}

// Every terminal batch shape the build graph can end in, through Status.
func TestStatus_BatchScenarios(t *testing.T) {
	type check func(t *testing.T, obs provider.Observation)
	hasTail := func(subs ...string) check {
		return func(t *testing.T, obs provider.Observation) {
			t.Helper()
			for _, s := range subs {
				if !strings.Contains(obs.LogTail, s) {
					t.Errorf("LogTail %q lacks %q", obs.LogTail, s)
				}
			}
			if len(obs.LogTail) > provider.MaxLogTail {
				t.Errorf("LogTail is %d bytes, over %d", len(obs.LogTail), provider.MaxLogTail)
			}
		}
	}
	cases := []struct {
		name   string
		script func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build)
		phase  provider.Phase
		class  provider.FailureClass
		checks []check
	}{
		{
			name:   "in progress",
			script: func(*fakeAWS, *fakeBatch, func(string) *cbtypes.Build) {},
			phase:  provider.PhaseRunning,
		},
		{
			name: "arm64 apt package missing: BUILD FAILED, amd64 stopped by fast-fail",
			script: func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				arm := task(TaskArm64)
				*arm = withPhases(*arm, cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed)
				f.setLog(arm, "#7 [linux/arm64 2/3] RUN apt-get install -y libc6-i386", "E: Unable to locate package libc6-i386")
				task(TaskAmd64).BuildStatus = cbtypes.StatusTypeStopped
				b.status = cbtypes.StatusTypeFailed
			},
			phase: provider.PhaseFailed, class: provider.ClassBuild,
			checks: []check{hasTail("linux/arm64 (task arm64) failed in phase BUILD", "E: Unable to locate package libc6-i386"),
				func(t *testing.T, obs provider.Observation) {
					if !strings.Contains(obs.LogsURL, "arm64/") {
						t.Errorf("LogsURL %q is not the failed arm64 task's deep link", obs.LogsURL)
					}
				}},
		},
		{
			name: "amd64 PROVISIONING failed",
			script: func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				amd := task(TaskAmd64)
				*amd = withPhases(*amd, cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeProvisioning, cbtypes.StatusTypeFailed)
				f.setLog(amd, "provisioning failed")
				b.status = cbtypes.StatusTypeFailed
			},
			phase: provider.PhaseFailed, class: provider.ClassInfra,
			checks: []check{hasTail("linux/amd64 (task amd64) failed in phase PROVISIONING")},
		},
		{
			name: "merge failed after both arches pushed",
			script: func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				task(TaskAmd64).BuildStatus = cbtypes.StatusTypeSucceeded
				task(TaskArm64).BuildStatus = cbtypes.StatusTypeSucceeded
				m := task(TaskMerge)
				*m = withPhases(*m, cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed)
				f.setLog(m, "index lacks linux/arm64")
				b.status = cbtypes.StatusTypeFailed
			},
			phase: provider.PhaseFailed, class: provider.ClassInfra,
			checks: []check{hasTail("task merge failed in phase BUILD", "index lacks linux/arm64")},
		},
		{
			name: "one task TIMED_OUT inside a FAILED batch",
			script: func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				arm := task(TaskArm64)
				*arm = withPhases(*arm, cbtypes.StatusTypeTimedOut, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeTimedOut)
				f.setLog(arm, "still compiling")
				b.status = cbtypes.StatusTypeFailed
			},
			phase: provider.PhaseTimedOut, class: provider.ClassTimeout,
		},
		{
			name: "batch FAULT is infra even when a task failed in BUILD",
			script: func(f *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				arm := task(TaskArm64)
				*arm = withPhases(*arm, cbtypes.StatusTypeFailed, cbtypes.BuildPhaseTypeBuild, cbtypes.StatusTypeFailed)
				f.setLog(arm, "boom")
				b.status = cbtypes.StatusTypeFault
			},
			phase: provider.PhaseFailed, class: provider.ClassInfra,
		},
		{
			name: "batch TIMED_OUT",
			script: func(_ *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				task(TaskArm64).BuildStatus = cbtypes.StatusTypeTimedOut
				b.status = cbtypes.StatusTypeTimedOut
			},
			phase: provider.PhaseTimedOut, class: provider.ClassTimeout,
		},
		{
			name: "batch STOPPED",
			script: func(_ *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				task(TaskArm64).BuildStatus = cbtypes.StatusTypeStopped
				task(TaskAmd64).BuildStatus = cbtypes.StatusTypeStopped
				b.status = cbtypes.StatusTypeStopped
			},
			phase: provider.PhaseCancelled, class: provider.ClassCancelled,
		},
		{
			name: "batch FAILED before any task (DOWNLOAD_BATCHSPEC)",
			script: func(_ *fakeAWS, b *fakeBatch, task func(string) *cbtypes.Build) {
				task(TaskAmd64).BuildStatus = cbtypes.StatusTypeStopped
				task(TaskArm64).BuildStatus = cbtypes.StatusTypeStopped
				b.phases = []cbtypes.BuildBatchPhase{
					{PhaseType: cbtypes.BuildBatchPhaseTypeSubmitted, PhaseStatus: cbtypes.StatusTypeSucceeded},
					{PhaseType: cbtypes.BuildBatchPhaseTypeDownloadBatchspec, PhaseStatus: cbtypes.StatusTypeFailed,
						Contexts: []cbtypes.PhaseContext{{StatusCode: aws.String("YAML_FILE_ERROR"), Message: aws.String("batch: unknown key")}}},
				}
				b.status = cbtypes.StatusTypeFailed
			},
			phase: provider.PhaseFailed, class: provider.ClassInfra,
			checks: []check{hasTail("DOWNLOAD_BATCHSPEC FAILED", "batch: unknown key")},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			req, h := w.dispatch()
			w.f.scenario(req.BuildID, func(b *fakeBatch, task func(string) *cbtypes.Build) { c.script(w.f, b, task) })
			obs := w.status(h)
			if obs.Phase != c.phase || obs.Class != c.class {
				t.Fatalf("observation %+v: want phase %q class %q", obs, c.phase, c.class)
			}
			if !obs.At.Equal(w.now) {
				t.Errorf("At = %v, want the provider clock %v", obs.At, w.now)
			}
			for _, ck := range c.checks {
				ck(t, obs)
			}
		})
	}
}

func withPhases(b cbtypes.Build, status cbtypes.StatusType, failed cbtypes.BuildPhaseType, phaseStatus cbtypes.StatusType) cbtypes.Build {
	tb := taskBuild(status, failed, phaseStatus)
	b.BuildStatus, b.Phases = tb.BuildStatus, tb.Phases
	return b
}

// The success observation carries the merge task's exported IMAGE_DIGEST
// (the cross-check value) and its logs link.
func TestStatus_SuccessDigest(t *testing.T) {
	w := newWorld(t)
	req, h := w.dispatch()
	w.f.Complete(req.BuildID, "sha256:"+strings.Repeat("ab", 32))
	obs := w.status(h)
	if obs.Phase != provider.PhaseSucceeded || obs.Digest != "sha256:"+strings.Repeat("ab", 32) || !strings.Contains(obs.LogsURL, "merge/") {
		t.Fatalf("success observation %+v", obs)
	}

	// A failed read of the merge task skips the cross-check, not the poll.
	w2 := newWorld(t)
	req2, h2 := w2.dispatch()
	w2.f.Complete(req2.BuildID, "sha256:"+strings.Repeat("cd", 32))
	w2.f.inject("BatchGetBuilds", apiErr("AccessDeniedException", smithy.FaultClient))
	obs2 := w2.status(h2)
	if obs2.Phase != provider.PhaseSucceeded || obs2.Digest != "" {
		t.Fatalf("success with an unreadable merge task: %+v, want succeeded with no digest", obs2)
	}
}

// The failure tail is the LAST lines of the failed task's log stream,
// read once with startFromHead=false, limit=100, capped at 8 KiB with the
// arch header kept.
func TestStatus_LogTail(t *testing.T) {
	w := newWorld(t)
	req, h := w.dispatch()
	lines := make([]string, 0, 1001)
	for i := 0; i < 1000; i++ {
		lines = append(lines, fmt.Sprintf("#12 [linux/arm64 3/7] RUN apt-get install line %04d ……………………………………", i))
	}
	lines = append(lines, "E: Unable to locate package does-not-exist-arm64")
	w.f.Fail(req.BuildID, provider.ClassBuild, strings.Join(lines, "\n"))
	obs := w.status(h)
	if obs.Class != provider.ClassBuild {
		t.Fatalf("class %q, want build", obs.Class)
	}
	if len(obs.LogTail) > provider.MaxLogTail {
		t.Fatalf("LogTail %d bytes > %d", len(obs.LogTail), provider.MaxLogTail)
	}
	if !strings.HasPrefix(obs.LogTail, "linux/arm64 (task arm64) failed in phase BUILD (FAILED):\n") {
		t.Fatalf("LogTail does not start with the arch header: %q", obs.LogTail[:80])
	}
	if !strings.HasSuffix(obs.LogTail, "E: Unable to locate package does-not-exist-arm64") {
		t.Fatalf("LogTail lost the last line")
	}
	if strings.Contains(obs.LogTail, "line 0899") {
		t.Fatalf("LogTail reaches back further than the last 100 events")
	}
	q := w.f.logQueries
	if len(q) != 1 || aws.ToBool(q[0].StartFromHead) || aws.ToInt32(q[0].Limit) != 100 || aws.ToString(q[0].LogGroupName) != fakeLogGroup {
		t.Fatalf("GetLogEvents queries %+v: want one, startFromHead=false, limit=100, group %s", q, fakeLogGroup)
	}
}

// Log and task reads degrade instead of hiding the terminal state —
// except a transient task read, which is retried so a selection failure
// is not misfiled as infra.
func TestStatus_FailureReadsDegrade(t *testing.T) {
	t.Run("log stream unreadable", func(t *testing.T) {
		w := newWorld(t)
		req, h := w.dispatch()
		w.f.Fail(req.BuildID, provider.ClassBuild, "x")
		w.f.inject("GetLogEvents", apiErr("AccessDeniedException", smithy.FaultClient))
		obs := w.status(h)
		if obs.Class != provider.ClassBuild || !strings.Contains(obs.LogTail, "log tail unavailable: AccessDeniedException") ||
			!strings.Contains(obs.LogTail, "COMMAND_EXECUTION_ERROR") {
			t.Fatalf("%+v", obs)
		}
	})
	t.Run("task read throttled", func(t *testing.T) {
		w := newWorld(t)
		req, h := w.dispatch()
		w.f.Fail(req.BuildID, provider.ClassBuild, "x")
		w.f.injectOnce("BatchGetBuilds", apiErr("ThrottlingException", smithy.FaultClient))
		_, err := w.p.Status(t.Context(), h)
		if !errors.Is(err, provider.ErrTransient) {
			t.Fatalf("Status with the task read throttled: %v, want ErrTransient", err)
		}
		if obs := w.status(h); obs.Class != provider.ClassBuild {
			t.Fatalf("after the retry: %+v, want build", obs)
		}
	})
	t.Run("task read denied", func(t *testing.T) {
		w := newWorld(t)
		req, h := w.dispatch()
		w.f.Fail(req.BuildID, provider.ClassBuild, "x")
		w.f.inject("BatchGetBuilds", apiErr("AccessDeniedException", smithy.FaultClient))
		obs := w.status(h)
		if obs.Phase != provider.PhaseFailed || obs.Class != provider.ClassInfra || !strings.Contains(obs.LogTail, "task details unavailable: AccessDeniedException") {
			t.Fatalf("%+v", obs)
		}
	})
	t.Run("logs in another group are not read", func(t *testing.T) {
		w := newWorld(t)
		req, h := w.dispatch()
		w.f.Fail(req.BuildID, provider.ClassBuild, "x")
		w.f.scenario(req.BuildID, func(_ *fakeBatch, task func(string) *cbtypes.Build) {
			task(TaskArm64).Logs.GroupName = aws.String("/aws/codebuild/other")
		})
		obs := w.status(h)
		if w.f.count("GetLogEvents") != 0 || !strings.Contains(obs.LogTail, "not the configured logGroup") {
			t.Fatalf("GetLogEvents calls %d, tail %q", w.f.count("GetLogEvents"), obs.LogTail)
		}
	})
}

func TestStatus_Errors(t *testing.T) {
	w := newWorld(t)
	_, h := w.dispatch()
	cases := []struct {
		name string
		h    provider.BuildHandle
		err  error
		want error
	}{
		{"empty ref", provider.BuildHandle{BuildID: h.BuildID}, nil, provider.ErrBuildNotFound},
		{"unknown batch", provider.BuildHandle{BuildID: h.BuildID, Ref: fakeProject + ":nope"}, nil, provider.ErrBuildNotFound},
		{"ResourceNotFoundException", h, &cbtypes.ResourceNotFoundException{}, provider.ErrBuildNotFound},
		{"InvalidInputException (malformed id)", h, &cbtypes.InvalidInputException{}, provider.ErrBuildNotFound},
		{"ThrottlingException", h, apiErr("ThrottlingException", smithy.FaultClient), provider.ErrTransient},
		{"5xx", h, apiErr("InternalFailure", smithy.FaultServer), provider.ErrTransient},
		{"AccessDeniedException", h, apiErr("AccessDeniedException", smithy.FaultClient), provider.ErrUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w.f.inject("BatchGetBuildBatches", c.err)
			_, err := w.p.Status(t.Context(), c.h)
			if !errors.Is(err, c.want) {
				t.Fatalf("Status: %v, want %v", err, c.want)
			}
			var pe *provider.Error
			if !errors.As(err, &pe) || pe.Provider != Name || pe.Op != "Status" {
				t.Fatalf("%T %v is not this provider's Status *provider.Error", err, err)
			}
		})
	}
}
