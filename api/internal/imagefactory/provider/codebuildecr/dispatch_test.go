// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"archive/zip"
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/smithy-go"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// The StartBuildBatch request is exactly the IAM-allowed shape (design
// §5.2, §5.10): the project, an S3 source under <bucket>/contexts/, the
// three contract variables, the BuildID as idempotencyToken — and no
// other override.
func TestDispatch_StartBuildBatchShape(t *testing.T) {
	w := newWorld(t)
	req := w.request()
	res, err := w.p.Dispatch(t.Context(), req)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	in := w.f.lastStart
	if aws.ToString(in.ProjectName) != fakeProject || in.SourceTypeOverride != cbtypes.SourceTypeS3 || aws.ToString(in.IdempotencyToken) != req.BuildID {
		t.Fatalf("StartBuildBatch %+v", in)
	}
	loc := aws.ToString(in.SourceLocationOverride)
	if !regexp.MustCompile(`^` + regexp.QuoteMeta(fakeBucket) + `/contexts/` + regexp.QuoteMeta(req.BuildID) + `-[0-9a-f]{16}\.zip$`).MatchString(loc) {
		t.Fatalf("sourceLocationOverride %q: want <bucket>/contexts/<BuildID>-<fingerprint>.zip", loc)
	}
	var names []string
	env := map[string]string{}
	for _, v := range in.EnvironmentVariablesOverride {
		names = append(names, aws.ToString(v.Name))
		env[aws.ToString(v.Name)] = aws.ToString(v.Value)
		if v.Type != cbtypes.EnvironmentVariableTypePlaintext {
			t.Errorf("variable %s has type %q, want PLAINTEXT", aws.ToString(v.Name), v.Type)
		}
	}
	if !slices.Equal(names, []string{"BUILD_ID", "IMAGE_REPO", "IMAGE_TAG"}) {
		t.Fatalf("environment variable names %v: want exactly BUILD_ID, IMAGE_REPO, IMAGE_TAG (no ARCHS)", names)
	}
	if env["BUILD_ID"] != req.BuildID || env["IMAGE_REPO"] != fakeRepo || env["IMAGE_TAG"] != req.Key.Hash+"-"+req.Key.BaseVersion {
		t.Fatalf("environment %v", env)
	}
	if in.BuildspecOverride != nil || in.ImageOverride != nil || in.EnvironmentTypeOverride != "" || in.ComputeTypeOverride != "" ||
		in.PrivilegedModeOverride != nil || in.ServiceRoleOverride != nil || in.BuildBatchConfigOverride != nil ||
		in.ArtifactsOverride != nil || in.LogsConfigOverride != nil || in.BuildTimeoutInMinutesOverride != nil ||
		in.QueuedTimeoutInMinutesOverride != nil || in.SourceVersion != nil || in.DebugSessionEnabled != nil {
		t.Fatalf("StartBuildBatch sets an override IAM denies: %+v", in)
	}
	if !strings.HasPrefix(string(res.Ref), fakeProject+":") {
		t.Fatalf("Ref %q: want the batch id <project>:<uuid>", res.Ref)
	}

	// The context is a zip holding only the rendered Dockerfile.
	got, err := w.f.dockerfileAt(loc)
	if err != nil || got != req.Dockerfile {
		t.Fatalf("context Dockerfile %q, %v: want the request's", got, err)
	}
}

// The context zip is deterministic, so an idempotent re-upload is
// byte-identical.
func TestContextZip_Deterministic(t *testing.T) {
	a, err := contextZip("FROM x\n")
	if err != nil {
		t.Fatal(err)
	}
	b, err := contextZip("FROM x\n")
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("contextZip is not byte-identical for identical input")
	}
	zr, err := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	if err != nil {
		t.Fatal(err)
	}
	if !zr.File[0].Modified.Equal(zipEpoch) {
		t.Fatalf("zip entry mtime %v: want the fixed epoch, not the wall clock", zr.File[0].Modified)
	}
}

// Strict idempotency (design §3.4): one StartBuildBatch per BuildID in a
// process; across processes (an API restart inside CodeBuild's 5-minute
// window) the idempotencyToken returns the same batch; a transient
// failure is retried with the same token.
func TestDispatch_StrictIdempotency(t *testing.T) {
	t.Run("same process: one StartBuildBatch", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		r1, err1 := w.p.Dispatch(t.Context(), req)
		r2, err2 := w.p.Dispatch(t.Context(), req)
		if err1 != nil || err2 != nil || r1.Ref != r2.Ref {
			t.Fatalf("%v / %v, refs %q %q", err1, err2, r1.Ref, r2.Ref)
		}
		if n := w.f.count("StartBuildBatch"); n != 1 {
			t.Fatalf("StartBuildBatch called %d times, want 1", n)
		}
		if n := w.f.StartCount(req.BuildID); n != 1 {
			t.Fatalf("%d batches, want 1", n)
		}
	})
	t.Run("another process: the token returns the same batch", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		r1, _ := w.p.Dispatch(t.Context(), req)
		p2 := newTestProvider(t, w.f, func() time.Time { return w.now })
		r2, err := p2.Dispatch(t.Context(), req)
		if err != nil || r2.Ref != r1.Ref || w.f.StartCount(req.BuildID) != 1 {
			t.Fatalf("restart re-dispatch: %v, ref %q vs %q, %d batches", err, r2.Ref, r1.Ref, w.f.StartCount(req.BuildID))
		}
	})
	t.Run("transient failure, retried with the same token", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		w.f.injectOnce("StartBuildBatch", apiErr("ThrottlingException", smithy.FaultClient))
		if _, err := w.p.Dispatch(t.Context(), req); !errors.Is(err, provider.ErrTransient) {
			t.Fatalf("first attempt: %v, want ErrTransient", err)
		}
		if _, err := w.p.Dispatch(t.Context(), req); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if w.f.StartCount(req.BuildID) != 1 || aws.ToString(w.f.lastStart.IdempotencyToken) != req.BuildID {
			t.Fatalf("%d batches", w.f.StartCount(req.BuildID))
		}
	})
	t.Run("changed parameters: ErrConflict, no call, context untouched", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		if _, err := w.p.Dispatch(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		puts, starts := w.f.count("PutObject"), w.f.count("StartBuildBatch")
		changed := req
		changed.Dockerfile += "RUN echo changed\n"
		_, err := w.p.Dispatch(t.Context(), changed)
		if !errors.Is(err, provider.ErrConflict) {
			t.Fatalf("%v, want ErrConflict", err)
		}
		if w.f.count("PutObject") != puts || w.f.count("StartBuildBatch") != starts {
			t.Fatal("a conflicting re-dispatch reached AWS")
		}
	})
	t.Run("changed parameters in another process: never overwrites the running batch's context", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		if _, err := w.p.Dispatch(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		first := aws.ToString(w.f.lastStart.SourceLocationOverride)
		changed := req
		changed.Dockerfile += "RUN echo changed\n"
		p2 := newTestProvider(t, w.f, func() time.Time { return w.now })
		_, err := p2.Dispatch(t.Context(), changed)
		if err == nil {
			t.Fatal("CodeBuild accepted a reused idempotency token with different parameters")
		}
		if got, _ := w.f.dockerfileAt(first); got != req.Dockerfile {
			t.Fatalf("the original context was overwritten: %q", got)
		}
		if w.f.StartCount(req.BuildID) != 1 {
			t.Fatalf("%d batches", w.f.StartCount(req.BuildID))
		}
	})
	t.Run("the in-process memory expires after the idempotency window", func(t *testing.T) {
		w := newWorld(t)
		req := w.request()
		if _, err := w.p.Dispatch(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		w.now = w.now.Add(idempotencyWindow + time.Second)
		other := w.request()
		if _, err := w.p.Dispatch(t.Context(), other); err != nil {
			t.Fatal(err)
		}
		w.p.mu.Lock()
		_, kept := w.p.dispatched[req.BuildID]
		w.p.mu.Unlock()
		if kept {
			t.Fatal("dispatch memory is unbounded")
		}
	})
}

// Requests the CDK project cannot build are rejected before any AWS call.
func TestDispatch_InvalidRequests(t *testing.T) {
	cases := map[string]func(*world, *provider.DispatchRequest){
		"one architecture": func(_ *world, r *provider.DispatchRequest) { r.Architectures = []string{"linux/amd64"} },
		"extra architecture": func(_ *world, r *provider.DispatchRequest) {
			r.Architectures = append(r.Architectures, "linux/riscv64")
		},
		"empty Dockerfile":   func(_ *world, r *provider.DispatchRequest) { r.Dockerfile = "  \n" },
		"over the 1 MiB cap": func(_ *world, r *provider.DispatchRequest) { r.Dockerfile = strings.Repeat("#", MaxContextBytes+1) },
		"foreign target": func(_ *world, r *provider.DispatchRequest) {
			r.Target.Repository = "ghcr.io/lenaxia/llmsafespaces-images/ws"
		},
		"target tag mismatch": func(_ *world, r *provider.DispatchRequest) { r.Target.Tag = "latest" },
		"unsafe BuildID":      func(_ *world, r *provider.DispatchRequest) { r.BuildID = "../../etc" },
		"empty BuildID":       func(_ *world, r *provider.DispatchRequest) { r.BuildID = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			req := w.request()
			mutate(w, &req)
			_, err := w.p.Dispatch(t.Context(), req)
			if !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatalf("%v, want ErrInvalidRequest", err)
			}
			if w.f.count("PutObject")+w.f.count("StartBuildBatch") != 0 {
				t.Fatal("an invalid request reached AWS")
			}
		})
	}
	// Exactly at the cap is accepted.
	w := newWorld(t)
	req := w.request()
	req.Dockerfile = "FROM x\n" + strings.Repeat("#", MaxContextBytes-len("FROM x\n"))
	if _, err := w.p.Dispatch(t.Context(), req); err != nil {
		t.Fatalf("a Dockerfile of exactly MaxContextBytes: %v", err)
	}
}

// Cancel is StopBuildBatch on the batch id — the path the core's deadline
// takes (timeout → Cancel → StopBuildBatch); an empty Ref makes no call.
func TestCancel_StopBuildBatch(t *testing.T) {
	w := newWorld(t)
	req, h := w.dispatch()
	if err := w.p.Cancel(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if got := w.f.Stops(); !slices.Equal(got, []string{req.BuildID}) {
		t.Fatalf("stops %v", got)
	}
	if obs := w.status(h); obs.Phase != provider.PhaseCancelled || obs.Class != provider.ClassCancelled {
		t.Fatalf("after StopBuildBatch: %+v", obs)
	}
	if err := w.p.Cancel(t.Context(), h); err != nil { // already terminal
		t.Fatalf("second Cancel: %v", err)
	}
	before := w.f.count("StopBuildBatch")
	if err := w.p.Cancel(t.Context(), provider.BuildHandle{BuildID: req.BuildID}); err != nil || w.f.count("StopBuildBatch") != before {
		t.Fatalf("empty-ref Cancel: %v, calls %d → %d", err, before, w.f.count("StopBuildBatch"))
	}
}

func TestVerifyCallback_Unsupported(t *testing.T) {
	w := newWorld(t)
	_, err := w.p.VerifyCallback(t.Context(), provider.BuildHandle{}, nil)
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("%v", err)
	}
}

func TestProbe(t *testing.T) {
	w := newWorld(t)
	if err := w.p.Probe(t.Context()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if w.f.count("GetCallerIdentity") != 1 || w.f.count("BatchGetProjects") != 1 {
		t.Fatalf("Probe calls: sts %d, projects %d", w.f.count("GetCallerIdentity"), w.f.count("BatchGetProjects"))
	}

	w = newWorld(t)
	w.f.inject("GetCallerIdentity", apiErr("InvalidClientTokenId", smithy.FaultClient))
	if err := w.p.Probe(t.Context()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("Probe with bad identity: %v", err)
	}

	w = newWorld(t)
	w.f.inject("BatchGetProjects", apiErr("AccessDeniedException", smithy.FaultClient))
	if err := w.p.Probe(t.Context()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("Probe denied BatchGetProjects: %v", err)
	}

	cfg := mustConfig(t, testConfig())
	cfg.ProjectName = "no-such-project"
	p := newProvider(cfg, newFakeAWS(t).clients(), provider.Deps{})
	if err := p.Probe(t.Context()); !errors.Is(err, provider.ErrConfig) || !strings.Contains(err.Error(), "no-such-project") {
		t.Fatalf("Probe with a missing project: %v", err)
	}
}

func TestPullRefPinsTheIndexDigest(t *testing.T) {
	w := newWorld(t)
	tgt := w.p.ImageTarget(provider.BuildKey{Hash: "s-0123456789abcdef", BaseVersion: "2026.09.0"})
	if tgt.Repository != fakeRepo || tgt.Tag != "s-0123456789abcdef-2026.09.0" {
		t.Fatalf("ImageTarget %+v", tgt)
	}
	d := "sha256:" + strings.Repeat("0", 64)
	if got := w.p.PullRef(tgt, provider.ResolvedImage{Digest: d}); got != fakeRepo+":s-0123456789abcdef-2026.09.0@"+d {
		t.Fatalf("PullRef %q", got)
	}
	if got := w.p.PullRef(tgt, provider.ResolvedImage{}); got != tgt.String() {
		t.Fatalf("PullRef without a digest %q", got)
	}
}
