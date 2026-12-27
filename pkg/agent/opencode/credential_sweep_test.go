// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// fakeCredentialStoreV2 is a minimal opencode 2.x credential store:
// GET /api/credential lists, DELETE /api/credential/{id} removes (404
// when absent). deleteStatus forces a status for one id's DELETE.
type fakeCredentialStoreV2 struct {
	mu           sync.Mutex
	entries      map[string]CredentialEntryV2
	order        []string
	deleteStatus map[string]int
	deletes      []string
	listStatus   int
	listBody     string
	lists        int
	afterList    func(n int) // called (under the lock) after list n is served
}

func newFakeCredentialStoreV2(entries ...CredentialEntryV2) *fakeCredentialStoreV2 {
	f := &fakeCredentialStoreV2{entries: map[string]CredentialEntryV2{}, deleteStatus: map[string]int{}}
	for _, e := range entries {
		f.entries[e.ID] = e
		f.order = append(f.order, e.ID)
	}
	return f
}

func (f *fakeCredentialStoreV2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := r.BasicAuth(); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/credential":
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			return
		}
		if f.listBody != "" {
			_, _ = w.Write([]byte(f.listBody))
			return
		}
		data := []CredentialEntryV2{}
		for _, id := range f.order {
			if e, ok := f.entries[id]; ok {
				data = append(data, e)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		f.lists++
		if f.afterList != nil {
			f.afterList(f.lists)
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/credential/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/credential/")
		f.deletes = append(f.deletes, id)
		if code, ok := f.deleteStatus[id]; ok {
			w.WriteHeader(code)
			return
		}
		if _, ok := f.entries[id]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.entries, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeCredentialStoreV2) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.entries))
	for id := range f.entries {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func credEntry(id, value string) CredentialEntryV2 {
	return CredentialEntryV2{ID: id, IntegrationID: id, Label: id, Active: true, Value: json.RawMessage(value)}
}

// TestRemoveEmptyKeyCredentials_RemovesStaleBedrockKeepsRealKeys is the
// live 091fa3f6 shape: an active amazon-bedrock key credential with an
// empty key survives a restart. It is removed; a real key, an oauth
// credential and a key-arm value missing the key field all survive.
func TestRemoveEmptyKeyCredentials_RemovesStaleBedrockKeepsRealKeys(t *testing.T) {
	store := newFakeCredentialStoreV2(
		credEntry("amazon-bedrock", `{"type":"key","key":""}`),
		credEntry("openai", `{"type":"key","key":"sk-live"}`),
		credEntry("whitespace", `{"type":"key","key":" "}`),
		credEntry("anthropic", `{"type":"oauth","methodID":"m","refresh":"r","access":"a","expires":1}`),
		credEntry("nokey", `{"type":"key"}`),
		credEntry("custom", `{"type":"key","key":"","metadata":{"baseURL":"https://x.example/v1"}}`),
	)
	srv := httptest.NewServer(store)
	defer srv.Close()

	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"amazon-bedrock", "custom"}, removed)
	assert.Equal(t, []string{"anthropic", "nokey", "openai", "whitespace"}, store.ids(),
		"only exact empty-key key credentials are deleted; a non-empty key is never touched")
	assert.ElementsMatch(t, []string{"amazon-bedrock", "custom"}, store.deletes,
		"no DELETE may target a credential that has a non-empty key")
}

// A 404 on delete (the credential vanished between list and delete)
// counts as success.
func TestRemoveEmptyKeyCredentials_DeleteNotFoundIsSuccess(t *testing.T) {
	store := newFakeCredentialStoreV2(credEntry("amazon-bedrock", `{"type":"key","key":""}`))
	store.deleteStatus["amazon-bedrock"] = http.StatusNotFound
	srv := httptest.NewServer(store)
	defer srv.Close()

	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"amazon-bedrock"}, removed)
}

// A delete failure is returned, but every other matching entry is
// still attempted.
func TestRemoveEmptyKeyCredentials_DeleteFailureContinues(t *testing.T) {
	store := newFakeCredentialStoreV2(
		credEntry("amazon-bedrock", `{"type":"key","key":""}`),
		credEntry("other", `{"type":"key","key":""}`),
	)
	store.deleteStatus["amazon-bedrock"] = http.StatusInternalServerError
	srv := httptest.NewServer(store)
	defer srv.Close()

	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Equal(t, []string{"other"}, removed)
}

// A list that does not decode (the 1.x HTML catch-all) or errors is
// never treated as an empty store, and deletes nothing.
func TestRemoveEmptyKeyCredentials_ListFailureDeletesNothing(t *testing.T) {
	for name, set := range map[string]func(*fakeCredentialStoreV2){
		"html":   func(f *fakeCredentialStoreV2) { f.listBody = "<!doctype html><html></html>" },
		"503":    func(f *fakeCredentialStoreV2) { f.listStatus = http.StatusServiceUnavailable },
		"nodata": func(f *fakeCredentialStoreV2) { f.listBody = `{}` },
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeCredentialStoreV2(credEntry("amazon-bedrock", `{"type":"key","key":""}`))
			set(store)
			srv := httptest.NewServer(store)
			defer srv.Close()
			c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
			removed, err := c.RemoveEmptyKeyCredentials(context.Background())
			require.Error(t, err)
			assert.Empty(t, removed)
			assert.Empty(t, store.deletes)
		})
	}
}

// An id that would need path escaping is never sent raw.
func TestRemoveEmptyKeyCredentials_UnsafeIDSkipped(t *testing.T) {
	store := newFakeCredentialStoreV2(credEntry("a/b", `{"type":"key","key":""}`))
	srv := httptest.NewServer(store)
	defer srv.Close()
	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.Error(t, err)
	assert.Empty(t, removed)
	assert.Empty(t, store.deletes)
}

// The 1.x arm has no credential list or delete verb: no wire traffic.
func TestRemoveEmptyKeyCredentials_V1IsNoOp(t *testing.T) {
	store := newFakeCredentialStoreV2(credEntry("amazon-bedrock", `{"type":"key","key":""}`))
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		store.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t)) // unpinned = V1
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.NoError(t, err)
	assert.Empty(t, removed)
	assert.Zero(t, hits)
}

func TestIsEmptyKeyCredential(t *testing.T) {
	for value, want := range map[string]bool{
		`{"type":"key","key":""}`:      true,
		`{"type":"key","key":"x"}`:     false,
		`{"type":"key","key":" "}`:     false,
		`{"type":"key"}`:               false,
		`{"type":"key","key":null}`:    false,
		`{"type":"oauth","access":""}`: false,
		`{"type":"external"}`:          false,
		`"key"`:                        false,
		``:                             false,
	} {
		assert.Equal(t, want, isEmptyKeyCredential(json.RawMessage(value)), value)
	}
}

// A writer binds a real key to the id after the sweep's first list:
// the re-verify sees it and no DELETE lands.
func TestRemoveEmptyKeyCredentials_ConcurrentPushNotClobbered(t *testing.T) {
	store := newFakeCredentialStoreV2(credEntry("amazon-bedrock", `{"type":"key","key":""}`))
	store.afterList = func(n int) {
		if n == 1 {
			store.entries["amazon-bedrock"] = credEntry("amazon-bedrock", `{"type":"key","key":"sk-fresh"}`)
		}
	}
	srv := httptest.NewServer(store)
	defer srv.Close()
	c := NewClient(srv.URL, "pw", zaptest.NewLogger(t), WithServerGeneration(true))
	removed, err := c.RemoveEmptyKeyCredentials(context.Background())
	require.NoError(t, err)
	assert.Empty(t, removed)
	assert.Empty(t, store.deletes, "a credential that gained a real key after the list must not be deleted")
	assert.Equal(t, []string{"amazon-bedrock"}, store.ids())
}
