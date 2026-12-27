// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// tsk-spurious-wagon-types: the live-binary gate for 2.x auto-titles.
// The pinned 2.x binary generates a session title after the first
// exchange ONLY while the session's title is still the default (the
// binary's SessionRunner gates the SessionTitle.generate call on
// `title === undefined || title === "New session - <created ISO>"`).
// The seam's 2.x create used to send {"title": ""} for an untitled
// create, which the binary stores verbatim — an explicit empty title
// that is neither undefined nor the default, so the title agent never
// ran and every top-level session stayed "" forever (the observed
// raw-stone-80 sidebar: all "New chat"). Run against the pinned binary:
//
//	OPENCODE_BINARY=/opencode/usr/local/bin/opencode \
//	  go test -tags integration -run TestV2SessionTitle ./pkg/agent/opencode/

package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// titleMockPort is this file's fixed mock-provider port (the pinned
// binary's outbound fetch fails against ephemeral ports — see
// port_lifecycle_integration_test.go's file doc).
const titleMockPort = 14186

const mockGeneratedTitle = "Mock generated title"

// titleMockProvider answers the title agent's request (its system
// prompt opens "You name conversations") with a fixed title, and every
// other request with plain text. It records whether a title request
// was seen — the evidence that the binary's title leg ran.
type titleMockProvider struct {
	mu          sync.Mutex
	titleAsked  int
	chatAnswers int
}

func (m *titleMockProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "completions") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, _ := io.ReadAll(r.Body)
	isTitle := strings.Contains(string(body), "You name conversations")
	m.mu.Lock()
	if isTitle {
		m.titleAsked++
	} else {
		m.chatAnswers++
	}
	m.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "close")
	text := "MOCK-REPLY-TEXT"
	if isTitle {
		text = mockGeneratedTitle
	}
	chunk := map[string]any{
		"id": "chatcmpl-title", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
		"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "delta": map[string]any{"role": "assistant", "content": text}}},
		"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13},
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", mustJSONBytes(chunk))
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func (m *titleMockProvider) counts() (title, chat int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.titleAsked, m.chatAnswers
}

func startTitleMock(t *testing.T) *titleMockProvider {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", titleMockPort))
	if err != nil {
		t.Skipf("mock port %d unavailable: %v", titleMockPort, err)
	}
	m := &titleMockProvider{}
	srv := &http.Server{Handler: m, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return m
}

// subscribeV2Frames streams the binary's live /api/event data frames
// (raw JSON) until the test ends; it returns once the subscription has
// had time to attach, so frames for work started afterwards are seen.
func subscribeV2Frames(t *testing.T, ctx context.Context, base string) <-chan string {
	t.Helper()
	frames := make(chan string, 1024)
	sseCtx, sseCancel := context.WithCancel(ctx)
	t.Cleanup(sseCancel)
	go func() {
		req, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/api/event", nil)
		req.SetBasicAuth("opencode", "test-password")
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				select {
				case frames <- line[len("data: "):]:
				case <-sseCtx.Done():
					return
				}
			}
		}
	}()
	time.Sleep(500 * time.Millisecond)
	return frames
}

// TestV2SessionTitle_UntitledCreateGetsGeneratedTitle: an UNTITLED
// create through the seam (the interactive "new chat" path — the
// frontend and the session service pass title "") must end up with the
// binary's generated title after the first exchange. RED pre-fix: the
// seam's {"title": ""} body disabled the binary's title leg (no title
// request ever reached the provider; the title stayed "").
func TestV2SessionTitle_UntitledCreateGetsGeneratedTitle(t *testing.T) {
	mock := startTitleMock(t)
	binary := findOrDownloadBinaryV2(t)
	t.Setenv("OPENCODE_BINARY", binary)

	configJSON := fmt.Sprintf(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {
			"mock": {
				"npm": "@ai-sdk/openai-compatible",
				"options": {"apiKey": "test", "baseURL": "http://127.0.0.1:%d/v1"},
				"models": {"mockmodel": {"name": "Mock Model", "limit": {"context": 100000, "output": 4096}}}
			}
		},
		"model": "mock/mockmodel"
	}`, titleMockPort)

	srv := StartIntegrationServer(t, 40975, configJSON)
	// A generous HTTP timeout: the binary's first prompt boots the
	// project's location services before it answers (observed >10s, the
	// client default, on a loaded shared node).
	c := NewClient(srv.IntegrationBaseURL(), "test-password", nil, WithServerGeneration(true),
		WithHTTPClient(&http.Client{Timeout: 60 * time.Second}))
	ctx := context.Background()

	caps, err := c.Capabilities(ctx)
	require.NoError(t, err)
	require.True(t, caps.ServerGenerationV2, "this test requires a 2.x binary")

	frames := subscribeV2Frames(t, ctx, srv.IntegrationBaseURL())

	// The interactive create: no caller-supplied title.
	id, err := c.SessionCreate(ctx, "")
	require.NoError(t, err)

	_, err = c.PromptV2(ctx, id, "debug the 500 errors in production", V2DeliverySteer)
	require.NoError(t, err)

	var title string
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		info, gerr := c.SessionGetV2(ctx, id)
		require.NoError(t, gerr)
		title = info.Title
		if title == mockGeneratedTitle {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	titleAsked, chat := mock.counts()
	require.Equalf(t, mockGeneratedTitle, title,
		"an untitled 2.x session must carry the generated title after its first exchange (title requests seen=%d, chat requests=%d)", titleAsked, chat)
	require.GreaterOrEqual(t, titleAsked, 1, "the binary's title agent must have asked the provider for a title")

	// The platform-sync leg (#2495): the generated title must reach the
	// platform on the LIVE stream — the frame the binary emits for the
	// title change, parsed by the ABI translator, is a session update
	// carrying the title (the usagestream consumer's SessionTitle bridge
	// input). Pins the live 2.5.1 title-event shape, not a spec fixture.
	tr := &ABITranslator{}
	var synced string
	var titleFrames []string
	drain := time.After(10 * time.Second)
sync:
	for {
		select {
		case f := <-frames:
			if !strings.Contains(f, id) || !strings.Contains(f, mockGeneratedTitle) {
				continue
			}
			titleFrames = append(titleFrames, f)
			evt, ok, perr := tr.Parse([]byte(f))
			if perr == nil && ok && evt.GetSession().GetId() == id && evt.GetSession().GetTitle() == mockGeneratedTitle {
				synced = evt.GetSession().GetTitle()
				break sync
			}
		case <-drain:
			break sync
		}
	}
	require.Equalf(t, mockGeneratedTitle, synced,
		"the generated title must ride a live frame the ABI translator maps to a titled session update (title-bearing frames seen: %v)", titleFrames)

	// A caller-supplied title is the user's choice: the binary must NOT
	// overwrite it (the generation gate's other half — a board worker's
	// story title survives its first exchange).
	named, err := c.SessionCreate(ctx, "tsk-alpha Explicit worker title")
	require.NoError(t, err)
	_, err = c.PromptV2(ctx, named, "do the work", V2DeliverySteer)
	require.NoError(t, err)
	time.Sleep(3 * time.Second)
	info, err := c.SessionGetV2(ctx, named)
	require.NoError(t, err)
	require.Equal(t, "tsk-alpha Explicit worker title", info.Title, "an explicit create title must survive the first exchange")
}

// subagentMockProvider drives the pinned binary's REAL subagent tool:
// the parent's first turn (its prompt carries spawnMarker) answers a
// "subagent" tool call; every other request (the child's turn, the
// parent's post-tool continuation, the woken parent) answers plain text.
type subagentMockProvider struct {
	mu       sync.Mutex
	spawned  int
	requests int
}

const (
	spawnMarker      = "SPAWN-A-CHILD-NOW"
	childPromptText  = "CHILD-PROMPT audit the dialogs"
	childDescription = "Audit settings-like dialogs"
)

func (m *subagentMockProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "completions") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	m.mu.Lock()
	m.requests++
	spawn := strings.Contains(body, spawnMarker) && !strings.Contains(body, `"role":"tool"`) &&
		!strings.Contains(body, "You name conversations") && m.spawned == 0
	if spawn {
		m.spawned++
	}
	m.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "close")
	var delta map[string]any
	finish := "stop"
	if spawn {
		args, _ := json.Marshal(map[string]string{"agent": "general", "description": childDescription, "prompt": childPromptText})
		delta = map[string]any{"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"index": 0, "id": "call_subagent_1", "type": "function",
				"function": map[string]any{"name": "subagent", "arguments": string(args)}}}}
		finish = "tool_calls"
	} else {
		delta = map[string]any{"role": "assistant", "content": "MOCK-REPLY-TEXT"}
	}
	chunk := map[string]any{
		"id": "chatcmpl-sub", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
		"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "delta": delta}},
		"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13},
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", mustJSONBytes(chunk))
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// TestV2SessionParent_SubagentChildCarriesParentLink is the live-binary
// pin for the nesting half (review r0 finding parent-link-shape-no-live-
// evidence): a child session spawned by the pinned binary's own subagent
// tool must carry its parent on (a) the GET /api/session row the seam
// maps (SessionInfoV2.ParentID → session.ParentID — the parent backfill
// and agentd session-state source) and (b) the live session.created
// frame as the ABI translator parses it (abiv1.Session.ParentId — the
// usagestream bridge's UpsertParent source). Either half missing renders
// the child as a top-level sidebar row.
func TestV2SessionParent_SubagentChildCarriesParentLink(t *testing.T) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", titleMockPort))
	if err != nil {
		t.Skipf("mock port %d unavailable: %v", titleMockPort, err)
	}
	mock := &subagentMockProvider{}
	msrv := &http.Server{Handler: mock, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = msrv.Serve(ln) }()
	t.Cleanup(func() { _ = msrv.Close() })

	binary := findOrDownloadBinaryV2(t)
	t.Setenv("OPENCODE_BINARY", binary)
	configJSON := fmt.Sprintf(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {
			"mock": {
				"npm": "@ai-sdk/openai-compatible",
				"options": {"apiKey": "test", "baseURL": "http://127.0.0.1:%d/v1"},
				"models": {"mockmodel": {"name": "Mock Model", "limit": {"context": 100000, "output": 4096}, "tool_call": true}}
			}
		},
		"model": "mock/mockmodel"
	}`, titleMockPort)
	srv := StartIntegrationServer(t, 40976, configJSON)
	base := srv.IntegrationBaseURL()
	c := NewClient(base, "test-password", nil, WithServerGeneration(true),
		WithHTTPClient(&http.Client{Timeout: 60 * time.Second}))
	ctx := context.Background()
	caps, err := c.Capabilities(ctx)
	require.NoError(t, err)
	require.True(t, caps.ServerGenerationV2, "this test requires a 2.x binary")

	// Live frames, subscribed before the child exists.
	frames := subscribeV2Frames(t, ctx, base)

	parent, err := c.SessionCreate(ctx, "parent worker")
	require.NoError(t, err)
	_, err = c.PromptV2(ctx, parent, "please "+spawnMarker, V2DeliverySteer)
	require.NoError(t, err)

	// (a) the row: GET /api/session lists the child with parentID, and
	// the seam's row mapping carries it onto session.Session.
	var child *SessionInfoV2
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) && child == nil {
		page, lerr := c.SessionListV2(ctx, "")
		require.NoError(t, lerr)
		rows := page.Sessions
		for i := range rows {
			if rows[i].ID != parent && rows[i].ParentID != "" {
				child = &rows[i]
			}
		}
		if child == nil {
			time.Sleep(300 * time.Millisecond)
		}
	}
	mock.mu.Lock()
	spawned, reqs := mock.spawned, mock.requests
	mock.mu.Unlock()
	require.NotNilf(t, child, "the pinned binary's subagent tool must create a child row with parentID (subagent tool calls answered=%d, provider requests=%d)", spawned, reqs)
	assert.Equal(t, parent, child.ParentID, "the child row's parentID is the spawning session")
	assert.Equal(t, parent, sessionFromInfoV2(child, "ws").ParentID, "the seam's row mapping carries the parent link")

	// (b) the live frame: the child's session.created, parsed by the ABI
	// translator, carries the parent on the ABI session.
	tr := &ABITranslator{}
	var gotParent string
	var seen []string
	drain := time.After(10 * time.Second)
loop:
	for {
		select {
		case f := <-frames:
			if !strings.Contains(f, child.ID) || !strings.Contains(f, "session.created") {
				continue
			}
			seen = append(seen, f)
			evt, ok, perr := tr.Parse([]byte(f))
			if perr == nil && ok && evt.GetSession().GetId() == child.ID {
				gotParent = evt.GetSession().GetParentId()
				break loop
			}
		case <-drain:
			break loop
		}
	}
	require.Equalf(t, parent, gotParent, "the child's live session.created must translate to an ABI session carrying the parent (child created frames seen: %v)", seen)
}
