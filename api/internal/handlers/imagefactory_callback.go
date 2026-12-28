// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

// buildStore is the data-access surface for build lifecycle operations
// (callback transitions and the multi-arch verify gate). Satisfied by
// *database.Service. Separate from imageFactoryStore (catalog/config
// reads) via ISP — the callback handler needs a different method subset.
// It is buildsvc.TransitionStore.
type buildStore interface {
	buildsvc.TransitionStore
}

// extensionReviewer flags an extension for admin review when the LLM
// attributes a build failure to it (design/0046 attribution). Optional —
// when nil, attribution is recorded but no flag is set.
type extensionReviewer interface {
	SetExtensionReviewRequested(ctx context.Context, id string, v bool) error
}

// Callback handles POST /internal/image-factory/builds/:id/callback.
//
// This is the authenticated path by which an external build runner
// reports results back to the API (design/0046 #18). The provider
// authenticates the request (today: the per-build callback_token compared
// in constant time against the Authorization Bearer header) and decodes
// it; buildsvc applies the result with a guarded transition.
//
// On success: the multi-arch verify gate (design §3.11) reads the tag's
// index from the registry; only a complete linux/amd64 + linux/arm64
// index moves build → succeeded, config → ready, image_ref/digest set. An
// incomplete or absent image fails the build as infra; an unreadable
// registry leaves it verifying for the reconciler (204 either way).
// On failure: build → failed, config → rejected, known failure recorded
// with the LLM explanation (S6).
//
// The callback is idempotent: a POST for an already-terminal build
// returns 204 without re-transitioning, and a callback that loses a race
// to another observation of the same build is a no-op.
func (h *ImageFactoryHandler) Callback(c *gin.Context) {
	buildID := c.Param("id")
	if buildID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "build id is required"})
		return
	}
	svc := h.BuildService()
	if svc == nil {
		// No provider: builds are disabled, so nothing can complete.
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "image builds are not configured"})
		return
	}
	err := svc.OnCallback(c.Request.Context(), buildID, c.Request)
	if err == nil {
		c.Status(http.StatusNoContent)
		return
	}
	switch buildsvc.StageOf(err) {
	case buildsvc.StageLoad:
		if errors.Is(err, database.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "build not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load build"})
		}
	case buildsvc.StageUnsupported:
		c.JSON(http.StatusNotFound, gin.H{"error": "build not found"})
	case buildsvc.StageCallback:
		switch {
		case errors.Is(err, provider.ErrCallbackRejected):
			c.JSON(http.StatusForbidden, gin.H{"error": providerCause(err, "invalid callback token")})
		case errors.Is(err, provider.ErrUnsupported):
			c.JSON(http.StatusNotFound, gin.H{"error": "build not found"})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": providerCause(err, "invalid callback body")})
		}
	case buildsvc.StageSucceeded:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to transition build to succeeded"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to transition build to failed"})
	}
}

// providerCause is the provider's own message for a rejected callback
// (e.g. "missing callback token"), or fallback. Provider error strings
// never carry a credential (the conformance suite checks it).
func providerCause(err error, fallback string) string {
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err.Error()
	}
	return fallback
}

// failureExplainer is the LLM seam interface (S6 provides the real impl).
// It is buildsvc.Explainer.
type failureExplainer interface {
	Explain(ctx context.Context, logTail string, rv imagefactory.ResolvedValues) (explanation string, attributedExtensionID string, err error)
}
