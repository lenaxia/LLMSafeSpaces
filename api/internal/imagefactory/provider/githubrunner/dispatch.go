// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ghActionsDispatcher calls the GitHub Actions API (workflow_dispatch
// endpoint). Moved verbatim from handlers/imagefactory_dispatcher.go
// (image-factory story S3); the only changes are the per-instance API base
// URL and clock (both were package globals / time.Now) and status errors
// that keep their text but carry the status for classification.
//
// Authentication: uses a GitHub App (not a PAT). The App credentials
// (appID + privateKey) are used to mint a short-lived JWT, which is
// exchanged for an installation access token. The token is cached for
// 50 minutes (tokens last 1 hour). This is the same model the workflow
// itself uses via tj-actions/github-app-token.
type ghActionsDispatcher struct {
	appID      string
	privateKey string
	owner      string
	repo       string
	workflowID string
	ref        string
	client     *http.Client
	// apiBase is the GitHub API origin ("https://api.github.com").
	apiBase string
	// now is the clock (token-cache expiry and JWT claims).
	now func() time.Time

	// Cached installation token (avoids re-minting on every dispatch).
	// Protected by tokenMu — concurrent dispatches must not race on the cache.
	tokenMu        sync.Mutex
	cachedToken    string
	cachedTokenExp time.Time
}

// newGHActionsDispatcher constructs a production dispatcher. The appID
// and privateKey are the GitHub App credentials. The ref parameter is
// the git ref to dispatch against (e.g. "main", "master").
func newGHActionsDispatcher(appID, privateKey, owner, repo, workflowID, ref, apiBase string, client *http.Client, now func() time.Time) *ghActionsDispatcher {
	if ref == "" {
		ref = "main"
	}
	if apiBase == "" {
		apiBase = defaultAPIBase
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if now == nil {
		now = time.Now
	}
	return &ghActionsDispatcher{
		appID:      appID,
		privateKey: privateKey,
		owner:      owner,
		repo:       repo,
		workflowID: workflowID,
		ref:        ref,
		client:     client,
		apiBase:    apiBase,
		now:        now,
	}
}

// defaultAPIBase is the GitHub API base URL.
const defaultAPIBase = "https://api.github.com"

func (d *ghActionsDispatcher) base() string {
	if d.apiBase == "" {
		return defaultAPIBase
	}
	return strings.TrimRight(d.apiBase, "/")
}

func (d *ghActionsDispatcher) clock() time.Time {
	if d.now == nil {
		return time.Now()
	}
	return d.now()
}

// dispatchRequest is the input to the GH Actions workflow_dispatch. Mirrors
// the dispatch contract in design/0046 "Build dispatch contract".
type dispatchRequest struct {
	BuildID       string
	CallbackURL   string
	CallbackToken string
	Hash          string
	BaseName      string
	BaseVersion   string
	Architectures []string
	Dockerfile    string
}

// statusError is an unexpected GitHub API status. Its text is exactly
// today's ("unexpected status %d: %s"); the status and headers let the
// provider classify it (error taxonomy, design §3.3).
type statusError struct {
	code   int
	body   string
	header http.Header
}

func (e *statusError) Error() string { return fmt.Sprintf("unexpected status %d: %s", e.code, e.body) }

func newStatusError(resp *http.Response) *statusError {
	raw, _ := io.ReadAll(resp.Body)
	return &statusError{code: resp.StatusCode, body: string(raw), header: resp.Header.Clone()}
}

type ghDispatchPayload struct {
	Ref    string            `json:"ref"`
	Inputs map[string]string `json:"inputs"`
}

func (d *ghActionsDispatcher) Dispatch(ctx context.Context, req dispatchRequest) (int64, error) {
	token, err := d.getInstallationToken(ctx)
	if err != nil {
		return 0, fmt.Errorf("gh dispatch: get token: %w", err)
	}

	url := fmt.Sprintf("%s/repos/%s/%s/actions/workflows/%s/dispatches", d.base(), d.owner, d.repo, d.workflowID)

	payload := ghDispatchPayload{
		Ref: d.ref,
		Inputs: map[string]string{
			"build_id":       req.BuildID,
			"callback_url":   req.CallbackURL,
			"callback_token": req.CallbackToken,
			"hash":           req.Hash,
			"base_name":      req.BaseName,
			"base_version":   req.BaseVersion,
			"architectures":  joinArchs(req.Architectures),
			"dockerfile":     req.Dockerfile,
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("gh dispatch: marshal: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("gh dispatch: request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := d.client.Do(httpReq)
	if err != nil {
		return 0, fmt.Errorf("gh dispatch: call: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// GitHub's workflow_dispatch endpoint returns 204 No Content on success
	// (not 201 Created). Accept either as success to be robust to API changes.
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return 0, fmt.Errorf("gh dispatch: %w", newStatusError(resp))
	}

	return 0, nil
}

// Cancel aborts a dispatched workflow run (#936). The workflow_dispatch
// API does not return the run ID (Dispatch returns 0 until GitHub's API
// grows a synchronous-ID variant), so callers pass the build's recorded
// ID; runID <= 0 is a SILENT no-op (nothing to cancel, nothing to log).
// Best-effort by contract.
func (d *ghActionsDispatcher) Cancel(ctx context.Context, ghRunID int64) error {
	if ghRunID <= 0 {
		return nil
	}
	token, err := d.getInstallationToken(ctx)
	if err != nil {
		return fmt.Errorf("gh cancel: get token: %w", err)
	}
	url := fmt.Sprintf("%s/repos/%s/%s/actions/runs/%d/cancel", d.base(), d.owner, d.repo, ghRunID)
	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, nil)
	if err != nil {
		return fmt.Errorf("gh cancel: request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := d.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("gh cancel: call: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	// 202 Accepted = cancellation queued; 409 = already completed.
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusConflict {
		return fmt.Errorf("gh cancel: %w", newStatusError(resp))
	}
	return nil
}

// getInstallationToken returns a cached installation token or mints a
// new one. Tokens last 1 hour; we cache for 50 minutes to avoid edge
// cases near expiry.
func (d *ghActionsDispatcher) getInstallationToken(ctx context.Context) (string, error) {
	d.tokenMu.Lock()
	cached := d.cachedToken
	exp := d.cachedTokenExp
	d.tokenMu.Unlock()

	// Check cache (50-minute window).
	if cached != "" && d.clock().Before(exp) {
		return cached, nil
	}

	// Step 1: Mint a JWT signed with the App's private key.
	jwtToken, err := d.mintAppJWT()
	if err != nil {
		return "", fmt.Errorf("mint app jwt: %w", err)
	}

	// Step 2: Find the installation ID for this App on this owner/repo.
	installID, err := d.getInstallationID(ctx, jwtToken)
	if err != nil {
		return "", fmt.Errorf("get installation id: %w", err)
	}

	// Step 3: Exchange the JWT for an installation access token.
	token, err := d.createInstallationToken(ctx, jwtToken, installID)
	if err != nil {
		return "", fmt.Errorf("create installation token: %w", err)
	}

	d.tokenMu.Lock()
	d.cachedToken = token
	d.cachedTokenExp = d.clock().Add(50 * time.Minute)
	d.tokenMu.Unlock()

	return token, nil
}

// mintAppJWT creates a signed JWT for GitHub App authentication.
func (d *ghActionsDispatcher) mintAppJWT() (string, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(d.privateKey))
	if err != nil {
		return "", fmt.Errorf("parse private key: %w", err)
	}

	now := d.clock()
	claims := jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
		Issuer:    d.appID,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	return token.SignedString(key)
}

// getInstallationID finds the App's installation on the owner/repo.
func (d *ghActionsDispatcher) getInstallationID(ctx context.Context, appJWT string) (int64, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/installation", d.base(), d.owner, d.repo)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+appJWT)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return 0, newStatusError(resp)
	}

	var installation struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&installation); err != nil {
		return 0, fmt.Errorf("decode installation: %w", err)
	}
	return installation.ID, nil
}

// createInstallationToken exchanges the App JWT for an installation
// access token (the token used for API calls as the App).
func (d *ghActionsDispatcher) createInstallationToken(ctx context.Context, appJWT string, installID int64) (string, error) {
	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", d.base(), installID)
	req, err := http.NewRequestWithContext(ctx, "POST", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+appJWT)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		return "", newStatusError(resp)
	}

	var tokenResp struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return "", fmt.Errorf("decode token: %w", err)
	}
	return tokenResp.Token, nil
}

func joinArchs(archs []string) string {
	result := ""
	for i, a := range archs {
		if i > 0 {
			result += ","
		}
		result += a
	}
	return result
}
