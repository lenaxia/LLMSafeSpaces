//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// TestV2CredentialDelivery_IRSAReloadNoEmptyKey — coverage audit S3: the
// IRSA empty-credential incident (release 0.44.77; fixes #2534, #2540,
// #2569) reproduced on the REAL pinned opencode 2.x binary, with every
// agentd writer to opencode's credential store driven through its
// production entry point.
//
// What the fakes could not see: opencode 2.x resolves a stored
// {"type":"key"} credential BEFORE its SigV4 path, so an empty key for
// amazon-bedrock pre-empts IRSA on every request ("Missing auth
// credential: value", no request ever leaves the binary). This leg pins
// that behavior (the precondition sub-checks) and then each fix:
//
//   - runtime reload (#2534): an env_secrets_changed batch carrying the
//     IRSA provider runs applySecretsBatch → the production credential
//     stager → PushCredentials. GET /api/credential must hold no empty key.
//   - restart onto a damaged store (#2540): a pre-fix writer's empty-key
//     row, persisted in <data>/opencode/opencode.db, survives a restart of
//     the binary onto the same data dir; the production boot sweep must
//     remove it.
//   - generation flip (#2569): a 2.x server that answered its boot window
//     like 1.x latches V1; the boot sweep gives up NotV2; when the
//     lifetime re-verify flips the latch, the production onFlip hook must
//     sweep.
//
// After each phase a real turn must authenticate: the binary SigV4-signs a
// converse-stream call to a fake Bedrock endpoint (the AWS default
// credential chain resolves static env credentials here, standing in for
// IRSA's web-identity credentials — the same chain, the same SigV4 path).
//
// Run: OPENCODE_BINARY=/path/to/opencode-2.x \
//      go test -tags=integration -run TestV2CredentialDelivery_ ./cmd/workspace-agentd/ -timeout 600s

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
)

const (
	irsaSlug       = "amazon-bedrock"
	irsaModel      = "anthropic.claude-irsa-probe-v1:0"
	irsaRegion     = "us-east-1"
	irsaAccessKey  = "AKIAIRSAPROBEFAKE000"
	irsaReply      = "IRSA-SIGV4-OK"
	irsaOCPassword = "test-password" // the integration harness's server password
)

// fakeBedrock is a Bedrock-runtime stand-in: it accepts a converse-stream
// call only when it is SigV4-signed with the probe access key, and answers
// with a minimal AWS event stream carrying irsaReply.
type fakeBedrock struct {
	signed   atomic.Int64 // SigV4-signed converse-stream calls served
	unsigned atomic.Int64 // anything else that reached the endpoint
}

func (f *fakeBedrock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/converse-stream") ||
		!strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+irsaAccessKey+"/") {
		f.unsigned.Add(1)
		http.Error(w, `{"message":"fake bedrock: SigV4-signed converse-stream only"}`, http.StatusForbidden)
		return
	}
	f.signed.Add(1)
	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	w.WriteHeader(http.StatusOK)
	for _, ev := range []struct {
		typ     string
		payload any
	}{
		{"messageStart", map[string]any{"role": "assistant"}},
		{"contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": irsaReply}}},
		{"contentBlockStop", map[string]any{"contentBlockIndex": 0}},
		{"messageStop", map[string]any{"stopReason": "end_turn"}},
		{"metadata", map[string]any{
			"usage":   map[string]int{"inputTokens": 10, "outputTokens": 3, "totalTokens": 13},
			"metrics": map[string]int{"latencyMs": 1},
		}},
	} {
		payload, _ := json.Marshal(ev.payload)
		_, _ = w.Write(awsEventStreamMessage(map[string]string{
			":event-type":   ev.typ,
			":content-type": "application/json",
			":message-type": "event",
		}, payload))
	}
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

// awsEventStreamMessage encodes one application/vnd.amazon.eventstream
// message: prelude (total length, headers length, prelude CRC32), string
// headers (type 7), payload, message CRC32.
func awsEventStreamMessage(headers map[string]string, payload []byte) []byte {
	var hb bytes.Buffer
	for _, k := range []string{":event-type", ":content-type", ":message-type"} {
		v, ok := headers[k]
		if !ok {
			continue
		}
		hb.WriteByte(byte(len(k)))
		hb.WriteString(k)
		hb.WriteByte(7)
		_ = binary.Write(&hb, binary.BigEndian, uint16(len(v)))
		hb.WriteString(v)
	}
	total := 12 + hb.Len() + len(payload) + 4
	var msg bytes.Buffer
	_ = binary.Write(&msg, binary.BigEndian, uint32(total))
	_ = binary.Write(&msg, binary.BigEndian, uint32(hb.Len()))
	_ = binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	msg.Write(hb.Bytes())
	msg.Write(payload)
	_ = binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	return msg.Bytes()
}

// v1WindowProxy fronts the real binary and, while v1 is set, answers
// /api/info with the 1.x HTML catch-all shape (the e845e1d1 boot-window
// answer that latched a 2.5.1 server V1); every other request passes
// through.
type v1WindowProxy struct {
	v1   atomic.Bool
	next http.Handler
}

func (p *v1WindowProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.v1.Load() && r.URL.Path == "/api/info" {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
		return
	}
	p.next.ServeHTTP(w, r)
}

type irsaLeg struct {
	t *testing.T
	// root owns every boot: a server booted from a subtest would be
	// stopped by that subtest's cleanup.
	root    *testing.T
	ctx     context.Context
	bedrock *fakeBedrock
	dataDir string
	config  string
	srv     interface {
		IntegrationBaseURL() string
		ResolvedLoopbackClient() *opencode.Client
		Stop()
	}
}

// boot (re)starts the binary onto the leg's data dir — the second and
// later boots are a pod restart onto the same PVC — and points agentd's
// opencode address at it.
func (l *irsaLeg) boot() {
	l.t.Helper()
	if l.srv != nil {
		l.srv.Stop()
	}
	l.srv = opencode.StartIntegrationServerWith(l.root, opencode.IntegrationBoot{Config: l.config, DataDir: l.dataDir})
	agentAddrAtomic.Store(l.srv.IntegrationBaseURL())
}

func (l *irsaLeg) store() *opencode.Client {
	return opencode.NewClient(l.srv.IntegrationBaseURL(), irsaOCPassword, nil, opencode.WithServerGeneration(true))
}

// emptyKeyCredentials lists the stored credentials whose value is a key
// credential with an empty key — the incident's row.
func (l *irsaLeg) emptyKeyCredentials() []string {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	entries, err := l.store().ListCredentialsV2(ctx)
	require.NoError(l.t, err, "GET /api/credential")
	var out []string
	for _, e := range entries {
		var v struct {
			Type string  `json:"type"`
			Key  *string `json:"key"`
		}
		if json.Unmarshal(e.Value, &v) == nil && v.Type == "key" && v.Key != nil && *v.Key == "" {
			out = append(out, e.ID+"("+e.IntegrationID+")")
		}
	}
	return out
}

// seedPreFixRow writes the row the pre-#2534 runtime writer wrote: the
// verbatim setAuthV2 body for an IRSA provider (APIKey == "").
func (l *irsaLeg) seedPreFixRow() {
	l.t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": irsaSlug, "integrationID": irsaSlug, "label": irsaSlug,
		"value": map[string]any{"type": "key", "key": ""}, "activate": true,
	})
	require.NoError(l.t, err)
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	require.NoError(l.t, l.store().CreateCredentialV2(ctx, body))
	require.NotEmpty(l.t, l.emptyKeyCredentials(), "precondition: the seeded pre-fix row is visible")
}

// turn runs one real generation and reports whether it authenticated: the
// binary SigV4-signed a converse-stream call and the reply came back.
func (l *irsaLeg) turn(name string) (ok bool, detail string) {
	l.t.Helper()
	c := l.srv.ResolvedLoopbackClient()
	ctx, cancel := context.WithTimeout(l.ctx, 90*time.Second)
	defer cancel()
	before := l.bedrock.signed.Load()
	id, err := c.SessionCreate(ctx, "irsa-"+name)
	require.NoError(l.t, err)
	res, err := c.SessionSend(ctx, id, "say the probe word", "", nil)
	signed := l.bedrock.signed.Load() - before
	if err != nil {
		body, _, _ := c.SessionMessagesRaw(ctx, id, 5, "")
		return false, fmt.Sprintf("send error: %v; signed calls: %d; transcript: %.600s", err, signed, body)
	}
	if signed == 0 || !strings.Contains(res.Text, irsaReply) {
		return false, fmt.Sprintf("signed calls: %d; reply: %.200q", signed, res.Text)
	}
	return true, ""
}

func (l *irsaLeg) requireTurnAuthenticates(name string) {
	l.t.Helper()
	ok, detail := l.turn(name)
	require.True(l.t, ok, "%s: the turn must authenticate through SigV4 (IRSA path) — %s", name, detail)
}

func (l *irsaLeg) waitNoEmptyKey(d time.Duration) []string {
	l.t.Helper()
	deadline := time.Now().Add(d)
	for {
		left := l.emptyKeyCredentials()
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestV2CredentialDelivery_IRSAReloadNoEmptyKey(t *testing.T) {
	// The AWS default credential chain inside the binary: static env
	// credentials (IRSA's web-identity exchange yields the same shape).
	// Everything else that could pick another auth path is cleared.
	t.Setenv("AWS_ACCESS_KEY_ID", irsaAccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "irsa-probe-secret")
	t.Setenv("AWS_SESSION_TOKEN", "irsa-probe-session-token")
	t.Setenv("AWS_REGION", irsaRegion)
	t.Setenv("AWS_DEFAULT_REGION", irsaRegion)
	for _, k := range []string{"AWS_PROFILE", "AWS_BEARER_TOKEN_BEDROCK", "AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
		t.Setenv(k, "")
	}
	t.Setenv("AGENTD_HARNESS", "opencode")

	// Process-global agentd state this leg drives; restored after.
	oldAddr := agentAddrAtomic.Load().(string)
	oldGen := agentdServerGeneration.Load()
	oldBound, oldRetry := bootCredentialSweepBound, bootCredentialSweepRetry
	oldPoll, oldConfirm, oldReverify := generationPollEvery, generationV1Confirm, generationV1ReverifyEvery
	t.Cleanup(func() {
		agentAddrAtomic.Store(oldAddr)
		agentdServerGeneration.Store(oldGen)
		bootCredentialSweepBound, bootCredentialSweepRetry = oldBound, oldRetry
		generationPollEvery, generationV1Confirm, generationV1ReverifyEvery = oldPoll, oldConfirm, oldReverify
	})

	bedrock := &fakeBedrock{}
	bedrockSrv := httptest.NewServer(bedrock)
	t.Cleanup(bedrockSrv.Close)

	// The production IRSA render (openCodeProviderFromEntry's IsIRSABacked
	// branch: region + models, no apiKey/npm), plus the one test-only
	// option: baseURL → the fake Bedrock endpoint.
	cfg, err := json.Marshal(map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{irsaSlug: map[string]any{
			"options": map[string]any{"region": irsaRegion, "baseURL": bedrockSrv.URL},
			"models": map[string]any{irsaModel: map[string]any{
				"name": "IRSA probe", "limit": map[string]int{"context": 100000, "output": 4096},
			}},
		}},
		"model":       irsaSlug + "/" + irsaModel,
		"small_model": irsaSlug + "/" + irsaModel,
	})
	require.NoError(t, err)

	l := &irsaLeg{t: t, root: t, bedrock: bedrock, dataDir: filepath.Join(t.TempDir(), "data"), config: string(cfg)}
	var cancel context.CancelFunc
	l.ctx, cancel = context.WithCancel(context.Background())
	t.Cleanup(cancel)
	lg := zap.NewNop()
	getenv := os.Getenv

	l.boot()
	if !l.srv.(interface{ ResolvedGeneration() bool }).ResolvedGeneration() {
		t.Skip("the IRSA credential-store leg is 2.x-only (GET /api/credential); the booted binary is 1.x")
	}
	agentdServerGeneration.Store(true)

	// Precondition: the binary's own precedence — the reason this leg must
	// be real-binary. With an empty key stored, the turn never reaches
	// SigV4; with it removed, it does.
	t.Run("precondition: an empty key pre-empts SigV4 on the pinned binary", func(t *testing.T) {
		l.t = t
		l.requireTurnAuthenticates("fresh-boot")
		l.seedPreFixRow()
		ok, detail := l.turn("shadowed")
		require.False(t, ok, "an empty key credential must break the IRSA turn on this binary (else the leg below proves nothing): %s", detail)
		t.Logf("shadowed turn, as in the incident: %s", detail)
		dctx, dcancel := context.WithTimeout(l.ctx, 10*time.Second)
		defer dcancel()
		require.NoError(t, l.store().DeleteCredentialV2(dctx, irsaSlug))
		require.Empty(t, l.emptyKeyCredentials())
	})
	l.t = t

	t.Run("runtime env_secrets_changed reload never stores an empty key (#2534)", func(t *testing.T) {
		l.t = t
		dir := t.TempDir()
		mcfg := materializeConfig{
			secretsBaseDir:   filepath.Join(dir, "secrets"),
			sshDir:           filepath.Join(dir, ".ssh"),
			agentConfigPath:  filepath.Join(dir, "agent-config.json"),
			secretsEnvPath:   filepath.Join(dir, "secrets-env"),
			gitCredsPath:     filepath.Join(dir, ".git-credentials"),
			enricherCacheDir: filepath.Join(dir, "enricher"),
			home:             dir,
		}
		provider, err := json.Marshal(map[string]any{
			"kind": "bedrock", "slug": irsaSlug, "apiKey": "",
			"region": irsaRegion, "isIRSABacked": true,
			"models": []map[string]any{{"id": irsaModel, "label": "IRSA probe"}},
		})
		require.NoError(t, err)
		batch := []secrets.Secret{
			{Type: "llm-provider", Name: irsaSlug, Metadata: map[string]string{}, Plaintext: string(provider)},
			{Type: "env-secret", Name: "probe", Metadata: map[string]string{"var_name": "IRSA_PROBE_ENV"}, Plaintext: "v1"},
		}
		proc := &mockManagedProcess{}
		outcome, aErr := applySecretsBatch(l.ctx, mcfg, applySecretsDeps{
			Proc:                    proc,
			Tracker:                 newSessionStatusTracker(),
			OpencodePassword:        irsaOCPassword,
			StageCredentials:        newCredentialStager(getenv, irsaOCPassword, lg),
			RestartReasonMarkerPath: filepath.Join(dir, "restart-reason.json"),
		}, batch, nil)
		require.Nil(t, aErr, "the reload must apply")
		require.NotNil(t, outcome.result)
		require.False(t, outcome.result.HasFailures(), "every batch entry must materialize: %+v", outcome.result)
		require.Equal(t, 1, proc.restartCount(), "an env_secrets_changed batch restarts the agent")

		assert.Empty(t, l.emptyKeyCredentials(), "the runtime reload stored an empty-key credential for the IRSA provider (the #2534 regression)")

		// The restart the reload asked for: the binary comes back on the
		// same data dir.
		l.boot()
		assert.Empty(t, l.emptyKeyCredentials(), "after the reload's restart")
		l.requireTurnAuthenticates("after-reload-restart")
	})
	l.t = t

	t.Run("restart onto a damaged store: the boot sweep removes the persisted row (#2540)", func(t *testing.T) {
		l.t = t
		l.seedPreFixRow()
		l.boot()
		require.NotEmpty(t, l.emptyKeyCredentials(), "precondition: the empty-key row persists across a restart onto the same data dir (opencode.db on the PVC)")

		agentdServerGeneration.Store(true)
		done := startBootCredentialSweep(l.ctx, getenv, irsaOCPassword, lg)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatal("the boot sweep did not finish")
		}
		assert.Empty(t, l.emptyKeyCredentials(), "the boot credential sweep left the persisted empty-key row (the #2540 regression)")
		l.requireTurnAuthenticates("after-boot-sweep")
	})
	l.t = t

	t.Run("V1 mis-latch flipped to 2.x re-runs the sweep (#2569)", func(t *testing.T) {
		l.t = t
		l.seedPreFixRow()
		l.boot()
		require.NotEmpty(t, l.emptyKeyCredentials(), "precondition: the row persists across the restart")

		target, err := url.Parse(l.srv.IntegrationBaseURL())
		require.NoError(t, err)
		proxy := &v1WindowProxy{next: httputil.NewSingleHostReverseProxy(target)}
		proxy.v1.Store(true)
		proxySrv := httptest.NewServer(proxy)
		t.Cleanup(proxySrv.Close)
		agentAddrAtomic.Store(proxySrv.URL)

		generationPollEvery = 50 * time.Millisecond
		generationV1Confirm = 300 * time.Millisecond
		generationV1ReverifyEvery = 300 * time.Millisecond
		bootCredentialSweepBound = 1 * time.Second
		bootCredentialSweepRetry = 100 * time.Millisecond
		agentdServerGeneration.Store(false)

		// The pod wiring (main.go / sidecar_mode.go): the generation
		// resolver with the production onFlip hook, and the boot sweep.
		done := startPodCredentialWiring(t, l.ctx, getenv, lg)
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the boot sweep did not give up")
		}
		require.False(t, agentdServerGeneration.Load(), "precondition: the boot window latched V1")
		require.NotEmpty(t, l.emptyKeyCredentials(), "precondition: the boot sweep gave up NotV2 and left the row")

		// The boot window ends: /api/info answers 2.x; the re-verify flips.
		proxy.v1.Store(false)
		deadline := time.Now().Add(15 * time.Second)
		for !agentdServerGeneration.Load() && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		require.True(t, agentdServerGeneration.Load(), "the lifetime re-verify must flip the V1 latch to 2.x")
		left := l.waitNoEmptyKey(20 * time.Second)
		assert.Empty(t, left, "the V1→2.x flip did not re-run the credential sweep (the #2569 regression)")
		l.requireTurnAuthenticates("after-generation-flip")
	})
	l.t = t

	assert.Zero(t, bedrock.unsigned.Load(), "every call that reached the fake Bedrock endpoint must be a SigV4-signed converse-stream")
}

// startPodCredentialWiring starts what main.go / sidecar_mode.go start at
// boot: the generation resolver with the production onFlip hook
// (credentialSweepOnGenerationFlip) and the boot credential sweep. Both
// stop at the test's end; the returned channel closes when the boot sweep
// ends.
func startPodCredentialWiring(t *testing.T, parent context.Context, getenv func(string) string, lg *zap.Logger) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	client := &OpenCodeClient{password: irsaOCPassword, client: &http.Client{Timeout: 5 * time.Second}}
	wg.Add(1)
	go func() {
		defer wg.Done()
		resolveServerGeneration(ctx, client, lg, credentialSweepOnGenerationFlip(ctx, getenv, irsaOCPassword, lg))
	}()
	return startBootCredentialSweep(ctx, getenv, irsaOCPassword, lg)
}
