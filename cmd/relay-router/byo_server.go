// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/redact"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/version"
)

// Machine-readable rejection codes (K3/§4.7): violations are
// CredentialRejected-class events, never silent.
const (
	byoRejectUnauthorized        = "unauthorized"
	byoRejectCredentialStale     = "credential_stale"
	byoRejectScopeViolation      = "scope_violation"
	byoRejectSanitization        = "sanitization_refused"
	byoRejectQuota               = "quota_exceeded"
	byoRejectMintUnavailable     = "mint_unavailable"
	byoRejectUpstreamUnreachable = "upstream_unreachable"
)

const (
	byoDefaultMaxBodyBytes = 10 << 20 // 10 MiB request cap (§4.7 rule 3)
	byoDefaultMaxRespBytes = 50 << 20 // response cap
	byoInternalAuthHeader  = "Authorization"
)

// sanitizeMeta strips control characters from K7 metadata values before
// logging (workspace/slug/keyID originate from client-visible routing
// paths — a newline could otherwise inject forged log lines).
func sanitizeMeta(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
}

// byoServerConfig carries the deployment-tunable knobs.
type byoServerConfig struct {
	listenAddr   string
	maxBodyBytes int64
	maxRespBytes int64
}

func byoReject(w http.ResponseWriter, code string, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":  "relay_rejected",
		"reason": code,
		"detail": detail,
	})
}

// byoMintService is the minter surface the server depends on: token
// mint/verify plus the controller-facing mint-auth key (static in tests,
// Secret-held and cached at runtime).
type byoMintService interface {
	Mint(payload byoTokenPayload) (string, error)
	Verify(token string) (byoTokenPayload, error)
	AuthKey(ctx context.Context) (string, error)
}

// staticMintService serves a fixed signing + auth key (tests).
type staticMintService struct {
	minter  *byoTokenMinter
	authKey string
}

func (s staticMintService) Mint(p byoTokenPayload) (string, error)   { return s.minter.Mint(p) }
func (s staticMintService) Verify(t string) (byoTokenPayload, error) { return s.minter.Verify(t) }
func (s staticMintService) AuthKey(context.Context) (string, error)  { return s.authKey, nil }

// byoServer is the BYO resolve router (design 0058 §4.1 hop 5): verify
// token → resolve envelope from the informer cache (local decrypt, µs) →
// sanitize → inject the real key → forward upstream. Persistence posture
// (K7): metadata-only logging; bodies never logged; body-adjacent
// diagnostics pass the redaction engine.
type byoServer struct {
	cfg      byoServerConfig
	minter   byoMintService
	cache    *byoEnvelopeCache
	resolve  resolveDispatcher
	quota    *byoWorkspaceQuota
	redactor *redact.Redactor
	client   *http.Client
	metrics  *byoMetrics

	// agedArgs (#1949 v3 / #2141 v4) restructures prior tool usage in
	// chat-completion request bodies before they are forwarded upstream
	// — the poisoned-context emission cure (voice/caps/scrub per the
	// v4 header in agedarg.go). Nil-safe (Compact on a nil compactor
	// is a passthrough).
	agedArgs *agedArgCompactor
}

func (s *byoServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/internal/v1/tokens", s.requireMintAuth(s.handleMintToken))
	mux.HandleFunc("/internal/v1/keys/rotate", s.requireMintAuth(s.handleRotateKeys))
	mux.HandleFunc("/w/", s.handleWorkspaceTraffic)
	return mux
}

func (s *byoServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Llmsafespaces-Version", version.Version)
	w.WriteHeader(http.StatusOK)
}

func (s *byoServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s.metrics.writePrometheus(w, r)
}

// requireMintAuth gates the internal API: only the controller holds the
// mint key (delivered as a Secret; design §4.4).
func (s *byoServer) requireMintAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, err := s.minter.AuthKey(r.Context())
		if err != nil {
			byoReject(w, byoRejectMintUnavailable, http.StatusServiceUnavailable, "mint key unavailable")
			s.metrics.recordInternal(r.URL.Path, http.StatusServiceUnavailable)
			return
		}
		token, ok := extractBearerToken(r.Header.Get(byoInternalAuthHeader))
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(key)) != 1 {
			byoReject(w, byoRejectUnauthorized, http.StatusUnauthorized, "mint auth required")
			s.metrics.recordInternal(r.URL.Path, http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

type modelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
}

type modelListing struct {
	Object string       `json:"object"`
	Data   []modelEntry `json:"data"`
}

type rotateReceipt struct {
	KeyID      string `json:"keyID"`
	Generation int64  `json:"generation"`
	PublicKey  []byte `json:"publicKey"`
}

// scopeModels intersects the staged catalog with the token allowlist; an
// empty allowlist passes the catalog through (unreachable in production —
// US-72.3 always stages one).
func scopeModels(models, allowlist []string) []string {
	if len(allowlist) == 0 {
		return models
	}
	allowed := make(map[string]bool, len(allowlist))
	for _, m := range allowlist {
		allowed[m] = true
	}
	out := make([]string, 0, len(models))
	for _, m := range models {
		if allowed[m] {
			out = append(out, m)
		}
	}
	return out
}

type mintTokenRequest struct {
	WorkspaceID    string   `json:"workspaceID"`
	ProviderSlug   string   `json:"providerSlug"`
	BaseURL        string   `json:"baseURL"`
	ModelAllowlist []string `json:"modelAllowlist"`
	TTLSec         int64    `json:"ttlSeconds"`
	KeyID          string   `json:"keyID"`
}

func (s *byoServer) handleMintToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		byoReject(w, byoRejectSanitization, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var req mintTokenRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		byoReject(w, byoRejectSanitization, http.StatusBadRequest, "invalid mint request")
		return
	}
	now := time.Now()
	ttl := time.Duration(req.TTLSec) * time.Second
	if ttl <= 0 || ttl > 7*24*time.Hour {
		byoReject(w, byoRejectSanitization, http.StatusBadRequest, "ttlSeconds out of range")
		return
	}
	token, err := s.minter.Mint(byoTokenPayload{
		WorkspaceID:    req.WorkspaceID,
		ProviderSlug:   req.ProviderSlug,
		BaseURL:        req.BaseURL,
		ModelAllowlist: req.ModelAllowlist,
		IssuedAt:       now.Unix(),
		ExpiresAt:      now.Add(ttl).Unix(),
		KeyID:          req.KeyID,
	})
	if err != nil {
		byoReject(w, byoRejectSanitization, http.StatusBadRequest, "invalid scope")
		s.metrics.recordInternal(r.URL.Path, http.StatusBadRequest)
		return
	}
	s.metrics.recordInternal(r.URL.Path, http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}

func (s *byoServer) handleRotateKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		byoReject(w, byoRejectSanitization, http.StatusMethodNotAllowed, "POST only")
		return
	}
	pub, err := s.resolve.keys.Rotate(r.Context())
	if err != nil {
		log.Printf("byo-router: rotate failed: %v", err) // metadata only
		reason := byoRejectUpstreamUnreachable
		if errors.Is(err, errRotatePrecondition) {
			reason = "rotate_precondition_failed" // a peer won the write; retry lands on it
		}
		byoReject(w, reason, http.StatusInternalServerError, "rotate failed")
		s.metrics.recordInternal(r.URL.Path, http.StatusInternalServerError)
		return
	}
	s.metrics.recordInternal(r.URL.Path, http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rotateReceipt{
		KeyID:      secrets.HPKEKeyID(pub.Generation),
		Generation: pub.Generation,
		PublicKey:  pub.PublicKey,
	})
}

// parseWorkspacePath splits /w/<workspaceID>/<providerSlug>/v1/<sub...>.
var errBadWorkspacePath = errors.New("expected /w/<workspaceID>/<providerSlug>/v1/<subpath>")

func parseWorkspacePath(path string) (workspaceID, providerSlug, subPath string, err error) {
	rest, ok := strings.CutPrefix(path, "/w/")
	if !ok {
		return "", "", "", errBadWorkspacePath
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || !strings.HasPrefix(parts[2], "v1/") {
		return "", "", "", errBadWorkspacePath
	}
	return parts[0], parts[1], strings.TrimPrefix(parts[2], "v1/"), nil
}

// handleWorkspaceTraffic is the full §4.7 pipeline. Logging is
// metadata-only (K7): workspace, slug, keyID, status, latency, bytes,
// rejection reason.
func (s *byoServer) handleWorkspaceTraffic(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	workspaceID, providerSlug, subPath, err := parseWorkspacePath(r.URL.Path)
	if err != nil {
		byoReject(w, byoRejectSanitization, http.StatusNotFound, "bad routing path")
		return
	}

	reject := func(code string, status int, detail string) {
		s.metrics.recordRequest(workspaceID, providerSlug, status)
		log.Printf("byo-router: ws=%s slug=%s status=%d reason=%s latency=%s", //nolint:gosec // sanitized metadata only (K7)
			sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), status, sanitizeMeta(code), time.Since(start))
		byoReject(w, code, status, detail)
	}

	// (1) Method/path allowlist before anything touches a body.
	if err := byoMethodPathAllowed(r.Method, subPath); err != nil {
		reject(byoRejectSanitization, http.StatusNotFound, err.Error())
		return
	}

	// (2) Token: HMAC ∧ staged-Secret-present ∧ not-expired (K3).
	rawToken, ok := extractBearerToken(r.Header.Get(byoInternalAuthHeader))
	if !ok {
		reject(byoRejectUnauthorized, http.StatusUnauthorized, "bearer token required")
		return
	}
	payload, err := s.minter.Verify(rawToken)
	if err != nil {
		reject(byoRejectUnauthorized, http.StatusUnauthorized, "token invalid or expired")
		return
	}
	if payload.WorkspaceID != workspaceID || payload.ProviderSlug != providerSlug {
		reject(byoRejectScopeViolation, http.StatusForbidden, "token scope does not match routing path")
		return
	}

	envelope, cached := s.cache.Envelope(workspaceID, providerSlug)
	if !cached {
		// Revocation (Secret deletion) or not-yet-staged: HMAC-valid but
		// no ciphertext — fail closed with the distinct stale signal.
		reject(byoRejectCredentialStale, http.StatusUnauthorized, "no staged credential")
		return
	}
	if _, envKeyID, ierr := secrets.InspectStagingEnvelope(envelope); ierr == nil && envKeyID != payload.KeyID {
		reject(byoRejectCredentialStale, http.StatusUnauthorized, "token keyID does not match staged envelope")
		return
	}

	// (3) Quota (§4.7 rule 6): request-rate AND byte-rate budgets.
	if !s.quota.Admit(workspaceID) || s.quota.BytesLeft(workspaceID) <= 0 {
		w.Header().Set("Retry-After", "10")
		reject(byoRejectQuota, http.StatusTooManyRequests, "workspace quota exceeded")
		return
	}

	// (4) Read the request body (capped) for the model-allowlist check and
	// the staged-key body redaction.
	var bodyBytes []byte
	if r.Body != nil {
		capped := io.LimitReader(r.Body, s.cfg.maxBodyBytes+1)
		bodyBytes, err = io.ReadAll(capped)
		if err != nil {
			reject(byoRejectSanitization, http.StatusBadRequest, "reading request body")
			return
		}
		if int64(len(bodyBytes)) > s.cfg.maxBodyBytes {
			reject(byoRejectSanitization, http.StatusRequestEntityTooLarge, "request body exceeds cap")
			return
		}
	}
	shape, err := parseByoRequestBody(bodyBytes)
	if err != nil {
		reject(byoRejectSanitization, http.StatusBadRequest, "request body must be JSON")
		return
	}
	if r.Method == http.MethodPost {
		if err := byoModelAllowed(shape, payload.ModelAllowlist); err != nil {
			reject(byoRejectScopeViolation, http.StatusForbidden, "model outside token allowlist")
			return
		}
	}

	// (4.5) Aged-arg compaction v3 (#1949): restructure prior tool
	// usage in the in-context history into plain markdown (params +
	// results as bullets — LOSSLESS) before anything else touches the
	// body: the tool_call JSON structure the tiling pattern-continues
	// is removed entirely. The client's on-disk session store is
	// untouched (the router never persists bodies, K7). Fires loudly:
	// log (metadata only) + metrics on every fire; passthrough-safe
	// otherwise (any anomalous span forwards verbatim).
	if r.Method == http.MethodPost && subPath == "chat/completions" {
		compacted, cstats := s.agedArgs.Compact(bodyBytes)
		if cstats.Changed {
			log.Printf("byo-router: ws=%s slug=%s aged-arg restructure: %d tool calls rendered as markdown (recent window %d), body %d -> %d bytes", //nolint:gosec // sanitized metadata + counts only (K7)
				sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), cstats.CallsStubbed, s.agedArgs.recentWindow(), cstats.BytesBefore, cstats.BytesAfter)
			s.metrics.recordAgedArgCompaction(workspaceID, providerSlug, cstats.CallsStubbed, cstats.BytesBefore-cstats.BytesAfter)
			bodyBytes = compacted
		}
	}

	// GET /models is served from the staged catalog (design §4.5): zero
	// upstream fetches (AC2), zero key bytes in the response — the model
	// list travels in the envelope Secret (US-72.3 writer), not the key.
	if subPath == "models" && r.Method == http.MethodGet {
		models, staged := s.cache.Models(workspaceID, providerSlug)
		if staged {
			// Request counted at admission (Admit above); bytes are 0.
			s.metrics.recordRequest(workspaceID, providerSlug, http.StatusOK)
			log.Printf("byo-router: ws=%s slug=%s keyID=%s status=%d latency=%s bytes=%d", //nolint:gosec // sanitized metadata only (K7)
				sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), sanitizeMeta(payload.KeyID), http.StatusOK, time.Since(start), 0)
			// The staged catalog is scoped to the token's allowlist — the
			// listing never widens beyond what the workspace was granted.
			allowed := scopeModels(models, payload.ModelAllowlist)
			entries := make([]modelEntry, 0, len(allowed))
			for _, id := range allowed {
				entries = append(entries, modelEntry{ID: id, Object: "model", OwnedBy: "byo"})
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(modelListing{Object: "list", Data: entries})
			return
		}
		// No staged catalog: fall through to the upstream fetch below.
	}

	// (5) Per-request resolve — local decrypt, discard (D2). Registration
	// with the redaction engine happens inside Resolve (US-72.1 seam), so
	// the dynamic staged-key rules below are live for this key.
	providerKey, err := s.resolve.Resolve(r.Context(), envelope)
	if err != nil {
		if errors.Is(err, errUnknownStagingKey) {
			reject(byoRejectCredentialStale, http.StatusUnauthorized, "staged credential unreadable")
			return
		}
		reject(byoRejectCredentialStale, http.StatusUnauthorized, "resolve failed")
		return
	}

	// (6) Body redaction: the precise dynamic staged-key rules — a
	// resolved key can never be echoed back through the relay (§4.9).
	redactedBody := s.redactor.RedactDynamicOnly(string(bodyBytes))
	// Request-direction bytes count against the byte budget (the residual
	// is primarily prompt-direction content — §3).
	s.quota.RecordBytes(workspaceID, int64(len(redactedBody)))

	// (7) Forward: sanitized headers, resolved key injected, destination
	// pinned to the token's baseURL (SSRF-proof by construction, §4.4).
	target := strings.TrimSuffix(payload.BaseURL, "/") + "/" + subPath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	upstreamReq, err := http.NewRequestWithContext(r.Context(), r.Method, target, strings.NewReader(redactedBody)) //nolint:gosec // target is the token's baseURL, controller-minted (SSRF-proof pinning, §4.4)
	if err != nil {
		reject(byoRejectUpstreamUnreachable, http.StatusBadGateway, "building upstream request")
		return
	}
	copyByoHeaders(upstreamReq.Header, r.Header)
	upstreamReq.Header.Set(byoInternalAuthHeader, "Bearer "+string(providerKey))
	if len(bodyBytes) > 0 {
		upstreamReq.Header.Set("Content-Type", "application/json")
	}
	upstreamReq.ContentLength = int64(len(redactedBody))

	resp, err := s.client.Do(upstreamReq) //nolint:gosec // target is the token's baseURL (see above)
	if err != nil {
		// K7: log the unwrapped transport error only (proxy.go's
		// logUpstreamError precedent — URLs may carry secrets).
		if ue, ok := err.(*url.Error); ok { //nolint:errorlint // matching the fleet router's precedent
			err = ue.Err
		}
		log.Printf("byo-router: ws=%s slug=%s upstream request failed: %v", //nolint:gosec // sanitized metadata + unwrapped transport error
			sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), err)
		if r.Context().Err() != nil {
			return
		}
		reject(byoRejectUpstreamUnreachable, http.StatusBadGateway, "upstream unreachable")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	// (8) Response: sanitized headers, capped, streamed with the staged-key
	// redaction carry, flushed per chunk for SSE.
	copyByoHeaders(w.Header(), resp.Header)
	// The body is rewritten (redaction/cap), so any upstream length framing
	// is invalid — drop it and let the server re-frame (chunked).
	w.Header().Del("Content-Length")
	w.Header().Del("Transfer-Encoding")
	w.WriteHeader(resp.StatusCode)

	matcher := newExactValueMatcher(s.redactor)
	stream := newStreamRedactor(matcher)
	// v4 (#2141): response-side fabricated-transcript detector — scans
	// the FIRST bytes of the outbound stream for the fake-bullet
	// signature (both classes start with the bullet; the interleaved
	// finish=tool-calls recap and the pure-fake transcript). Detection
	// only, never modification: log + metric so the fleet census is a
	// relay-side query, no pod DB access needed. The signature bytes
	// survive JSON/SSE escaping unchanged (backticks, dashes, spaces
	// are not escaped), and a chunk-boundary split is covered by the
	// accumulating buffer. False positives (content legitimately
	// quoting the format) are possible and merely add a log line —
	// the same trade the scrub's conservative signature makes.
	detector := newFabricationDetector()
	var total int64
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > s.cfg.maxRespBytes {
				// Over cap: stop copying. The stream is truncated at a
				// chunk boundary (length framing already dropped above).
				log.Printf("byo-router: ws=%s slug=%s response exceeded cap (%d bytes)", //nolint:gosec // sanitized metadata only
					sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), s.cfg.maxRespBytes)
				s.quota.RecordBytes(workspaceID, total)
				s.metrics.recordRequest(workspaceID, providerSlug, resp.StatusCode)
				s.metrics.recordBytes(workspaceID, total)
				return
			}
			out := stream.Write(buf[:n])
			if detector != nil && detector.Scan(out) {
				log.Printf("byo-router: ws=%s slug=%s fabricated-transcript signature in response (aged-arg v4 detector)", //nolint:gosec // sanitized metadata only
					sanitizeMeta(workspaceID), sanitizeMeta(providerSlug))
				s.metrics.recordFabricatedResponse(workspaceID, providerSlug)
			}
			if len(out) > 0 {
				_, _ = w.Write(out)
				if canFlush {
					flusher.Flush()
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if detector != nil && detector.Finish() {
		log.Printf("byo-router: ws=%s slug=%s fabricated-transcript signature in response (aged-arg v4 detector)", //nolint:gosec // sanitized metadata only
			sanitizeMeta(workspaceID), sanitizeMeta(providerSlug))
		s.metrics.recordFabricatedResponse(workspaceID, providerSlug)
	}
	if tail := stream.Flush(); len(tail) > 0 {
		_, _ = w.Write(tail)
		if canFlush {
			flusher.Flush()
		}
	}

	s.quota.RecordBytes(workspaceID, total)
	s.metrics.recordRequest(workspaceID, providerSlug, resp.StatusCode)
	s.metrics.recordBytes(workspaceID, total)
	log.Printf("byo-router: ws=%s slug=%s keyID=%s status=%d latency=%s bytes=%d", //nolint:gosec // sanitized metadata only (K7)
		sanitizeMeta(workspaceID), sanitizeMeta(providerSlug), sanitizeMeta(payload.KeyID), resp.StatusCode, time.Since(start), total)
}
