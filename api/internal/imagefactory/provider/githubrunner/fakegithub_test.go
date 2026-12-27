// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/providertest"
)

// fakeGitHub is the scripted world behind github-runner for the
// conformance suite: one TLS server playing both the GitHub API (App
// installation + token, workflow_dispatch, runs-cancel) and ghcr (anonymous
// token + /v2 manifests). The provider talks to it over real HTTP, so the
// suite exercises the moved dispatcher and resolver code, not a double.
type fakeGitHub struct {
	srv *httptest.Server

	mu       sync.Mutex
	builds   map[string]*fakeBuild // by BuildID (the workflow's build_id input)
	tags     map[string]fakeManifest
	children map[string]bool // child manifest digests the registry holds
	registry providertest.RegistryState
	dispErr  error
	stops    []string
}

type fakeBuild struct {
	inputs  map[string]string
	starts  int
	outcome map[string]string // the callback body the workflow would POST; nil while running
	dropped bool
}

type fakeManifest struct {
	digest, mediaType string
	body              []byte
}

const (
	fakeOwner         = "lenaxia"
	fakeRepo          = "llmsafespaces-images"
	fakeWorkflow      = "image-build.yml"
	fakeInstallID     = 4711
	fakeInstallToken  = "ghs_fake-installation-token"
	fakeRegistryToken = "anon-pull-token"
	fakeImagePath     = "lenaxia/llmsafespaces-images/ws"
)

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{builds: map[string]*fakeBuild{}, tags: map[string]fakeManifest{}, children: map[string]bool{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

var _ providertest.FakeBackend = (*fakeGitHub)(nil)

// config is the provider's config subtree pointed at this server.
func (f *fakeGitHub) config() map[string]any {
	return map[string]any{
		"owner":      fakeOwner,
		"repo":       fakeRepo,
		"workflowId": fakeWorkflow,
		"imageRepo":  f.host() + "/" + fakeImagePath,
		"apiBaseURL": f.srv.URL,
	}
}

func (f *fakeGitHub) host() string { return strings.TrimPrefix(f.srv.URL, "https://") }

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/repos/"+fakeOwner+"/"+fakeRepo+"/installation" && r.Method == http.MethodGet:
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") { // an RS256 App JWT
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": fakeInstallID})
	case p == fmt.Sprintf("/app/installations/%d/access_tokens", fakeInstallID) && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": fakeInstallToken})
	case p == "/repos/"+fakeOwner+"/"+fakeRepo+"/actions/workflows/"+fakeWorkflow+"/dispatches" && r.Method == http.MethodPost:
		f.dispatch(w, r)
	case strings.HasPrefix(p, "/repos/"+fakeOwner+"/"+fakeRepo+"/actions/runs/") && strings.HasSuffix(p, "/cancel"):
		// workflow_dispatch yields no run id, so the provider never has
		// one to cancel; a call here is a bug the suite would see.
		f.stops = append(f.stops, "run "+strings.TrimSuffix(strings.TrimPrefix(p, "/repos/"+fakeOwner+"/"+fakeRepo+"/actions/runs/"), "/cancel"))
		w.WriteHeader(http.StatusAccepted)
	case p == "/token":
		f.registryToken(w, r)
	case strings.HasPrefix(p, "/v2/"+fakeImagePath+"/manifests/"):
		f.manifest(w, r, strings.TrimPrefix(p, "/v2/"+fakeImagePath+"/manifests/"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeGitHub) dispatch(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+fakeInstallToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
		return
	}
	switch f.dispErr {
	case nil:
	case provider.ErrTransient: // a secondary rate limit
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
		return
	case provider.ErrQuotaExceeded: // the installation's primary rate limit is spent
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation."}`)
		return
	default: // auth
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
		return
	}
	var payload ghDispatchPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Inputs["build_id"] == "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	id := payload.Inputs["build_id"]
	b := f.builds[id]
	if b == nil {
		b = &fakeBuild{}
		f.builds[id] = b
	}
	b.inputs = payload.Inputs
	b.starts++
	w.WriteHeader(http.StatusNoContent)
}

func (f *fakeGitHub) registryToken(w http.ResponseWriter, r *http.Request) {
	switch f.registry {
	case providertest.RegistryUnavailableAuth:
		w.WriteHeader(http.StatusForbidden)
		return
	case providertest.RegistryUnavailable5xx:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.URL.Query().Get("scope") != "repository:"+fakeImagePath+":pull" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"token": fakeRegistryToken})
}

func (f *fakeGitHub) manifest(w http.ResponseWriter, r *http.Request, ref string) {
	if r.Header.Get("Authorization") != "Bearer "+fakeRegistryToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch f.registry {
	case providertest.RegistryNotFound:
		w.WriteHeader(http.StatusNotFound)
		return
	case providertest.RegistryUnavailable5xx:
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if strings.HasPrefix(ref, "sha256:") {
		if !f.children[ref] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Docker-Content-Digest", ref)
		w.WriteHeader(http.StatusOK)
		return
	}
	m, ok := f.tags[ref]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Docker-Content-Digest", m.digest)
	w.Header().Set("Content-Type", m.mediaType)
	if r.Method == http.MethodGet {
		_, _ = w.Write(m.body)
	}
}

// ── scripting (providertest.FakeBackend) ───────────────────────────────

func childDigest(index, platform string) string {
	sum := sha256.Sum256([]byte(index + "|" + platform))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// tagOf is the tag the workflow pushes: <hash>-<base_version>
// (images:.github/workflows/image-build.yml).
func (f *fakeGitHub) tagOf(buildID string) (string, *fakeBuild) {
	b := f.builds[buildID]
	if b == nil {
		return "", nil
	}
	return b.inputs["hash"] + "-" + b.inputs["base_version"], b
}

type indexEntry struct {
	platform    string
	digest      string
	attestation bool
}

func indexJSON(entries []indexEntry) []byte {
	type plat struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	}
	type desc struct {
		MediaType   string            `json:"mediaType"`
		Digest      string            `json:"digest"`
		Size        int               `json:"size"`
		Platform    plat              `json:"platform"`
		Annotations map[string]string `json:"annotations,omitempty"`
	}
	out := struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Manifests     []desc `json:"manifests"`
	}{2, provider.MediaTypeOCIIndex, nil}
	for _, e := range entries {
		os, arch, _ := strings.Cut(e.platform, "/")
		d := desc{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: e.digest, Size: 1024, Platform: plat{os, arch}}
		if e.attestation {
			d.Annotations = map[string]string{"vnd.docker.reference.type": "attestation-manifest"}
		}
		out.Manifests = append(out.Manifests, d)
	}
	b, _ := json.Marshal(out)
	return b
}

// push writes an index for buildID's tag holding platforms (children
// present unless missing names one) and scripts the success callback.
func (f *fakeGitHub) push(buildID, digest string, platforms []string, missing string, attestations bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tag, b := f.tagOf(buildID)
	if b == nil {
		return
	}
	if len(platforms) > 0 {
		var entries []indexEntry
		for _, p := range platforms {
			d := childDigest(digest, p)
			entries = append(entries, indexEntry{platform: p, digest: d})
			if p != missing {
				f.children[d] = true
			}
		}
		if attestations {
			for _, p := range platforms[:2] {
				d := childDigest(digest, "att "+p)
				entries = append(entries, indexEntry{platform: provider.AttestationPlatform, digest: d, attestation: true})
				f.children[d] = true
			}
		}
		f.tags[tag] = fakeManifest{digest: digest, mediaType: provider.MediaTypeOCIIndex, body: indexJSON(entries)}
	}
	b.outcome = map[string]string{"status": "succeeded", "digest": digest}
}

func (f *fakeGitHub) Complete(buildID, digest string) {
	f.push(buildID, digest, provider.RequiredPlatforms, "", false)
}

func (f *fakeGitHub) CompleteWithAttestations(buildID, digest string) {
	f.push(buildID, digest, provider.RequiredPlatforms, "", true)
}

func (f *fakeGitHub) PushOnly(buildID, digest string, platforms ...string) {
	f.push(buildID, digest, platforms, "", false)
}

func (f *fakeGitHub) PushMissingChild(buildID, digest, platform string) {
	f.push(buildID, digest, provider.RequiredPlatforms, platform, false)
}

func (f *fakeGitHub) PushSingleManifest(buildID, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tag, b := f.tagOf(buildID)
	if b == nil {
		return
	}
	f.tags[tag] = fakeManifest{
		digest: digest, mediaType: "application/vnd.oci.image.manifest.v1+json",
		body: []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{},"layers":[]}`),
	}
	b.outcome = map[string]string{"status": "succeeded", "digest": digest}
}

// Fail scripts today's failure callback; only a non-build class sends the
// optional failureClass (today's workflow sends none).
func (f *fakeGitHub) Fail(buildID string, class provider.FailureClass, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.builds[buildID]; b != nil {
		b.outcome = map[string]string{"status": "failed", "failureReason": log}
		if class != provider.ClassBuild {
			b.outcome["failureClass"] = string(class)
		}
	}
}

func (f *fakeGitHub) Hang(buildID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.builds[buildID]; b != nil {
		b.outcome = nil
	}
}

func (f *fakeGitHub) DropCompletion(buildID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.builds[buildID]; b != nil {
		b.dropped = true
	}
}

func (f *fakeGitHub) StartCount(buildID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.builds[buildID]; b != nil {
		return b.starts
	}
	return 0
}

func (f *fakeGitHub) Stops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stops...)
}

func (f *fakeGitHub) SetRegistry(s providertest.RegistryState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registry = s
}

func (f *fakeGitHub) SetDispatchError(kind error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dispErr = kind
}

// Callback is the request today's workflow sends
// (images:.github/workflows/image-build.yml "Report … callback"):
// POST ${callback_url}/builds/${build_id}/callback, JSON body, bearer
// token.
func (f *fakeGitHub) Callback(buildID, token string) *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.builds[buildID]
	if b == nil || b.outcome == nil || b.dropped {
		return nil
	}
	body, _ := json.Marshal(b.outcome)
	url := b.inputs["callback_url"] + "/builds/" + buildID + "/callback"
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body)) //nolint:noctx // a scripted inbound request
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}
