// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package llmsafespaces

import "fmt"

// APIError represents an error response from the LLMSafeSpaces API.
type APIError struct {
	Status     int
	Message    string
	Reason     string // structured reason for 503s (not_ready, agent_unreachable, agent_restarting)
	RetryAfter int    // seconds to wait before retrying (for 429/503)
	Phase      string // current workspace phase on upload 409s (Epic 68 D5)

	// Rejected and InvokableModels carry the richer 400 body from
	// PUT /orgs/{id}/policies/allowed_models when a submitted
	// Bedrock-shaped model ID is outside the platform's real,
	// CDK/IAM-derived invokable set (this task, 2026-12-23). Empty on
	// every other error — this is a user-facing admin action, so the
	// plain Message string alone would leave a caller to guess what IS
	// allowed; InvokableModels names the real set directly.
	Rejected        []string
	InvokableModels []string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("llmsafespaces: %d %s", e.Status, e.Message)
}

// IsNotFound returns true if the error is a 404.
func IsNotFound(err error) bool {
	if e, ok := err.(*APIError); ok {
		return e.Status == 404
	}
	return false
}

// IsAuth returns true if the error is a 401 or 403.
func IsAuth(err error) bool {
	if e, ok := err.(*APIError); ok {
		return e.Status == 401 || e.Status == 403
	}
	return false
}

// IsConflict returns true if the error is a 409.
func IsConflict(err error) bool {
	if e, ok := err.(*APIError); ok {
		return e.Status == 409
	}
	return false
}

// IsRateLimit returns true if the error is a 429.
func IsRateLimit(err error) bool {
	if e, ok := err.(*APIError); ok {
		return e.Status == 429
	}
	return false
}

// IsServiceUnavailable returns true if the error is a 503 — the workspace
// exists but the agent is unreachable, restarting, or not yet booted.
func IsServiceUnavailable(err error) bool {
	if e, ok := err.(*APIError); ok {
		return e.Status == 503
	}
	return false
}
