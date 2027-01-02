// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// logTailEvents is how many log events the failure tail reads (design
// §5.6: GetLogEvents(startFromHead=false, limit=100)).
const logTailEvents = 100

// verdict is what a batch (or its failed task) says about the build.
type verdict struct {
	phase provider.Phase
	class provider.FailureClass
}

// batchVerdict maps buildBatchStatus to Phase/Class (design §5.6). A
// FAILED batch's class is refined from its failed task (taskVerdict);
// until then it is infra.
//
//	IN_PROGRESS → running
//	SUCCEEDED   → succeeded
//	FAILED      → failed (class from the failed task; infra if none)
//	FAULT       → failed / infra
//	TIMED_OUT   → timed_out / timeout
//	STOPPED     → canceled / canceled
//	anything else → unknown (non-terminal: the reconciler polls again)
func batchVerdict(status cbtypes.StatusType) verdict {
	switch status {
	case cbtypes.StatusTypeInProgress:
		return verdict{phase: provider.PhaseRunning}
	case cbtypes.StatusTypeSucceeded:
		return verdict{phase: provider.PhaseSucceeded}
	case cbtypes.StatusTypeFailed, cbtypes.StatusTypeFault:
		return verdict{phase: provider.PhaseFailed, class: provider.ClassInfra}
	case cbtypes.StatusTypeTimedOut:
		return verdict{phase: provider.PhaseTimedOut, class: provider.ClassTimeout}
	case cbtypes.StatusTypeStopped:
		return verdict{phase: provider.PhaseCancelled, class: provider.ClassCancelled}
	default:
		return verdict{phase: provider.PhaseUnknown}
	}
}

// failedStatus reports a terminal non-success task or phase status.
func failedStatus(s cbtypes.StatusType) bool {
	switch s {
	case "", cbtypes.StatusTypeSucceeded, cbtypes.StatusTypeInProgress:
		return false
	default:
		return true
	}
}

// failedPhase is the first phase of b that did not succeed, or nil.
func failedPhase(b cbtypes.Build) *cbtypes.BuildPhase {
	for i := range b.Phases {
		if failedStatus(b.Phases[i].PhaseStatus) {
			return &b.Phases[i]
		}
	}
	return nil
}

// taskVerdict classifies the failed task of a FAILED batch (design §5.4
// failure table, §5.6 "Failure class"):
//
//   - the task TIMED_OUT, or its failed phase TIMED_OUT → timed_out
//   - the task FAULT, or its failed phase FAULT → infra
//   - an amd64/arm64 build task failed in phase BUILD → build: the
//     selection's fault (e.g. an apt package missing on one arch), so
//     the LLM explainer runs on that task's log tail
//   - any other phase (SUBMITTED, QUEUED, PROVISIONING, DOWNLOAD_SOURCE,
//     INSTALL, PRE_BUILD — the ECR login —, POST_BUILD, UPLOAD_ARTIFACTS,
//     FINALIZING, COMPLETED), and the merge task in any phase (both
//     platforms were already built: a merge failure is never the
//     selection's) → infra
func taskVerdict(identifier string, b cbtypes.Build) verdict {
	timedOut := verdict{phase: provider.PhaseTimedOut, class: provider.ClassTimeout}
	infra := verdict{phase: provider.PhaseFailed, class: provider.ClassInfra}
	switch b.BuildStatus {
	case cbtypes.StatusTypeTimedOut:
		return timedOut
	case cbtypes.StatusTypeFault:
		return infra
	case cbtypes.StatusTypeFailed:
	default:
		return infra
	}
	ph := failedPhase(b)
	switch {
	case ph == nil:
		return infra
	case ph.PhaseStatus == cbtypes.StatusTypeTimedOut:
		return timedOut
	case ph.PhaseStatus == cbtypes.StatusTypeFault:
		return infra
	case ph.PhaseType == cbtypes.BuildPhaseTypeBuild && TaskPlatform(identifier) != "":
		return verdict{phase: provider.PhaseFailed, class: provider.ClassBuild}
	default:
		return infra
	}
}

// statusRank orders failed task statuses: the task that FAILED is the
// cause; fast-fail STOPPED its siblings.
func statusRank(s cbtypes.StatusType) int {
	switch s {
	case cbtypes.StatusTypeFailed:
		return 0
	case cbtypes.StatusTypeTimedOut:
		return 1
	case cbtypes.StatusTypeFault:
		return 2
	default:
		return -1
	}
}

// taskRank orders tasks by graph position for a deterministic choice.
func taskRank(identifier string) int {
	switch identifier {
	case TaskAmd64:
		return 0
	case TaskArm64:
		return 1
	case TaskMerge:
		return 2
	default:
		return 3
	}
}

// failedTask is the batch's failed task group: the first whose current
// build FAILED, else TIMED_OUT, else FAULT. nil when no task failed (the
// batch itself failed, e.g. in DOWNLOAD_BATCHSPEC).
func failedTask(groups []cbtypes.BuildGroup) *cbtypes.BuildGroup {
	var cands []*cbtypes.BuildGroup
	for i := range groups {
		g := &groups[i]
		if g.CurrentBuildSummary != nil && statusRank(g.CurrentBuildSummary.BuildStatus) >= 0 {
			cands = append(cands, g)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool {
		ri, rj := statusRank(cands[i].CurrentBuildSummary.BuildStatus), statusRank(cands[j].CurrentBuildSummary.BuildStatus)
		if ri != rj {
			return ri < rj
		}
		ii, ij := aws.ToString(cands[i].Identifier), aws.ToString(cands[j].Identifier)
		if taskRank(ii) != taskRank(ij) {
			return taskRank(ii) < taskRank(ij)
		}
		return ii < ij
	})
	return cands[0]
}

// group is the batch's task group with identifier, or nil.
func group(groups []cbtypes.BuildGroup, identifier string) *cbtypes.BuildGroup {
	for i := range groups {
		if aws.ToString(groups[i].Identifier) == identifier {
			return &groups[i]
		}
	}
	return nil
}

// buildID turns a build ARN (arn:…:build/<project>:<uuid>) into the id
// BatchGetBuilds takes; an id passes through.
func buildID(arnOrID string) string {
	if i := strings.Index(arnOrID, ":build/"); i >= 0 {
		return arnOrID[i+len(":build/"):]
	}
	return arnOrID
}

// Status polls the batch: BatchGetBuildBatches, plus — on success — the
// merge task's exported IMAGE_DIGEST, and — on failure — the failed task's
// failed phase (for the class) and its CloudWatch log tail.
func (p *Provider) Status(ctx context.Context, b provider.BuildHandle) (provider.Observation, error) {
	const op = "Status"
	if b.Ref == "" {
		return provider.Observation{}, fail(provider.ErrBuildNotFound, op, errors.New("empty build ref"))
	}
	out, err := p.aws.codebuild.BatchGetBuildBatches(ctx, &codebuild.BatchGetBuildBatchesInput{Ids: []string{string(b.Ref)}})
	if err != nil {
		switch errorCode(err) {
		case codeResourceNotFound, codeInvalidInput:
			return provider.Observation{}, fail(provider.ErrBuildNotFound, op, fmt.Errorf("codebuild batch get build batches: %w", err))
		}
		return provider.Observation{}, failAWS(op, fmt.Errorf("codebuild batch get build batches: %w", err))
	}
	var batch *cbtypes.BuildBatch
	for i := range out.BuildBatches {
		if aws.ToString(out.BuildBatches[i].Id) == string(b.Ref) {
			batch = &out.BuildBatches[i]
		}
	}
	if batch == nil {
		return provider.Observation{}, fail(provider.ErrBuildNotFound, op, fmt.Errorf("batch %s not found", b.Ref))
	}

	v := batchVerdict(batch.BuildBatchStatus)
	obs := provider.Observation{Phase: v.phase, Class: v.class, At: p.now()}
	switch v.phase {
	case provider.PhaseSucceeded:
		p.observeSuccess(ctx, batch, &obs)
	case provider.PhaseFailed, provider.PhaseTimedOut:
		if err := p.observeFailure(ctx, batch, &obs); err != nil {
			return provider.Observation{}, err
		}
	}
	return obs, nil
}

// observeSuccess reads the merge task's exported IMAGE_DIGEST and logs
// link. The digest is a cross-check only (the core's ResolveImage is
// authoritative), so a failed read leaves it empty rather than failing
// the poll.
func (p *Provider) observeSuccess(ctx context.Context, batch *cbtypes.BuildBatch, obs *provider.Observation) {
	g := group(batch.BuildGroups, TaskMerge)
	if g == nil || g.CurrentBuildSummary == nil || aws.ToString(g.CurrentBuildSummary.Arn) == "" {
		p.warn("codebuild-ecr: succeeded batch has no merge task", "batch", aws.ToString(batch.Id))
		return
	}
	build, err := p.getBuild(ctx, aws.ToString(g.CurrentBuildSummary.Arn))
	if err != nil {
		p.warn("codebuild-ecr: reading the merge task failed; digest cross-check skipped", "batch", aws.ToString(batch.Id), "error", err.Error())
		return
	}
	for _, ev := range build.ExportedEnvironmentVariables {
		if aws.ToString(ev.Name) == ExportedDigest {
			obs.Digest = strings.TrimSpace(aws.ToString(ev.Value))
		}
	}
	if build.Logs != nil {
		obs.LogsURL = aws.ToString(build.Logs.DeepLink)
	}
}

// observeFailure refines a failed batch from its failed task. A FAULT or
// TIMED_OUT batch keeps its batch-level class (infra / timeout); a FAILED
// batch takes the task's. A transient failure to read the task is
// returned (the reconciler polls again with backoff) so a selection
// failure is not misfiled as infra; any other read failure degrades to the
// batch-level class with an explanatory tail.
func (p *Provider) observeFailure(ctx context.Context, batch *cbtypes.BuildBatch, obs *provider.Observation) error {
	g := failedTask(batch.BuildGroups)
	if g == nil {
		obs.LogTail = provider.TruncateLogTail(batchPhaseSummary(batch))
		return nil
	}
	identifier := aws.ToString(g.Identifier)
	build, err := p.getBuild(ctx, aws.ToString(g.CurrentBuildSummary.Arn))
	if err != nil {
		if errors.Is(err, provider.ErrTransient) {
			return err
		}
		obs.LogTail = taskHeader(identifier, nil) + fmt.Sprintf("(task details unavailable: %s)", errorCode(err))
		return nil
	}
	if batch.BuildBatchStatus == cbtypes.StatusTypeFailed {
		tv := taskVerdict(identifier, *build)
		obs.Phase, obs.Class = tv.phase, tv.class
	}
	if build.Logs != nil {
		obs.LogsURL = aws.ToString(build.Logs.DeepLink)
	}
	obs.LogTail = withHeader(taskHeader(identifier, failedPhase(*build)), p.logTail(ctx, build))
	return nil
}

// getBuild is BatchGetBuilds for one task build.
func (p *Provider) getBuild(ctx context.Context, arn string) (*cbtypes.Build, error) {
	const op = "Status"
	id := buildID(arn)
	out, err := p.aws.codebuild.BatchGetBuilds(ctx, &codebuild.BatchGetBuildsInput{Ids: []string{id}})
	if err != nil {
		return nil, failAWS(op, fmt.Errorf("codebuild batch get builds: %w", err))
	}
	for i := range out.Builds {
		if aws.ToString(out.Builds[i].Id) == id || aws.ToString(out.Builds[i].Arn) == arn {
			return &out.Builds[i], nil
		}
	}
	return nil, fail(provider.ErrBuildNotFound, op, fmt.Errorf("task build %s not found", id))
}

// taskHeader names the failed task (and so the arch) at the top of the
// tail: the explanation must say which platform failed ("linux/arm64: …").
func taskHeader(identifier string, ph *cbtypes.BuildPhase) string {
	who := "task " + identifier
	if pl := TaskPlatform(identifier); pl != "" {
		who = pl + " (task " + identifier + ")"
	}
	if ph == nil {
		return who + " failed:\n"
	}
	return fmt.Sprintf("%s failed in phase %s (%s):\n", who, ph.PhaseType, ph.PhaseStatus)
}

// withHeader prefixes the tail with header, keeping the result within
// provider.MaxLogTail by cutting the tail's head (the end of a build log is
// where the error is).
func withHeader(header, tail string) string {
	room := provider.MaxLogTail - len(header)
	if room < 0 {
		return provider.TruncateLogTail(header)
	}
	if len(tail) > room {
		tail = tail[len(tail)-room:]
		for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
			tail = tail[1:]
		}
	}
	return header + tail
}

// logTail reads the last logTailEvents events of a task build's log
// stream. It never fails: an unreadable log becomes a one-line note, since
// the terminal state is already known.
func (p *Provider) logTail(ctx context.Context, build *cbtypes.Build) string {
	if build.Logs == nil || aws.ToString(build.Logs.GroupName) == "" || aws.ToString(build.Logs.StreamName) == "" {
		return failedPhaseContexts(build) + "(no CloudWatch log stream recorded for this task)"
	}
	groupName := aws.ToString(build.Logs.GroupName)
	if p.cfg.LogGroup != "" && groupName != p.cfg.LogGroup {
		return failedPhaseContexts(build) + fmt.Sprintf("(task logs are in %s, not the configured logGroup)", groupName)
	}
	out, err := p.aws.logs.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{
		LogGroupName:  aws.String(groupName),
		LogStreamName: build.Logs.StreamName,
		StartFromHead: aws.Bool(false),
		Limit:         aws.Int32(logTailEvents),
	})
	if err != nil {
		code := errorCode(err)
		if code == "" {
			code = classifyAWS(err).Error()
		}
		return failedPhaseContexts(build) + fmt.Sprintf("(log tail unavailable: %s)", code)
	}
	var sb strings.Builder
	for _, ev := range out.Events {
		msg := aws.ToString(ev.Message)
		sb.WriteString(msg)
		if !strings.HasSuffix(msg, "\n") {
			sb.WriteByte('\n')
		}
	}
	if sb.Len() == 0 {
		return failedPhaseContexts(build) + "(the task's log stream is empty)"
	}
	return strings.TrimRight(sb.String(), "\n")
}

// failedPhaseContexts is the failed phase's CodeBuild messages (e.g.
// "COMMAND_EXECUTION_ERROR: Error while executing command …"), one per
// line, or "".
func failedPhaseContexts(build *cbtypes.Build) string {
	ph := failedPhase(*build)
	if ph == nil {
		return ""
	}
	var sb strings.Builder
	for _, c := range ph.Contexts {
		if m := strings.TrimSpace(aws.ToString(c.Message)); m != "" {
			fmt.Fprintf(&sb, "%s: %s\n", aws.ToString(c.StatusCode), m)
		}
	}
	return sb.String()
}

// batchPhaseSummary describes a batch that failed without a failed task
// (e.g. its buildspec could not be read).
func batchPhaseSummary(batch *cbtypes.BuildBatch) string {
	var sb strings.Builder
	sb.WriteString("build batch failed before any task failed:\n")
	for _, ph := range batch.Phases {
		if !failedStatus(ph.PhaseStatus) {
			continue
		}
		fmt.Fprintf(&sb, "%s %s", ph.PhaseType, ph.PhaseStatus)
		for _, c := range ph.Contexts {
			if m := strings.TrimSpace(aws.ToString(c.Message)); m != "" {
				fmt.Fprintf(&sb, ": %s", m)
			}
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

func (p *Provider) warn(msg string, kv ...any) {
	if p.logger != nil {
		p.logger.Warn(msg, kv...)
	}
}
