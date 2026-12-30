// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package fake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// RegistryState scripts the registry's answers.
type RegistryState int

// Registry states (mirroring providertest.RegistryState).
const (
	RegistryOK RegistryState = iota
	RegistryNotFound
	RegistryUnavailable5xx
	RegistryUnavailableAuth
)

const mediaTypeOCIManifest = "application/vnd.oci.image.manifest.v1+json"

// Backend is the fake's world: a build service keyed by BuildID and a
// registry keyed by "repository:tag". It is safe for concurrent use.
type Backend struct {
	mu          sync.Mutex
	token       string
	seq         int
	runs        map[string]*run
	byRef       map[provider.BuildRef]string
	registry    map[string]image
	regState    RegistryState
	dispatchErr error
	stops       []string
}

type run struct {
	req         provider.DispatchRequest
	fingerprint string
	ref         provider.BuildRef
	starts      int
	platforms   []string // what this build actually builds
	phase       provider.Phase
	class       provider.FailureClass
	log         string
	digest      string
	completed   bool // a completion event exists
	dropped     bool // …and it was lost
}

type image struct {
	mediaType string
	digest    string
	entries   []imageEntry
}

type imageEntry struct {
	platform     string
	digest       string
	attestation  bool
	childMissing bool
}

// NewBackend returns an empty world that accepts token as its credential.
func NewBackend(token string) *Backend {
	return &Backend{
		token:    token,
		runs:     map[string]*run{},
		byRef:    map[provider.BuildRef]string{},
		registry: map[string]image{},
	}
}

func fingerprint(req provider.DispatchRequest) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]any{req.Key, req.BaseName, req.BaseRef, req.Architectures, req.Dockerfile, req.Target})
	return hex.EncodeToString(h.Sum(nil))
}

// dispatch starts (or, under Strict, re-finds) the build for req.
func (b *Backend) dispatch(token string, req provider.DispatchRequest, platforms []string, strict, emptyRef bool) (provider.BuildRef, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if token != b.token {
		return "", provider.ErrUnauthorized
	}
	if b.dispatchErr != nil {
		return "", b.dispatchErr
	}
	fp := fingerprint(req)
	if r, ok := b.runs[req.BuildID]; ok {
		if strict {
			if r.fingerprint != fp {
				return "", provider.ErrConflict
			}
			return r.ref, nil
		}
		r.starts++ // OutcomeOnly: a second backend run, same content
		return r.ref, nil
	}
	b.seq++
	r := &run{req: req, fingerprint: fp, starts: 1, platforms: slices.Clone(platforms), phase: provider.PhaseRunning}
	if !emptyRef {
		r.ref = provider.BuildRef(fmt.Sprintf("fake-run-%d", b.seq))
		b.byRef[r.ref] = req.BuildID
	}
	b.runs[req.BuildID] = r
	return r.ref, nil
}

// lookup returns a copy of the run behind ref.
func (b *Backend) lookup(ref provider.BuildRef) (run, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id, ok := b.byRef[ref]
	if !ok {
		return run{}, false
	}
	return *b.runs[id], true
}

// stop handles a stop request; unknown refs are ignored.
func (b *Backend) stop(ref provider.BuildRef) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id, ok := b.byRef[ref]
	if !ok {
		return
	}
	b.stops = append(b.stops, id)
	r := b.runs[id]
	if r.phase == provider.PhaseRunning || r.phase == provider.PhaseQueued {
		r.phase, r.class, r.completed = provider.PhaseCancelled, provider.ClassCancelled, false
	}
}

func (b *Backend) resolve(t provider.ImageTarget) (image, RegistryState, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	img, ok := b.registry[t.String()]
	return img, b.regState, ok
}

// ── scripting (the providertest.FakeBackend surface) ──────────────────

func childDigest(index, platform string) string {
	sum := sha256.Sum256([]byte(index + "/" + platform))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func indexOf(digest string, platforms []string) image {
	img := image{mediaType: provider.MediaTypeOCIIndex, digest: digest}
	for _, p := range platforms {
		img.entries = append(img.entries, imageEntry{platform: p, digest: childDigest(digest, p)})
	}
	return img
}

// succeed marks the build succeeded and stores img (nil = nothing pushed).
func (b *Backend) succeed(buildID, digest string, img *image) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[buildID]
	if !ok {
		return
	}
	r.phase, r.digest, r.class, r.log = provider.PhaseSucceeded, digest, "", ""
	r.completed, r.dropped = true, false
	tag := r.req.Target.String()
	if img == nil {
		delete(b.registry, tag)
		return
	}
	b.registry[tag] = *img
}

func (b *Backend) platformsOf(buildID string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[buildID]; ok {
		return slices.Clone(r.platforms)
	}
	return nil
}

// Complete finishes the build: the index holds exactly the platforms the
// build built.
func (b *Backend) Complete(buildID, digest string) {
	img := indexOf(digest, b.platformsOf(buildID))
	b.succeed(buildID, digest, &img)
}

// CompleteWithAttestations is Complete plus two attestation entries.
func (b *Backend) CompleteWithAttestations(buildID, digest string) {
	img := indexOf(digest, b.platformsOf(buildID))
	for i := 0; i < 2; i++ {
		img.entries = append(img.entries, imageEntry{
			platform: provider.AttestationPlatform, digest: childDigest(digest, fmt.Sprintf("att-%d", i)), attestation: true,
		})
	}
	b.succeed(buildID, digest, &img)
}

// PushOnly reports success with an index of only platforms (none =
// nothing pushed).
func (b *Backend) PushOnly(buildID, digest string, platforms ...string) {
	if len(platforms) == 0 {
		b.succeed(buildID, digest, nil)
		return
	}
	img := indexOf(digest, platforms)
	b.succeed(buildID, digest, &img)
}

// PushSingleManifest reports success with a plain manifest at the tag.
func (b *Backend) PushSingleManifest(buildID, digest string) {
	platform := provider.RequiredPlatforms[0]
	if ps := b.platformsOf(buildID); len(ps) > 0 {
		platform = ps[0]
	}
	img := image{mediaType: mediaTypeOCIManifest, digest: digest, entries: []imageEntry{{platform: platform, digest: digest}}}
	b.succeed(buildID, digest, &img)
}

// PushMissingChild reports success; the index lists every built platform
// but platform's child manifest is absent.
func (b *Backend) PushMissingChild(buildID, digest, platform string) {
	img := indexOf(digest, b.platformsOf(buildID))
	for i := range img.entries {
		if img.entries[i].platform == platform {
			img.entries[i].childMissing = true
		}
	}
	b.succeed(buildID, digest, &img)
}

// Fail ends the build failed.
func (b *Backend) Fail(buildID string, class provider.FailureClass, log string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[buildID]; ok {
		r.phase, r.class, r.log, r.digest = provider.PhaseFailed, class, log, ""
		r.completed, r.dropped = true, false
	}
}

// Hang keeps the build running.
func (b *Backend) Hang(buildID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[buildID]; ok {
		r.phase, r.completed = provider.PhaseRunning, false
	}
}

// DropCompletion loses the completion event.
func (b *Backend) DropCompletion(buildID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[buildID]; ok {
		r.dropped = true
	}
}

// StartCount is the number of backend builds started for buildID.
func (b *Backend) StartCount(buildID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[buildID]; ok {
		return r.starts
	}
	return 0
}

// Stops lists the BuildIDs of every stop request.
func (b *Backend) Stops() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.stops)
}

// SetRegistry scripts the registry.
func (b *Backend) SetRegistry(s RegistryState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.regState = s
}

// SetDispatchError makes Dispatch fail with kind until cleared with nil.
func (b *Backend) SetDispatchError(kind error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dispatchErr = kind
}

// callbackBody is the wire format of the fake's completion callback.
type callbackBody struct {
	BuildID string                `json:"buildId"`
	Status  provider.Phase        `json:"status"`
	Digest  string                `json:"digest,omitempty"`
	Class   provider.FailureClass `json:"class,omitempty"`
	Log     string                `json:"log,omitempty"`
}

// CallbackPath is the path the fake's callbacks are POSTed to.
const CallbackPath = "/internal/image-factory/builds/"

// Callback is the completion POST the backend would send for buildID,
// carrying token as a bearer credential. nil when there is no completion
// or it was dropped.
func (b *Backend) Callback(buildID, token string) *http.Request {
	b.mu.Lock()
	r, ok := b.runs[buildID]
	if !ok || !r.completed || r.dropped {
		b.mu.Unlock()
		return nil
	}
	body := callbackBody{BuildID: buildID, Status: r.phase, Digest: r.digest, Class: r.class, Log: r.log}
	b.mu.Unlock()
	raw, err := json.Marshal(body)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"https://api.fake.invalid"+CallbackPath+buildID+"/callback", bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}
