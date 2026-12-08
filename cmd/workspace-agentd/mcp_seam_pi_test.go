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

	"github.com/stretchr/testify/assert"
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
	t.Helper()
	body := fmt.Sprintf(
		`{"type":"session","id":%q,"timestamp":"2026-12-05T00:00:00Z"}`+"\n"+
			`{"type":"session_info","id":"si1","name":%q}`+"\n"+
			`{"type":"message","id":"m1","parent":null,"timestamp":"2026-12-05T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n"+
			`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-05T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n",
		sid, title, userText, assistantText)
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251205T000000_"+sid+".jsonl", body)
}

func TestMCPSessionList_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinlist1", "Pin List Title", "hello from pin", "pin reply back")

	body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
	require.NoError(t, err, "session_list must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, body, "pinlist1", "the persisted pi session must be listed")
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
	require.NotEmpty(t, res.SessionID, "the harness id must emit (no platform API in tests → the degraded phrase path)")

	// The child booted (pinned to the minted id).
	_, statErr := os.Stat(filepath.Join(fixture, "boot", res.SessionID+".boot"))
	require.NoError(t, statErr, "the bridge must have spawned the fixture child")

	// The background first-prompt DELIVERED: the child's command log
	// records the prompt (bounded wait — the delivery is asynchronous
	// by design, "delivering_in_background").
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", res.SessionID+".cmds")) {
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out, err := mcpCreateSession(ctx, "seam-pin-pw", "the rename carrier prompt", "Before Title", false, "")
	require.NoError(t, err)
	var created struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &created))
	require.NotEmpty(t, created.SessionID)

	// The carrier's persisted file exists once the first prompt lands.
	require.Eventually(t, func() bool {
		matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+created.SessionID+".jsonl"))
		return len(matches) > 0
	}, 10*time.Second, 50*time.Millisecond, "the carrier session must persist before rename")

	out, err = mcpRenameSession(ctx, "seam-pin-pw", created.SessionID, "After Title")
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
var pinKnownInstant = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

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

// TestMCPSessionMetadata_PiHarness_ContextLimitFromCatalog pins the
// tsk-handsome-teapot-supports decoupling END-TO-END on the pi arm:
// the row's model (the model-scan fold off the persisted file) drives
// a ModelInfo catalog lookup, so context_limit renders with ZERO
// token evidence — the pi seam hard-zeroes SessionPromptTokens by
// design (the unknown encoding), and the fill stays unset so
// "unknown usage" stays honest. A switchless row renders neither
// field; a model the catalog lacks, or a zero contextWindow entry,
// leaves the fields unset exactly as before.
func TestMCPSessionMetadata_PiHarness_ContextLimitFromCatalog(t *testing.T) {
	srv, fixture := piSeamFixture(t,
		`PI_FAKE_MODELS_JSON={"models":[`+
			`{"id":"pin-model","provider":"pinprov","contextWindow":2000},`+
			`{"id":"pin-zero","provider":"pinprov","contextWindow":0}]}`)
	piSeamWriteSessionFile(t, fixture, "pinlim1", "Pin Limit Title", "hello from limit", "the limit reply")
	piSeamWriteSessionFile(t, fixture, "pinlim0", "Pin No Model Title", "hello from bare", "the bare reply")
	piSeamWriteSessionFile(t, fixture, "pinlim2", "Pin Absent Model Title", "hello from absent", "the absent reply")
	piSeamWriteSessionFile(t, fixture, "pinlim3", "Pin Zero Window Title", "hello from zero", "the zero reply")
	// The fold's source: one model_change record per switched file
	// (pi's on-disk spelling — provider+modelId flat; the entry's id
	// is the key the scan keys records on).
	persist := filepath.Join(fixture, "persist")
	piFakeAppend(persist, "20251205T000000_pinlim1.jsonl",
		`{"type":"model_change","id":"mc1","provider":"pinprov","modelId":"pin-model"}`)
	piFakeAppend(persist, "20251205T000000_pinlim2.jsonl",
		`{"type":"model_change","id":"mc2","provider":"pinprov","modelId":"pin-absent"}`)
	piFakeAppend(persist, "20251205T000000_pinlim3.jsonl",
		`{"type":"model_change","id":"mc3","provider":"pinprov","modelId":"pin-zero"}`)

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "", "", true, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc struct {
		Sessions []map[string]any `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	byTitle := map[string]map[string]any{}
	for _, s := range doc.Sessions {
		title, _ := s["title"].(string)
		byTitle[title] = s
	}

	// Model + zero tokens (the pi shape, by design): the LIMIT
	// renders from catalog evidence; the FILL and the token count
	// stay unset.
	lim := byTitle["Pin Limit Title"]
	require.NotNil(t, lim, "the switched session must render: %s", out)
	assert.Equal(t, "pinprov/pin-model", lim["model"], "the scan's model fold reaches the row end-to-end")
	assert.Equal(t, float64(2000), lim["context_limit"],
		"the catalog window renders with NO token evidence (the seam's hard-zero)")
	assert.NotContains(t, lim, "context_fill", "hard-zero prompt tokens → no fill (unknown usage stays unknown)")
	assert.NotContains(t, lim, "context_tokens", "the pi unknown-usage encoding omits the count")

	// Switchless row: no model → no catalog lookup → neither field.
	bare := byTitle["Pin No Model Title"]
	require.NotNil(t, bare, "the switchless session must render: %s", out)
	assert.NotContains(t, bare, "model", "no model_change in the file → no model on the row")
	assert.NotContains(t, bare, "context_limit")
	assert.NotContains(t, bare, "context_fill")

	// Catalog miss (ModelInfo answers nil): fields unset exactly as
	// before — the model itself still renders.
	absent := byTitle["Pin Absent Model Title"]
	require.NotNil(t, absent)
	assert.Equal(t, "pinprov/pin-absent", absent["model"])
	assert.NotContains(t, absent, "context_limit", "model absent from the catalog → no limit")
	assert.NotContains(t, absent, "context_fill")

	// Zero contextWindow (ContextLimit <= 0): fields unset.
	zero := byTitle["Pin Zero Window Title"]
	require.NotNil(t, zero)
	assert.Equal(t, "pinprov/pin-zero", zero["model"])
	assert.NotContains(t, zero, "context_limit", "a zero contextWindow is no limit evidence")
	assert.NotContains(t, zero, "context_fill")
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_AgentVersionFromProbe pins the
// tsk-superb-okra-triumphs fallback END-TO-END on the pi arm: the
// file-scan rows never carry a Version, so agent_version renders the
// supervisor's --version probe — the same harnessStatusSnapshot
// statusz reports. The pin installs the source through the same
// shape the sidecar wiring installs (a harnessStatusStore snapshot
// read — the wiring-level pin lives in
// sessionstate_pi_wiring_test.go) and asserts the render consults it
// only because the row's own Version is empty: a real row Version
// always wins (the opencode-side precedence pin in mcp_tools_test.go),
// and a missing probe stays empty (the companion pin below).
func TestMCPSessionMetadata_PiHarness_AgentVersionFromProbe(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinver1", "Pin Version Title", "hello from version", "the version reply")

	// The wiring's own shape: the snapshot the sidecar's poller would
	// have stored (supervisor probe → control socket → store).
	store := &harnessStatusStore{}
	store.store(harnessStatusSnapshot{AgentVersion: "pi 1.7.0-probe"})
	setSeamPiAgentVersion(func() string {
		snap, ok := store.snapshot()
		if !ok {
			return ""
		}
		return snap.AgentVersion
	})
	t.Cleanup(func() { setSeamPiAgentVersion(nil) })

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "", "", true, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc struct {
		AgentVersion string `json:"agent_version"`
		Sessions     []struct {
			Title string `json:"title"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Len(t, doc.Sessions, 1, "the persisted session must render: %s", out)
	assert.Equal(t, "pi 1.7.0-probe", doc.AgentVersion,
		"agent_version must render the supervisor's probe when the row carries no Version")
	_ = srv
}

// TestMCPSessionMetadata_PiHarness_AgentVersionMissingProbeStaysEmpty
// pins the fallback's honesty: no probe reported (none installed, or
// a probe that failed) leaves agent_version EMPTY — unreported, never
// a placeholder ("unknown", "n/a", a build constant, ...). The field
// still renders (the output shape is unchanged) — with an empty
// string value.
func TestMCPSessionMetadata_PiHarness_AgentVersionMissingProbeStaysEmpty(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinver0", "Pin No Probe Title", "hello from no probe", "the no probe reply")

	// No probe installed — and none may leak from an earlier test in
	// this binary (package-level seam state): reset explicitly.
	setSeamPiAgentVersion(nil)
	t.Cleanup(func() { setSeamPiAgentVersion(nil) })

	out, err := mcpSessionMetadata(context.Background(), "seam-pin-pw", "", "", true, false)
	require.NoError(t, err, "session_metadata must round-trip through the pi seam")
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "session_metadata body: %s", out)
	require.Contains(t, doc, "agent_version", "the field must render — empty, not absent")
	assert.Equal(t, "", doc["agent_version"],
		"a missing probe leaves agent_version empty — unreported, never a guess")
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
