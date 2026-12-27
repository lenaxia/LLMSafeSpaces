// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// credentialListReadLimit bounds the GET /api/credential body read. A
// workspace carries a handful of provider credentials; 1 MiB is far
// above any real store and keeps a misbehaving server from ballooning
// agentd's memory.
const credentialListReadLimit = 1 << 20

// CredentialEntryV2 is one row of GET /api/credential (2.x
// Credential.Entry, openapi-2.4.5: {id, integrationID, label, active,
// value}). Value stays raw: it is a union (Credential.Key / OAuth /
// External), and only the Key arm's emptiness matters to the sweep.
// Never log Value — a non-empty key is a secret.
type CredentialEntryV2 struct {
	ID            string          `json:"id"`
	IntegrationID string          `json:"integrationID"`
	Label         string          `json:"label"`
	Active        bool            `json:"active"`
	Value         json.RawMessage `json:"value"`
}

// ListCredentialsV2 reads opencode's credential store (GET
// /api/credential → {data: [Credential.Entry]}, 2.x only).
func (c *Client) ListCredentialsV2(ctx context.Context) ([]CredentialEntryV2, error) {
	op := "GET /api/credential"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/credential", nil)
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", op, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error(op, resp.StatusCode, errBody)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, credentialListReadLimit))
	if err != nil {
		return nil, fmt.Errorf("%s: read body: %w", op, err)
	}
	var out struct {
		Data *[]CredentialEntryV2 `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		// The 1.x HTML catch-all answers 200 text/html here — a body
		// that does not decode is never treated as an empty store.
		return nil, fmt.Errorf("%s: decode body: %w", op, err)
	}
	if out.Data == nil {
		return nil, fmt.Errorf("%s: response carries no data array", op)
	}
	return *out.Data, nil
}

// isEmptyKeyCredential reports whether a stored credential value is
// the exact damage shape #2534 stopped writing: a Credential.Key arm
// ({"type":"key"}) whose "key" field is PRESENT and the empty string.
// Anything else — a non-empty key, an oauth/external arm, a value that
// does not decode, a key arm with the field absent — is not matched.
// The match is deliberately exact (no whitespace trimming): the sweep
// removes only what agentd's own pre-#2534 push produced.
func isEmptyKeyCredential(value json.RawMessage) bool {
	var v struct {
		Type string  `json:"type"`
		Key  *string `json:"key"`
	}
	if len(value) == 0 || json.Unmarshal(value, &v) != nil {
		return false
	}
	return v.Type == "key" && v.Key != nil && *v.Key == ""
}

// RemoveEmptyKeyCredentials is the boot-time cleanup for a store that
// already carries a stale empty-key credential (the follow-up to
// #2534). It lists opencode's credentials and deletes every entry
// whose value is a key credential with an empty key
// (isEmptyKeyCredential); every other entry is left alone, so a
// credential with a non-empty key is never deleted.
//
// Why the filter is the value and not the provider list: an empty
// "type:key" credential is never valid for any provider — for an
// IRSA-backed provider it pre-empts the SigV4 path ("Missing auth
// credential: value"), and for any other provider it is an empty
// bearer token. Matching on the stored value needs no secrets batch,
// covers every slug the pre-fix push could have damaged, and cannot
// reach a working credential.
//
// Each candidate is re-verified with a fresh list immediately before
// its DELETE, so a value changed to a real key after the first list is
// left alone.
//
// Returns the IDs removed. A 404 on delete is success
// (DeleteCredentialV2's contract: already gone). A list failure
// returns the error and removes nothing; per-entry delete failures are
// joined and returned after every other matching entry was attempted.
// An ID that would need path escaping is skipped and reported in the
// error (agentd writes slug IDs, which never need it). On a server not
// pinned to 2.x this is a no-op: the 1.x auth store has no list or
// delete verb.
func (c *Client) RemoveEmptyKeyCredentials(ctx context.Context) ([]string, error) {
	if !c.isV2Server(ctx) {
		return nil, nil
	}
	entries, err := c.ListCredentialsV2(ctx)
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, e := range entries {
		if !isEmptyKeyCredential(e.Value) {
			continue
		}
		if e.ID == "" || neturl.PathEscape(e.ID) != e.ID {
			errs = append(errs, fmt.Errorf("empty-key credential for integration %q has an id that is not path-safe (%q); not deleted", e.IntegrationID, e.ID))
			continue
		}
		// Re-verify right before the DELETE: a writer (a secrets push,
		// the user) may have bound a real key to this id since the
		// list. agentd's own pushes are additionally serialized against
		// the sweep by the caller (cmd/workspace-agentd's
		// opencodeCredentialWriteMu); this check covers any other
		// writer down to the re-list → DELETE gap.
		still, verr := c.credentialStillEmptyKey(ctx, e.ID)
		if verr != nil {
			errs = append(errs, verr)
			continue
		}
		if !still {
			continue
		}
		if derr := c.DeleteCredentialV2(ctx, e.ID); derr != nil {
			errs = append(errs, derr)
			continue
		}
		removed = append(removed, e.ID)
		if c.logger != nil {
			c.logger.Info("removed a stale empty-key credential from opencode's store",
				zap.String("credentialID", e.ID),
				zap.String("integrationID", e.IntegrationID),
				zap.Bool("wasActive", e.Active))
		}
	}
	return removed, errors.Join(errs...)
}

// credentialStillEmptyKey re-reads the store and reports whether id is
// still present with an empty key value. Absent → false (nothing to
// delete).
func (c *Client) credentialStillEmptyKey(ctx context.Context, id string) (bool, error) {
	entries, err := c.ListCredentialsV2(ctx)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.ID == id {
			return isEmptyKeyCredential(e.Value), nil
		}
	}
	return false, nil
}
