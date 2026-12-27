// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/githubrunner"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

// ── the scripted world: GitHub API + ghcr on one TLS server ─────────────

const (
	ghOwner       = "lenaxia"
	ghRepo        = "llmsafespaces-images"
	ghWorkflow    = "image-build.yml"
	ghInstallID   = 77
	ghInstallTok  = "ghs_contract-installation-token"
	regToken      = "anon-pull-token"
	imagePath     = "lenaxia/llmsafespaces-images/ws"
	ociIndex      = "application/vnd.oci.image.index.v1+json"
	ociManifest   = "application/vnd.oci.image.manifest.v1+json"
	callbackBase  = "https://api.example.com/internal/image-factory"
	fixedBuildID  = "3f9c2a1e-7b4d-4c8e-9a2f-1d6e5b0c4a7f"
	fixedCBToken  = "cbtok-0123456789abcdef"
	contractAppID = "123456"
)

// world is GitHub (App installation token, workflow_dispatch, runs-cancel)
// and ghcr (anonymous pull token, /v2 manifests) over real HTTP, so the
// provider's own dispatcher and resolver code runs.
type world struct {
	srv *httptest.Server

	mu         sync.Mutex
	dispatches [][]byte          // raw workflow_dispatch bodies
	tags       map[string][]byte // tag → index/manifest JSON
	tagDigest  map[string]string
	tagType    map[string]string
	children   map[string]bool // child digests the registry holds
	down       bool            // registry answers 503
	cancels    int
	regReads   int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{tags: map[string][]byte{}, tagDigest: map[string]string{}, tagType: map[string]string{}, children: map[string]bool{}}
	w.srv = httptest.NewTLSServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *world) host() string      { return strings.TrimPrefix(w.srv.URL, "https://") }
func (w *world) imageRepo() string { return w.host() + "/" + imagePath }

func (w *world) serve(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/repos/"+ghOwner+"/"+ghRepo+"/installation":
		_ = json.NewEncoder(rw).Encode(map[string]any{"id": ghInstallID})
	case p == fmt.Sprintf("/app/installations/%d/access_tokens", ghInstallID):
		rw.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(rw).Encode(map[string]any{"token": ghInstallTok})
	case p == "/repos/"+ghOwner+"/"+ghRepo+"/actions/workflows/"+ghWorkflow+"/dispatches":
		if r.Header.Get("Authorization") != "Bearer "+ghInstallTok {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.dispatches = append(w.dispatches, body)
		rw.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(p, "/cancel"):
		w.cancels++
		rw.WriteHeader(http.StatusAccepted)
	case p == "/token":
		w.regReads++
		if w.down {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(rw).Encode(map[string]string{"token": regToken})
	case strings.HasPrefix(p, "/v2/"+imagePath+"/manifests/"):
		w.manifest(rw, r, strings.TrimPrefix(p, "/v2/"+imagePath+"/manifests/"))
	default:
		rw.WriteHeader(http.StatusNotFound)
	}
}

func (w *world) manifest(rw http.ResponseWriter, r *http.Request, ref string) {
	if r.Header.Get("Authorization") != "Bearer "+regToken {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	if w.down {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if strings.HasPrefix(ref, "sha256:") {
		if !w.children[ref] {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		rw.Header().Set("Docker-Content-Digest", ref)
		return
	}
	body, ok := w.tags[ref]
	if !ok {
		rw.WriteHeader(http.StatusNotFound)
		return
	}
	rw.Header().Set("Docker-Content-Digest", w.tagDigest[ref])
	rw.Header().Set("Content-Type", w.tagType[ref])
	if r.Method == http.MethodGet {
		_, _ = rw.Write(body)
	}
}

// pushIndex makes tag an OCI index of platforms (each child present).
func (w *world) pushIndex(tag, digest string, platforms ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	type entry struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Platform  struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	}
	idx := struct {
		SchemaVersion int     `json:"schemaVersion"`
		MediaType     string  `json:"mediaType"`
		Manifests     []entry `json:"manifests"`
	}{SchemaVersion: 2, MediaType: ociIndex}
	for _, pl := range platforms {
		os, arch, _ := strings.Cut(pl, "/")
		e := entry{MediaType: ociManifest, Digest: "sha256:child-" + arch}
		e.Platform.OS, e.Platform.Architecture = os, arch
		idx.Manifests = append(idx.Manifests, e)
		w.children[e.Digest] = true
	}
	body, _ := json.Marshal(idx)
	w.tags[tag], w.tagDigest[tag], w.tagType[tag] = body, digest, ociIndex
}

func (w *world) setDown(down bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.down = down
}

func (w *world) lastDispatch() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dispatches) == 0 {
		return nil
	}
	return w.dispatches[len(w.dispatches)-1]
}

// appKey is a throwaway RSA key for the App JWT (generated, never stored).
func appKey(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

// openRunner builds github-runner through the registry, exactly as app.go
// does (provider.New runs the startup capability checks).
func openRunner(t *testing.T, w *world, now func() time.Time) provider.ImageFactoryProvider {
	t.Helper()
	env := map[string]string{githubrunner.AppIDEnv: contractAppID, githubrunner.PrivateKeyEnv: appKey(t)}
	p, err := provider.New(githubrunner.Name, provider.Deps{
		HTTPClient: w.srv.Client(),
		Getenv:     func(k string) string { return env[k] },
		Now:        now,
	}, map[string]any{
		"owner": ghOwner, "repo": ghRepo, "workflowId": ghWorkflow, "ref": "main",
		"apiBaseURL": w.srv.URL, "imageRepo": w.imageRepo(),
	})
	if err != nil {
		t.Fatalf("provider.New(github-runner): %v", err)
	}
	return p
}

// ── the store: image_factory_builds with the production guards ─────────

// memStore mirrors services/database/imagefactory.go's guarded UPDATEs:
// every transition requires status = 'dispatched'; the verify mark also
// requires verify_pending_since IS NULL, and so does the class-'build'
// failure (an observation a verifying row no longer accepts).
type memStore struct {
	mu      sync.Mutex
	builds  map[string]*imagefactory.Build
	configs map[string]imagefactory.ConfigStatus
	kf      int // known_failure INSERTs
}

func newMemStore() *memStore {
	return &memStore{builds: map[string]*imagefactory.Build{}, configs: map[string]imagefactory.ConfigStatus{}}
}

var (
	_ buildsvc.ReconcileStore = (*memStore)(nil)
	_ buildsvc.CommitStore    = (*memStore)(nil)
)

func (m *memStore) CreateConfigAndBuild(_ context.Context, c *imagefactory.Config, b *imagefactory.Build) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.ID, b.ConfigID = "cfg-"+b.ID, "cfg-"+b.ID
	b.StartedAt = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	bb := *b
	m.builds[b.ID], m.configs[c.ID] = &bb, c.Status
	return nil
}

func (m *memStore) GetBuild(_ context.Context, id string) (imagefactory.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.builds[id]
	if !ok {
		return imagefactory.Build{}, database.ErrNotFound
	}
	return *b, nil
}

func (m *memStore) open(id string) (*imagefactory.Build, error) {
	b, ok := m.builds[id]
	if !ok || b.Status != imagefactory.BuildDispatched {
		return nil, imagefactory.ErrBuildNotOpen
	}
	return b, nil
}

func (m *memStore) TransitionBuildSucceeded(_ context.Context, id, cfg, ref, digest string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.open(id)
	if err != nil {
		return err
	}
	b.Status, b.ImageRef, b.Digest, b.NextPollAt, b.VerifyPendingSince = imagefactory.BuildSucceeded, ref, digest, nil, nil
	m.configs[cfg] = imagefactory.StatusReady
	return nil
}

func (m *memStore) TransitionBuildFailed(_ context.Context, id, cfg string, kf imagefactory.KnownFailure) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.open(id)
	if err != nil {
		return err
	}
	if b.VerifyPendingSince != nil {
		return imagefactory.ErrBuildNotOpen
	}
	b.Status, b.FailureClass, b.FailureReason, b.NextPollAt = imagefactory.BuildFailed, "build", kf.FailureReason, nil
	m.kf++
	m.configs[cfg] = imagefactory.StatusRejected
	return nil
}

func (m *memStore) TransitionBuildFailedClass(_ context.Context, id, cfg, class, reason, explanation string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.open(id)
	if err != nil {
		return err
	}
	b.Status, b.FailureClass, b.FailureReason, b.Explanation, b.NextPollAt, b.VerifyPendingSince = imagefactory.BuildFailed, class, reason, explanation, nil, nil
	m.configs[cfg] = imagefactory.StatusRejected
	return nil
}

func (m *memStore) MarkBuildVerifyPending(_ context.Context, id string, at, next time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.open(id)
	if err != nil {
		return err
	}
	if b.VerifyPendingSince != nil {
		return imagefactory.ErrBuildNotOpen
	}
	b.VerifyPendingSince, b.NextPollAt = &at, &next
	return nil
}

func (m *memStore) ClaimDueBuilds(_ context.Context, name string, now time.Time, lease time.Duration, limit int) ([]imagefactory.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.builds))
	for id := range m.builds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []imagefactory.Build
	for _, id := range ids {
		b := m.builds[id]
		if len(out) >= limit || b.Status != imagefactory.BuildDispatched || b.Provider != name {
			continue
		}
		pollDue := b.NextPollAt != nil && !b.NextPollAt.After(now)
		deadlineDue := b.DeadlineAt != nil && !b.DeadlineAt.After(now)
		if !pollDue && !deadlineDue {
			continue
		}
		n := now.Add(lease)
		b.NextPollAt = &n
		out = append(out, *b)
	}
	return out, nil
}

func (m *memStore) SetBuildPollState(_ context.Context, id string, next time.Time, misses int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, err := m.open(id); err == nil {
		b.NextPollAt, b.PollMisses = &next, misses
	}
	return nil
}

func (m *memStore) ListStaleForeignBuilds(context.Context, string, time.Time, int) ([]imagefactory.Build, error) {
	return nil, nil
}

func (m *memStore) build(id string) imagefactory.Build {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.builds[id]
}

// ── the wired core ──────────────────────────────────────────────────────

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type rig struct {
	w     *world
	clock *clock
	p     provider.ImageFactoryProvider
	store *memStore
	svc   *buildsvc.Service
	rec   *buildsvc.Reconciler
	expl  *explainer
}

type explainer struct{ calls int }

func (e *explainer) Explain(context.Context, string, imagefactory.ResolvedValues) (string, string, error) {
	e.calls++
	return "llm explanation", "ffmpeg", nil
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{w: newWorld(t), clock: &clock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}, store: newMemStore(), expl: &explainer{}}
	r.p = openRunner(t, r.w, r.clock.Now)
	r.svc = buildsvc.New(buildsvc.Options{
		Provider: r.p, Builds: r.store, Commits: r.store, Explainer: r.expl,
		CallbackURL: callbackBase,
		Now:         r.clock.Now,
		NewID:       func() string { return fixedBuildID },
		NewToken:    func() (string, error) { return fixedCBToken, nil },
	})
	r.rec = r.svc.NewReconciler(r.store)
	return r
}

var testBase = imagefactory.Base{Name: "bookworm", Version: "2026.09.0", Image: "ghcr.io/lenaxia/llmsafespaces/base", Tag: "2026.09.0", IsDefault: true}

// start saves one novel config (dispatch → commit) and returns its build.
func (r *rig) start(t *testing.T) imagefactory.Build {
	t.Helper()
	owner := "user-1"
	_, err := r.svc.Start(context.Background(), buildsvc.StartRequest{
		Config: imagefactory.Config{
			Hash: "s-0123456789abcdef", Name: "ffmpeg", Selection: imagefactory.Selection{"ffmpeg"},
			ResolvedValues: imagefactory.ResolvedValues{"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"}},
			BaseName:       testBase.Name, BaseVersion: testBase.Version,
			Scope: imagefactory.ScopeMember, OwnerID: &owner,
		},
		Base: testBase,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return r.store.build(fixedBuildID)
}

// tag is the build's ghcr tag (github-runner's DefaultTag naming).
func (r *rig) tag(b imagefactory.Build) string { return b.Hash + "-" + b.BaseVersion }

// callback is the workflow's completion POST, as image-build.yml sends it.
func (r *rig) callback(t *testing.T, b imagefactory.Build, status, digest string) *http.Request {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"status": status, "digest": digest})
	req := httptest.NewRequest(http.MethodPost, "/internal/image-factory/builds/"+b.ID+"/callback", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+b.CallbackToken)
	req.Header.Set("Content-Type", "application/json")
	return req
}
