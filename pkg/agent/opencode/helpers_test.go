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

// v2InfoBody is the live-observed opencode 2.x GET /api/info answer —
// the body the resolve seam's generation gate (generation.go) accepts.
const v2InfoBody = `{"version":"2.4.5"}`

// isV2InfoProbe reports whether r is the generation gate's /api/info
// read.
func isV2InfoProbe(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/api/info"
}

// writeV2Info answers the generation probe as opencode 2.x.
func writeV2Info(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(v2InfoBody))
}

// withV2Info wraps a fake opencode handler so GET /api/info answers as
// opencode 2.x (the resolve seam refuses anything else); every other
// request reaches next untouched.
func withV2Info(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isV2InfoProbe(r) {
			writeV2Info(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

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
