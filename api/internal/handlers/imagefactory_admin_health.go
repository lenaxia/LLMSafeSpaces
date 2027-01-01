// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Image-factory health / admin build surface (image-factory design §8 S5,
// §3.6 step 5, §3.7). Read-only and platform-admin only: every route is
// registered behind AuthMiddleware + AdminGuard. The handler sees the
// provider only through the ImageFactoryProvider interface (README-LLM.md
// Rule 12): Name() and Probe() — never a concrete provider or an SDK.

const (
	// imageFactoryProbeTTL bounds how often the health view re-runs the
	// provider's networked Probe: an admin page refresh must not turn
	// into an STS/CodeBuild (or GitHub token-mint) call each time.
	imageFactoryProbeTTL = 60 * time.Second
	// imageFactoryProbeTimeout bounds one Probe call from the health view.
	imageFactoryProbeTimeout = 10 * time.Second
	// imageFactoryProbeErrMax caps the probe error echoed to the UI.
	imageFactoryProbeErrMax = 512

	adminBuildsDefaultLimit = 50
	adminBuildsMaxLimit     = 200
)

// imageFactoryBuildViewStore is the read surface the health and admin
// build views need. Satisfied by *database.Service. Separate from
// imageFactoryAdminStore (ISP): the catalog CRUD tests need none of it.
type imageFactoryBuildViewStore interface {
	// CountInFlightBuilds counts builds in 'dispatched' (any provider).
	CountInFlightBuilds(ctx context.Context) (int, error)
	// ListRecentBuilds returns up to limit builds, newest first.
	ListRecentBuilds(ctx context.Context, limit int) ([]imagefactory.Build, error)
}

// ImageFactoryProbeStatus is the cached outcome of provider.Probe.
type ImageFactoryProbeStatus struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	// CheckedAt is when the probe last ran; nil = never (builds disabled).
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// ImageFactoryHealthResponse is GET /admin/image-factory/health.
type ImageFactoryHealthResponse struct {
	// Provider is the selected provider's Name(); "" = builds disabled.
	Provider string `json:"provider"`
	// Explicit is true when imageFactory.provider named the provider
	// (false = the legacy github-runner synthesis, or disabled).
	Explicit bool                    `json:"explicit"`
	Probe    ImageFactoryProbeStatus `json:"probe"`
	// InFlight counts builds still 'dispatched' (any provider).
	InFlight int `json:"inFlight"`
}

// AdminBuildView is one build as the platform admin sees it. The embedded
// imagefactory.Build carries the public JSON; the admin-only columns are
// re-exposed here explicitly, because imagefactory.Build hides them
// (`json:"-"`) on every non-admin path (design §3.7: a CloudWatch console
// link reveals the account id). The callback token is never exposed.
type AdminBuildView struct {
	imagefactory.Build
	Provider           string     `json:"provider"`
	ProviderRef        string     `json:"providerRef,omitempty"`
	LogsURL            string     `json:"logsUrl,omitempty"`
	FailureClass       string     `json:"failureClass,omitempty"`
	FailureReason      string     `json:"failureReason,omitempty"`
	DeadlineAt         *time.Time `json:"deadlineAt,omitempty"`
	VerifyPendingSince *time.Time `json:"verifyPendingSince,omitempty"`
}

func newAdminBuildView(b imagefactory.Build) AdminBuildView {
	return AdminBuildView{
		Build:              b,
		Provider:           b.Provider,
		ProviderRef:        b.ProviderRef,
		LogsURL:            b.LogsURL,
		FailureClass:       b.FailureClass,
		FailureReason:      b.FailureReason,
		DeadlineAt:         b.DeadlineAt,
		VerifyPendingSince: b.VerifyPendingSince,
	}
}

// ImageFactoryHealth holds the selected provider and its cached probe
// result. Safe for concurrent use; at most one Probe runs at a time.
type ImageFactoryHealth struct {
	p        provider.ImageFactoryProvider // nil = builds disabled
	explicit bool
	disabled string // why builds are disabled (p == nil)
	now      func() time.Time
	ttl      time.Duration
	timeout  time.Duration

	probeMu sync.Mutex // serializes Probe calls (held across the network call)
	mu      sync.Mutex // guards last, lastClass, valid (never held across I/O)
	last    ImageFactoryProbeStatus
	// lastClass is the user-safe class of the last probe failure ("" = ok).
	lastClass string
	valid     bool
}

// NewImageFactoryHealth records the startup selection (design §3.6). p
// nil means builds are disabled; disabled (may be nil) is the reason.
func NewImageFactoryHealth(p provider.ImageFactoryProvider, explicit bool, disabled error) *ImageFactoryHealth {
	h := &ImageFactoryHealth{p: p, explicit: explicit, now: time.Now, ttl: imageFactoryProbeTTL, timeout: imageFactoryProbeTimeout}
	if p == nil {
		h.disabled = "image builds are disabled"
		if disabled != nil {
			h.disabled += ": " + disabled.Error()
		}
	}
	return h
}

// RecordProbe stores a probe outcome run elsewhere (the one boot probe,
// app.go), so the first health read shows it without a second call.
func (h *ImageFactoryHealth) RecordProbe(err error) {
	if h == nil || h.p == nil {
		return
	}
	h.store(err)
}

func (h *ImageFactoryHealth) store(err error) {
	at := h.now().UTC()
	st := ImageFactoryProbeStatus{OK: err == nil, CheckedAt: &at}
	class := ""
	if err != nil {
		st.Error = truncateProbeErr(err.Error())
		class = probeFailureClass(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last, h.lastClass, h.valid = st, class, true
}

// cached returns the last probe status and whether it is still within
// the TTL.
func (h *ImageFactoryHealth) cached() (st ImageFactoryProbeStatus, class string, valid, fresh bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fresh = h.valid && h.last.CheckedAt != nil && h.now().Sub(*h.last.CheckedAt) < h.ttl
	return h.last, h.lastClass, h.valid, fresh
}

// Probe returns the cached probe status, re-running provider.Probe when
// the cache is empty, older than the TTL, or force is set.
func (h *ImageFactoryHealth) Probe(ctx context.Context, force bool) ImageFactoryProbeStatus {
	if h.p == nil {
		return ImageFactoryProbeStatus{OK: false, Error: h.disabled}
	}
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	return h.probeLocked(ctx, force)
}

// probeLocked runs under probeMu.
func (h *ImageFactoryHealth) probeLocked(ctx context.Context, force bool) ImageFactoryProbeStatus {
	if st, _, _, fresh := h.cached(); fresh && !force {
		return st
	}
	pctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	h.store(h.p.Probe(pctx))
	st, _, _, _ := h.cached()
	return st
}

// User-safe reasons image builds are unavailable, surfaced to members on
// the catalog (buildsDisabledReason) and in the create 503. They never
// carry the probe's raw error, which may name an ARN, account or role.
const (
	buildsReasonNoProvider  = "no image-build provider configured"
	buildsReasonProbeFailed = "the provider probe failed: "
)

// BuildsStatus reports whether members can start image builds and, when
// not, a user-safe reason. It never blocks on the provider: it reads the
// cached probe outcome (the boot probe or the admin health view). A
// provider never probed (the legacy github-runner path keeps a no-call
// boot) counts as enabled. When a recorded outcome has outlived the TTL,
// a background re-probe is started so a recovered (or newly broken)
// provider is reflected within about one TTL.
func (h *ImageFactoryHealth) BuildsStatus() (enabled bool, reason string) {
	if h.p == nil {
		return false, buildsReasonNoProvider
	}
	st, class, valid, fresh := h.cached()
	if valid && !fresh {
		h.refreshAsync()
	}
	if !valid || st.OK {
		return true, ""
	}
	return false, buildsReasonProbeFailed + class
}

// refreshAsync re-probes in the background unless a probe is already
// running. The request context is not used: the probe outlives the
// request that noticed the stale cache.
func (h *ImageFactoryHealth) refreshAsync() {
	if !h.probeMu.TryLock() {
		return
	}
	go func() {
		defer h.probeMu.Unlock()
		h.probeLocked(context.Background(), false)
	}()
}

// probeFailureClass maps a probe error to a short, user-safe class: the
// provider error taxonomy's kind name, never the message.
func probeFailureClass(err error) string {
	if k := provider.KindOf(err); k != nil {
		return k.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "unclassified error"
}

func truncateProbeErr(s string) string {
	if len(s) > imageFactoryProbeErrMax {
		return s[:imageFactoryProbeErrMax] + "…"
	}
	return s
}

// SetHealth wires the provider health view and the build read store.
// Without it the health/builds endpoints answer 503.
func (h *ImageFactoryAdminHandler) SetHealth(health *ImageFactoryHealth, builds imageFactoryBuildViewStore) {
	h.health = health
	h.builds = builds
}

// GetHealth handles GET /api/v1/admin/image-factory/health:
// {provider, explicit, probe:{ok,error,checkedAt}, inFlight}.
// ?refresh=true forces a fresh Probe instead of the ≤60s cached one.
func (h *ImageFactoryAdminHandler) GetHealth(c *gin.Context) {
	if h.health == nil || h.builds == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "image factory health is not configured"})
		return
	}
	ctx := c.Request.Context()
	n, err := h.builds.CountInFlightBuilds(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to count in-flight builds"})
		return
	}
	force, _ := strconv.ParseBool(c.Query("refresh"))
	resp := ImageFactoryHealthResponse{
		Explicit: h.health.explicit,
		Probe:    h.health.Probe(ctx, force),
		InFlight: n,
	}
	if h.health.p != nil {
		resp.Provider = h.health.p.Name()
	}
	c.JSON(http.StatusOK, resp)
}

// ListBuilds handles GET /api/v1/admin/image-factory/builds?limit=N: the
// most recent builds (default 50, max 200), with the admin-only columns
// (logsUrl, failureClass, failureReason, provider). Read-only.
func (h *ImageFactoryAdminHandler) ListBuilds(c *gin.Context) {
	if h.builds == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "image factory build views are not configured"})
		return
	}
	limit := adminBuildsDefaultLimit
	if q := c.Query("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be a positive integer"})
			return
		}
		limit = min(n, adminBuildsMaxLimit)
	}
	builds, err := h.builds.ListRecentBuilds(c.Request.Context(), limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load builds"})
		return
	}
	out := make([]AdminBuildView, 0, len(builds))
	for _, b := range builds {
		out = append(out, newAdminBuildView(b))
	}
	c.JSON(http.StatusOK, gin.H{"builds": out})
}
