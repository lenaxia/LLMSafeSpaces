// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/agentpush"
	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

type fakeWorkspaces struct {
	mu       sync.Mutex
	active   []WorkspaceRef
	lists    int
	gets     int
	listErr  error
	getCalls []string
}

func (f *fakeWorkspaces) ListActive(context.Context) ([]WorkspaceRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return append([]WorkspaceRef(nil), f.active...), f.listErr
}

func (f *fakeWorkspaces) GetActive(_ context.Context, id string) (WorkspaceRef, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	f.getCalls = append(f.getCalls, id)
	for _, ws := range f.active {
		if ws.WorkspaceID == id {
			return ws, true, nil
		}
	}
	return WorkspaceRef{}, false, nil
}

type notifyCall struct{ user, ws string }

type fakePods struct {
	mu    sync.Mutex
	calls []notifyCall
	err   error
}

func (f *fakePods) Notify(_ context.Context, user, ws string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, notifyCall{user, ws})
	return f.err
}

func (f *fakePods) workspaces() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.ws)
	}
	sort.Strings(out)
	return out
}

func fleet() *fakeWorkspaces {
	return &fakeWorkspaces{active: []WorkspaceRef{
		{WorkspaceID: "w-alice-1", OwnerUserID: "alice", OrgID: ""},
		{WorkspaceID: "w-alice-2", OwnerUserID: "alice", OrgID: "acme"},
		{WorkspaceID: "w-bob", OwnerUserID: "bob", OrgID: "acme"},
		{WorkspaceID: "w-carol", OwnerUserID: "carol", OrgID: "globex"},
	}}
}

func TestFanOut_ScopeResolution(t *testing.T) {
	cases := []struct {
		name  string
		scope configplane.Scope
		want  []string
	}{
		{"all", configplane.All(), []string{"w-alice-1", "w-alice-2", "w-bob", "w-carol"}},
		{"user", configplane.User("alice"), []string{"w-alice-1", "w-alice-2"}},
		{"org", configplane.Org("acme"), []string{"w-alice-2", "w-bob"}},
		{"workspace", configplane.Workspace("w-bob"), []string{"w-bob"}},
		{"workspace not active", configplane.Workspace("w-suspended"), []string{}},
		{"workspaces", configplane.Workspaces("w-carol", "w-alice-1", "w-carol", "w-gone"), []string{"w-alice-1", "w-carol"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := fleet()
			pods := &fakePods{}
			NewFanOut(ws, pods, nil, nil).Process(context.Background(), tc.scope)
			assert.Equal(t, tc.want, append([]string{}, pods.workspaces()...))
			for _, c := range pods.calls {
				assert.NotEmpty(t, c.user, "the pod is notified as its OWNER (the pod resolver's ownership check)")
			}
		})
	}
}

func TestFanOut_WorkspaceScopeDoesNotListTheFleet(t *testing.T) {
	ws := fleet()
	NewFanOut(ws, &fakePods{}, nil, nil).Process(context.Background(), configplane.Workspace("w-bob"))
	assert.Equal(t, 0, ws.lists)
	assert.Equal(t, 1, ws.gets)
}

func TestFanOut_BuildsManifestBeforeNotify(t *testing.T) {
	ws := fleet()
	pods := &fakePods{}
	st := &fakeSettings{vals: map[string][]string{allowKey: {"/tmp/*"}}}
	store := NewMemStore()
	fo := NewFanOut(ws, pods, NewBuilder(store, 0, AllowDirSource{Settings: st}), nil)

	fo.Process(context.Background(), configplane.All())
	for _, w := range ws.active {
		m, err := store.Load(context.Background(), w.WorkspaceID)
		require.NoError(t, err)
		require.NotNil(t, m, w.WorkspaceID)
		assert.Equal(t, uint64(1), m.Rev)
	}

	// The admin edits allowedExternalDirectories; the setting writer's one
	// Changed(All) advances every Active workspace's manifest rev.
	st.set(allowKey, "/tmp/*", "/scratch/*")
	fo.Process(context.Background(), configplane.All())
	for _, w := range ws.active {
		m, _ := store.Load(context.Background(), w.WorkspaceID)
		assert.Equal(t, uint64(2), m.Rev, w.WorkspaceID)
	}
	assert.Len(t, pods.calls, 8)
}

// Failures never propagate: a failing build still notifies (the pod
// pull re-derives), a failing notify is dropped, a failing list skips.
func TestFanOut_FailuresAreDropped(t *testing.T) {
	ws := fleet()
	pods := &fakePods{err: errors.New("no pod")}
	st := &fakeSettings{err: errors.New("settings down")}
	fo := NewFanOut(ws, pods, NewBuilder(NewMemStore(), 0, AllowDirSource{Settings: st}), nil)
	fo.Process(context.Background(), configplane.User("alice"))
	assert.Len(t, pods.calls, 2)

	ws.listErr = errors.New("apiserver down")
	pods.calls = nil
	fo.Process(context.Background(), configplane.All())
	assert.Empty(t, pods.calls)
}

func TestFanOut_ChangedIsAsyncAndCoalesced(t *testing.T) {
	ws := fleet()
	pods := &fakePods{}
	fo := NewFanOut(ws, pods, nil, nil)

	// Queued before the worker runs: three writes to one scope, one to
	// another, an invalid one dropped.
	fo.Changed(context.Background(), configplane.Workspace("w-bob"))
	fo.Changed(context.Background(), configplane.Workspace("w-bob"))
	fo.Changed(context.Background(), configplane.Workspace("w-bob"))
	fo.Changed(context.Background(), configplane.Workspace("w-carol"))
	fo.Changed(context.Background(), configplane.Workspace(""))
	assert.Empty(t, pods.calls, "Changed must not deliver inline")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fo.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return len(pods.workspaces()) == 2 }, 2*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, []string{"w-bob", "w-carol"}, pods.workspaces(), "pending duplicates coalesce into one pass")
	cancel()
	<-done
}

// TestFanOut_WorkspaceNotifyIsOneEmptyResync carries the US-70.3 flip
// pin that used to live on the bindings handler: one Changed for a
// workspace dispatches exactly ONE empty, authenticated POST to the
// pod's /v1/resync-secrets (no batch body — the pod re-pulls through
// the conditional bootstrap path).
func TestFanOut_WorkspaceNotifyIsOneEmptyResync(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:4097")
	if err != nil {
		t.Skip("port 4097 not available for test agentd mock")
	}
	type call struct {
		path, auth string
		bodyLen    int
	}
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, call{r.URL.Path, r.Header.Get("Authorization"), len(body)})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"status":"applied","appliedRev":"2:a:b","restarted":false}`))
	}))
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)

	pusher := agentpush.New(
		agentpush.WithPodIPResolver(staticPodIP("127.0.0.1")),
		agentpush.WithPasswordProvider(staticPassword("pw")),
	)
	pods := podNotifyFunc(func(ctx context.Context, user, ws string) error {
		_, err := pusher.Notify(ctx, user, ws)
		return err
	})
	NewFanOut(fleet(), pods, nil, nil).Process(context.Background(), configplane.Workspace("w-bob"))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, calls, 1, "one Changed(workspace) = exactly one notify")
	assert.Equal(t, "/v1/resync-secrets", calls[0].path)
	assert.Equal(t, 0, calls[0].bodyLen, "the notify must carry NO batch body")
	assert.Contains(t, calls[0].auth, "Basic ")
}

type staticPodIP string

func (s staticPodIP) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(s), nil
}

type staticPassword string

func (s staticPassword) WorkspacePassword(context.Context, string) (string, error) {
	return string(s), nil
}

type podNotifyFunc func(ctx context.Context, user, ws string) error

func (f podNotifyFunc) Notify(ctx context.Context, user, ws string) error { return f(ctx, user, ws) }
