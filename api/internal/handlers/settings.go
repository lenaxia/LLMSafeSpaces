// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// SettingsHandler handles admin and user settings API requests.
type SettingsHandler struct {
	tzPushHook  TimezonePushHook
	instanceSvc *settings.InstanceService
	userSvc     *settings.UserService
}

// TimezonePushHook runs after a successful user `timezone` setting
// update (userID + new zone) so the platform can push it to the user's
// active workspace pods. Optional; failures in the hook never fail the
// PUT — the SSE-connect push is the reliable re-delivery path.
type TimezonePushHook func(ctx context.Context, userID, timezone string)

// SetTimezonePushHook installs the post-update hook (app wiring).
func (h *SettingsHandler) SetTimezonePushHook(hook TimezonePushHook) {
	h.tzPushHook = hook
}

// NewSettingsHandler creates a new settings handler.
func NewSettingsHandler(instanceSvc *settings.InstanceService, userSvc *settings.UserService) *SettingsHandler {
	return &SettingsHandler{
		instanceSvc: instanceSvc,
		userSvc:     userSvc,
	}
}

// GetAdminSettings returns all instance settings merged with defaults.
func (h *SettingsHandler) GetAdminSettings(c *gin.Context) {
	all, err := h.instanceSvc.GetAll(c.Request.Context())
	if err != nil {
		// Graceful degradation: return schema defaults if DB unavailable
		defaults := make(map[string]any)
		for _, def := range h.instanceSvc.Schema() {
			defaults[def.Key] = def.Default
		}
		c.JSON(http.StatusOK, gin.H{
			"settings":      defaults,
			"schemaVersion": settings.SchemaVersion,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"settings":      all,
		"schemaVersion": settings.SchemaVersion,
	})
}

// GetAdminSettingsSchema returns the full Tier 2 schema definition.
func (h *SettingsHandler) GetAdminSettingsSchema(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"schemaVersion": settings.SchemaVersion,
		"settings":      h.instanceSvc.Schema(),
	})
}

// SetAdminSetting updates a single instance setting.
func (h *SettingsHandler) SetAdminSetting(c *gin.Context) {
	key := c.Param("key")

	var body struct {
		Value json.RawMessage `json:"value" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "value is required"})
		return
	}

	var value any
	if err := json.Unmarshal(body.Value, &value); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid value format"})
		return
	}

	if err := h.instanceSvc.Set(c.Request.Context(), key, value); err != nil {
		if errors.Is(err, settings.ErrReadOnly) {
			c.JSON(http.StatusConflict, gin.H{"error": "setting is managed by Helm; edit the Helm values and upgrade"})
			return
		}
		// Workspace resource rules (limit >= request, cluster caps): the
		// value is well-formed but semantically refused — a 422 naming the
		// offending field, the same status create/resize use for the
		// same rules (design 0083_2026-12-27_explicit-workspace-limits §2).
		var resErr *settings.ResourceError
		if errors.As(err, &resErr) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error(), "field": resErr.Field})
			return
		}
		// Settings audit S5 / F10: a save-time ValueValidator verdict.
		// Rejected = the value is wrong (422, e.g. "StorageClass not
		// found"); unavailable = the check could not run (503, nothing
		// persisted — fail closed).
		if errors.Is(err, settings.ErrValueRejected) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, settings.ErrValidatorUnavailable) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
			return
		}
		resp := gin.H{"error": err.Error()}
		// A vocabulary-bounded list (harness.enabled) also carries its
		// valid values machine-readably, so a caller can self-correct
		// without parsing the message.
		if def, ok := settings.InstanceSettingIndex()[key]; ok && def.Type == settings.TypeStrings && len(def.Enum) > 0 {
			resp["validValues"] = def.Enum
		}
		c.JSON(http.StatusBadRequest, resp)
		return
	}

	// Echo the value as STORED (Normalize ran inside Set): for
	// harness.enabled that is the effective list — opencode kept,
	// registry order — not the caller's raw input.
	if def, ok := settings.InstanceSettingIndex()[key]; ok {
		value = settings.Normalize(def, value)
	}
	c.JSON(http.StatusOK, gin.H{"key": key, "value": value})
}

// GetUserSettings returns all user settings merged with defaults.
func (h *SettingsHandler) GetUserSettings(c *gin.Context) {
	userID, _ := extractAuth(c)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}

	all, err := h.userSvc.GetAll(c.Request.Context(), userID)
	if err != nil {
		// Graceful degradation: return schema defaults if DB unavailable
		defaults := make(map[string]any)
		for _, def := range h.userSvc.Schema() {
			defaults[def.Key] = def.Default
		}
		c.JSON(http.StatusOK, gin.H{
			"settings":      defaults,
			"schemaVersion": settings.SchemaVersion,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"settings":      all,
		"schemaVersion": settings.SchemaVersion,
	})
}

// GetUserSettingsSchema returns the full Tier 3 schema definition.
func (h *SettingsHandler) GetUserSettingsSchema(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"schemaVersion": settings.SchemaVersion,
		"settings":      h.userSvc.Schema(),
	})
}

// SetUserSetting updates a single user setting.
func (h *SettingsHandler) SetUserSetting(c *gin.Context) {
	userID, _ := extractAuth(c)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}

	key := c.Param("key")

	var body struct {
		Value json.RawMessage `json:"value" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "value is required"})
		return
	}

	var value any
	if err := json.Unmarshal(body.Value, &value); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid value format"})
		return
	}

	if err := h.userSvc.Set(c.Request.Context(), userID, key, value); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if key == "timezone" && h.tzPushHook != nil {
		if tz, ok := value.(string); ok && tz != "" {
			go h.tzPushHook(context.WithoutCancel(c.Request.Context()), userID, tz)
		}
	}

	c.JSON(http.StatusOK, gin.H{"key": key, "value": value})
}
