// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_pi_wiring_test.go — the born-red pins for #2165/#2164
// scope 1 (the chat blocker): the pi session-state authority + delivery
// ledger. Every pin rides the REAL path — the pi authority's seams over
// the REAL bridge + the scripted pi fixture binary (pi_fake_test.go) —
// exactly the wiring a pi pod's sidecar boots.
//
// Born-red against the pre-#2165 wiring (sidecar_mode.go's pi branch
// constructed NO authority — "nil-safe by design"):
//
//   - Deliver 404'd at /llmsafespaces.abi.v1.HarnessABIService/Deliver
//     (the outbox terminus — a pi workspace's first message sat pending
//     forever): the mount + ledger pins redden as 404/no-row.
//   - The usage stream died "unimplemented: HTTP status 404" every ~2s:
//     the Events-op pin redds as the connect error.
//   - The interrupter POSTed opencode's /session/:id/abort at the
//     bridge (404 — the interrupt silently never landed): the [Am. 2a]
//     pin redds as the aborted-commands-absent shape.
//   - The 0071 subscription surface had no wake source (nil authority
//     → Run returns immediately): the [Am. 2b] pin redds as the
//     undelivered notification.
//   - The presence fold derived rows from the harness-status store (a
//     second view of the same records): the [Am. 2c] pin redds because
//     the poller-store path publishes nothing without a poll snapshot.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// piAuthorityFixture is the pi-authority twin of piSeamFixture: the
// REAL bridge behind Basic auth over the scripted pi fixture, the
// harness env + agent addr the selection points read, a fresh
// platform/ dir (the durable cursor + WAL ledger), the pi seam +
// authority, and the event pump running. Returns the authority, the
// seam, and the fixture dir (file-side assertions).
func piAuthorityFixture(t *testing.T) (authority *sessionstate.Authority, seam *piAuthoritySeam, fixture string, capture *piBridgeCapture) {
	t.Helper()
	withTestLogger(t)
	fixture = t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-auth-pin-pw")
	bridgeCap := piAuthCaptureBridge(b.handler())
	srv := httptest.NewServer(bridgeCap)
	t.Cleanup(srv.Close)

	// The any-id script: the fake emits start+settle for every prompt
	// (the settle-gated admission needs it).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	// The durable authority state (cursor + ledger) under a fresh dir.
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))

	// The PRODUCTION construction path (sidecar_mode.go's pi branch
	// calls this exact function — the mount, the interrupter re-point,
	// the degraded gate, and the pump all ride it): the pins exercise
	// what a pi pod's sidecar actually boots.
	poller := newHarnessStatusPoller("127.0.0.1:1", time.Hour) // no live control socket: the busy map reads empty
	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	var pumpWg sync.WaitGroup
	t.Cleanup(func() {
		pumpCancel()
		pumpWg.Wait()
	})
	wireDeps := serverDeps{}
	authority, seam = wirePiSidecarAuthority(pumpCtx, &pumpWg, &wireDeps, "pi-auth-pin-pw", "pin-control-pw", poller)
	require.NotNil(t, authority, "the pi authority must construct (the production wiring)")
	require.NotNil(t, wireDeps.stateAuthority, "the wiring must mount the authority into the deps (the mount's precondition)")
	require.NotNil(t, seam, "the wiring returns the seam it built over")
	t.Cleanup(func() { _ = authority.Close() })
	return authority, seam, fixture, bridgeCap
}

// piAuthSawRequest is the capture accessor (nil-capture safe: tests
// that did not stand up the recording bridge never match).
func piAuthSawRequest(c *piBridgeCapture, target string) bool {
	if c == nil {
		return false
	}
	return c.saw(target)
}

// TestPiSidecarWiringIsBornRed is the mutation anchor for the whole
// story: the PRODUCTION wiring function must (a) mount the authority
// into serverDeps (the user mux's ABI subtree — delete the assignment
// and the mount pin 404s), (b) re-point the interrupter off the
// opencode actor ([Am. 2a] — revert it and the interrupt 404s at the
// bridge), and (c) install the degraded gate + statusz warning ([Am.
// 12] — delete them and degraded goes silent). The pins below each
// exercise one mutation's red mode.
func TestPiSidecarWiringIsBornRed(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	t.Setenv("AGENTD_HARNESS", "pi")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store("http://127.0.0.1:1") // no bridge: construction must not need it
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	poller := newHarnessStatusPoller("127.0.0.1:1", time.Hour)

	// (b) The interrupter is no longer the opencode actor: it
	// dispatches the PI abort dance. The seam binds the bridge address
	// at construction, so the capture sink is up BEFORE the wiring.
	// The capture is mutex-guarded (the piBridgeCapture pattern below):
	// the wiring's background arms probe the bridge concurrently with
	// the dance (the pump's session-dir scan GET /v1/pi/sessions
	// overlapped the dance's /rpc under -race — CI hit it 3 of 4 runs
	// on the lanes-3+4 merge; two in-flight sink requests are legal
	// bridge traffic, the bare capture write was the defect).
	var gotPathMu sync.Mutex
	var gotPath string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPathMu.Lock()
		gotPath = r.URL.Path
		gotPathMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// A valid response envelope for every RPC (clear_queue/abort).
		_, _ = w.Write([]byte(`{"type":"response","command":"clear_queue","success":true,"data":{"ok":true}}`))
	}))
	t.Cleanup(sink.Close)
	oldAddr := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(sink.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(oldAddr) })

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // LIFO: runs AFTER the cancel below
	t.Cleanup(cancel)
	deps := serverDeps{interrupter: newSessionInterrupter("pw")} // the pre-#2165 default the branch overwrites
	authority, _ := wirePiSidecarAuthority(ctx, &wg, &deps, "pw", "control-pw", poller)
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	require.NotNil(t, deps.stateAuthority, "(a) the authority lands in serverDeps — buildUserMux's mount condition")
	require.NotNil(t, deps.ledgerInFlight, "the flip-gate drain signal wires")
	require.NotNil(t, deps.stateAuthorityGate, "(c) the [Am. 12] degraded gate wires")
	require.NotNil(t, deps.stateAuthorityWarning, "(c) the [Am. 12] statusz line wires")

	require.NoError(t, deps.interrupter(ctx, "pinmutate1"),
		"the wired interrupter must complete against the pi surface")
	gotPathMu.Lock()
	captured := gotPath
	gotPathMu.Unlock()
	require.NotEqual(t, "/session/pinmutate1/abort", captured,
		"[Am. 2a] the interrupter must NOT be the opencode actor (its abort POSTs the bridge and 404s)")
}

// piBridgeCapture records every bridge request's method+path (the
// pump-subscription observability: the no-attach events GET is the
// pump's subscription signature — nothing else emits that query).
// It IS an http.Handler (wraps the bridge's mux).
type piBridgeCapture struct {
	next  http.Handler
	mu    sync.Mutex
	paths []string
	// losePromptAnswer: the next prompt RPC reaches the bridge (pi
	// takes it), but the admitter gets a 503 instead of its answer —
	// the lost-ack window with no disposition known.
	losePromptAnswer bool
}

func piAuthCaptureBridge(h http.Handler) *piBridgeCapture {
	return &piBridgeCapture{next: h}
}

func (c *piBridgeCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.paths = append(c.paths, r.Method+" "+r.URL.RequestURI())
	lose := c.losePromptAnswer
	c.mu.Unlock()
	if lose && strings.HasSuffix(r.URL.Path, "/rpc") {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"type":"prompt"`)) {
			c.next.ServeHTTP(httptest.NewRecorder(), r)
			c.mu.Lock()
			c.losePromptAnswer = false
			c.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	c.next.ServeHTTP(w, r)
}

// loseNextPromptAnswer arms losePromptAnswer.
func (c *piBridgeCapture) loseNextPromptAnswer() {
	c.mu.Lock()
	c.losePromptAnswer = true
	c.mu.Unlock()
}

// saw reports whether a request with exactly this method+path crossed.
func (c *piBridgeCapture) saw(target string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.paths {
		if p == target {
			return true
		}
	}
	return false
}

// piAuthEntriesFor writes one session's get_entries transcript: a user
// entry carrying text then an assistant entry — the admitter's
// correlation read and the store reader's presence/counts read both
// answer from it.
func piAuthEntriesFor(t *testing.T, fixture, sid, userText, assistantText string) {
	t.Helper()
	// Deterministically OLD stamps: outside every idempotence window,
	// so a delivery's text-scan pre-check misses and the REAL prompt
	// path runs (the fresh-stamped variant is the crash-window hit).
	piAuthEntriesForAt(t, fixture, sid, userText, assistantText, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
}

// piAuthEntriesForAt plants the transcript with explicit entry stamps
// (the replay pin stamps NOW — inside the window: the idempotence hit).
// BOTH planes get the same entries: the fake bridge's get_entries
// payload (the RPC plane) AND the persisted .jsonl (the file plane —
// the F4 file-scan reads ride it; production serves get_entries FROM
// the .jsonl, so a fixture that split them made the two planes
// disagree).
func piAuthEntriesForAt(t *testing.T, fixture, sid, userText, assistantText string, at time.Time) {
	t.Helper()
	stamp := at.UTC().Format("2006-01-02T15:04:05Z")
	second := at.Add(time.Second).UTC().Format("2006-01-02T15:04:05Z")
	body := fmt.Sprintf(
		`{"entries":[`+
			`{"type":"message","id":"eu_%s","parent":null,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}},`+
			`{"type":"message","id":"ea_%s","parentId":"eu_%s","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+
			`],"leafId":"ea_%s"}`,
		sid, stamp, userText, sid, sid, second, assistantText, sid)
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".entries.json", body)

	// The file plane: the same two entries as .jsonl lines (chained,
	// the shape scanSessionFile translates). The session file is
	// created with its header when the caller planted none.
	persist := filepath.Join(fixture, "persist")
	name := "20251206T000000_" + sid + ".jsonl"
	path := filepath.Join(persist, name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		header := fmt.Sprintf(`{"type":"session","id":%q,"timestamp":"2026-12-06T00:00:00Z"}`+"\n", sid)
		require.NoError(t, os.MkdirAll(persist, 0o755))
		require.NoError(t, os.WriteFile(path, []byte(header), 0o644))
	}
	lines := fmt.Sprintf(
		`{"type":"message","id":"eu_%s","parentId":null,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}],"timestamp":1794554129533}}`+"\n"+
			`{"type":"message","id":"ea_%s","parentId":"eu_%s","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}],"timestamp":1794554129534}}`+"\n",
		sid, stamp, userText, sid, sid, second, assistantText)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(lines)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// piAuthAgeUserEntries rewinds the fake's prompt-written user entries
// (id prefix "fp") by age — the honest "prior turn age" control: a
// sequential repeat arrives after the prior turn completed, so its
// entry's timestamp sits past the oracle's window. The planted
// (eu_/ea_) entries keep their stamps.
func piAuthAgeUserEntries(t *testing.T, fixture, sid string, age time.Duration) {
	t.Helper()
	path := filepath.Join(fixture, "entries", sid+".entries.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
		LeafID  *string           `json:"leafId"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	stamp := time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
	for i, e := range doc.Entries {
		var probe struct {
			ID        string          `json:"id"`
			Timestamp string          `json:"timestamp"`
			Message   json.RawMessage `json:"message"`
		}
		if json.Unmarshal(e, &probe) != nil || !strings.HasPrefix(probe.ID, "fp") {
			continue
		}
		var role struct {
			Role string `json:"role"`
		}
		_ = json.Unmarshal(probe.Message, &role)
		if role.Role != "user" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal(e, &entry) != nil {
			continue
		}
		entry["timestamp"] = stamp
		out, err := json.Marshal(entry)
		require.NoError(t, err)
		doc.Entries[i] = out
	}
	out, err := json.Marshal(&doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(out, '\n'), 0o644))
}

// piAuthSessionFile plants one persisted session row (the dir scan's
// truth — the listing, the store reader's list, the pump's discovery).
func piAuthSessionFile(t *testing.T, fixture, sid string) {
	t.Helper()
	body := fmt.Sprintf(
		`{"type":"session","id":%q,"timestamp":"2026-12-06T00:00:00Z"}`+"\n"+
			`{"type":"session_info","id":"si_%s","name":"Pin %s"}`+"\n",
		sid, sid, sid)
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251206T000000_"+sid+".jsonl", body)
}

// piAuthDeliver POSTs one Deliver envelope the way the outbox terminus
// does (connect unary JSON + Basic auth) and returns the ack.
func piAuthDeliver(t *testing.T, base, pw, sessionID, entryID string, attempt int) (int, string) {
	t.Helper()
	payload := map[string]any{
		"sessionId": sessionID,
		"entryId":   entryID,
		"attempt":   attempt,
		"parts":     []map[string]any{{"text": "Hi"}},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Deliver", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return resp.StatusCode, string(data)
	}
	var ack struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(data, &ack)
	return resp.StatusCode, ack.State
}

// piAuthLedgerStatus polls GetDeliveryStatus the way the terminus does.
func piAuthLedgerStatus(t *testing.T, base, pw, entryID string, attempt int) (int, string) {
	t.Helper()
	payload := map[string]any{"entryId": entryID, "attempt": attempt}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/GetDeliveryStatus", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return resp.StatusCode, string(data)
	}
	var st struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(data, &st)
	return resp.StatusCode, st.State
}

// piAuthServe mounts the authority on a REAL user-mux the way
// wireHTTPServers does (the production mount path, gate included when
// installed) and serves it.
func piAuthServe(t *testing.T, authority *sessionstate.Authority, gate func(http.Handler) http.Handler) string {
	t.Helper()
	deps := serverDeps{
		stateAuthority:     authority,
		stateAuthorityGate: gate,
	}
	mux := buildUserMux(context.Background(), &sync.WaitGroup{}, deps)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// --- AC1: Deliver lands in the ledger; the queue drains ----------------------

// TestPiDeliverLandsInLedgerAndQueueDrains is the chat-blocker pin: on
// a pi pod the first chat message ("Hi") must land in the WAL ledger,
// admit through the bridge, and drain — the pre-fix pod 404'd the
// Deliver POST and the outbox entry sat pending forever.
func TestPiDeliverLandsInLedgerAndQueueDrains(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pinchat1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "an earlier turn's text", "hello back from pin")

	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-pin-1", 1)
	require.Equal(t, 200, code, "Deliver must land (the pre-fix pi pod 404'd — the pending-forever case)")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state, "the 202-equivalent ack: the WAL row exists")

	// The terminus's completion mapping: admitted-or-later is DONE.
	// Admission drives asynchronously (the settle-gated pi Send).
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-pin-1", 1)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "the delivery must admit through the bridge (prompt → settle)")

	// Promotion is store-evidence-driven on pi (the #1311 arm): one
	// reconcile pass over the entries file promotes the admitted row.
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-pin-1", 1)
		return st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 10*time.Second, 100*time.Millisecond, "the store evidence must promote the row")

	// The M4 flip-gate drain: in-flight (ledgered+admitted+stalled) = 0.
	require.EqualValues(t, 0, authority.InFlightDeliveries(),
		"the queue must drain — the flip gate's signal")
}

// TestPiDeliverDedupeByEntryAttempt pins the I5 at-least-once shape:
// the (entryID, attempt) re-POST dedupes — no second row, no second
// prompt on the child.
func TestPiDeliverDedupeByEntryAttempt(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pindedupe1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "an earlier turn's text", "dedupe reply")

	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-dedupe", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// Drive the first admission to completion, then re-POST the SAME
	// (entryID, attempt): the ledger acks the EXISTING row (created=false
	// — the dedupe), never a second admission.
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-dedupe", 1)
		return st != "LEDGER_STATE_LEDGERED"
	}, 30*time.Second, 200*time.Millisecond, "first admission completes")

	code, state = piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-dedupe", 1)
	require.Equal(t, 200, code)
	require.NotEqual(t, "LEDGER_STATE_LEDGERED", state,
		"a duplicate (entryID, attempt) POST must dedupe onto the existing row")
	prompts := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompts++
		}
	}
	require.Equal(t, 1, prompts, "the deduped POST must not prompt the child a second time")
	_ = seam
}

// --- AC2: the usage stream mounts + streams; boot replay --------------------

// piAuthEventsClient opens the ABI Events op with the generated
// connect client (the usagestream/contractstream consumer's shape).
func piAuthEventsClient(t *testing.T, base, pw string) abiconnect.HarnessABIServiceClient {
	t.Helper()
	tr := &authTransportPi{password: pw}
	return abiconnect.NewHarnessABIServiceClient(&http.Client{Transport: tr}, base)
}

type authTransportPi struct{ password string }

func (a *authTransportPi) RoundTrip(r *http.Request) (*http.Response, error) {
	r.SetBasicAuth("opencode", a.password)
	return http.DefaultTransport.RoundTrip(r)
}

// TestPiUsageStreamMountsAndStreams pins the no-404-loop half of AC2:
// the Events op answers with a snapshot frame and then LIVE frames for
// events the pump ingests — the pre-fix pod answered 404
// ("unimplemented: HTTP status 404") every ~2s.
func TestPiUsageStreamMountsAndStreams(t *testing.T) {
	authority, seam, fixture, bridgeCap := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	client := piAuthEventsClient(t, base, "pi-auth-pin-pw")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err, "the Events op must mount (the pre-fix 404 loop)")
	defer func() { _ = stream.Close() }()

	// First frame: the snapshot (the connection's mandatory opener).
	require.True(t, stream.Receive(), "the snapshot frame must arrive: %v", stream.Err())
	require.NotNil(t, stream.Msg().GetSnapshot(), "the stream must open with the stamped snapshot")

	// A live frame: prompt the fake child (the real pump path — the
	// bridge's SSE → Ingest → fanout). The prompt's session must show
	// up as a live event frame.
	sid := "pinstream1"
	piAuthSessionFile(t, fixture, sid)
	// The pump's subscription must exist BEFORE the prompt (the
	// no-attach events GET is the pump's signature; the prompt then
	// attaches the child itself and the records flow to the armed feed).
	require.Eventually(t, func() bool {
		return piAuthSawRequest(bridgeCap, "GET /v1/pi/sessions/"+sid+"/events?attach=0")
	}, 10*time.Second, 100*time.Millisecond, "the pump must discover and subscribe the session (no attach)")
	sc, err := seam.transport.Session(ctx, "", "", sid)
	require.NoError(t, err)
	promptCtx, promptCancel := context.WithTimeout(ctx, 10*time.Second)
	defer promptCancel()
	_, err = sc.Call(promptCtx, map[string]any{"type": "prompt", "message": "stream me"})
	require.NoError(t, err, "prompting the pinned child")

	gotLive := false
	deadline := time.Now().Add(15 * time.Second)
	for !gotLive && time.Now().Before(deadline) {
		if !stream.Receive() {
			break
		}
		if stream.Msg().GetEvent() != nil && stream.Msg().GetEvent().GetEvent().GetSessionId() == sid {
			gotLive = true
		}
	}
	require.True(t, gotLive, "a live frame for the prompted session must cross the Events op (the usage stream's substrate)")
}

// TestPiLedgerBootReplayRestoresInFlight pins the WAL discipline half
// of AC2: a delivery ledgered but un-admitted when agentd died is
// REPLAYED at the next boot's reseed — the row re-drives admission and
// completes. (The pre-fix pod had no ledger at all.)
func TestPiLedgerBootReplayRestoresInFlight(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-auth-pin-pw")
	srv := httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	platform := filepath.Join(fixture, "platform")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", platform)

	sid := "pinreplay1"
	piAuthSessionFile(t, fixture, sid)
	// NO script yet (admission blocks on the settle wait) and NO
	// entries (nothing to correlate): the row stays LEDGERED while the
	// first authority dies mid-admission. Authority A's admitter budget
	// is collapsed (set BEFORE construction — the Config snapshots it)
	// so its dangling admission goroutine lets go of the SSE connection
	// promptly; authority B replays with the production budget.
	piAdmitterTimeoutBudget = 750 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	// The seam is constructed with the same platform dir the env
	// pins (the delivery-metadata ledger shares the authority's
	// durable plane — production's newPiAuthoritySeam call shape).
	seamA := newPiAuthoritySeam("pi-auth-pin-pw", nil, platformDirFromEnv())
	authorityA, _ := newPiStateAuthority(seamA, "pi-auth-pin-pw", "pin-control-pw")
	piAdmitterTimeoutBudget = 0
	require.NotNil(t, authorityA)
	baseA := piAuthServe(t, authorityA, nil)

	code, state := piAuthDeliver(t, baseA, "pi-auth-pin-pw", sid, "entry-replay", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// Death mid-admission: close the first authority (the ledger's WAL
	// row survives on the platform dir — fsync'd at the ack).
	time.Sleep(200 * time.Millisecond) // let the admission enter its settle wait
	require.NoError(t, authorityA.Close())

	// The next boot: same platform dir, the entries + script NOW in
	// place (the harness completed the turn after the crash).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+`{"type":"agent_settled"}`+"\n")
	piAuthEntriesFor(t, fixture, sid, "Hi", "replayed reply")
	seamB := newPiAuthoritySeam("pi-auth-pin-pw", nil, platformDirFromEnv())
	authorityB, _ := newPiStateAuthority(seamB, "pi-auth-pin-pw", "pin-control-pw")
	require.NotNil(t, authorityB)
	t.Cleanup(func() { _ = authorityB.Close() })
	baseB := piAuthServe(t, authorityB, nil)

	// The boot reseed + replay: the unresolved row re-drives admission.
	require.NoError(t, authorityB.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	authorityB.ReplayUnresolvedDeliveries(context.Background())
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, baseB, "pi-auth-pin-pw", "entry-replay", 1)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "boot replay must restore the in-flight delivery (the WAL discipline)")
}

// --- [Am. 2a]: the interrupter routes through the pi actor -------------------

// TestPiInterrupterInterruptsPiTurn pins the HALT-class interrupt on
// pi wiring: the interrupter (the seam the relay-kill leg, the resync
// apply, and the admission-watch restarts hold) must dispatch the PI
// abort dance — clear_queue → abort on the pinned child — and the
// settle semantics (agent_settled{aborted}) must clear the fold's busy
// truth. The pre-fix interrupter was the opencode actor: its abort
// POSTs the bridge's /v1/pi/*-only mux and 404s — the interrupt
// silently never landed.
func TestPiInterrupterInterruptsPiTurn(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	require.NotNil(t, authority)

	sid := "pinhalt1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "halt reply")

	// The pi branch's interrupter ([Am. 2a]): through the authority's
	// actor, NOT the opencode actor.
	interrupter := newPiSessionInterrupter(piActor{seam: seam})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, interrupter(ctx, sid),
		"the interrupt must land on the pi child (the pre-fix wrong-harness Act 404'd at the bridge)")

	// The abort dance reached the child: clear_queue AND abort in the
	// command log (the queued-input-survives contract's two halves).
	cmds := strings.Join(piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")), "\n")
	require.Contains(t, cmds, "clear_queue", "the pi abort dance starts with clear_queue")
	require.Contains(t, cmds, "abort", "the pi abort dance ends with abort")

	// A HALT directive interrupts a pi turn at the fold level too: the
	// busy→(aborted) settle transition clears busy in the projection.
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_start"}`), sid))
	require.Eventually(t, func() bool {
		snap := authority.State()
		return snap.Sessions[sid] != nil && snap.Sessions[sid].Busy
	}, 5*time.Second, 50*time.Millisecond, "agent_start must mark the session busy in the fold")
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_settled","aborted":true}`), sid))
	require.Eventually(t, func() bool {
		snap := authority.State()
		return snap.Sessions[sid] != nil && !snap.Sessions[sid].Busy
	}, 5*time.Second, 50*time.Millisecond, "the aborted settle must clear busy — a HALT'd turn ends")
}

// --- [Am. 2b]: the 0071 subscription surface's wake delivers -----------------

// TestPiNotifierWakeDelivers pins the subscribe_session wake on pi
// wiring: a subscription registered, a busy→idle transition crossing
// the authority's stream (the pump's Ingest path), and the settle
// notification DELIVERED to the subscriber session through the
// harness-keyed seam (the pi arm's SessionSend → the bridge's prompt).
// Pre-fix: wireSidecarNotifierBus got a NIL authority on pi — Run
// returned immediately and the wake never delivered.
func TestPiNotifierWakeDelivers(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	sid := "pinwake1"
	sub := "pinwakesub1"
	piAuthSessionFile(t, fixture, sid)
	piAuthSessionFile(t, fixture, sub)
	piAuthEntriesFor(t, fixture, sub, "Hi", "wake subscriber reply")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	notifier, _ := wireSidecarNotifierBus(ctx, &wg, authority, os.Getenv, "pi-auth-pin-pw", log)
	require.NotNil(t, notifier)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	_, err := notifier.Subscribe(sid, sub, nil)
	require.NoError(t, err)

	// Run's stream subscription must be armed BEFORE the turn (the
	// production shape: the notifier boots long before any turn) —
	// else the edge is only a snapshot, never observed live.
	require.Eventually(t, func() bool { return authority.Metrics().Subscribers >= 1 },
		10*time.Second, 50*time.Millisecond, "the notifier's Run must arm its stream subscription")

	// The busy→idle transition through the REAL fold path (Ingest →
	// the authority's fanout → the notifier's Run).
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_start"}`), sid))
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_settled"}`), sid))

	// The wake delivered: the SUBSCRIBER's child received the settle
	// notification prompt through the pi seam (SessionSend).
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sub+".cmds")) {
			if strings.HasPrefix(l, "prompt") {
				return true
			}
		}
		return false
	}, 20*time.Second, 100*time.Millisecond,
		"the settle notification must deliver to the subscriber's session on pi wiring (pre-fix: nil authority, no wake)")
}

// --- [Am. 12]: mounted-but-degraded is LOUD -----------------------------------

// TestPiAuthorityDegradedGateTyped503 pins the loud posture: an
// authority whose store reader is failing (bridge unreachable)
// answers the ABI surface with a TYPED 503 ({"code":"unavailable"})
// and renders the statusz warning line — never the silent-absence 404
// class. A healthy authority passes the same POST through (200).
func TestPiAuthorityDegradedGateTyped503(t *testing.T) {
	withTestLogger(t)
	// A seam pointed at a DEAD bridge: every store read fails.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	dead.Close() // unreachable from here on

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(dead.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(t.TempDir(), "platform"))

	seam := newPiAuthoritySeam("pi-auth-pin-pw", nil, platformDirFromEnv())
	authority, health := newPiStateAuthority(seam, "pi-auth-pin-pw", "pin-control-pw")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	// Flip the health degraded: one failing store read (SessionStates
	// against the dead bridge).
	_, err := piStoreReader{seam: seam}.SessionStates(context.Background())
	require.Error(t, err, "the dead bridge must fail the store read")

	base := piAuthServe(t, authority, func(h http.Handler) http.Handler {
		return authorityDegradedGate(h, health)
	})

	payload, err := json.Marshal(map[string]any{
		"sessionId": "pindegraded", "entryId": "entry-degraded", "attempt": 1,
		"parts": []map[string]any{{"text": "Hi"}},
	})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Deliver", bytes.NewReader(payload))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", "pi-auth-pin-pw")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode,
		"a degraded authority answers the ABI surface with a typed 503 — never the silent 404")
	require.Contains(t, string(data), "unavailable", "the 503 body carries the typed code")
	require.Contains(t, string(data), "degraded", "the 503 body names the degradation")

	// The statusz line renders ([Am. 12]'s other half).
	require.Contains(t, health.statuszWarning(), "degraded",
		"the statusz warning line names the mounted-but-degraded state")
}

// TestPiAuthorityHealthyGatePassthrough pins the healthy half: a
// mounted authority with a live store serves Deliver normally — the
// gate never fires without a failing read.
func TestPiAuthorityHealthyGatePassthrough(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	piAuthSessionFile(t, fixture, "pinhealthy1")
	piAuthEntriesFor(t, fixture, "pinhealthy1", "Hi", "healthy reply")

	// One successful store read: healthy.
	_, err := piStoreReader{seam: seam}.SessionStates(context.Background())
	require.NoError(t, err)
	bad, _ := seam.health.degraded()
	require.False(t, bad)

	base := piAuthServe(t, authority, func(h http.Handler) http.Handler {
		return authorityDegradedGate(h, seam.health)
	})
	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", "pinhealthy1", "entry-healthy", 1)
	require.Equal(t, 200, code, "a healthy authority passes Deliver through the gate")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
}

// --- [Am. 2c]: the presence fold reads the authority's ordered stream --------

// TestPiPresenceFoldSourceIsAuthority pins the single-projection rule:
// with the authority mounted, the presence publisher's rows come from
// the AUTHORITY's fold (the ordered stream the pump feeds) — the
// harness-status-store derivation (the pre-fix second view) is
// retired to the authority-absent fallback. Rows stay diagnostic
// class (harness "pi", §3.4).
func TestPiPresenceFoldSourceIsAuthority(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-auth-pin-pw")
	srv := httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))

	// The presence sink's platform endpoint: an httptest capture of
	// the publication POSTs (the automation seam's env contract).
	var mu sync.Mutex
	var bodies []string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(sink.Close)
	tokenPath := filepath.Join(fixture, "token")
	require.NoError(t, os.WriteFile(tokenPath, []byte("pin-sa-token"), 0o600))
	t.Setenv("WORKSPACE_ID", "pin-presence-ws")
	t.Setenv("LLMSAFESPACE_API_URL", sink.URL)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", tokenPath)

	// Flag ON for this pin only, deterministically in both once-orders:
	// the env covers the once-fires-here case, the forced once + var
	// flip covers the already-fired case (the default-off world is
	// pinned elsewhere).
	t.Setenv("LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER", "true")
	boardPresencePublisherOnce.Do(func() { /* force: the flip below owns the verdict */ })
	boardPresencePublisherVal = true
	t.Cleanup(func() { boardPresencePublisherVal = false })

	sid := "pinpresence1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "presence reply")

	seam := newPiAuthoritySeam("pi-auth-pin-pw", nil, platformDirFromEnv())
	authority, _ := newPiStateAuthority(seam, "pi-auth-pin-pw", "pin-control-pw")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	// The fold's truth: the authority ingests the session's busy→idle
	// (the ordered stream — the single projection the fold reads).
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_start"}`), sid))
	authority.Ingest(pi.InjectSessionID([]byte(`{"type":"agent_settled"}`), sid))

	// The [Am. 2c] selection: authority mounted → the authority's
	// publisher runs (NOT the poller-store derivation — the poller
	// never polled here, so a store-derived row would be absent).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	piPresencePublisherStart(ctx, &wg, serverDeps{stateAuthority: authority}, nil)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(bodies) > 0
	}, 15*time.Second, 100*time.Millisecond,
		"the presence fold must publish from the authority's ordered stream (pre-fix: the poller-store second view)")

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(bodies, "\n")
	require.Contains(t, joined, `"harness":"pi"`, "pi rows stay diagnostic-class (§3.4)")
	require.Contains(t, joined, sid, "the folded session's row publishes")
}

// --- the parser (dialect discipline) ------------------------------------------

// TestPiEventParserRecords pins the parser's record→ABI mapping: the
// fixture-record vocabulary (events_stream.jsonl's shapes) onto the
// projection's contract events — the settle contract (agent_start
// busy, agent_settled idle — never agent_end), message/tool
// lifecycle, title, and the tolerated non-events.
func TestPiEventParserRecords(t *testing.T) {
	p := newPiEventParser()

	cases := []struct {
		name string
		raw  string
		want func(*abiv1.Event) bool
	}{
		{"agent_start marks busy", `{"type":"agent_start","sessionId":"s1"}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_SESSION_STATUS && e.Status == abiv1.SessionStatus_SESSION_STATUS_BUSY
		}},
		{"agent_settled clears busy", `{"type":"agent_settled","sessionId":"s1"}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_SESSION_STATUS && e.Status == abiv1.SessionStatus_SESSION_STATUS_IDLE
		}},
		{"agent_end is not a settle", `{"type":"agent_end","sessionId":"s1"}`, nil},
		{"message_end carries the message", `{"type":"message_end","sessionId":"s1","message":{"role":"user","content":"Hi"}}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_MESSAGE_END && e.MessageId != "" && e.Message != nil
		}},
		// The TEXT family's own arms (#2480 F4 — the parser table omits
		// the message_update text rows; the family's contract was held
		// transitively by the parity matrix + the adapter contract test,
		// never at the parser's own layer). The shapes are the REAL
		// capture's (events_stream.jsonl's message_update
		// assistantMessageEvent rows verbatim). The parser above them is
		// shared and stateful per session, in table order: the
		// message_end row minted pi-msg-1, so the text family's part id
		// is the deterministic content-index key pi-msg-1:c0 — the same
		// key the parity matrix's pi leg and the frontend matrix's pi
		// leg pin.
		{"text_start announces the text part", `{"type":"message_update","sessionId":"s1","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`, func(e *abiv1.Event) bool {
			text, ok := e.GetPart().GetPayload().(*abiv1.Part_Text)
			return ok && e.Type == abiv1.EventType_EVENT_TYPE_PART_START &&
				e.GetPartId() == "pi-msg-1:c0" && text.Text == ""
		}},
		{"text_delta streams keyed", `{"type":"message_update","sessionId":"s1","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"hello "}}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_PART_DELTA &&
				e.GetPartId() == "pi-msg-1:c0" && e.GetDelta() == "hello "
		}},
		{"text_end is authoritative", `{"type":"message_update","sessionId":"s1","assistantMessageEvent":{"type":"text_end","contentIndex":0,"content":"hello world"}}`, func(e *abiv1.Event) bool {
			text, ok := e.GetPart().GetPayload().(*abiv1.Part_Text)
			return ok && e.Type == abiv1.EventType_EVENT_TYPE_PART_END &&
				e.GetPartId() == "pi-msg-1:c0" && text.Text == "hello world"
		}},
		{"tool_execution_end completes the tool part", `{"type":"tool_execution_end","sessionId":"s1","toolCallId":"call_1","toolName":"bash","result":"ok"}`, func(e *abiv1.Event) bool {
			tool, ok := e.GetPart().GetPayload().(*abiv1.Part_Tool)
			return ok && e.Type == abiv1.EventType_EVENT_TYPE_PART_END && tool.Tool.GetState().GetStatus() == abiv1.ToolStatus_TOOL_STATUS_COMPLETED
		}},
		{"session_info_changed renames", `{"type":"session_info_changed","sessionId":"s1","name":"New Title"}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_SESSION_UPDATED && e.GetSession().GetTitle() == "New Title"
		}},
		{"extension_error errors", `{"type":"extension_error","sessionId":"s1","error":"boom"}`, func(e *abiv1.Event) bool {
			return e.Type == abiv1.EventType_EVENT_TYPE_ERROR && e.Error != nil
		}},
		{"unknown type is a non-event", `{"type":"brand_new_event","sessionId":"s1"}`, nil},
		{"unattributed record is a non-event", `{"type":"agent_start"}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evt, ok, err := p.Parse([]byte(tc.raw))
			require.NoError(t, err)
			if tc.want == nil {
				require.False(t, ok, "this record must not project")
				return
			}
			require.True(t, ok, "this record must project")
			require.NotNil(t, evt)
			require.Equal(t, "s1", evt.SessionId, "the injected session id is the projection key")
			require.True(t, tc.want(evt), "the ABI mapping must hold: %+v", evt)
		})
	}
}

// TestPiEventParserPartCorrelation pins the stateful half: parts minted
// at toolcall_start correlate across records — tool_execution_* updates
// the SAME part (the per-session translator state).
func TestPiEventParserPartCorrelation(t *testing.T) {
	p := newPiEventParser()
	sid := "scorr"

	// toolcall_start mints the tool part (message_update family).
	evt, ok, err := p.Parse(pi.InjectSessionID([]byte(
		`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_start","contentIndex":1,"id":"call_9","toolName":"read"}}`), sid))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, abiv1.EventType_EVENT_TYPE_PART_START, evt.Type, "toolcall_start is a PART_START")
	pid := evt.PartId

	// tool_execution_update targets the same part.
	evt, ok, err = p.Parse(pi.InjectSessionID([]byte(
		`{"type":"tool_execution_update","toolCallId":"call_9","toolName":"read","partialResult":"..."}`), sid))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, pid, evt.PartId, "tool_execution_* must target the toolcall's part id")

	// tool_execution_end completes it.
	evt, ok, err = p.Parse(pi.InjectSessionID([]byte(
		`{"type":"tool_execution_end","toolCallId":"call_9","toolName":"read","result":"done"}`), sid))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, pid, evt.PartId)
	tool, isTool := evt.GetPart().GetPayload().(*abiv1.Part_Tool)
	require.True(t, isTool)
	require.Equal(t, abiv1.ToolStatus_TOOL_STATUS_COMPLETED, tool.Tool.GetState().GetStatus())
}

// --- the store reader -----------------------------------------------------------

// TestPiStoreReaderSeedsAndPresence pins the store seam over the REAL
// bridge: the file-scan list seeds the projection's rows (works while
// no child lives), busy truth folds in from the injected live source,
// MessagePresence answers from the persisted transcript, and PendingInputs
// is the §1.5 authoritative empty.
func TestPiStoreReaderSeedsAndPresence(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	require.NotNil(t, authority)
	sid := "pinstore1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "store reply")

	r := piStoreReader{seam: seam}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.Contains(t, seeds, sid, "the file-scan list seeds the session row")
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, seeds[sid].Status)
	// #2495: the title-less record shape's fix, mirrored on the pi leg —
	// the scan's title (the session_info name "Pin <sid>"; ListSessions'
	// sum.title() assignment) rides the seed. RED pre-fix: the read
	// carried the title and the seed dropped it.
	require.Equal(t, "Pin "+sid, seeds[sid].Title, "the scan's title rides the seed (the pi's ListSessions title assignment mirrored)")

	// Live busy from the injected source (the harness-status store's
	// map — the [Am. 2c] single busy source).
	seamBusy := &piAuthoritySeam{transport: seam.transport, adapter: seam.adapter, busy: func(ctx context.Context) map[string]string {
		return map[string]string{sid: "busy"}
	}, health: seam.health}
	busySeeds, err := piStoreReader{seam: seamBusy}.SessionStates(context.Background())
	require.NoError(t, err)
	require.True(t, busySeeds[sid].LiveBusy, "the live registry's busy verdict folds into the seed")

	present, err := r.MessagePresence(context.Background(), sid, []string{"eu_" + sid, "ea_" + sid, "eu_missing"})
	require.NoError(t, err)
	require.True(t, present["eu_"+sid], "the user entry id is presence-true")
	require.True(t, present["ea_"+sid], "the assistant entry id is presence-true")
	require.False(t, present["eu_missing"], "an absent id is presence-false (definitive — the file is the store)")

	tail, err := r.SessionPresenceTail(context.Background(), sid, sessionstate.PresenceTailLimit)
	require.NoError(t, err)
	require.Len(t, tail.Messages, 2, "the plain transcript's user + assistant entries ride the tail")
	require.Equal(t, "assistant", tail.Messages[1].Kind, "chronological: the reply is the newest")
	require.Empty(t, tail.Messages[1].Tools, "no tool parts in the plain transcript")
	require.False(t, tail.Open, "the reply closed the turn")

	pending, err := r.PendingInputs(context.Background())
	require.NoError(t, err)
	require.Empty(t, pending, "pi has no ask surface — the authoritative empty (§1.5)")
}

// TestPiStoreReaderEvidenceReadsNeverAttach is F4's born-red pin (the
// 2026-12-19 rev-2 real-LLM verification): the store reader's
// transcript reads ride the PERSISTED FILE (Adapter.GetHistoryFromFile)
// — never the attach-on-demand GetHistory. Pre-fix, MessagePresence and
// SessionEventCounts (now SessionPresenceTail) attached children at evidence time and competed
// with the delivery fleet for the C1 cap slots: under saturation the
// attach refused, the read failed, and the [Am. 12] health gate closed
// the whole ABI surface exactly when the fleet was hottest (b7/
// busy-samples.log: the 503 gate flapping across the idle window, the
// delivery ladder's rows stalled at ADMITTED). The pin proves the
// reads' wire discipline directly: the evidence reads touch ONLY the
// file endpoints (GET .../sessions, GET .../sessions/{id}/file) — no
// attach-class route ever crosses the bridge.
func TestPiStoreReaderEvidenceReadsNeverAttach(t *testing.T) {
	authority, seam, fixture, capture := piAuthorityFixture(t)
	require.NotNil(t, authority)
	sid := "pinstorenoattach"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "store reply")

	r := piStoreReader{seam: seam}
	capture.mu.Lock()
	capture.paths = nil // baseline: only the reads below count
	capture.mu.Unlock()

	present, err := r.MessagePresence(context.Background(), sid, []string{"eu_" + sid})
	require.NoError(t, err)
	require.True(t, present["eu_"+sid], "the presence read answers from the file")

	_, err = r.SessionPresenceTail(context.Background(), sid, sessionstate.PresenceTailLimit)
	require.NoError(t, err, "the tail read answers from the file")

	capture.mu.Lock()
	wire := append([]string(nil), capture.paths...)
	capture.mu.Unlock()
	require.NotEmpty(t, wire, "the evidence reads must cross the bridge (the file scan)")
	for _, p := range wire {
		require.NotContains(t, p, "/rpc",
			"the store reader's evidence reads must never attach a child (the RPC route is the attach surface — the pre-fix GetHistory read drove exactly this shape): %q", p)
		require.NotContains(t, p, "release",
			"no lifecycle mutations ride a read path: %q", p)
	}
	fileRead := false
	for _, p := range wire {
		if strings.Contains(p, "/file") {
			fileRead = true
		}
	}
	require.True(t, fileRead, "the transcript evidence rides the file endpoint (GET .../sessions/{id}/file — the bytes on the PVC), wire: %v", wire)
}

// --- the mount pin (the 404 class itself) --------------------------------------

// TestPiAuthorityMountsOnUserMux pins the mount-level fix: a
// serverDeps carrying the pi authority serves the ABI procedure root
// on the user mux — the exact surface the outbox terminus, the usage
// stream, and the proxy actions route dial. Pre-fix, the pi branch
// left stateAuthority nil and the subtree was absent (404).
func TestPiAuthorityMountsOnUserMux(t *testing.T) {
	authority, _, _, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	// The mounted subtree answers (the pre-fix shape: 404 on every op).
	code, _ := piAuthDeliver(t, base, "pi-auth-pin-pw", "pinmount1", "entry-mount", 1)
	require.Equal(t, 200, code, "the ABI surface must mount on a pi pod (pre-fix: 404 — the chat blocker)")
}

// --- review r1 findings: the windowed oracle + the no-attach pump -------------

// TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn pins the
// text-scan oracle's WINDOW (the review's pi-text-scan-oracle
// finding): two DISTINCT outbox entries carrying identical text are
// two turns — the second must prompt, be admitted on its own
// correlation, and drain. A windowless scan (the r1 defect) resolved
// entry B onto entry A's durable user entry: B was acknowledged,
// promoted on A's id, and drained with pi never seeing a second turn
// — silent message loss.
func TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pindupetext1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "an earlier turn's text", "the earlier reply")

	// Entry A: prompts (its pre-check misses the old-text entries).
	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-dup-a", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-dup-a", 1)
		return st != "LEDGER_STATE_LEDGERED"
	}, 30*time.Second, 200*time.Millisecond, "entry A admits")

	// The production cadence: A's turn ran to completion (the fake
	// persisted its "Hi" user entry at the prompt) and settled; the
	// repeat arrives after it — age A's entry past the oracle's
	// window (the reachable sequential shape; the outbox's per-session
	// delivery lock serializes A before B ever posts).
	piAuthAgeUserEntries(t, fixture, sid, 30*time.Second)

	// Entry B: the SAME text, a distinct (newer) outbox entry. Its
	// idempotence window starts at ITS entry's first ledger stamp —
	// A's user entry is an OLDER delivery's write and must NOT absorb
	// B: B prompts.
	code, state = piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-dup-b", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-dup-b", 1)
		return st != "LEDGER_STATE_LEDGERED"
	}, 30*time.Second, 200*time.Millisecond, "entry B admits on its own turn")

	// The r1 defect's observable: two prompts at the child — the r1
	// windowless scan skipped the second entirely.
	prompts := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompts++
		}
	}
	require.Equal(t, 2, prompts, "two same-text distinct entries must drive two pi turns (the r1 windowless scan dropped the second)")

	// Promotion is store-evidence-driven on pi: one reconcile pass
	// promotes both admitted rows (each prompt's transcript presence).
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	require.Eventually(t, func() bool {
		_, stA := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-dup-a", 1)
		_, stB := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-dup-b", 1)
		return stA == "LEDGER_STATE_PROMOTED" || stA == "LEDGER_STATE_TURN_ENDED" ||
			stB == "LEDGER_STATE_PROMOTED" || stB == "LEDGER_STATE_TURN_ENDED"
	}, 10*time.Second, 100*time.Millisecond, "the store evidence promotes the rows")
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "both rows resolve — the queue drains")
}

// TestPiAdmitterWindowIdempotenceReDrive pins the window's OTHER side:
// a re-drive of the SAME entry (the crash/timeout window — the
// original reason the text-scan exists) still resolves
// idempotently: an entry persisted inside the row's window (at/after
// its ledger stamp) admits WITHOUT a second prompt.
func TestPiAdmitterWindowIdempotenceReDrive(t *testing.T) {
	_, _, fixture, _ := piAuthorityFixture(t)

	sid := "pinredrive1"
	piAuthSessionFile(t, fixture, sid)
	// The transcript's user entry carries the delivery text, stamped
	// INSIDE the window (after the row's ledger stamp): the prior
	// attempt landed it (ctx expiry mid-turn — the crash window).
	admitter := piAdmitter{seam: &piAuthoritySeam{
		transport: pi.NewLoopbackTransport(getAgentAddr(), "pi-auth-pin-pw"),
		adapter:   pi.NewAdapter(pi.NewLoopbackTransport(getAgentAddr(), "pi-auth-pin-pw"), log),
		health:    &piStoreHealth{},
	}}
	since := time.Now().Add(-time.Second)
	piAuthEntriesForAt(t, fixture, sid, "Hi", "the re-drive reply", time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id, err := admitter.Admit(ctx, sid, "msg_entry-redrive", "Hi", "", since)
	require.NoError(t, err)
	require.NotEmpty(t, id, "the in-window hit resolves the durable entry id")
	require.Equal(t, "eu_"+sid, id, "the correlation is the user entry's durable id")

	// No prompt reached the child — the idempotent leg.
	prompts := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompts++
		}
	}
	require.Zero(t, prompts, "an in-window re-drive must NOT re-prompt (at-most-once per text inside the window)")

	// OUTSIDE the window: a row ledgered AFTER the entry existed (its
	// window starts past the prior write) — the same text is a FRESH
	// admission: the pre-check misses and the prompt runs.
	future := time.Now().Add(time.Hour)
	id, err = admitter.Admit(ctx, sid, "msg_entry-old", "Hi", "", future)
	require.NoError(t, err)
	require.NotEqual(t, "eu_"+sid, id, "an out-of-window same text is a fresh admission (a new correlation)")
	prompts = 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompts++
		}
	}
	require.Equal(t, 1, prompts, "the out-of-window admission prompts (one fresh turn)")
}

// TestPiEventPumpDoesNotSpawnIdleChildren pins the review's
// pi-event-pump-attach-spawn finding: the pump's subscriptions do NOT
// attach pi children (the r1 defect: one ~79 MiB child per persisted
// session row just to hold SSE streams). Planted rows, no prompts ⇒
// no spawned children; a prompt (the admission path's own attach)
// still feeds the pump's armed subscription.
func TestPiEventPumpDoesNotSpawnIdleChildren(t *testing.T) {
	authority, seam, fixture, bridgeCap := piAuthorityFixture(t)

	// Plant three persisted session rows; the pump discovers and
	// subscribes them all (the no-attach signature).
	for _, sid := range []string{"pinnospawn1", "pinnospawn2", "pinnospawn3"} {
		piAuthSessionFile(t, fixture, sid)
	}
	for _, sid := range []string{"pinnospawn1", "pinnospawn2", "pinnospawn3"} {
		require.Eventually(t, func() bool {
			return piAuthSawRequest(bridgeCap, "GET /v1/pi/sessions/"+sid+"/events?attach=0")
		}, 10*time.Second, 100*time.Millisecond, "the pump must subscribe %s without attach", sid)
	}

	// NO child spawned for any of them: no boot logs exist (the
	// attach — and ONLY the attach — writes them).
	for _, sid := range []string{"pinnospawn1", "pinnospawn2", "pinnospawn3"} {
		_, statErr := os.Stat(filepath.Join(fixture, "boot", sid+".boot"))
		require.True(t, os.IsNotExist(statErr),
			"the pump must not spawn an idle child for %s (the r1 defect: one ~79 MiB child per persisted row)", sid)
	}

	// The armed feed still works: prompt ONE session (the admission
	// path's own attach) — its records reach the authority's fold.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sc, err := seam.transport.Session(ctx, "", "", "pinnospawn1")
	require.NoError(t, err)
	_, err = sc.Call(ctx, map[string]any{"type": "prompt", "message": "feed me"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(filepath.Join(fixture, "boot", "pinnospawn1.boot"))
		return statErr == nil
	}, 10*time.Second, 100*time.Millisecond, "the prompt's own attach spawns the child")
	require.Eventually(t, func() bool {
		state := authority.State()
		return state.Sessions["pinnospawn1"] != nil
	}, 15*time.Second, 100*time.Millisecond,
		"the prompt's records must reach the authority's fold through the pump's no-attach subscription")
}

// --- review r3: the immutable creation stamp ------------------------------

// piFlapProxy fronts the bridge with a toggle: down=true answers 503
// to every NEW request (established SSE streams keep flowing — the
// mid-turn settle-wait survives the flap, exactly a bridge outage's
// shape).
type piFlapProxy struct {
	mu   sync.Mutex
	down bool
	// losePromptAnswer: the next prompt RPC reaches the bridge (pi
	// takes it and persists the user entry), but its answer is lost
	// and the proxy goes down — the admitter never learns the
	// disposition.
	losePromptAnswer bool
	next             http.Handler
}

func (p *piFlapProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	down := p.down
	lose := p.losePromptAnswer
	p.mu.Unlock()
	if down {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"flap"}`))
		return
	}
	if lose && strings.HasSuffix(r.URL.Path, "/rpc") {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"type":"prompt"`)) {
			r.Body = io.NopCloser(bytes.NewReader(body))
			p.next.ServeHTTP(httptest.NewRecorder(), r)
			p.mu.Lock()
			p.losePromptAnswer = false
			p.down = true
			p.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"flap"}`))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	p.next.ServeHTTP(w, r)
}

func (p *piFlapProxy) setDown(v bool) {
	p.mu.Lock()
	p.down = v
	p.mu.Unlock()
}

// TestPiReDriveAfterFailedAttemptDoesNotDuplicate pins the review r3
// finding: the idempotence floor must be the entry's IMMUTABLE first
// ledger stamp, not a transition-bumped UpdatedAt. The re-arm path:
// the prompt lands the user entry (T_e), a bridge flap spanning the
// exhausted retry ladder fails the row (T_f ≈ T_e+6.2s of backoffs),
// the outbox re-arms at attempt+1 — the re-drive must resolve the
// LANDED entry (floor T_0, created at the first Deliver) and NOT
// prompt a second turn. The r3 defect (floor = the fail stamp − 5s)
// slid the floor PAST the entry: a duplicate pi turn for one delivery
// — the #1296/#1315 class the ledger exists to kill.
func TestPiReDriveAfterFailedAttemptDoesNotDuplicate(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-auth-pin-pw")
	bridge := httptest.NewServer(b.handler())
	t.Cleanup(bridge.Close)
	proxy := &piFlapProxy{next: b.handler()}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(front.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))

	// A SHORT admitter budget (set before construction — the Config
	// snapshots it): the mid-turn settle wait dies fast, the ladder
	// burns on the flapped bridge.
	piAdmitterTimeoutBudget = 600 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	sid := "pinflap1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "an earlier turn's text", "the flap reply")

	poller := newHarnessStatusPoller("127.0.0.1:1", time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(cancel)
	deps := serverDeps{}
	authority, _ := wirePiSidecarAuthority(ctx, &wg, &deps, "pi-auth-pin-pw", "pin-control-pw", poller)
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })
	base := piAuthServe(t, authority, nil)

	// t≈0: the delivery. The prompt lands (the fake persists "Hi"), but
	// its answer is lost and the bridge goes down for the whole retry
	// ladder: the admitter never learns pi accepted it. (A prompt whose
	// "started" answer DID arrive admits even when the settle wait
	// expires — TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised.)
	proxy.mu.Lock()
	proxy.losePromptAnswer = true
	proxy.mu.Unlock()
	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-flap", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
			if strings.HasPrefix(l, "prompt") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "attempt 1's prompt must land (the entry is persisted)")

	// The ladder exhausts (~6.2s of backoffs past the 600ms budget):
	// the row fails terminally for attempt 1.
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-flap", 1)
		return st == "LEDGER_STATE_FAILED"
	}, 30*time.Second, 200*time.Millisecond, "the flapped ladder must fail the attempt-1 row")

	// The bridge returns; the outbox re-arms at attempt+1 (the
	// terminus's automatic re-arm shape — the same entry, a fresh row).
	proxy.setDown(false)
	code, _ = piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-flap", 2)
	require.Equal(t, 200, code)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-flap", 2)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "the re-armed attempt must admit")

	// The r3 defect's observable: the floor slid to the FAIL stamp
	// (T_f−5s > T_e) — the re-drive re-prompted a second turn. The
	// immutable floor keeps the landed entry in-window: ONE prompt.
	prompts := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompts++
		}
	}
	require.Equal(t, 1, prompts,
		"the FAILED→re-arm re-drive must resolve the landed entry idempotently — no second pi turn for one delivery")
}

// --- the turn-start feed bootstrap (the 2026-12-07 first-turn incident) -----

// TestPiFirstTurnFoldIsComplete pins the pump's discovery race: a NEW
// session's first prompt (pi writes the session file AT the prompt;
// the pump discovers rows on its 2s dir scan) must not lose the turn's
// records. The pre-fix shape (live evidence, workspace 08d4585f):
// the authority's fold missed agent_start AND the user's
// message_start/message_end — the frontend's chat never saw the landed
// user message (the ordering defect) and the first busy mark never
// crossed the ABI stream. The admission path now bootstraps the
// session's event feed BEFORE the prompt: the folded stream must carry
// the USER message events for the delivery's session.
func TestPiFirstTurnFoldIsComplete(t *testing.T) {
	// Order independence: zero the warm floor (a prior test's failed
	// real pull stamps the shared last-pull clock; the floor would
	// otherwise skip this test's own warm attempts). Every mutation
	// rides piPhraseWarmMu: the ledger's admission goroutine can
	// outlive the test body and reads these vars under the same mutex
	// (the CI race detector's exact finding).
	piPhraseWarmMu.Lock()
	oldFloor := piPhraseWarmFloor
	piPhraseWarmFloor = 0
	piPhraseWarmLast = time.Time{}
	piPhraseWarmMu.Unlock()
	t.Cleanup(func() {
		piPhraseWarmMu.Lock()
		piPhraseWarmFloor = oldFloor
		piPhraseWarmMu.Unlock()
	})

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	client := piAuthEventsClient(t, base, "pi-auth-pin-pw")

	// The real-pi first-turn sequence (live capture, json.md): the
	// user's message_start/message_end ride the stream BEFORE the
	// assistant's — exactly the records the discovery race ate.
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"Hi"}],"timestamp":1796602424000}}`+"\n"+
			`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"Hi"}],"timestamp":1796602424000}}`+"\n"+
			`{"type":"message_start","message":{"role":"assistant","content":[{"type":"text","text":"pong"}]}}`+"\n"+
			`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"pong"}]}}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err, "the Events op must mount")
	defer func() { _ = stream.Close() }()
	require.True(t, stream.Receive(), "the snapshot frame must arrive: %v", stream.Err())
	require.NotNil(t, stream.Msg().GetSnapshot(), "the stream opens with the snapshot")

	// The first turn of a session whose file does not exist yet (the
	// pump's discovery surface is empty — no planted rows).
	sid := "pinfirstturn1"
	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-firstturn", 1)
	require.Equal(t, 200, code, "Deliver must land")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// The folded stream must carry the user's message records — the
	// events the chat's ordering (landed-user reconcile) and the busy
	// mark (agent_start) ride.
	sawUser, sawBusy := false, false
	deadline := time.Now().Add(25 * time.Second)
	for (!sawUser || !sawBusy) && time.Now().Before(deadline) {
		if !stream.Receive() {
			break
		}
		ev := stream.Msg().GetEvent()
		if ev == nil || ev.GetEvent().GetSessionId() != sid {
			continue
		}
		switch ev.GetEvent().GetType() {
		case abiv1.EventType_EVENT_TYPE_MESSAGE_START, abiv1.EventType_EVENT_TYPE_MESSAGE_END:
			if ev.GetEvent().GetMessage().GetType() == abiv1.MessageType_MESSAGE_TYPE_USER {
				sawUser = true
			}
		case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
			if ev.GetEvent().GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY {
				sawBusy = true
			}
		}
	}
	require.True(t, sawUser,
		"the first turn's USER message records must reach the authority's fold (the discovery race ate them pre-fix — the chat never saw the landed user message)")
	require.True(t, sawBusy,
		"the first turn's busy mark must reach the authority's fold (the discovery race ate agent_start pre-fix)")
}

// TestPiFirstTurnFramesArePhraseKeyed pins the bootstrap's PHRASE leg:
// the emission translator resolves the session's phrase from the local
// short-id replica, which the async warm worker fills ~1s after the
// FIRST FOLD — a race the first turn's frames lose (live evidence,
// workspace 08d4585f: seq 92/93 left harness-keyed, the chat dropped
// them as another session's noise). The admitter's pre-prompt warm
// fills the replica BEFORE the prompt, so every frame of the turn is
// phrase-keyed (wire session_id = the phrase, internal_session_id =
// the harness id — the #1817/#1821 piece-1 id space the frontend fold
// joins on). Pre-fix: no pull runs at all and the frames leave
// harness-keyed — both assertions red.
func TestPiFirstTurnFramesArePhraseKeyed(t *testing.T) {
	// Order independence: zero the warm floor (a prior test's warm —
	// failed real pull or fixture — stamps the shared last-pull clock
	// and would skip THIS test's fake pull). Every mutation rides
	// piPhraseWarmMu: the ledger's admission goroutine can outlive the
	// test body and reads these vars under the same mutex (the CI race
	// detector's exact finding).
	piPhraseWarmMu.Lock()
	oldFloor := piPhraseWarmFloor
	piPhraseWarmFloor = 0
	piPhraseWarmLast = time.Time{}
	piPhraseWarmMu.Unlock()
	t.Cleanup(func() {
		piPhraseWarmMu.Lock()
		piPhraseWarmFloor = oldFloor
		piPhraseWarmMu.Unlock()
	})

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	client := piAuthEventsClient(t, base, "pi-auth-pin-pw")

	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"Hi"}]}}`+"\n"+
			`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"Hi"}]}}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	// The registry pull seam: the pin's fake answers the warm by
	// populating the replica (the API's registry role in production).
	// Run-unique ids (count>1 / suite order independence): a fixed id
	// would already sit in the SHARED replica after the first run and
	// the warm would skip — the pull would never fire.
	sid := fmt.Sprintf("pinphrase%d", time.Now().UnixNano())
	phrase := fmt.Sprintf("shiny-phrase-pin-%d", time.Now().UnixNano())
	pulled := make(chan string, 1)
	fakePull := func(ctx context.Context) bool {
		currentSessionShortIDs().put(phrase, sid)
		select {
		case pulled <- sid:
		default:
		}
		return true
	}
	piPhraseWarmMu.Lock()
	oldPull := piPullSessionShortIDs
	piPullSessionShortIDs = fakePull
	piPhraseWarmMu.Unlock()
	t.Cleanup(func() {
		piPhraseWarmMu.Lock()
		piPullSessionShortIDs = oldPull
		piPhraseWarmMu.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err, "the Events op must mount")
	defer func() { _ = stream.Close() }()
	require.True(t, stream.Receive(), "the snapshot frame must arrive: %v", stream.Err())
	require.NotNil(t, stream.Msg().GetSnapshot(), "the stream opens with the snapshot")

	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-phrasekey", 1)
	require.Equal(t, 200, code, "Deliver must land")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// The warm leg ran (the pull fired for the session's turn).
	select {
	case <-pulled:
	case <-time.After(10 * time.Second):
		t.Fatal("the admitter's pre-prompt warm must invoke the registry pull (the phrase leg)")
	}

	// EVERY event frame for the session is phrase-keyed from the first
	// (the chat's join contract; the harness id rides additively). The
	// turn's settle ends the frame set — the loop exits there.
	frames, harnessKeyed := 0, ""
	deadline := time.Now().Add(20 * time.Second)
	settled := false
	for !settled && time.Now().Before(deadline) {
		if !stream.Receive() {
			break
		}
		ev := stream.Msg().GetEvent()
		if ev == nil {
			continue
		}
		// Match the session in EITHER id space: the phrase-keyed frame
		// carries internal_session_id=sid; a harness-keyed frame (the
		// defect) carries session_id=sid and NO internal — excluding it
		// here would exclude the failure mode the pin exists to catch.
		if ev.GetEvent().GetSessionId() != sid && ev.GetEvent().GetInternalSessionId() != sid {
			continue
		}
		frames++
		if ev.GetEvent().GetSessionId() != phrase && harnessKeyed == "" {
			harnessKeyed = ev.GetEvent().GetSessionId()
		}
		if ev.GetEvent().GetType() == abiv1.EventType_EVENT_TYPE_SESSION_STATUS &&
			ev.GetEvent().GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE {
			settled = true
		}
	}
	require.Greater(t, frames, 0, "the turn's frames must cross the Events op")
	require.Empty(t, harnessKeyed,
		"no frame of the turn may leave harness-keyed (sessionId=%q — the chat drops those as another session's noise); want the phrase on every frame", harnessKeyed)
}

// TestPiSidecarWiringInstallsFeedBootstrap is the bootstrap's mutation
// anchor: the production wiring must install the seam's feed
// bootstrap (delete the assignment and the first-turn pins above lose
// their arm — the admitter silently reverts to the discovery race).
func TestPiSidecarWiringInstallsFeedBootstrap(t *testing.T) {
	_, seam, _, _ := piAuthorityFixture(t)
	require.NotNil(t, seam.bootstrapFeed,
		"wirePiSidecarAuthority must install the seam's feed bootstrap (the admitter's pre-prompt arm)")
}

// TestPiEventPumpEnsureSubscribed_Contract pins the ensure leg's unit
// contract: an invalid id is refused without touching the pump, and an
// ensure against a serving bridge arms the subscription (live) so the
// second call is a cheap confirmation.
func TestPiEventPumpEnsureSubscribed_Contract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(": subscribed\n\n"))
			// SSE flush: without it the response headers sit in the
			// server's bufio and the pump's Do never returns (the real
			// bridge flushes per record).
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
			return
		}
		_, _ = w.Write([]byte(`{"sessions":[]}`))
	}))
	t.Cleanup(srv.Close)

	// A real authority for start's binding (its Ingest receives nothing
	// — the fake bridge emits no records); the pump under test points
	// at THIS test's bridge, not the fixture's.
	authority, _, _, _ := piAuthorityFixture(t)
	pump := newPiEventPump(srv.URL, "pw", zap.NewNop())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	pump.start(ctx, &wg, authority)

	// Invalid ids (charset / empty) are refused, never subscribed.
	for _, bad := range []string{"", "../etc", "sid.with.dots", "s " + strings.Repeat("x", 200)} {
		if pump.ensureSubscribed(ctx, bad) {
			t.Fatalf("ensureSubscribed must refuse an invalid session id %q", bad)
		}
	}

	// A valid id arms the feed: ensure returns true, the state reports
	// live, and the second ensure is the cheap confirmation.
	if !pump.ensureSubscribed(ctx, "pinensure1") {
		t.Fatal("ensureSubscribed must arm a serving bridge's subscription")
	}
	if !pump.state.live("pinensure1") {
		t.Fatal("the armed subscription must report live")
	}
	if !pump.ensureSubscribed(ctx, "pinensure1") {
		t.Fatal("an already-live session's ensure is a cheap confirmation")
	}
	cancel()
	wg.Wait()
}

// TestPiStatusz_ServesPollerSnapshot pins the statusz end of the
// missing-id chain: the poller's store (fed by the now-protocol-clean
// harness_status round trip) renders through buildPiStatuszHandler
// with sessions_ok:true and the snapshot's sessions/busy ages — the
// body the API's busy-snapshot flights decode authoritatively
// (sessions_ok:false is the "keep your state" answer that latched
// busy forever pre-fix).
func TestPiStatusz_ServesPollerSnapshot(t *testing.T) {
	store := &harnessStatusStore{}
	store.store(harnessStatusSnapshot{
		Sessions: []agentd.SessionInfo{
			{ID: "s1", Status: "busy"},
			{ID: "s2", Status: "idle"},
		},
		SessionsActive:    1,
		OldestBusySeconds: 42,
		BusyAges:          map[string]int{"s1": 42},
		AgentVersion:      "1.5.2",
	})
	deps := serverDeps{harnessStatus: store, healthCache: newHealthzCache(), startedAt: time.Now()}
	h := buildPiStatuszHandler(deps, nil, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/statusz", nil)
	h(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotNil(t, resp.SessionsOK, "sessions_ok must be present (the API's authoritative-signal gate)")
	require.True(t, *resp.SessionsOK, "a stored poll snapshot is authoritative session truth")
	require.Len(t, resp.Sessions, 2)
	require.Equal(t, "busy", resp.Sessions[0].Status)
	require.EqualValues(t, 42, resp.OldestBusySeconds)
	require.Equal(t, "1.5.2", resp.AgentVersion)
	require.Equal(t, "pi", resp.AgentType)
}

// piAuthAct issues one ABI Act op (the production V1-synchronous send
// route: the API's actSend → actSessionAction → this op).
func piAuthAct(t *testing.T, base, pw, sessionID, text string) (int, string) {
	t.Helper()
	payload := map[string]any{
		"sessionId": sessionID,
		"send":      map[string]any{"text": text},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Act", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(raw)
}

// TestPiActSendFirstTurnFoldIsComplete pins the PRODUCTION send route's
// first turn (the 2026-12-07 follow-up finding, live on v0.44.29): the
// frontend's synchronous POST /message rides actSend → the ABI Act op →
// piActor.Act's Send arm — which called adapter.Send directly and
// BYPASSED the admitter's feed bootstrap (the ledger/V2 path carried
// it). The actor's Send arm must arm the session's fold inputs (the
// pump subscription + the emission phrase) before the prompt too, or
// the new session's first-turn records — agent_start and the USER's
// message — are lost exactly as before the first fix (live evidence:
// turn started 05:32:59.26, the fold's first frame 05:33:01.56 — the
// 2s scan, no user records, zero MESSAGE_TYPE_USER frames).
func TestPiActSendFirstTurnFoldIsComplete(t *testing.T) {
	// Order independence: zero the warm floor (the shared-state
	// discipline of the first-turn pins above).
	piPhraseWarmMu.Lock()
	oldFloor := piPhraseWarmFloor
	piPhraseWarmFloor = 0
	piPhraseWarmLast = time.Time{}
	piPhraseWarmMu.Unlock()
	t.Cleanup(func() {
		piPhraseWarmMu.Lock()
		piPhraseWarmFloor = oldFloor
		piPhraseWarmMu.Unlock()
	})

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	client := piAuthEventsClient(t, base, "pi-auth-pin-pw")

	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"Hi"}]}}`+"\n"+
			`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"Hi"}]}}`+"\n"+
			`{"type":"message_start","message":{"role":"assistant","content":[{"type":"text","text":"pong"}]}}`+"\n"+
			`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"pong"}]}}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err, "the Events op must mount")
	defer func() { _ = stream.Close() }()
	require.True(t, stream.Receive(), "the snapshot frame must arrive: %v", stream.Err())
	require.NotNil(t, stream.Msg().GetSnapshot(), "the stream opens with the snapshot")

	// A NEW session's first turn, driven the way production drives it
	// (the Act send op — no ledger Deliver, no planted file).
	sid := "pinactsend1"
	code, body := piAuthAct(t, base, "pi-auth-pin-pw", sid, "Hi")
	require.Equal(t, 200, code, "the Act send must complete: %s", body)

	sawUser, sawBusy := false, false
	deadline := time.Now().Add(20 * time.Second)
	for (!sawUser || !sawBusy) && time.Now().Before(deadline) {
		if !stream.Receive() {
			break
		}
		ev := stream.Msg().GetEvent()
		if ev == nil {
			continue
		}
		if ev.GetEvent().GetSessionId() != sid && ev.GetEvent().GetInternalSessionId() != sid {
			continue
		}
		switch ev.GetEvent().GetType() {
		case abiv1.EventType_EVENT_TYPE_MESSAGE_START, abiv1.EventType_EVENT_TYPE_MESSAGE_END:
			if ev.GetEvent().GetMessage().GetType() == abiv1.MessageType_MESSAGE_TYPE_USER {
				sawUser = true
			}
		case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
			if ev.GetEvent().GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY {
				sawBusy = true
			}
		}
	}
	require.True(t, sawUser,
		"the ACT-driven first turn's USER message records must reach the fold (the actor's Send arm bypassed the bootstrap — the production route's live defect)")
	require.True(t, sawBusy, "the ACT-driven first turn's busy mark must reach the fold")
}

// TestPiStatusz_ReportsObservedProviders pins the 2026-12-07 false
// degradation: the controller's deep-status gate degrades pods whose
// statusz Connected list is empty — the pi statusz never populated it
// (connected:null, providers_configured:0) and EVERY healthy pi
// workspace flapped AgentHealthy=False (the HealthBanner's regular "no
// providers connected (configured=0, connected=[])" alarm). The pi
// statusz must report the providers observed in use (the snapshot's
// session models).
func TestPiStatusz_ReportsObservedProviders(t *testing.T) {
	store := &harnessStatusStore{}
	store.store(harnessStatusSnapshot{
		Sessions: []agentd.SessionInfo{
			{ID: "s1", Status: "idle", Model: "thekaocloud/glm-5.3"},
			{ID: "s2", Status: "busy", Model: "thekaocloud/glm-5.3"},
			{ID: "s3", Status: "idle", Model: "relay/opencode-relay"},
		},
		AgentVersion: "1.5.2",
	})
	deps := serverDeps{harnessStatus: store, healthCache: newHealthzCache(), startedAt: time.Now()}
	h := buildPiStatuszHandler(deps, nil, nil)

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotNil(t, resp.Connected, "the pi statusz must report observed providers — the controller's provider gate reads this")
	require.Len(t, resp.Connected, 2)
	require.Contains(t, resp.Connected, "thekaocloud")
	require.Contains(t, resp.Connected, "relay")
	require.Equal(t, 2, resp.ProvidersConfigured)
}

// TestPiEventPump_EnsureEvictsIdleSubscription — the 2026-12-20 storm's
// owner-directive pin: an actively ADMITTED session must never be
// refused its event stream while idle historical subscriptions hold the
// cap. The pump's cap is 2; A and B hold it; C's ensure (the admission
// path's own bootstrap arm) evicts the IDLEST subscription and arms C.
// Born-RED: the pre-fix shape refuses C outright ("the session streams
// on churn" — which, for a 993-session workspace whose dir listing is
// first-come-oldest, means NEVER: the user's session streams nothing
// and its badge latches busy).
//
// The LRU proof rides the touch: A receives an event (the recency
// fresh), B stays silent (the stalest) — the eviction's victim is B,
// never A. The scan's cap probe also asserts the pump's own cap field
// (the pins' 2, not the production 256).
func TestPiEventPump_EnsureEvictsIdleSubscription(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// The bridge stub: the SSE streams per session (the keepalive
	// frames, flushing — the pumpSession's scanner consumes them).
	var streamClosed sync.Map // sessionID -> chan struct{}
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/events") {
			http.NotFound(w, r)
			return
		}
		sid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/pi/sessions/"), "/events")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		flusher.Flush()
		done := make(chan struct{})
		streamClosed.Store(sid, done)
		defer close(done)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
				_, _ = w.Write([]byte("data: {\"kind\":\"keepalive\"}\n\n"))
				flusher.Flush()
			}
		}
	}))
	defer bridge.Close()

	logger := zap.NewNop()
	p := newPiEventPump(bridge.URL, "pw", logger)
	p.maxSubs = 2
	wg := &sync.WaitGroup{}
	pctx, pcancel := startPiEventPumpForTest(t, p, wg)
	defer pcancel()

	// A and B hold the cap. A streams an event (the touch: the LRU's
	// recency fresh); B stays silent (the stalest). All three dials ride
	// the ONE test-scoped cancellable parent (pctx — the pump loop's own
	// ctx): a dial on context.Background() orphans the reader from
	// pcancel, and the deferred bridge.Close() then blocks forever on
	// the outstanding SSE request (the CI hang class — 2× 25m timeouts).
	p.state.add("ses-A")
	p.spawnSession(pctx, "ses-A")
	p.state.add("ses-B")
	p.spawnSession(pctx, "ses-B")
	require.Eventually(t, func() bool { return p.state.isLive("ses-A") && p.state.isLive("ses-B") },
		3*time.Second, 20*time.Millisecond, "A and B's streams establish")
	p.state.touch("ses-A") // A's recency: the LRU keeps A, evicts B

	// C's ensure: the admission's bootstrap arm — the eviction's relief
	// valve must arm C (born-red: the pre-fix shape refuses).
	p.subscribeOne(pctx, "ses-C")
	require.True(t, p.state.has("ses-C"),
		"the ensured session must be armed (born-red: the pre-fix shape refused it — the user's session streamed nothing)")
	require.False(t, p.state.has("ses-B"),
		"the eviction's victim is the IDLEST subscription (B never streamed), never the touched A")
	require.True(t, p.state.has("ses-A"), "the touched session survives")

	// THE UNWIND PIN (the regression guard for the CI 25m-timeout
	// class): the pump's parent cancel must REACH every per-sub dial —
	// pumpSession rides NewRequestWithContext(subCtx), so the readers
	// exit, the subscriptions drain, and the deferred bridge.Close()
	// below can never block on an orphaned live stream. Born-RED:
	// against the context.Background() dial shape the readers are
	// orphaned from pcancel, this Eventually times out (and the
	// deferred Close then hangs the package — the 2× 25m CI lane kill).
	pcancel()
	require.Eventually(t, func() bool { return p.state.count() == 0 },
		2*time.Second, 20*time.Millisecond,
		"the pump's parent cancel unwinds every subscription reader (the per-sub dial rides the pump's ctx)")
}

// TestPiEventPump_ScanStillBoundsCap — the scan's cap discipline is
// untouched: the discovery pass respects the cap (the LRU is the ENSURE
// leg's relief valve only — the scan never evicts).
func TestPiEventPump_ScanStillBoundsCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		// The listing: three sessions (the cap 2 bounds the subs). The
		// wire shape mirrors the production bridge's contract
		// ({"sessions":[{"id":...}]} — piBridgeSessionList's parser), not
		// an invented {"data":[...]} that decodes to zero ids.
		_, _ = w.Write([]byte(`{"sessions":[{"id":"s1"},{"id":"s2"},{"id":"s3"}]}`))
	}))
	defer bridge.Close()

	logger := zap.NewNop()
	p := newPiEventPump(bridge.URL, "pw", logger)
	p.maxSubs = 2
	wg := &sync.WaitGroup{}
	pctx, pcancel := startPiEventPumpForTest(t, p, wg)
	defer pcancel()
	// The scan rides the test-scoped cancellable parent (never
	// context.Background() — the spawned readers must unwind with the
	// pin, or the deferred bridge.Close() blocks on their live streams).
	p.scan(pctx)
	require.Equal(t, 2, p.state.count(),
		"the scan's cap discipline holds — the LRU belongs to the ensure leg alone")
}

// startPiEventPumpForTest binds the pump's loop with the test's WaitGroup
// and a REAL light authority (the per-session reader's Ingest walks the
// authority's parse path — a nil authority SIGSEGVs the ordinals'
// atomic: the pump pins need the parse boundary alive). Returns the
// pump loop's OWN cancellable parent ctx: the pins' direct dials
// (spawnSession/subscribeOne/scan) must ride it, never
// context.Background() — an orphaned reader blocks bridge.Close()
// forever (the CI 25m-timeout class).
func startPiEventPumpForTest(t *testing.T, p *piEventPump, wg *sync.WaitGroup) (context.Context, context.CancelFunc) {
	auth, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      newPiEventParser(),
		Passwords:   []string{"pw"},
	})
	if err != nil {
		t.Fatalf("sessionstate.New: %v", err)
	}
	pctx, pcancel := context.WithCancel(context.Background())
	t.Cleanup(pcancel) // the safety net; the pins' own defer runs FIRST
	p.start(pctx, wg, auth)
	return pctx, pcancel
}

func (s *piEventPumpState) isLive(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.liveSub[id]
	return ok
}
