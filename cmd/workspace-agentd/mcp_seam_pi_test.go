// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_seam_pi_test.go — the born-red pins for the harness-keyed MCP
// seam client (#2175/#2164 scope 5): session_list, session_read,
// create_session (+ background first-prompt delivery), and
// rename_session round-trip on an AGENTD_HARNESS=pi wiring.
//
// Born-red: against the pre-seam construction
// (opencode.NewLoopbackClient(getAgentAddr()) unconditionally) every
// pin fails — the opencode-shaped routes 404 against the bridge's
// /v1/pi/*-only mux. The pins ride the REAL path: the MCP tool
// function → seamClientWithPassword (the ONE selection point) → the
// pi seam client → the REAL bridge (per-session policy + aggregator)
// → the scripted pi fixture binary (pi_fake_test.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// piSeamFixture stands up the full pi wiring the pins need: the fake
// fixture env, the supervisor with the process-per-session policy, the
// REAL bridge behind Basic auth on a live listener, and the harness
// env + agent addr the selection point reads. Returns the listener
// and the fixture dir (for file-side assertions). extraEnv rides the
// spawn env (the pi fake's per-fixture knobs, e.g.
// PI_FAKE_ANSWER_ON_PROMPT for the workflow agent-node pins).
func piSeamFixture(t *testing.T, extraEnv ...string) (srv *httptest.Server, fixture string) {
	t.Helper()
	withTestLogger(t)
	fixture = t.TempDir()
	cfg := piFakeBaseConfig(t, fixture, extraEnv...)
	// The fake persists under <ts>_<sid>.jsonl in PERSIST_DIR; the
	// bridge lists its cfg.SessionDir — one dir so the file surfaces
	// (persisted-session truth) reach the listing.
	cfg.SessionDir = filepath.Join(fixture, "persist")

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "seam-pin-pw")
	srv = httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	// The any-id script: the fake emits start+settle for every prompt
	// (the minted ids are unknown to the test up front).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	// Same reset as TestMCPSessionList_HappyPath: the default listing
	// path filters the archived set; a stale seeded cache from an
	// earlier test must not bleed in.
	archivedSetCacheMu.Lock()
	archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt = nil, time.Time{}, time.Time{}
	archivedSetCacheMu.Unlock()
	return srv, fixture
}

// piSeamWriteSessionFile writes one persisted pi session (the
// file-driven truth the read/list pins assert against).
func piSeamWriteSessionFile(t *testing.T, fixture, sid, title, userText, assistantText string) {
	piSeamWriteSessionFileModel(t, fixture, sid, title, userText, assistantText, "")
}

// piSeamWriteSessionFileModel is piSeamWriteSessionFile plus an
// optional model_change line — the persisted truth the #2227 metadata
// pins fold (empty model line = a session that never recorded a
// model selection). Real pi chains the message entries UNDER the
// model_change (the recorded artifact's shape — the fold reads the
// branch, so a detached switch line would prove nothing).
func piSeamWriteSessionFileModel(t *testing.T, fixture, sid, title, userText, assistantText, modelLine string) {
	t.Helper()
	m1Parent := "null"
	if modelLine != "" {
		m1Parent = `"pm0"`
	}
	body := fmt.Sprintf(
		`{"type":"session","id":%q,"timestamp":"2026-12-05T00:00:00Z"}`+"\n"+
			`{"type":"session_info","id":"si1","name":%q}`+"\n"+
			`{"type":"message","id":"m1","parentId":`+m1Parent+`,"timestamp":"2026-12-05T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n"+
			`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-05T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n",
		sid, title, userText, assistantText)
	if modelLine != "" {
		body = modelLine + "\n" + body
	}
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251205T000000_"+sid+".jsonl", body)
}

func TestMCPSessionList_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinlist1", "Pin List Title", "hello from pin", "pin reply back")
	withPhrases(t, "pinlist1")

	body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
	require.NoError(t, err, "session_list must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, body, testPhrase("pinlist1"), "the persisted pi session must be listed (by its phrase)")
	require.NotContains(t, body, "pinlist1", "the harness id never reaches the listing")
	require.Contains(t, body, "Pin List Title", "the session_info name must surface as the title")
	_ = srv
}

func TestMCPSessionRead_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinread1", "Pin Read Title", "hello from pin read", "the pin read reply")

	body, err := mcpSessionRead(context.Background(), "seam-pin-pw", "pinread1", 0)
	require.NoError(t, err, "session_read must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, body, "hello from pin read", "the user turn must cross")
	require.Contains(t, body, "the pin read reply", "the assistant turn must cross")
	_ = srv
}

func TestMCPCreateSession_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	regSrv, _ := registerCapturePlatform(t)
	setupPodSessionEnv(t, regSrv)
	store := withShortIDStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out, err := mcpCreateSession(ctx, "seam-pin-pw", "the first prompt text", "Pin Create Title", false, "")
	require.NoError(t, err, "create_session must round-trip through the pi seam (was: opencode 404 at the bridge)")

	var res struct {
		Status    string `json:"status"`
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Equal(t, "created", res.Status)
	require.Equal(t, "coral-mint-tides", res.SessionID, "the registered phrase emits, never the harness id")
	harnessID, ok := store.resolveShortID(res.SessionID)
	require.True(t, ok, "the replica maps the phrase to the minted harness id")

	// The child booted (pinned to the minted id).
	_, statErr := os.Stat(filepath.Join(fixture, "boot", harnessID+".boot"))
	require.NoError(t, statErr, "the bridge must have spawned the fixture child")

	// The background first-prompt DELIVERED: the child's command log
	// records the prompt (bounded wait — the delivery is asynchronous
	// by design, "delivering_in_background").
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", harnessID+".cmds")) {
			if strings.HasPrefix(l, "prompt") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "the first prompt must reach the pinned child")
	_ = srv
}

func TestMCPRenameSession_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	regSrv, _ := registerCapturePlatform(t)
	setupPodSessionEnv(t, regSrv)
	store := withShortIDStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out, err := mcpCreateSession(ctx, "seam-pin-pw", "the rename carrier prompt", "Before Title", false, "")
	require.NoError(t, err)
	var created struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &created))
	require.NotEmpty(t, created.SessionID)
	phrase := created.SessionID
	created.SessionID, _ = store.resolveShortID(phrase)
	require.NotEmpty(t, created.SessionID, "the replica maps the emitted phrase to the harness id")

	// The carrier's persisted file exists once the first prompt lands.
	require.Eventually(t, func() bool {
		matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+created.SessionID+".jsonl"))
		return len(matches) > 0
	}, 10*time.Second, 50*time.Millisecond, "the carrier session must persist before rename")

	out, err = mcpRenameSession(ctx, "seam-pin-pw", phrase, "After Title")
	require.NoError(t, err, "rename_session must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, out, "renamed")
	require.Contains(t, out, "After Title")

	// set_session_name reached the pinned child...
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", created.SessionID+".cmds")) {
			if strings.HasPrefix(l, "set_session_name") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "set_session_name must reach the pinned child")

	// ...and the new name SURFACES in the listing (the session_info
	// entry lands in the persisted file — real-pi behavior).
	require.Eventually(t, func() bool {
		body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
		return err == nil && strings.Contains(body, "After Title")
	}, 10*time.Second, 50*time.Millisecond, "the renamed title must surface in session_list")
	_ = srv
}

// pinKnownInstant is the deterministic file clock the timestamp pins
// read back: chtimes plants it on the persisted file, the bridge's
// listing carries it (mtime, RFC3339Nano), and the seam contract must
// render it in epoch MILLISECONDS — the unit every consumer of
// SessionSummary.Time reads (mcp_tools.go renders created with
// time.UnixMilli). A seconds-scale emit misrenders as 1970 — the pins
// redden on exactly that (review r1: pi-seam-time-unit-seconds).
// Relative to the run (two days back, whole seconds): a fixed calendar
// date aged past the metadata pin's 30-day bound on 2026-12-31 and
// turned the pin red for every branch.
var pinKnownInstant = time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)

// piSeamPlantFileClock chtimes the persisted session file to the known
// instant — the bridge lists mtime and the adapter's ListSessions
// carries it as the session clock, so the pin is deterministic.
func piSeamPlantFileClock(t *testing.T, fixture, sid string) time.Time {
	t.Helper()
	path := filepath.Join(fixture, "persist", "20251205T000000_"+sid+".jsonl")
	require.NoError(t, os.Chtimes(path, pinKnownInstant, pinKnownInstant))
	return pinKnownInstant
}

// TestMCPSessionList_PiHarness_TimeMilliseconds is the magnitude pin
// on SessionList rows: the seam's Time contract is epoch milliseconds
// (the opencode arm passes opencode's V1 fields through verbatim, and
// every consumer decodes with time.UnixMilli) — the pi arm must
// convert its file clock once, at the arm boundary.
func TestMCPSessionList_PiHarness_TimeMilliseconds(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pintime1", "Pin Time Title", "hello from time pin", "time pin reply")
	known := piSeamPlantFileClock(t, fixture, "pintime1")

	body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
	require.NoError(t, err, "session_list must round-trip through the pi seam")
	var rows []struct {
		Time struct {
			Created int64 `json:"created"`
			Updated int64 `json:"updated"`
		} `json:"time"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &rows), "session_list body: %s", body)
	require.Len(t, rows, 1, "the planted session must be the one row: %s", body)
	// The unit pin: ms-scale, never seconds-scale (seconds misread as
	// ms renders 1970 — the r1 finding).
	require.Greater(t, rows[0].Time.Created, int64(1_000_000_000_000),
		"time.created must be epoch milliseconds, not seconds")
	// The exact instant: the planted file clock, converted once.
	require.Equal(t, known.UnixMilli(), rows[0].Time.Created, "created must be the planted instant in ms")
	require.Equal(t, known.UnixMilli(), rows[0].Time.Updated, "updated must be the planted instant in ms")
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_TimestampsMilli pins the consumer
// of the seam's Time contract: session_metadata's created_at must
// decode to the persisted instant (the time.UnixMilli render) and the
// age must track it — a seconds-scale emit renders 1970 and an age of
// ~56 years.
func TestMCPSessionMetadata_PiHarness_TimestampsMilli(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinmeta1", "Pin Meta Title", "hello from meta pin", "meta pin reply")
	known := piSeamPlantFileClock(t, fixture, "pinmeta1")

	// Scope by TITLE (the metadata tool's design-0066 alias path —
	// pi's uuid-hex ids are not id-form for the inline scope
	// resolver; the id-class gap is the recorded residual on the
	// parent epic, not this pin's subject).
	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "Pin Meta Title", "", false, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc struct {
		Sessions []struct {
			CreatedAt string `json:"created_at"`
			Age       string `json:"age"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 1, "the scoped session must render: %s", out)
	created, err := time.Parse(time.RFC3339, doc.Sessions[0].CreatedAt)
	require.NoError(t, err, "created_at must be RFC3339: %q", doc.Sessions[0].CreatedAt)
	require.True(t, created.Equal(known),
		"created_at must decode to the persisted instant %s, got %s (a seconds-scale emit renders 1970)",
		known.Format(time.RFC3339), created.Format(time.RFC3339))
	age, err := time.ParseDuration(doc.Sessions[0].Age)
	require.NoError(t, err, "age must be a duration: %q", doc.Sessions[0].Age)
	require.Less(t, age, 30*24*time.Hour,
		"age must track the persisted instant (~days), never the ~56-year 1970 misread")
	_ = srv
}

// pinImagePayload stands in for the multi-KB base64 blob a pi
// toolResult image block carries: it must NEVER cross the seam
// (review r1: pi-toolresult-image-unstripped).
var pinImagePayload = strings.Repeat("cGluSW1hZ2VCeXRlcw==", 128)

// TestMCPSessionRead_PiHarness_ImageStripped pins the #1307 wire rule
// on the pi arm: a toolResult's image block (mimeType+data keys — the
// pi shape the opencode read-surface stripper cannot see) loses its
// bytes at translate time and gains the omission marker, while the
// sibling text block survives.
func TestMCPSessionRead_PiHarness_ImageStripped(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	body := `{"type":"session","id":"pinimg1","timestamp":"2026-12-05T00:00:00Z"}` + "\n" +
		`{"type":"session_info","id":"si1","name":"Pin Image Title"}` + "\n" +
		`{"type":"message","id":"m1","parent":null,"timestamp":"2026-12-05T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"run the vision probe"}]}}` + "\n" +
		`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-05T00:00:02Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_img1","name":"vision_probe","arguments":{"path":"shot.png"}}]}}` + "\n" +
		`{"type":"message","id":"m3","parentId":"m2","timestamp":"2026-12-05T00:00:03Z","message":{"role":"toolResult","toolCallId":"call_img1","toolName":"vision_probe","content":[{"type":"text","text":"vision probe complete"},{"type":"image","data":"` + pinImagePayload + `","mimeType":"image/png"}]}}` + "\n"
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251205T000000_pinimg1.jsonl", body)

	served, err := mcpSessionRead(context.Background(), "seam-pin-pw", "pinimg1", 0)
	require.NoError(t, err, "session_read must round-trip through the pi seam")
	require.Contains(t, served, "vision probe complete", "the sibling text block must survive the strip")
	require.NotContains(t, served, pinImagePayload, "image BYTES must never cross the seam (#1307)")
	require.Contains(t, served, "imageOmitted", "the stripped block must carry the omission marker")
	_ = srv
}

// pinPiModelLine is the persisted model_change the #2227 metadata pins
// fold: fixture/fixture-model — the pair the fake's catalog answers
// (contextWindow 1000).
const pinPiModelLine = `{"type":"model_change","id":"pm0","parentId":null,"timestamp":"2026-12-05T00:00:00.500Z","provider":"fixture","modelId":"fixture-model"}`

// pinPiSetVersion installs the seam's agent-version source (the
// supervisor --version probe's injection surface — the sidecar wiring
// installs the real one; the pin exercises the seam path with a known
// answer) and resets it on cleanup.
func pinPiSetVersion(t *testing.T, version string) {
	t.Helper()
	setSeamPiAgentVersion(func() string { return version })
	t.Cleanup(func() { setSeamPiAgentVersion(nil) })
}

// TestMCPSessionMetadata_PiHarness_ContextRendered is the #2227
// born-red pin: a pi session's metadata must render model (folded from
// the persisted model_change), context_limit (resolved from the model
// catalog — usage no longer gates the lookup), and agent_version (the
// supervisor probe's answer through the seam's injection). Before the
// fix all three were empty: no fold, the 0-token gate, and an unset
// Version field.
func TestMCPSessionMetadata_PiHarness_ContextRendered(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFileModel(t, fixture, "pinmeta2", "Pin Context Title", "hello from context pin", "context pin reply", pinPiModelLine)
	pinPiSetVersion(t, "pi-pin-1.4.2")

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "Pin Context Title", "", false, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc struct {
		AgentVersion string `json:"agent_version"`
		Sessions     []struct {
			Model        string  `json:"model"`
			ContextLimit float64 `json:"context_limit"`
			ContextFill  float64 `json:"context_fill"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 1, "the scoped session must render: %s", out)
	row := doc.Sessions[0]
	require.Equal(t, "fixture/fixture-model", row.Model,
		"model must fold from the persisted model_change (was: empty — the scan never folded it)")
	require.Equal(t, float64(1000), row.ContextLimit,
		"context_limit must resolve from the catalog whenever the model is known (was: gated on the 0-encoding tokens)")
	require.Empty(t, row.ContextFill, "context_fill stays ABSENT: 0 tokens is the unknown encoding, never a 0%% bar")
	require.Equal(t, "pi-pin-1.4.2", doc.AgentVersion,
		"agent_version must report the supervisor probe's answer (was: sessions[0].Version never set)")
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_NoModelStaysUnknown guards the
// honest-unknown edge: a session that never recorded a model_change
// renders neither model nor limit — the fold must not fabricate a
// selection the file never made.
func TestMCPSessionMetadata_PiHarness_NoModelStaysUnknown(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinmeta3", "Pin No Model Title", "hello from no-model pin", "no-model pin reply")
	pinPiSetVersion(t, "pi-pin-1.4.2")

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "Pin No Model Title", "", false, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc struct {
		Sessions []map[string]any `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 1, "the scoped session must render: %s", out)
	row := doc.Sessions[0]
	require.NotContains(t, row, "model", "no model_change on the branch → no model field, never a guess")
	require.NotContains(t, row, "context_limit", "no model → no limit lookup, never a fabricated window")
	require.NotContains(t, row, "context_fill", "no fill without a limit")
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_CatalogMemoizedOnce pins the cost
// posture #2227's decouple could have broken: the catalog fetch is one
// EPHEMERAL CONTROL-CHILD SPAWN per client instance (per tool
// invocation), NOT one per row — the metadata render of N model-bearing
// sessions must spawn the control child exactly once (the memo), the
// same per-invocation shape the opencode arm's /config/providers GET
// has. Without the memo, N sessions = N spawns per render — the exact
// per-row child cost the 0-encoding exists to avoid.
func TestMCPSessionMetadata_PiHarness_CatalogMemoizedOnce(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFileModel(t, fixture, "pinmemo1", "Pin Memo One", "hello one", "reply one", pinPiModelLine)
	piSeamWriteSessionFileModel(t, fixture, "pinmemo2", "Pin Memo Two", "hello two", "reply two", pinPiModelLine)
	piSeamWriteSessionFileModel(t, fixture, "pinmemo3", "Pin Memo Three", "hello three", "reply three", pinPiModelLine)
	pinPiSetVersion(t, "pi-pin-1.4.2")

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "", "", true, false)
	require.NoError(t, err, "session_metadata (all sessions) must round-trip through the pi seam")
	var doc struct {
		Sessions []struct {
			Model        string  `json:"model"`
			ContextLimit float64 `json:"context_limit"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 3, "all three sessions must render: %s", out)
	for _, row := range doc.Sessions {
		require.Equal(t, "fixture/fixture-model", row.Model)
		require.Equal(t, float64(1000), row.ContextLimit)
	}
	// The control child (no --session-id) logs to _nosession_.cmds: the
	// ONE catalog spawn this render was allowed.
	spawns := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", "_nosession_.cmds")) {
		if l == "get_available_models" {
			spawns++
		}
	}
	require.Equal(t, 1, spawns,
		"one metadata render of 3 model-bearing rows must spawn the control child EXACTLY once (the per-instance memo); got %d", spawns)
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_UncataloguedModelNoPanic pins the
// review-r1 blocker: a persisted model_change naming a model ABSENT
// from the live catalog (a stale .jsonl outliving a config change)
// must render no limit and NO PANIC. The pi arm's ModelInfo answers
// (nil, nil) for an uncataloged pair — the seam contract ("nil when
// absent") — so the metadata caller MUST nil-guard info before
// reading ContextLimit; the pre-fix caller (r1) dereferenced it
// unguarded and one stale row killed the whole all-sessions render.
func TestMCPSessionMetadata_PiHarness_UncataloguedModelNoPanic(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	// The model line names a model the fake's catalog (fixture/
	// fixture-model, contextWindow 1000) does not carry.
	stale := `{"type":"model_change","id":"pm0","parentId":null,"timestamp":"2026-12-05T00:00:00Z","provider":"fixture","modelId":"gone-model"}`
	piSeamWriteSessionFileModel(t, fixture, "pinstale1", "Pin Stale Model Title", "hello from stale pin", "stale pin reply", stale)

	// A panic inside the tool would fail the test via the runtime's
	// panic propagation (mcpSessionMetadata has no recover()); the
	// assertion is the SURVIVAL plus the honest-unknown render.
	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "Pin Stale Model Title", "", false, false)
	require.NoError(t, err, "an uncataloged model must not fail the metadata render")
	var doc struct {
		Sessions []map[string]any `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 1, "the scoped session must render: %s", out)
	row := doc.Sessions[0]
	require.Equal(t, "fixture/gone-model", row["model"],
		"the model still folds from the file (the file is the truth) even when the catalog no longer knows it")
	require.NotContains(t, row, "context_limit",
		"an uncataloged model renders NO limit — (nil,nil) is the not-found contract, never a panic and never a fabricated window")
	require.NotContains(t, row, "context_fill")
	_ = srv
}
