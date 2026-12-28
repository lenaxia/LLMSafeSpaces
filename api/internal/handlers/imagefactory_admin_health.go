// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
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

	mu    sync.Mutex // serializes Probe calls and guards last
	last  ImageFactoryProbeStatus
	valid bool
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
	h.mu.Lock()
	defer h.mu.Unlock()
	h.store(err)
}

func (h *ImageFactoryHealth) store(err error) {
	at := h.now().UTC()
	st := ImageFactoryProbeStatus{OK: err == nil, CheckedAt: &at}
	if err != nil {
		st.Error = truncateProbeErr(err.Error())
	}
	h.last, h.valid = st, true
}

// Probe returns the cached probe status, re-running provider.Probe when
// the cache is empty, older than the TTL, or force is set.
func (h *ImageFactoryHealth) Probe(ctx context.Context, force bool) ImageFactoryProbeStatus {
	if h.p == nil {
		return ImageFactoryProbeStatus{OK: false, Error: h.disabled}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !force && h.valid && h.last.CheckedAt != nil && h.now().Sub(*h.last.CheckedAt) < h.ttl {
		return h.last
	}
	pctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	h.store(h.p.Probe(pctx))
	return h.last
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
