// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// Delivery verification for the outbox ambiguity resolver (#987).
//
// opencode persists the user message BEFORE the turn starts
// (v1.18.10 prompt.ts: createUserMessage runs before the run loop), so
// "a user message with this exact text exists in the transcript at or
// after the send-window start" proves delivery even while the turn is
// still running. Absence is only definitive when the paged scan covered
// the full window (a message older than the window start, or history
// exhausted): newest-N truncation alone proves nothing.
//
// This is opencode-specific knowledge (the persist-first contract) and
// therefore lives behind the adapter seam — platform code (the outbox)
// only sees delivered/definitive/err.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"strconv"
	"time"
)

const (
	// verifyPageSize is the history page size (GET /session/:id/message
	// ?limit=N, newest N ascending).
	verifyPageSize = 500
	// verifyPageBudget bounds pages per verification pass. 40 pages ×
	// 500 = 20k messages — beyond that the scan reports inconclusive
	// (coverage incomplete) rather than guessing.
	verifyPageBudget = 40
	// verifyClockSkew absorbs API-server vs agent-pod clock drift when
	// comparing the message creation time to the send-window start.
	verifyClockSkew = 2 * time.Minute
)

// VerifyDelivery reports whether a user message whose text part equals
// text exactly was persisted in the session transcript at or after
// since (minus a clock-skew margin).
//
// delivered=true is definitive proof the message reached the agent.
// definitive=true with delivered=false proves the message is ABSENT
// (full window coverage) and a re-send cannot duplicate. definitive=
// false means coverage was incomplete — treat as inconclusive and
// recheck later, never re-send. err is a transport failure (also
// inconclusive).

// verifyDeliveryV1Store checks the V1 history store (GET /session/:id/message)
// for the delivered text (#1314: extracted from the flag-dependent dispatch —
// the V1 and V2 stores are queried by their respective adapters).
func (a *Adapter) verifyDeliveryV1StoreResolved(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (bool, bool, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return false, false, err
	}
	return a.verifyDeliveryV1Store(ctx, a.withVerifyClient(c), sessionID, text, since)
}

// VerifyDelivery — the shared adapter's dispatch (#2269): the V1
// walk reads the deleted V1 pagination (the HTML catch-all on a 2.x
// pod — every verification errored); the 2.x arm reads the V2 store
// through the SAME resolved-client + verify-client discipline. The
// V1 arm's wire below the dispatch is byte-identical to the
// pre-port resolve-then-walk (one generation probe at the resolve).
func (a *Adapter) VerifyDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (bool, bool, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return false, false, err
	}
	vc := a.withVerifyClient(c)
	if c.isV2Server(ctx) {
		return a.verifyDeliveryV2Store(ctx, vc, sessionID, text, since)
	}
	return a.verifyDeliveryV1Store(ctx, vc, sessionID, text, since)
}

func (a *Adapter) verifyDeliveryV1Store(ctx context.Context, c *Client, sessionID, text string, since time.Time) (bool, bool, error) {
	floor := since.Add(-verifyClockSkew).UnixMilli()
	cursor := ""
	for page := 0; page < verifyPageBudget; page++ {
		path := "/session/" + sessionID + "/message?limit=" + strconv.Itoa(verifyPageSize)
		if cursor != "" {
			path += "&before=" + url.QueryEscape(cursor)
		}
		resp, err := a.doGet(ctx, c, path)
		if err != nil {
			return false, false, fmt.Errorf("GET %s: %w", path, err)
		}
		if resp.StatusCode >= 400 {
			return false, false, a.httpError("GET "+path, resp)
		}
		var msgs []ocMessage
		if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &msgs); err != nil {
			resp.Body.Close() //nolint:errcheck // best-effort drain
			return false, false, fmt.Errorf("GET %s: decode: %w", path, err)
		}
		resp.Body.Close() //nolint:errcheck // best-effort drain

		oldest := int64(math.MaxInt64)
		for _, m := range msgs {
			if m.Info.Time == nil {
				continue
			}
			created := m.Info.Time.Created
			if created < oldest {
				oldest = created
			}
			if created >= floor && m.Info.Role == "user" && userTextMatches(m, text) {
				return true, true, nil
			}
		}
		next := resp.Header.Get("X-Next-Cursor")
		if next == "" {
			return false, true, nil // history exhausted — absence is proven
		}
		if oldest != math.MaxInt64 && oldest < floor {
			return false, true, nil // scan passed the window start — absence is proven
		}
		cursor = next
	}
	return false, false, nil // page budget exhausted — coverage incomplete
}

// userTextMatches reports whether any text part of m equals text
// exactly. The platform sends prompts as a single text part; exact
// equality keeps the delivered-proof conservative.
func userTextMatches(m ocMessage, text string) bool {
	for _, p := range m.Parts {
		if p.Type == "text" && p.Text == text {
			return true
		}
	}
	return false
}

// verifyDeliveryV2StoreResolved is the explicit-V2-adapter entry
// (AdapterV2's path): resolve, then the paged 2.x store walk.
func (a *Adapter) verifyDeliveryV2StoreResolved(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (bool, bool, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return false, false, err
	}
	return a.verifyDeliveryV2Store(ctx, a.withVerifyClient(c), sessionID, text, since)
}

// verifyDeliveryV2Store is the V2-store branch of VerifyDelivery.
// The 2.x message route is CURSORED (limit ≤ 200 + body cursor), so
// the walk pages newest→older until a page's oldest row predates the
// send window (absence proven), the store is exhausted (absence
// proven), or the page budget runs out (inconclusive — never a
// guess). Same semantics as the V1 walk below; same 20k-message
// coverage (100 pages × 200 — the V1 walk's 40 × 500).
func (a *Adapter) verifyDeliveryV2Store(ctx context.Context, c *Client, sessionID, text string, since time.Time) (bool, bool, error) {
	const pageSize = v2MessagePageLimitMax
	const pageBudget = 100
	floor := since.Add(-verifyClockSkew).UnixMilli()
	cursor := ""
	for page := 0; page < pageBudget; page++ {
		raw, next, err := c.sessionMessagesRawV2(ctx, sessionID, pageSize, cursor)
		if err != nil {
			return false, false, err
		}
		var pageBody struct {
			Data []V2Message `json:"data"`
		}
		if err := json.Unmarshal(raw, &pageBody); err != nil {
			return false, false, fmt.Errorf("GET /api/session/%s/message (2.x verify): decode page: %w", sessionID, err)
		}
		if len(pageBody.Data) == 0 {
			return false, true, nil // store exhausted — absence is proven
		}
		oldest := pageBody.Data[len(pageBody.Data)-1].Time.Created
		for _, m := range pageBody.Data {
			if m.Type == "user" && m.Text == text && m.Time.Created >= floor {
				return true, true, nil
			}
		}
		if oldest < floor {
			return false, true, nil // scan passed the window start — absence is proven
		}
		if next == "" {
			return false, true, nil // store exhausted — absence is proven
		}
		cursor = next
	}
	return false, false, nil // page budget exhausted — coverage incomplete
}
