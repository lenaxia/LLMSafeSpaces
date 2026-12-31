// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_session_mesh_pi_test.go — #2258's born-red pins, the pi leg: the
// session mesh (send_message / subscribe_session) through the REAL
// MCP HTTP surface on REAL pi wiring (the bridge + scripted fixture
// children, the pi seam client, AGENTD_HARNESS=pi). The caller
// identity arrives connection-scoped — the X-LLS-Caller-Session header
// the pi child's MCP client stamps (supervisor env → mcp.json's
// ${ENV} header) — and the choke point derives it into
// lsp_injected_session, so the mesh resolves exactly as it does on
// opencode pods.
//
// Born-red: against the pre-seam tree both pins fail loudly —
// send_message answers 'no origin … the workspace's opencode plugin is
// absent', subscribe_session answers 'no caller identity' — the
// pi-session mesh was empty (issue #2258).

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// piMeshPersistBody joins a persisted session's USER MESSAGE TEXTS
// (JSON-decoded — the sentinel rides INSIDE a JSON string value, so a
// raw byte scan would hunt for escaped quotes), plus the raw lines as
// a fallback for shapes the decoder does not model.
func piMeshPersistBody(t *testing.T, fixture, sid string) string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+sid+".jsonl"))
	require.NotEmpty(t, matches, "session %s must have a persisted file", sid)
	// The prompt lands in a NEW timestamped file (the fake's persist
	// shape), not the seeded one — read EVERY glob match.
	var body strings.Builder
	for _, m := range matches {
		b, err := os.ReadFile(m) //nolint:gosec // test fixture path
		require.NoError(t, err)
		body.Write(b)
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var rec struct {
				Message struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil {
				for _, p := range rec.Message.Content {
					if p.Type == "text" {
						body.WriteString("\n")
						body.WriteString(p.Text)
					}
				}
			}
		}
	}
	return body.String()
}

// TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress: a pi
// session (header-bearing connection) sends to a peer — the delivery
// lands on the peer's child carrying the PI session's return address
// (the sentinel's fromSession), where the pre-fix surface refused with
// 'no origin'.
func TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	_ = srv

	sender := "pinmeshsend1"
	target := "pinmeshtarget1"
	piSeamWriteSessionFile(t, fixture, sender, "Pi Mesh Sender", "sender turn", "sender reply")
	piSeamWriteSessionFile(t, fixture, target, "Pi Mesh Target", "target turn", "target reply")
	withPhrases(t, sender, target)

	result := callMCPEnvelopeWithHeader(t, "seam-pin-pw", "send_message",
		map[string]any{"session_id": testPhrase(target), "message": "hello from a pi session"}, sender)

	isErr, _ := result["isError"].(bool)
	require.False(t, isErr, "send_message must deliver from a pi session (was: 'no origin')")
	var out map[string]any
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &out), "block: %s", blocks[0])
	assert.Equal(t, testPhrase(sender), out["origin"], "the return address is the pi session's phrase")
	assert.NotContains(t, blocks[0], sender, "the harness id never reaches the tool output")
	assert.Equal(t, "injected", out["origin_mode"])

	// The delivery (detached by design) reaches the target's child and
	// its persisted truth carries the pi return address.
	require.Eventually(t, func() bool {
		return strings.Contains(piMeshPersistBody(t, fixture, target), `"fromSession":"`+testPhrase(sender)+`"`)
	}, 20*time.Second, 200*time.Millisecond,
		"the delivered message must carry the pi session's return address")
	require.Eventually(t, func() bool {
		return strings.Contains(piMeshPersistBody(t, fixture, target), "hello from a pi session")
	}, 20*time.Second, 200*time.Millisecond, "the message body must land")
	body := piMeshPersistBody(t, fixture, target)
	assert.Contains(t, body, `"mode":"injected"`, "the sentinel's mode is injected — platform-attested, not self-declared")
}

// TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires: a pi
// session subscribes to a peer through the REAL MCP surface — the
// watch edge arms (list_subscriptions, on the same header-derived
// identity, shows it) and the wake FIRES when the watched session's
// turn ends: the settle notification delivers into the subscriber's
// thread (a prompt on its child). Pre-fix: 'no caller identity', no
// edge, no wake.
func TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)

	watched := "pinmeshwatched1"
	subscriber := "pinmeshsub1"
	piAuthSessionFile(t, fixture, watched)
	piAuthSessionFile(t, fixture, subscriber)
	piAuthEntriesFor(t, fixture, subscriber, "Hi", "wake subscriber reply")
	withPhrases(t, watched, subscriber)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	notifier, _ := wireSidecarNotifierBus(ctx, &wg, authority, os.Getenv, "pi-auth-pin-pw", log)
	require.NotNil(t, notifier)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	// The subscribe itself, through the real MCP HTTP surface, with the
	// pi caller's connection-scoped identity.
	sub := callMCPEnvelopeWithHeader(t, "pi-auth-pin-pw", "subscribe_session",
		map[string]any{"session_id": testPhrase(watched)}, subscriber)
	isErr, _ := sub["isError"].(bool)
	require.False(t, isErr, "subscribe must arm from a pi session (was: 'no caller identity')")
	var subOut map[string]any
	blocks := envelopeTextBlocks(t, sub)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &subOut), "block: %s", blocks[0])
	assert.Equal(t, "subscribed", subOut["status"])
	assert.Equal(t, testPhrase(watched), subOut["session_id"])

	// The edge is listed under the SAME header-derived identity (no
	// session_id argument: the caller's own outbound edges).
	listed := callMCPEnvelopeWithHeader(t, "pi-auth-pin-pw", "list_subscriptions",
		map[string]any{}, subscriber)
	isErr, _ = listed["isError"].(bool)
	require.False(t, isErr)
	var listOut struct {
		Count         int `json:"count"`
		Subscriptions []struct {
			SessionID string   `json:"session_id"`
			Events    []string `json:"events"`
		} `json:"subscriptions"`
	}
	lblocks := envelopeTextBlocks(t, listed)
	require.NotEmpty(t, lblocks)
	require.NoError(t, json.Unmarshal([]byte(lblocks[0]), &listOut), "block: %s", lblocks[0])
	require.Equal(t, 1, listOut.Count, "the watch edge must be armed (list_subscriptions shows it)")
	require.Equal(t, testPhrase(watched), listOut.Subscriptions[0].SessionID)

	// Run's stream subscription must be armed BEFORE the turn (the
	// production shape: the notifier boots long before any turn).
	require.Eventually(t, func() bool { return authority.Metrics().Subscribers >= 1 },
		10*time.Second, 50*time.Millisecond, "the notifier's Run must arm its stream subscription")

	// The watched session's turn ends (busy → settled through the REAL
	// fold path) — the wake must fire into the subscriber's thread.
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_start"}`), watched))
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_settled"}`), watched))

	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", subscriber+".cmds")) {
			if strings.HasPrefix(l, "prompt") {
				return true
			}
		}
		return false
	}, 25*time.Second, 100*time.Millisecond,
		"the settle notification must deliver to the pi subscriber's session (the wake fires)")
}

// --- the supply side: the supervisor env + the mcp.json header -------

// TestPiSessionMesh_SubscribeBoardArmsWatchEdge: design 0076 §9's
// identity posture from a pi-shaped header-bearing connection — a pi
// session calls subscribe_board through the REAL MCP surface and the
// edge arms: the wire carries the caller's RESOLVED pi session id as
// the subscriber (stamped by boardManagerPost, never self-declared)
// with the story→task wire mapping, and the extended list_subscriptions
// (the same header-derived identity) answers its board section. The
// automation seam env points at a fake platform API — the pod SA
// token leg the agentd speaks. Pre-#2258 this answered 'no caller
// identity' and no edge armed.
func TestPiSessionMesh_SubscribeBoardArmsWatchEdge(t *testing.T) {
	_, _, fixture, _ := piAuthorityFixture(t)
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)

	subscriber := "pinmeshboardsub1"
	piAuthSessionFile(t, fixture, subscriber)

	// The automation seam env: the fake platform API the agentd's
	// board-subscription wire leg speaks (pod SA token + workspace).
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	sub := callMCPEnvelopeWithHeader(t, "pi-auth-pin-pw", "subscribe_board",
		map[string]any{"entity": "story", "entityId": "tsk-amber-falcon-glides"}, subscriber)
	isErr, _ := sub["isError"].(bool)
	require.False(t, isErr, "subscribe_board must arm from a pi session (was: 'no caller identity')")
	var subOut map[string]any
	blocks := envelopeTextBlocks(t, sub)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &subOut), "block: %s", blocks[0])
	assert.Equal(t, "subscribed", subOut["status"])

	// The wire: the pi session's resolved id is the subscriber, the
	// story spelling mapped onto the wire enum, the workspace stamped.
	hits := api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions")
	require.Len(t, hits, 1, "exactly one subscribe wire call")
	var wire map[string]any
	require.NoError(t, json.Unmarshal([]byte(hits[0].Body), &wire), "wire body: %s", hits[0].Body)
	assert.Equal(t, "task", wire["entity"], "the story spelling maps to the wire enum")
	assert.Equal(t, "tsk-amber-falcon-glides", wire["entityId"])
	assert.Equal(t, subscriber, wire["sessionId"], "the RESOLVED pi session id is the subscriber on the wire")
	assert.Equal(t, "ws-1", wire["workspaceID"])

	// The extended listing, on the same header-derived identity: the
	// board section answers (the merged view a pi session sees).
	listed := callMCPEnvelopeWithHeader(t, "pi-auth-pin-pw", "list_subscriptions",
		map[string]any{}, subscriber)
	isErr, _ = listed["isError"].(bool)
	require.False(t, isErr, "list_subscriptions must answer the merged view for a pi session")
	lblocks := envelopeTextBlocks(t, listed)
	require.NotEmpty(t, lblocks)
	var listOut struct {
		Board []struct {
			Entity   string   `json:"entity"`
			EntityID string   `json:"entity_id"`
			Events   []string `json:"events"`
		} `json:"board"`
	}
	require.NoError(t, json.Unmarshal([]byte(lblocks[0]), &listOut), "block: %s", lblocks[0])
	require.Len(t, listOut.Board, 1, "the board section carries the armed edge")
	assert.Equal(t, "task", listOut.Board[0].Entity)
	assert.Equal(t, "tsk-amber-falcon-glides", listOut.Board[0].EntityID)
	// The ONE board consult addressed the pi subscriber on the query.
	ghits := api.hitsOf(http.MethodGet, "/internal/v1/automation/board/subscriptions")
	require.Len(t, ghits, 1)
	assert.Contains(t, ghits[0].Query, "sessionId="+subscriber)
}

// lastEnvPair returns the LAST occurrence of one KEY=VALUE pair in an
// env list (bun/Node last-wins semantics — the consumer the pi child
// actually is).
func lastEnvPair(env []string, key string) string {
	last := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			last = kv
		}
	}
	return last
}

// TestPiChildCmd_CallerSessionEnv pins the identity SUPPLY: every pi
// child carries its session id in LLMSAFESPACES_CALLER_SESSION (the
// env mcp.json's X-LLS-Caller-Session header expands per child), the
// no-session shapes carry the non-empty UNATTRIBUTED placeholder (pi
// refuses to resolve an unset/empty header env — the whole MCP server
// would fail for that child), and a fixture/user copy of the key can
// never win (platform parent-block ordering).
func TestPiChildCmd_CallerSessionEnv(t *testing.T) {
	base := piSpawnConfig{Binary: "/bin/true", SessionDir: "dir", AgentDir: "agentdir"}

	// Per-session child: its own session id.
	perSession := base
	perSession.SessionID = "pinmeshenv1"
	cmd := piChildCmd(perSession)
	assert.Equal(t, piCallerSessionEnv+"=pinmeshenv1", lastEnvPair(cmd.Env, piCallerSessionEnv),
		"a per-session child names its own session")

	// No-session shapes (the ephemeral control child, the
	// single-process policy's shared child): the placeholder.
	noSession := base
	noSession.Ephemeral = true
	cmd = piChildCmd(noSession)
	assert.Equal(t, piCallerSessionEnv+"="+piCallerSessionUnattributed,
		lastEnvPair(cmd.Env, piCallerSessionEnv),
		"a child with no single session identity carries the non-empty placeholder (never an unset env)")

	// Parent-wins: a fixture/user-supplied copy loses to the platform
	// pair (the envProvider's own parent-wins rule sees the same
	// ordering — platform vars are not user-overridable).
	forged := base
	forged.SessionID = "pinmeshenv2"
	forged.Env = []string{piCallerSessionEnv + "=forged-by-user"}
	cmd = piChildCmd(forged)
	assert.Equal(t, piCallerSessionEnv+"=pinmeshenv2", lastEnvPair(cmd.Env, piCallerSessionEnv),
		"the platform pair wins over a fixture/user copy")
}

// TestPlatformMCPPentry_CallerSessionHeader pins the pi mcp.json
// supply: the platform MCP entry renders the connection-scoped
// identity header as pi's ${ENV} expansion form (the supervisor seeds
// the env per child — piChildCmd's pin above), the Authorization pair
// rides unchanged, and the empty-password posture (#847) stamps NO
// entry at all.
func TestPlatformMCPPentry_CallerSessionHeader(t *testing.T) {
	entry, ok := platformAgentMCPServerEntry("pinmesh-pw")
	require.True(t, ok, "a password-bearing pod pins the entry")
	require.Equal(t, 660_000, entry.TimeoutMs,
		"the entry carries the long-verb ceiling (compact's 10m budget + margin) — delete it and every long verb times out at the caller's 60s default (the production field, not a test literal)")
	require.Equal(t, "${"+piCallerSessionEnv+"}", entry.Headers[mcpCallerSessionHeader],
		"the header rides pi's env expansion (resolved per child at connect time)")
	require.Equal(t, "Basic "+basicAuth("pinmesh-pw"), entry.Headers["Authorization"],
		"the credential pair is unchanged")

	// The rendered mcp.json carries the header verbatim — the
	// ${LLMSAFESPACES_CALLER_SESSION} spelling survives the render
	// (expansion is the child's, never the writer's).
	dir := t.TempDir()
	w := pi.NewConfigWriter(dir, pi.WithPlatformMCPEntry(entry))
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	raw, rerr := os.ReadFile(filepath.Join(dir, "mcp.json")) //nolint:gosec // test fixture path
	require.NoError(t, rerr)
	assert.Contains(t, string(raw), `"`+mcpCallerSessionHeader+`": "${`+piCallerSessionEnv+`}"`,
		"the rendered mcp.json carries the env-expansion header verbatim (the ${...} spelling survives the render)")

	// #847 parity: no password, no entry (never an
	// enabled-but-unauthenticated one).
	_, ok = platformAgentMCPServerEntry("")
	assert.False(t, ok)
}
