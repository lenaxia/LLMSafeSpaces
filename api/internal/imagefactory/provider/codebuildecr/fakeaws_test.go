// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwltypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/providertest"
)

// The fake AWS world: CodeBuild (the CDK project's batch build graph:
// amd64 + arm64 + merge, fast-fail), S3, ECR, CloudWatch Logs and STS,
// behind the provider's narrow client interfaces. It is the
// providertest.FakeBackend for the conformance suite, and it enforces the
// ImageFactoryApiRole policy (design §5.10): a StartBuildBatch that
// overrides anything but the S3 source and the three contract variables,
// or sources outside <bucket>/contexts/, is AccessDenied.

const (
	fakeAccount  = "123456789012"
	fakeRegion   = "us-west-2"
	fakeProject  = "llmsafespaces-imagefactory"
	fakeBucket   = "llmsafespaces-imagefactory-contexts"
	fakeRepoName = "llmsafespaces/ws"
	fakeRepo     = fakeAccount + ".dkr.ecr." + fakeRegion + ".amazonaws.com/" + fakeRepoName
	fakeLogGroup = "/llmsafespaces/imagefactory"
)

func testConfig() map[string]any {
	return map[string]any{
		"region":        fakeRegion,
		"projectName":   fakeProject,
		"repository":    fakeRepo,
		"contextBucket": fakeBucket,
		"logGroup":      fakeLogGroup,
		"maxInFlight":   10,
	}
}

type fakeBatch struct {
	id, arn  string
	buildID  string
	token    string
	fp       string // the StartBuildBatch parameters (idempotency)
	source   string
	env      map[string]string
	status   cbtypes.StatusType
	phases   []cbtypes.BuildBatchPhase
	tasks    map[string]string // identifier → current build id
	stopped  bool
	stopCall int
	// recorded, when set, is returned verbatim by BatchGetBuildBatches
	// instead of the rendered graph (a recorded CodeBuild response).
	recorded *cbtypes.BuildBatch
}

type fakeImage struct {
	mediaType string
	manifest  string
}

type fakeAWS struct {
	t  *testing.T
	mu sync.Mutex

	seq        int
	objects    map[string][]byte // "bucket/key" → body
	batches    map[string]*fakeBatch
	byToken    map[string]string // idempotency token → batch id
	builds     map[string]*cbtypes.Build
	logs       map[string][]string // "group/stream" → lines
	images     map[string]fakeImage
	tags       map[string]string // "repo:tag" → digest
	regState   providertest.RegistryState
	dispatch   error
	stops      []string
	calls      map[string]int
	errs       map[string]error   // op → injected error (every call)
	once       map[string][]error // op → injected errors, one per call, before errs
	lastStart  *codebuild.StartBuildBatchInput
	putBodies  map[string]int // key → PutObject count
	logQueries []cloudwatchlogs.GetLogEventsInput
	// noMirrorStack models a stack deployed without the base mirror: IAM
	// then denies BASE_CONTEXT.
	noMirrorStack bool
}

var _ providertest.FakeBackend = (*fakeAWS)(nil)

func newFakeAWS(t *testing.T) *fakeAWS {
	return &fakeAWS{
		t:         t,
		objects:   map[string][]byte{},
		batches:   map[string]*fakeBatch{},
		byToken:   map[string]string{},
		builds:    map[string]*cbtypes.Build{},
		logs:      map[string][]string{},
		images:    map[string]fakeImage{},
		tags:      map[string]string{},
		calls:     map[string]int{},
		errs:      map[string]error{},
		once:      map[string][]error{},
		putBodies: map[string]int{},
	}
}

func (f *fakeAWS) clients() clients {
	return clients{codebuild: f, s3: f, ecr: f, logs: f, sts: f}
}

func apiErr(code string, fault smithy.ErrorFault) error {
	return &smithy.GenericAPIError{Code: code, Message: "fake " + code, Fault: fault}
}

// called counts op and returns its injected error, if any.
func (f *fakeAWS) called(op string) error {
	f.calls[op]++
	if q := f.once[op]; len(q) > 0 {
		f.once[op] = q[1:]
		return q[0]
	}
	return f.errs[op]
}

// injectOnce makes the next call of op fail with err.
func (f *fakeAWS) injectOnce(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.once[op] = append(f.once[op], err)
}

func (f *fakeAWS) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[op]
}

func (f *fakeAWS) inject(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[op] = err
}

// ── S3 ────────────────────────────────────────────────────────────────

func (f *fakeAWS) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("PutObject"); err != nil {
		return nil, err
	}
	if aws.ToString(in.Bucket) != fakeBucket {
		return nil, apiErr("NoSuchBucket", smithy.FaultClient)
	}
	key := aws.ToString(in.Key)
	if !strings.HasPrefix(key, ContextPrefix) {
		return nil, apiErr("AccessDenied", smithy.FaultClient) // WriteContexts allows contexts/* only
	}
	body, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	f.objects[fakeBucket+"/"+key] = body
	f.putBodies[key]++
	return &s3.PutObjectOutput{}, nil
}

// dockerfileAt unzips the context at "bucket/key".
func (f *fakeAWS) dockerfileAt(loc string) (string, error) {
	body, ok := f.objects[loc]
	if !ok {
		return "", fmt.Errorf("no object %s", loc)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return "", err
	}
	if len(zr.File) != 1 || zr.File[0].Name != "Dockerfile" {
		return "", fmt.Errorf("context zip holds %d files, want exactly Dockerfile", len(zr.File))
	}
	rc, err := zr.File[0].Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	return string(b), err
}

// ── CodeBuild ─────────────────────────────────────────────────────────

func dispatchAPIError(kind error) error {
	switch kind {
	case provider.ErrTransient:
		return apiErr("ThrottlingException", smithy.FaultClient)
	case provider.ErrQuotaExceeded:
		return &cbtypes.AccountLimitExceededException{Message: aws.String("concurrent build limit")}
	case provider.ErrUnauthorized:
		return apiErr("AccessDeniedException", smithy.FaultClient)
	default:
		return apiErr("InternalFailure", smithy.FaultServer)
	}
}

// startFingerprint is what CodeBuild compares under one idempotency token.
func startFingerprint(in *codebuild.StartBuildBatchInput) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{in.ProjectName, in.SourceTypeOverride, in.SourceLocationOverride, in.EnvironmentVariablesOverride})
	return hex.EncodeToString(h.Sum(nil))
}

// iamDenies applies ImageFactoryApiRole's Deny statements. mirrorStack
// models a stack deployed with imageFactoryBaseMirrorEnabled, whose
// OnlyContractEnvNames also allows OptionalEnvNames (BASE_CONTEXT).
func iamDenies(in *codebuild.StartBuildBatchInput, mirrorStack bool) string {
	switch {
	case in.BuildspecOverride != nil:
		return "codebuild:source.buildspec"
	case in.ImageOverride != nil, in.EnvironmentTypeOverride != "", in.ComputeTypeOverride != "", in.PrivilegedModeOverride != nil:
		return "codebuild:environment.*"
	case in.ServiceRoleOverride != nil:
		return "codebuild:serviceRole"
	case in.BuildBatchConfigOverride != nil:
		return "codebuild:buildBatchConfig"
	case !strings.HasPrefix(aws.ToString(in.SourceLocationOverride), fakeBucket+"/"+ContextPrefix):
		return "OnlyFactoryContexts"
	}
	for _, v := range in.EnvironmentVariablesOverride {
		name := aws.ToString(v.Name)
		if !slices.Contains(EnvNames, name) && (!mirrorStack || !slices.Contains(OptionalEnvNames, name)) {
			return "OnlyContractEnvNames"
		}
	}
	return ""
}

func (f *fakeAWS) StartBuildBatch(_ context.Context, in *codebuild.StartBuildBatchInput, _ ...func(*codebuild.Options)) (*codebuild.StartBuildBatchOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("StartBuildBatch"); err != nil {
		return nil, err
	}
	f.lastStart = in
	if f.dispatch != nil {
		return nil, dispatchAPIError(f.dispatch)
	}
	if aws.ToString(in.ProjectName) != fakeProject {
		return nil, &cbtypes.ResourceNotFoundException{Message: aws.String("project not found")}
	}
	if deny := iamDenies(in, !f.noMirrorStack); deny != "" {
		return nil, apiErr("AccessDeniedException", smithy.FaultClient)
	}
	fp := startFingerprint(in)
	token := aws.ToString(in.IdempotencyToken)
	if id, ok := f.byToken[token]; ok && token != "" {
		b := f.batches[id]
		if b.fp != fp {
			return nil, &cbtypes.InvalidInputException{Message: aws.String("idempotency token reused with different parameters")}
		}
		return &codebuild.StartBuildBatchOutput{BuildBatch: f.render(b)}, nil
	}
	env := map[string]string{}
	for _, v := range in.EnvironmentVariablesOverride {
		env[aws.ToString(v.Name)] = aws.ToString(v.Value)
	}
	if _, err := f.dockerfileAt(aws.ToString(in.SourceLocationOverride)); err != nil {
		f.t.Errorf("StartBuildBatch before its context was uploaded: %v", err)
	}
	f.seq++
	uuid := fmt.Sprintf("00000000-0000-4000-a000-%012d", f.seq)
	id := fakeProject + ":" + uuid
	b := &fakeBatch{
		id: id, arn: "arn:aws:codebuild:" + fakeRegion + ":" + fakeAccount + ":build-batch/" + id,
		buildID: env[EnvBuildID], token: token, fp: fp, source: aws.ToString(in.SourceLocationOverride), env: env,
		status: cbtypes.StatusTypeInProgress, tasks: map[string]string{},
	}
	for _, task := range []string{TaskAmd64, TaskArm64} {
		b.tasks[task] = f.newBuild(b, task, cbtypes.StatusTypeInProgress)
	}
	f.batches[id] = b
	if token != "" {
		f.byToken[token] = id
	}
	return &codebuild.StartBuildBatchOutput{BuildBatch: f.render(b)}, nil
}

// newBuild creates a task build of batch b (caller holds mu).
func (f *fakeAWS) newBuild(b *fakeBatch, task string, status cbtypes.StatusType) string {
	f.seq++
	id := fmt.Sprintf("%s:%08d-%s", fakeProject, f.seq, task)
	stream := fmt.Sprintf("%s/%08d", task, f.seq)
	f.builds[id] = &cbtypes.Build{
		Id: aws.String(id), Arn: aws.String("arn:aws:codebuild:" + fakeRegion + ":" + fakeAccount + ":build/" + id),
		BuildStatus: status, BuildBatchArn: aws.String(b.arn),
		Logs: &cbtypes.LogsLocation{
			GroupName: aws.String(fakeLogGroup), StreamName: aws.String(stream),
			DeepLink: aws.String("https://console.aws.amazon.com/cloudwatch/home?region=" + fakeRegion + "#logEvent:group=" + fakeLogGroup + ";stream=" + stream),
		},
		Phases: []cbtypes.BuildPhase{{PhaseType: cbtypes.BuildPhaseTypeSubmitted, PhaseStatus: cbtypes.StatusTypeSucceeded}},
	}
	return id
}

// render is the BuildBatch CodeBuild returns (caller holds mu).
func (f *fakeAWS) render(b *fakeBatch) *cbtypes.BuildBatch {
	if b.recorded != nil {
		cp := *b.recorded
		return &cp
	}
	out := &cbtypes.BuildBatch{
		Id: aws.String(b.id), Arn: aws.String(b.arn), ProjectName: aws.String(fakeProject),
		BuildBatchStatus: b.status, Complete: b.status != cbtypes.StatusTypeInProgress, Phases: b.phases,
	}
	for _, task := range []string{TaskAmd64, TaskArm64, TaskMerge} {
		g := cbtypes.BuildGroup{Identifier: aws.String(task)}
		if task == TaskMerge {
			g.DependsOn = []string{TaskAmd64, TaskArm64}
		}
		if id, ok := b.tasks[task]; ok {
			bl := f.builds[id]
			g.CurrentBuildSummary = &cbtypes.BuildSummary{Arn: bl.Arn, BuildStatus: bl.BuildStatus}
		}
		out.BuildGroups = append(out.BuildGroups, g)
	}
	return out
}

func (f *fakeAWS) BatchGetBuildBatches(_ context.Context, in *codebuild.BatchGetBuildBatchesInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetBuildBatchesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("BatchGetBuildBatches"); err != nil {
		return nil, err
	}
	if len(in.Ids) > 100 {
		return nil, &cbtypes.InvalidInputException{Message: aws.String("at most 100 ids")}
	}
	out := &codebuild.BatchGetBuildBatchesOutput{}
	for _, id := range in.Ids {
		if b, ok := f.batches[id]; ok {
			out.BuildBatches = append(out.BuildBatches, *f.render(b))
		} else {
			out.BuildBatchesNotFound = append(out.BuildBatchesNotFound, id)
		}
	}
	return out, nil
}

func (f *fakeAWS) BatchGetBuilds(_ context.Context, in *codebuild.BatchGetBuildsInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("BatchGetBuilds"); err != nil {
		return nil, err
	}
	out := &codebuild.BatchGetBuildsOutput{}
	for _, id := range in.Ids {
		if b, ok := f.builds[id]; ok {
			out.Builds = append(out.Builds, *b)
		} else {
			out.BuildsNotFound = append(out.BuildsNotFound, id)
		}
	}
	return out, nil
}

func (f *fakeAWS) StopBuildBatch(_ context.Context, in *codebuild.StopBuildBatchInput, _ ...func(*codebuild.Options)) (*codebuild.StopBuildBatchOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("StopBuildBatch"); err != nil {
		return nil, err
	}
	b, ok := f.batches[aws.ToString(in.Id)]
	if !ok {
		return nil, &cbtypes.ResourceNotFoundException{Message: aws.String("batch not found")}
	}
	f.stops = append(f.stops, b.buildID)
	b.stopCall++
	if b.status == cbtypes.StatusTypeInProgress {
		b.status, b.stopped = cbtypes.StatusTypeStopped, true
		for _, id := range b.tasks {
			if bl := f.builds[id]; bl.BuildStatus == cbtypes.StatusTypeInProgress {
				bl.BuildStatus = cbtypes.StatusTypeStopped
			}
		}
	}
	return &codebuild.StopBuildBatchOutput{BuildBatch: f.render(b)}, nil
}

func (f *fakeAWS) BatchGetProjects(_ context.Context, in *codebuild.BatchGetProjectsInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetProjectsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("BatchGetProjects"); err != nil {
		return nil, err
	}
	out := &codebuild.BatchGetProjectsOutput{}
	for _, n := range in.Names {
		if n == fakeProject {
			out.Projects = append(out.Projects, cbtypes.Project{Name: aws.String(n)})
		} else {
			out.ProjectsNotFound = append(out.ProjectsNotFound, n)
		}
	}
	return out, nil
}

// ── STS ───────────────────────────────────────────────────────────────

func (f *fakeAWS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetCallerIdentity"); err != nil {
		return nil, err
	}
	return &sts.GetCallerIdentityOutput{Account: aws.String(fakeAccount)}, nil
}

// ── CloudWatch Logs ───────────────────────────────────────────────────

func (f *fakeAWS) GetLogEvents(_ context.Context, in *cloudwatchlogs.GetLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetLogEvents"); err != nil {
		return nil, err
	}
	f.logQueries = append(f.logQueries, *in)
	lines, ok := f.logs[aws.ToString(in.LogGroupName)+"/"+aws.ToString(in.LogStreamName)]
	if !ok {
		return nil, &cwltypes.ResourceNotFoundException{Message: aws.String("stream not found")}
	}
	limit := len(lines)
	if in.Limit != nil && int(*in.Limit) < limit {
		limit = int(*in.Limit)
	}
	if !aws.ToBool(in.StartFromHead) {
		lines = lines[len(lines)-limit:]
	} else {
		lines = lines[:limit]
	}
	out := &cloudwatchlogs.GetLogEventsOutput{}
	for _, l := range lines {
		out.Events = append(out.Events, cwltypes.OutputLogEvent{Message: aws.String(l + "\n")})
	}
	return out, nil
}

// ── ECR ───────────────────────────────────────────────────────────────

func (f *fakeAWS) registryError() error {
	switch f.regState {
	case providertest.RegistryUnavailable5xx:
		return &ecrtypes.ServerException{Message: aws.String("internal error")}
	case providertest.RegistryUnavailableAuth:
		return apiErr("AccessDeniedException", smithy.FaultClient)
	}
	return nil
}

func (f *fakeAWS) checkRepo(registryID, name *string) error {
	if aws.ToString(registryID) != fakeAccount || aws.ToString(name) != fakeRepoName {
		return &ecrtypes.RepositoryNotFoundException{Message: aws.String("repository not found")}
	}
	return nil
}

func (f *fakeAWS) DescribeImages(_ context.Context, in *ecr.DescribeImagesInput, _ ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("DescribeImages"); err != nil {
		return nil, err
	}
	if err := f.registryError(); err != nil {
		return nil, err
	}
	if err := f.checkRepo(in.RegistryId, in.RepositoryName); err != nil {
		return nil, err
	}
	out := &ecr.DescribeImagesOutput{}
	for _, id := range in.ImageIds {
		d, ok := f.tags[fakeRepo+":"+aws.ToString(id.ImageTag)]
		if !ok || f.regState == providertest.RegistryNotFound {
			return nil, &ecrtypes.ImageNotFoundException{Message: aws.String("image not found")}
		}
		img := f.images[d]
		out.ImageDetails = append(out.ImageDetails, ecrtypes.ImageDetail{
			ImageDigest: aws.String(d), ImageManifestMediaType: aws.String(img.mediaType), ImageTags: []string{aws.ToString(id.ImageTag)},
		})
	}
	return out, nil
}

func (f *fakeAWS) BatchGetImage(_ context.Context, in *ecr.BatchGetImageInput, _ ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("BatchGetImage"); err != nil {
		return nil, err
	}
	if err := f.registryError(); err != nil {
		return nil, err
	}
	if err := f.checkRepo(in.RegistryId, in.RepositoryName); err != nil {
		return nil, err
	}
	out := &ecr.BatchGetImageOutput{}
	for _, id := range in.ImageIds {
		d := aws.ToString(id.ImageDigest)
		img, ok := f.images[d]
		switch {
		case !ok || f.regState == providertest.RegistryNotFound:
			out.Failures = append(out.Failures, ecrtypes.ImageFailure{FailureCode: ecrtypes.ImageFailureCodeImageNotFound, ImageId: &id, FailureReason: aws.String("Requested image not found")})
		case len(in.AcceptedMediaTypes) > 0 && !slices.Contains(in.AcceptedMediaTypes, img.mediaType):
			out.Failures = append(out.Failures, ecrtypes.ImageFailure{FailureCode: ecrtypes.ImageFailureCode("UnsupportedImageType"), ImageId: &id})
		default:
			out.Images = append(out.Images, ecrtypes.Image{
				ImageId: &ecrtypes.ImageIdentifier{ImageDigest: aws.String(d)}, ImageManifest: aws.String(img.manifest),
				ImageManifestMediaType: aws.String(img.mediaType), RegistryId: aws.String(fakeAccount), RepositoryName: aws.String(fakeRepoName),
			})
		}
	}
	return out, nil
}

// ── registry contents ─────────────────────────────────────────────────

func childDigestOf(index, platform string) string {
	sum := sha256.Sum256([]byte(index + "/" + platform))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type indexEntry struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int               `json:"size"`
	Platform    map[string]string `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// platformJSON is how buildx writes a platform: arm64 carries variant v8.
func platformJSON(p string) map[string]string {
	parts := strings.Split(p, "/")
	m := map[string]string{"os": parts[0], "architecture": parts[1]}
	if parts[1] == "arm64" {
		m["variant"] = "v8"
	}
	return m
}

// pushIndex writes an index of platforms (missing: children absent from
// the repository; attestations: two attestation entries) at the batch's
// IMAGE_REPO:IMAGE_TAG. The merge task pushes where the env says, so a
// provider sending the wrong variables finds nothing at its target.
func (f *fakeAWS) pushIndex(b *fakeBatch, digest string, platforms []string, missing string, attestations bool) {
	var entries []indexEntry
	for _, p := range platforms {
		cd := childDigestOf(digest, p)
		entries = append(entries, indexEntry{MediaType: mediaTypeOCIManifest, Digest: cd, Size: 1234, Platform: platformJSON(p)})
		if p != missing {
			f.images[cd] = fakeImage{mediaType: mediaTypeOCIManifest, manifest: `{"schemaVersion":2}`}
		}
	}
	if attestations {
		for i, p := range platforms {
			ad := childDigestOf(digest, fmt.Sprintf("att-%d", i))
			entries = append(entries, indexEntry{
				MediaType: mediaTypeOCIManifest, Digest: ad, Size: 567,
				Platform:    map[string]string{"os": "unknown", "architecture": "unknown"},
				Annotations: map[string]string{attestationAnnotation: "attestation-manifest", "vnd.docker.reference.digest": childDigestOf(digest, p)},
			})
			f.images[ad] = fakeImage{mediaType: mediaTypeOCIManifest, manifest: `{"schemaVersion":2}`}
		}
	}
	raw, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": provider.MediaTypeOCIIndex, "manifests": entries})
	if err != nil {
		f.t.Fatal(err)
	}
	f.images[digest] = fakeImage{mediaType: provider.MediaTypeOCIIndex, manifest: string(raw)}
	f.tags[b.env[EnvImageRepo]+":"+b.env[EnvImageTag]] = digest
}

// ── scripting (providertest.FakeBackend) ──────────────────────────────

func (f *fakeAWS) batchOf(buildID string) *fakeBatch {
	for _, b := range f.batches {
		if b.buildID == buildID {
			return b
		}
	}
	return nil
}

func succeededPhases(upTo cbtypes.BuildPhaseType) []cbtypes.BuildPhase {
	var out []cbtypes.BuildPhase
	for _, ph := range cbtypes.BuildPhaseType("").Values() {
		out = append(out, cbtypes.BuildPhase{PhaseType: ph, PhaseStatus: cbtypes.StatusTypeSucceeded})
		if ph == upTo {
			break
		}
	}
	return out
}

// succeed ends the batch SUCCEEDED, with a merge task exporting digest.
func (f *fakeAWS) succeed(buildID, digest string, push func(b *fakeBatch)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.batchOf(buildID)
	if b == nil {
		return
	}
	for _, task := range []string{TaskAmd64, TaskArm64} {
		bl := f.builds[b.tasks[task]]
		bl.BuildStatus, bl.Phases = cbtypes.StatusTypeSucceeded, succeededPhases(cbtypes.BuildPhaseTypeCompleted)
	}
	if _, ok := b.tasks[TaskMerge]; !ok {
		b.tasks[TaskMerge] = f.newBuild(b, TaskMerge, cbtypes.StatusTypeSucceeded)
	}
	m := f.builds[b.tasks[TaskMerge]]
	m.BuildStatus, m.Phases = cbtypes.StatusTypeSucceeded, succeededPhases(cbtypes.BuildPhaseTypeCompleted)
	m.ExportedEnvironmentVariables = []cbtypes.ExportedEnvironmentVariable{{Name: aws.String(ExportedDigest), Value: aws.String(digest)}}
	b.status = cbtypes.StatusTypeSucceeded
	if push != nil {
		push(b)
	}
}

// Complete: both arches built natively, merged into a full index.
func (f *fakeAWS) Complete(buildID, digest string) {
	f.succeed(buildID, digest, func(b *fakeBatch) { f.pushIndex(b, digest, provider.Platforms(), "", false) })
}

// CompleteWithAttestations: the same index plus attestation entries.
func (f *fakeAWS) CompleteWithAttestations(buildID, digest string) {
	f.succeed(buildID, digest, func(b *fakeBatch) { f.pushIndex(b, digest, provider.Platforms(), "", true) })
}

// PushOnly: the batch reports success but the index holds only platforms
// (none: nothing pushed).
func (f *fakeAWS) PushOnly(buildID, digest string, platforms ...string) {
	f.succeed(buildID, digest, func(b *fakeBatch) {
		if len(platforms) > 0 {
			f.pushIndex(b, digest, platforms, "", false)
		}
	})
}

// PushSingleManifest: the final tag is a plain manifest.
func (f *fakeAWS) PushSingleManifest(buildID, digest string) {
	f.succeed(buildID, digest, func(b *fakeBatch) {
		f.images[digest] = fakeImage{mediaType: mediaTypeOCIManifest, manifest: `{"schemaVersion":2}`}
		f.tags[b.env[EnvImageRepo]+":"+b.env[EnvImageTag]] = digest
	})
}

// PushMissingChild: the index lists both platforms, platform's child is
// absent.
func (f *fakeAWS) PushMissingChild(buildID, digest, platform string) {
	f.succeed(buildID, digest, func(b *fakeBatch) { f.pushIndex(b, digest, provider.Platforms(), platform, false) })
}

// Fail fails the arm64 task as the class dictates: build = phase BUILD
// FAILED (an apt package missing on arm64); infra = PROVISIONING FAILED;
// timeout = the task TIMED_OUT. Fast-fail stops amd64; merge never runs.
func (f *fakeAWS) Fail(buildID string, class provider.FailureClass, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.batchOf(buildID)
	if b == nil {
		return
	}
	arm := f.builds[b.tasks[TaskArm64]]
	ctxs := []cbtypes.PhaseContext{{StatusCode: aws.String("COMMAND_EXECUTION_ERROR"), Message: aws.String("Error while executing command: docker buildx build. Reason: exit status 100")}}
	switch class {
	case provider.ClassInfra:
		arm.BuildStatus = cbtypes.StatusTypeFailed
		arm.Phases = append(succeededPhases(cbtypes.BuildPhaseTypeQueued),
			cbtypes.BuildPhase{PhaseType: cbtypes.BuildPhaseTypeProvisioning, PhaseStatus: cbtypes.StatusTypeFailed,
				Contexts: []cbtypes.PhaseContext{{StatusCode: aws.String("CLIENT_ERROR"), Message: aws.String("failed to provision build container")}}})
		b.status = cbtypes.StatusTypeFailed
	case provider.ClassTimeout:
		arm.BuildStatus = cbtypes.StatusTypeTimedOut
		arm.Phases = append(succeededPhases(cbtypes.BuildPhaseTypePreBuild),
			cbtypes.BuildPhase{PhaseType: cbtypes.BuildPhaseTypeBuild, PhaseStatus: cbtypes.StatusTypeTimedOut})
		b.status = cbtypes.StatusTypeFailed
	default:
		arm.BuildStatus = cbtypes.StatusTypeFailed
		arm.Phases = append(succeededPhases(cbtypes.BuildPhaseTypePreBuild),
			cbtypes.BuildPhase{PhaseType: cbtypes.BuildPhaseTypeBuild, PhaseStatus: cbtypes.StatusTypeFailed, Contexts: ctxs})
		b.status = cbtypes.StatusTypeFailed
	}
	if amd := f.builds[b.tasks[TaskAmd64]]; amd.BuildStatus == cbtypes.StatusTypeInProgress {
		amd.BuildStatus = cbtypes.StatusTypeStopped // fast-fail
	}
	f.logs[aws.ToString(arm.Logs.GroupName)+"/"+aws.ToString(arm.Logs.StreamName)] = strings.Split(log, "\n")
}

// Hang keeps the batch running.
func (f *fakeAWS) Hang(buildID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.batchOf(buildID); b != nil {
		b.status = cbtypes.StatusTypeInProgress
	}
}

// DropCompletion: there is no push-side event for a poll provider; the
// batch state stays readable, which is the point (lost-completion
// recovery).
func (f *fakeAWS) DropCompletion(string) {}

// StartCount is how many batches CodeBuild started for buildID.
func (f *fakeAWS) StartCount(buildID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		if b.buildID == buildID {
			n++
		}
	}
	return n
}

// Stops lists the BuildIDs of every StopBuildBatch.
func (f *fakeAWS) Stops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stops)
}

// SetRegistry scripts ECR.
func (f *fakeAWS) SetRegistry(s providertest.RegistryState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.regState = s
}

// SetDispatchError makes StartBuildBatch fail as CodeBuild would.
func (f *fakeAWS) SetDispatchError(kind error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dispatch = kind
}

// Callback: CodeBuild never calls back (poll provider).
func (f *fakeAWS) Callback(string, string) *http.Request { return nil }
