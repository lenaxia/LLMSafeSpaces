// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"net/http"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

const testPassword = "test-pw"

func requireAuth(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, ok := r.BasicAuth()
		if !ok || user != agentd.AuthUsername || pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// v2StoreReader reads history from the V2 store on a freshly resolved
// client, whatever generation the pod answers — the store-explicit
// read the history rows pin (the V2 arm of GetHistory/GetHistoryPage).
type v2StoreReader struct{ *Adapter }

func newV2StoreReader(a *Adapter) v2StoreReader { return v2StoreReader{a} }

func (r v2StoreReader) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	return r.GetHistoryPage(ctx, userID, workspaceID, sessionID, 0)
}

func (r v2StoreReader) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	c, err := r.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return r.historyFromV2Store(ctx, c, workspaceID, sessionID, limit)
}
