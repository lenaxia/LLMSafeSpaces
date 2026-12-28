// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Recorded CodeBuild responses. The live S4 run (smoke batch 76850573,
// 2026-12-27) showed that a real batch reports a fourth build group,
// DOWNLOAD_SOURCE, besides the graph's amd64/arm64/merge, and that on a
// fast-fail the merge build exists (CodeBuild pre-creates it when the batch
// is submitted) and is STOPPED before PROVISIONING with no log stream.
//
// testdata/batch_*_download_source.json reproduce those responses in the
// AWS CLI output shape (`aws codebuild batch-get-build-batches` /
// `batch-get-builds`, camelCase keys, ISO timestamps) with synthetic ids
// and the fake's account/project. They are decoded strictly into the SDK
// types, so a mistyped key fails the test instead of silently vanishing.

// recordedFixture is one recorded poll: the BatchGetBuildBatches batch,
// the task builds BatchGetBuilds returns, and the failed task's log lines.
type recordedFixture struct {
	BuildBatches []cbtypes.BuildBatch `json:"buildBatches"`
	Builds       []cbtypes.Build      `json:"builds"`
	ArmLog       []string             `json:"armLog"`
}

func loadRecorded(t *testing.T, name string) recordedFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var fx recordedFixture
	if err := dec.Decode(&fx); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	if len(fx.BuildBatches) != 1 {
		t.Fatalf("%s: %d batches, want 1", name, len(fx.BuildBatches))
	}
	if group(fx.BuildBatches[0].BuildGroups, "DOWNLOAD_SOURCE") == nil {
		t.Fatalf("%s: the fixture lacks the DOWNLOAD_SOURCE group it exists to cover", name)
	}
	return fx
}

// install puts the recorded batch (optionally edited) and its builds into
// a fresh fake, and returns the handle Status polls.
func installRecorded(t *testing.T, fx recordedFixture, edit func(b *cbtypes.BuildBatch)) (*world, provider.BuildHandle) {
	t.Helper()
	w := newWorld(t)
	bb := fx.BuildBatches[0]
	bb.BuildGroups = append([]cbtypes.BuildGroup(nil), bb.BuildGroups...)
	if edit != nil {
		edit(&bb)
	}
	id := aws.ToString(bb.Id)
	w.f.batches[id] = &fakeBatch{id: id, arn: aws.ToString(bb.Arn), status: bb.BuildBatchStatus, recorded: &bb}
	for i := range fx.Builds {
		bl := fx.Builds[i]
		w.f.builds[aws.ToString(bl.Id)] = &bl
		if l := bl.Logs; l != nil && aws.ToString(l.StreamName) != "" && strings.HasPrefix(aws.ToString(l.StreamName), TaskArm64+"/") {
			w.f.logs[aws.ToString(l.GroupName)+"/"+aws.ToString(l.StreamName)] = fx.ArmLog
		}
	}
	return w, provider.BuildHandle{BuildID: "recorded", Ref: provider.BuildRef(id)}
}

// mergeNeverRan reports why a fast-failed batch's merge build did run, or
// nil. CodeBuild pre-creates the merge build when the batch is submitted,
// so its existence proves nothing; what matters is that it never got a
// build container: no phase from PROVISIONING to FINALIZING (anything
// else — SUBMITTED, QUEUED, the COMPLETED marker every ended build
// carries, or an unknown pre-container phase — is fine), and no log stream.
func mergeNeverRan(b cbtypes.Build) error {
	switch b.BuildStatus {
	case cbtypes.StatusTypeStopped:
	default:
		return fmt.Errorf("merge build is %s, want STOPPED", b.BuildStatus)
	}
	// A deny-list, not an allow-list: any pre-PROVISIONING phase string
	// CodeBuild may report (the operator saw the stop described as
	// "INITIALIZED", which is no SDK BuildPhaseType) is tolerated.
	for _, ph := range b.Phases {
		switch ph.PhaseType {
		case cbtypes.BuildPhaseTypeProvisioning, cbtypes.BuildPhaseTypeDownloadSource,
			cbtypes.BuildPhaseTypeInstall, cbtypes.BuildPhaseTypePreBuild, cbtypes.BuildPhaseTypeBuild,
			cbtypes.BuildPhaseTypePostBuild, cbtypes.BuildPhaseTypeUploadArtifacts, cbtypes.BuildPhaseTypeFinalizing:
			return fmt.Errorf("merge build reached phase %s (%s)", ph.PhaseType, ph.PhaseStatus)
		}
	}
	if b.Logs != nil && aws.ToString(b.Logs.StreamName) != "" {
		return fmt.Errorf("merge build has log stream %s", aws.ToString(b.Logs.StreamName))
	}
	return nil
}

func TestMergeNeverRan(t *testing.T) {
	fx := loadRecorded(t, "batch_armfail_download_source.json")
	var merge *cbtypes.Build
	for i := range fx.Builds {
		if strings.HasSuffix(aws.ToString(fx.BuildBatches[0].BuildGroups[3].CurrentBuildSummary.Arn), aws.ToString(fx.Builds[i].Id)) {
			merge = &fx.Builds[i]
		}
	}
	if merge == nil {
		t.Fatal("fixture has no merge build")
	}
	if err := mergeNeverRan(*merge); err != nil {
		t.Fatalf("recorded pre-created merge build: %v, want never ran", err)
	}
	bad := map[string]func(b *cbtypes.Build){
		"succeeded": func(b *cbtypes.Build) { b.BuildStatus = cbtypes.StatusTypeSucceeded },
		"provisioned": func(b *cbtypes.Build) {
			b.Phases = append(b.Phases, cbtypes.BuildPhase{PhaseType: cbtypes.BuildPhaseTypeProvisioning, PhaseStatus: cbtypes.StatusTypeStopped})
		},
		"ran BUILD": func(b *cbtypes.Build) {
			b.Phases = append(b.Phases, cbtypes.BuildPhase{PhaseType: cbtypes.BuildPhaseTypeBuild, PhaseStatus: cbtypes.StatusTypeStopped})
		},
		"has a log stream": func(b *cbtypes.Build) {
			b.Logs = &cbtypes.LogsLocation{GroupName: aws.String(fakeLogGroup), StreamName: aws.String("merge/x")}
		},
	}
	for name, mut := range bad {
		b := *merge
		b.Phases = append([]cbtypes.BuildPhase(nil), merge.Phases...)
		mut(&b)
		if err := mergeNeverRan(b); err == nil {
			t.Errorf("%s: mergeNeverRan = nil, want an error", name)
		}
	}
	for _, ph := range []cbtypes.BuildPhaseType{"INITIALIZED", "SOME_FUTURE_PHASE"} {
		b := *merge
		b.Phases = append(append([]cbtypes.BuildPhase(nil), merge.Phases...), cbtypes.BuildPhase{PhaseType: ph, PhaseStatus: cbtypes.StatusTypeStopped})
		if err := mergeNeverRan(b); err != nil {
			t.Errorf("unknown pre-container phase %s: %v, want tolerated", ph, err)
		}
	}
	for _, ph := range cbtypes.BuildPhaseType("").Values() {
		b := *merge
		b.Phases = []cbtypes.BuildPhase{{PhaseType: ph, PhaseStatus: cbtypes.StatusTypeStopped}}
		ran := ph != cbtypes.BuildPhaseTypeSubmitted && ph != cbtypes.BuildPhaseTypeQueued && ph != cbtypes.BuildPhaseTypeCompleted
		if got := mergeNeverRan(b) != nil; got != ran {
			t.Errorf("phase %s: ran=%v, want %v", ph, got, ran)
		}
	}
	if err := mergeNeverRan(cbtypes.Build{BuildStatus: cbtypes.StatusTypeStopped}); err != nil {
		t.Errorf("stopped with no phases or logs: %v", err)
	}
}

// A real SUCCEEDED batch with the extra DOWNLOAD_SOURCE group maps to
// succeeded and still reads the merge task's digest and logs link.
func TestStatus_RecordedSuccessWithDownloadSourceGroup(t *testing.T) {
	fx := loadRecorded(t, "batch_success_download_source.json")
	extra := map[string]func(b *cbtypes.BuildBatch){
		"as recorded": nil,
		"plus an unknown future group": func(b *cbtypes.BuildBatch) {
			b.BuildGroups = append(b.BuildGroups, groupOf("SOME_FUTURE_GROUP", cbtypes.StatusTypeSucceeded))
		},
		"DOWNLOAD_SOURCE with no build summary": func(b *cbtypes.BuildBatch) {
			b.BuildGroups[0].CurrentBuildSummary = nil
		},
		"DOWNLOAD_SOURCE listed last": func(b *cbtypes.BuildBatch) {
			b.BuildGroups = append(b.BuildGroups[1:], b.BuildGroups[0])
		},
	}
	for name, edit := range extra {
		t.Run(name, func(t *testing.T) {
			w, h := installRecorded(t, fx, edit)
			obs := w.status(h)
			if obs.Phase != provider.PhaseSucceeded || obs.Class != "" {
				t.Fatalf("phase/class %s/%s, want succeeded", obs.Phase, obs.Class)
			}
			if want := "sha256:9f2c4e6a8b0d1f3e5a7c9b1d3f5e7a9c1b3d5f7e9a1c3b5d7f9e1a3c5b7d9f1e"; obs.Digest != want {
				t.Errorf("Digest %q, want the merge task's exported %q", obs.Digest, want)
			}
			if !strings.Contains(obs.LogsURL, "stream=merge/") {
				t.Errorf("LogsURL %q is not the merge task's", obs.LogsURL)
			}
			if obs.LogTail != "" {
				t.Errorf("LogTail %q on success", obs.LogTail)
			}
			if n := w.f.count("GetLogEvents"); n != 0 {
				t.Errorf("GetLogEvents called %d times on success", n)
			}
		})
	}
}

// A real arm-only failure (arm64 FAILED in BUILD, amd64 and the
// pre-created merge STOPPED by fast-fail, DOWNLOAD_SOURCE SUCCEEDED) is
// failed/build with the arm64 tail; the extra group never becomes the
// failed task unless it is the only one that failed, and then it is infra.
func TestStatus_RecordedArmFailureWithDownloadSourceGroup(t *testing.T) {
	fx := loadRecorded(t, "batch_armfail_download_source.json")
	setStatus := func(id string, s cbtypes.StatusType) func(b *cbtypes.BuildBatch) {
		return func(b *cbtypes.BuildBatch) {
			for i := range b.BuildGroups {
				if aws.ToString(b.BuildGroups[i].Identifier) == id {
					sum := *b.BuildGroups[i].CurrentBuildSummary
					sum.BuildStatus = s
					b.BuildGroups[i].CurrentBuildSummary = &sum
				}
			}
		}
	}
	armBuild := func(t *testing.T, obs provider.Observation) {
		t.Helper()
		if obs.Phase != provider.PhaseFailed || obs.Class != provider.ClassBuild {
			t.Fatalf("phase/class %s/%s, want failed/build; tail:\n%s", obs.Phase, obs.Class, obs.LogTail)
		}
		if !strings.HasPrefix(obs.LogTail, "linux/arm64 (task arm64) failed in phase BUILD (FAILED):\n") || !strings.Contains(obs.LogTail, "E: Unable to locate package libc6-i386") {
			t.Errorf("LogTail does not name the arm64 failure:\n%s", obs.LogTail)
		}
		if !strings.Contains(obs.LogsURL, "stream=arm64/") {
			t.Errorf("LogsURL %q is not the arm64 task's", obs.LogsURL)
		}
	}
	cases := []struct {
		name  string
		edit  func(b *cbtypes.BuildBatch)
		check func(t *testing.T, obs provider.Observation)
	}{
		{"as recorded", nil, armBuild},
		{"plus an unknown future group", func(b *cbtypes.BuildBatch) {
			b.BuildGroups = append(b.BuildGroups, groupOf("SOME_FUTURE_GROUP", cbtypes.StatusTypeStopped))
		}, armBuild},
		{"DOWNLOAD_SOURCE listed last", func(b *cbtypes.BuildBatch) {
			b.BuildGroups = append(b.BuildGroups[1:], b.BuildGroups[0])
		}, armBuild},
		{"DOWNLOAD_SOURCE also FAILED: the arch task still wins the tie", setStatus("DOWNLOAD_SOURCE", cbtypes.StatusTypeFailed), armBuild},
		{"merge never created (NOT_STARTED)", func(b *cbtypes.BuildBatch) {
			b.BuildGroups[3].CurrentBuildSummary = nil
		}, armBuild},
		{"only DOWNLOAD_SOURCE FAILED: infra, named by its identifier", func(b *cbtypes.BuildBatch) {
			setStatus("DOWNLOAD_SOURCE", cbtypes.StatusTypeFailed)(b)
			setStatus(TaskArm64, cbtypes.StatusTypeStopped)(b)
		}, func(t *testing.T, obs provider.Observation) {
			if obs.Phase != provider.PhaseFailed || obs.Class != provider.ClassInfra {
				t.Fatalf("phase/class %s/%s, want failed/infra; tail:\n%s", obs.Phase, obs.Class, obs.LogTail)
			}
			if !strings.HasPrefix(obs.LogTail, "task DOWNLOAD_SOURCE failed") {
				t.Errorf("LogTail does not name the DOWNLOAD_SOURCE task:\n%s", obs.LogTail)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, h := installRecorded(t, fx, c.edit)
			c.check(t, w.status(h))
		})
	}
}
