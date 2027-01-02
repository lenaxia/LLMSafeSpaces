// Copyright (C) 2026 Michael Klauser
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Package questioncallback is the pending_input lifecycle's completing
// suite (the 2026-12-16 owner directive "what about questions/callbacks?"):
// the platform's question/callback mechanism asserted at BEHAVIOR level —
//
//	the QUESTION leg: a worker's pending_input question renders for the
//	            manager (visible, attributable to the story) — born-red
//	            against the invisibility class;
//	the ANSWER leg: the answer routes back to the waiting worker and WAKES
//	            it (the injected-message mechanism) — born-red against the
//	            silent-drop class;
//	the RESUME leg: the post-answer resume PRESERVES the worker's context
//	            (the transcript continues; no re-charter; no ledger reset
//	            beyond the documented ONE attempts reset);
//	the TIMEOUT/WAIT semantics: the documented wait behavior asserted
//	            (board_wait's refusal classes; the pending_input
//	            lease/slot interaction — the 2026-12-14 lease-wedge class);
//
// as ONE class matrix: question type (block-on-answer / fire-and-forget /
// multi-question) × answer timing (immediate / delayed / never) × BOTH
// harness legs.
//
// ONE implementation parameterized by the harness handle (the
// ONE-implementation rule — tests/harness/README.md): the legs differ ONLY
// in their declared pending-ask capability (the §1.3 flag discipline).
// The question surface is harness-agnostic at this interface — the
// session contract's InputRequest vocabulary — and the suite drives the
// PRODUCTION pending-input composition on every leg:
// `api/internal/app.NewBoardPendingInputSource` (the #2127 wiring) over
// the leg's REAL adapter. The pi leg's adapter answers an AUTHORITATIVE
// EMPTY registry (pi documents no ask surface — pkg/agent/pi/adapter.go's
// §1.5 note): its registry-path cells type-skip NAMING the capability,
// never silently untested; its declared-path cells run the universal
// contract. The opencode leg's adapter rides the scripted harness's live
// ask registry (the 2.x /api/form + /api/permission/request lists the
// production consult polls), so the REAL parse path produces every ask.
//
// The world is the REAL board.Service over REAL PostgreSQL (the PG board
// lane — the invariants under test ARE Postgres arbitration: server-side
// stage machine writes, the wait-freeze predicates, the slot gate), with
// the seams scripted at their production interfaces: the spawner (the
// wake witness — a fresh worker receiving the token in its charter), the
// worker messenger (the directive plane), the event publisher (the
// §4.6 persist-then-publish plane — the wake's silent hole is a question
// that COMMITS but never PUBLISHES), and the reconciler's sweep (the
// coupling's auto-stage / auto-resume arms). Runs against TEST_DATABASE_URL
// (default: the CI PG service); skips typed when unreachable — a skip
// names what it skipped, never a silent green.
package questioncallback

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The suite's golden prose — byte-exact anchors across the legs (the
// sendsettle discipline: the worker's own words are the diagnosis AND
// the wire).
const (
	theGoldenQuestion  = "should the runtime bump land before the train cutoff?"
	theGoldenEventWait = "PR 2083 merge"
	testUser           = "qc-suite-user"

	// composePendingWaitReason's outputs (the coupling's own composer —
	// pkg/board/wait.go), pinned here as the manager-render contract.
	composedQuestionOnly = "worker session holds an unanswered question ask (waiting on a human)"
	composedPermAndQ     = "worker session holds unanswered permission and question asks (waiting on a human)"
	composedPermOnly     = "worker session holds an unanswered permission ask (waiting on a human)"
)

// ---------------------------------------------------------------------------
// The harness legs
// ---------------------------------------------------------------------------

// askRegistry is the leg's pending-ask surface at the abstract interface:
// the harness's live ask registry read through the leg's REAL adapter
// (ListPending — the production consult the PendingInputSource composes),
// armed in the session contract's InputRequest vocabulary (the
// harness-agnostic ask shape — the per-harness WIRE translation is the
// adapters' domain and stays there).
type askRegistry interface {
	// setPending replaces the harness's pending asks for one session (the
	// full set — an empty set is the ask RESOLVED, the answer having
	// routed through the harness's own ask flow).
	setPending(sessionID string, asks []session.InputRequest)
	// adapter is the leg's REAL adapter (the production delegate the
	// PendingInputSource consults).
	adapter() agent.Adapter
}

// harnessLeg is the suite's ONE handle type: the registered harness id +
// its declared pending-ask capability (the §1.3 flag discipline — flag
// off is DOCUMENTED absence, never silent untested) + the constructor of
// its registry world (the double from the adapter package — never a
// suite-local fake).
type harnessLeg struct {
	name        string
	askSurface  bool // the harness's live ask registry (pi: DOCUMENTED ABSENT)
	newRegistry func(t *testing.T) askRegistry
}

func qcLegs() []harnessLeg {
	return []harnessLeg{
		{name: "pi", askSurface: false, newRegistry: newPiRegistry},
		{name: "opencode", askSurface: true, newRegistry: newOCRegistry},
	}
}

// piRegistry is the pi leg's registry world: the REAL pi.Adapter over the
// adapter package's scripted harness. ListPending is pi's AUTHORITATIVE
// EMPTY (the §1.5 contract — no ask surface at all): setPending is a
// no-op BY THE LEG'S OWN DECLARED CAPABILITY, and every consult the
// coupling makes returns the honest empty.
type piRegistry struct {
	h  *pi.ScriptedHarness
	ad *pi.Adapter
}

func newPiRegistry(t *testing.T) askRegistry {
	t.Helper()
	h := pi.NewScriptedHarness(t.TempDir())
	return &piRegistry{h: h, ad: pi.NewAdapter(h, nil)}
}

func (r *piRegistry) setPending(string, []session.InputRequest) {}

func (r *piRegistry) adapter() agent.Adapter { return r.ad }

// ocRegistry is the opencode leg's registry world: the REAL
// opencode.Adapter over the adapter package's scripted harness, whose
// ask registry arms the 2.x /api/form + /api/permission/request lists
// the production consult polls — the REAL parse path produces every ask.
type ocRegistry struct {
	h  *opencode.ScriptedHarness
	ad *opencode.Adapter
}

func newOCRegistry(t *testing.T) askRegistry {
	t.Helper()
	h := opencode.NewScriptedHarness("qc-scripted-session")
	t.Cleanup(h.Close)
	return &ocRegistry{h: h, ad: h.Adapter(nil)}
}

func (r *ocRegistry) setPending(sessionID string, asks []session.InputRequest) {
	var qs, ps []string
	for _, a := range asks {
		if a.SessionID != sessionID {
			continue // the pod's registry is global; entries carry their session
		}
		switch a.Kind {
		case session.InputQuestion:
			qs = append(qs, ocQuestionWire(a))
		case session.InputPermission:
			ps = append(ps, ocPermissionWire(a))
		}
	}
	r.h.ArmPendingAsks(qs, ps)
}

func (r *ocRegistry) adapter() agent.Adapter { return r.ad }

// jq quotes one string as a JSON wire literal (the harness's entries are
// the wire JSON the Dialect's parsers consume — no suite-side struct
// drift).
func jq(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err) // a string literal cannot fail to marshal
	}
	return string(b)
}

// ocQuestionWire renders one question ask as the 2.x GET /api/form list
// entry — a bare Form.Info (DialectV2.ParseQuestionListItem's shape: id
// + sessionID + the fields array, the question on the field's
// description and the header on its title, the tool reference under
// metadata.tool {messageID, id} — the parse is the production path, the
// wire is its input).
func ocQuestionWire(a session.InputRequest) string {
	meta := `{"kind":"question"`
	if a.Tool != nil {
		meta += `,"tool":{"messageID":` + jq(a.Tool.MessageID) + `,"id":` + jq(a.Tool.CallID) + `}`
	}
	meta += `}`
	return `{"id":` + jq(a.ID) + `,"sessionID":` + jq(a.SessionID) + `,"title":"Questions","metadata":` + meta +
		`,"fields":[{"key":"q0","title":` + jq(a.Header) + `,"description":` + jq(a.Question) +
		`,"type":"string","options":[` + ocOptionsWire(a.Options) + `],"multiple":` +
		boolWire(a.Multiple) + `,"custom":` + boolWire(a.Custom) + `}]}`
}

// ocPermissionWire renders one permission ask as the 2.x GET
// /api/permission/request list entry — a bare Permission.Request
// (DialectV2.ParsePermissionListItem's shape: action ← permission,
// resources ← patterns, save ← always, the tool reference under
// source {type:"tool", messageID, id}).
func ocPermissionWire(a session.InputRequest) string {
	source := ""
	if a.Tool != nil {
		source = `,"source":{"type":"tool","messageID":` + jq(a.Tool.MessageID) + `,"id":` + jq(a.Tool.CallID) + `}`
	}
	pats := make([]string, 0, len(a.Patterns))
	for _, p := range a.Patterns {
		pats = append(pats, jq(p))
	}
	always := make([]string, 0, len(a.Always))
	for _, a2 := range a.Always {
		always = append(always, jq(a2))
	}
	return `{"id":` + jq(a.ID) + `,"sessionID":` + jq(a.SessionID) + `,"action":` + jq(a.Permission) +
		`,"resources":[` + strings.Join(pats, ",") + `],"save":[` + strings.Join(always, ",") + `]` + source + `}`
}

func ocOptionsWire(opts []session.InputOption) string {
	parts := make([]string, 0, len(opts))
	for _, o := range opts {
		parts = append(parts, `{"value":`+jq(o.Label)+`,"label":`+jq(o.Label)+`,"description":`+jq(o.Description)+`}`)
	}
	return strings.Join(parts, ",")
}

func boolWire(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// ---------------------------------------------------------------------------
// The scripted seams (the wake witnesses)
// ---------------------------------------------------------------------------

// spawnRecorder is the wake witness: every spawn is the board MINTING a
// fresh claim and delivering the token in its charter — the answer-wake
// arm of the re-claim exit. Silence is the preserve-case witness (the
// retraction and the coupling resume mint NOTHING).
type spawnRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *spawnRecorder) Spawn(_ context.Context, c *board.Claim) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c.ShortID)
	return "sess-" + c.ShortID, nil
}

func (r *spawnRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// abortRecorder is the wake's interrupt arm: the superseded live session
// aborted before the fresh worker spawns (nudge.fire's ordering).
type abortRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *abortRecorder) Abort(_ context.Context, _ string, sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sessionID)
	return nil
}

func (r *abortRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// directiveRecorder is the injected-message plane (#1747/#2046): the
// halt/resume directives delivered to in-flight workers ride the SAME
// orchestrator↔worker message machinery the platform already uses.
type directiveRecorder struct {
	mu    sync.Mutex
	calls []board.Directive
}

func (r *directiveRecorder) Deliver(_ context.Context, _ string, d board.Directive) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, d)
	return nil
}

func (r *directiveRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// planeRecorder is the §4.6 persist-then-publish event plane: every
// COMMITTED board event fans out here. The wake's silent hole is a
// question that COMMITS but never PUBLISHES — a discarded recordEventTx
// result commits a row nobody hears (the e2e pin's first CI exposure).
type planeRecorder struct {
	mu     sync.Mutex
	events []board.Event
}

func (r *planeRecorder) record(evt board.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, evt)
}

func (r *planeRecorder) count(action string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if e.Action == action {
			n++
		}
	}
	return n
}

// payloadMap returns the LAST event of the action's payload as a decoded
// map (JSON-robust field assertions — the payload's spacing is the
// writer's, never the assertion's).
func (r *planeRecorder) payloadMap(action string) map[string]any {
	raw := r.payload(action)
	if raw == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

// payload returns the LAST event of the action's JSON payload ("" when
// absent).
func (r *planeRecorder) payload(action string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].Action == action {
			return string(r.events[i].Payload)
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// The world
// ---------------------------------------------------------------------------

type qcWorld struct {
	t          *testing.T
	pool       *pgxpool.Pool
	svc        *board.Service
	recon      *board.Reconciler
	leg        harnessLeg
	reg        askRegistry
	spawns     *spawnRecorder
	aborts     *abortRecorder
	directives *directiveRecorder
	plane      *planeRecorder

	wsID      string
	projectID string
	epicID    string
	task      *board.Task
	claim     *board.Claim

	// The claim-time wake baselines: the CLAIM is itself a mint arm (the
	// fresh worker spawning at claim time), so every wake assertion in
	// the cells reads the DELTA against these baselines, never the
	// absolute count.
	spawnsAtClaim      int
	abortsAtClaim      int
	directivesAtClaim  int
	transitionsAtClaim int
}

func newQCWorld(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) *qcWorld {
	t.Helper()
	truncateBoard(t, pool)
	seedUser(t, pool)

	w := &qcWorld{
		t:          t,
		pool:       pool,
		leg:        leg,
		reg:        leg.newRegistry(t),
		spawns:     &spawnRecorder{},
		aborts:     &abortRecorder{},
		directives: &directiveRecorder{},
		plane:      &planeRecorder{},
	}
	// The harness-behavior config (the pkg/board kill-harness's shape:
	// the windows observable, the backoffs long enough to gate until
	// explicitly cleared).
	cfg := board.EngineConfig{
		LeaseDuration:      2700 * time.Second,
		NudgeMeasureWindow: 200 * time.Millisecond,
		ThrottleBackoff:    time.Hour,
		FailureBackoff:     500 * time.Millisecond,
		DRRQuantum:         1,
		SweepInterval:      time.Second,
	}
	// The pending source is the PRODUCTION composition (#2127) over the
	// leg's real adapter — never a suite-local re-implementation. The
	// phrase lookup errors loudly: this suite mints RAW session ids (the
	// pkg/board fake-spawner convention), so a phrase-form consult would
	// mean the identity discipline regressed under the suite.
	pendingSrc := board.NewAdapterPendingInputSource(w.reg.adapter(), loudPhraseLookup)
	w.svc = board.NewService(pool, cfg,
		board.WithWorkerSpawner(w.spawns.Spawn),
		board.WithWorkerAborter(w.aborts.Abort),
		board.WithWorkerMessenger(w.directives.Deliver),
		board.WithEventPublisher(w.plane.record),
		board.WithPendingInputSource(pendingSrc),
	)
	w.recon = board.NewReconciler(pool, cfg,
		board.WithWorkerAborter(w.aborts.Abort),
		board.WithPendingInputSource(pendingSrc),
	)
	// The reconciler wraps its OWN Service — the sweep's coupling events
	// publish through ITS plane, so the recorder installs on the
	// reconciler (the production wiring's own posture).
	w.recon.SetEventPublisher(w.plane.record)
	w.seedBoard()
	return w
}

// loudPhraseLookup refuses loudly: the suite's identities are raw.
func loudPhraseLookup(_ context.Context, _, phrase string) (string, error) {
	return "", fmt.Errorf("qc suite: unexpected phrase-form consult for %q (the suite mints raw session ids)", phrase)
}

func (w *qcWorld) seedBoard() {
	w.t.Helper()
	ws := newQCWorldSeed(w.t, w.pool)
	w.wsID = ws
	p, err := w.svc.CreateProject(context.Background(), w.owner(),
		board.ProjectInput{Name: "qc-proj-" + ws[:8], TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{}}, "")
	require.NoError(w.t, err)
	w.projectID = p.ID
	e, err := w.svc.CreateEpic(context.Background(), w.owner(), p.ID, "",
		board.EpicInput{Title: "qc-epic-" + p.ShortID, Outcome: "the question/callback lifecycle proven"}, "")
	require.NoError(w.t, err)
	// The claim scope requires an ACTIVE epic (the pkg/board harness's
	// seedEpic shape — a draft epic's tasks sit out of the claim scope).
	_, err = w.pool.Exec(context.Background(), `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID)
	require.NoError(w.t, err)
	w.epicID = e.ID
	task, err := w.svc.CreateTask(context.Background(), w.owner(), e.ID, "",
		board.TaskInput{
			Title:       "the question/callback story",
			Description: "the seeded charter — a re-charter would be the context-loss class",
			Tags:        []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{
				{Text: "the question renders", Met: false},
				{Text: "the answer wakes", Met: false},
			},
		}, "")
	require.NoError(w.t, err)
	w.task = task
}

// charterSnapshot is the context-preservation witness: the story's
// charter fields the lifecycle must never reset (no re-charter).
type charterSnapshot struct {
	Title, Description string
	Criteria           []board.AcceptanceCriterion
}

func (w *qcWorld) snapshotCharter() charterSnapshot {
	row := w.row()
	return charterSnapshot{Title: row.Title, Description: row.Description, Criteria: row.AcceptanceCriteria}
}

func (w *qcWorld) claimTask() {
	w.t.Helper()
	c, err := w.svc.ClaimNext(context.Background(), "qc-worker-"+w.wsID, w.wsID)
	require.NoError(w.t, err)
	require.NotNil(w.t, c.Task, "the seeded story claims")
	require.Equal(w.t, w.task.ID, c.TaskID)
	w.claim = c
	w.spawnsAtClaim = w.spawns.count()
	w.abortsAtClaim = w.aborts.count()
	w.directivesAtClaim = w.directives.count()
	require.NoError(w.t, w.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_transitions WHERE task_id=$1`, w.task.ID).Scan(&w.transitionsAtClaim))
}

// spawnDelta is the wake witness: spawns SINCE the claim (a positive
// delta is a mint behind the parked claim — the answer-wake arm; zero is
// the preserve-case).
func (w *qcWorld) spawnDelta() int { return w.spawns.count() - w.spawnsAtClaim }

func (w *qcWorld) abortDelta() int { return w.aborts.count() - w.abortsAtClaim }

func (w *qcWorld) worker() board.Actor {
	token := ""
	if w.claim != nil {
		token = w.claim.ClaimToken
	}
	return board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent, ClaimToken: token}
}

func (w *qcWorld) manager() board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: testUser,
		Surface: board.SurfaceAgentManager, WorkspaceID: w.wsID, SessionID: "qc-orchestrator-1"}
}

func (w *qcWorld) owner() board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceREST}
}

func (w *qcWorld) sweep() board.SweepResult {
	res, err := w.recon.Sweep(context.Background())
	require.NoError(w.t, err)
	return res
}

// row re-reads the story through the read edge (the same surface the
// manager's board_read rides — the render assertions read it).
func (w *qcWorld) row() *board.Task {
	t, err := w.svc.GetTask(context.Background(), w.task.ID, "")
	require.NoError(w.t, err)
	return t
}

func (w *qcWorld) declareUser(reason string) *board.Task {
	out, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, reason, "", "")
	require.NoError(w.t, err)
	return out
}

// rawRow is the raw DB row (the write-side truth beneath the read-edge
// decoration — the parked lease and the wait dress read at the store).
type rawTaskRow struct {
	PendingInput    bool
	PendingOrigin   *string
	WaitOn          *string
	WaitReason      *string
	ClaimToken      *string
	Attempts        int
	LeaseExpiresAt  *time.Time
	Stage           string
	AssigneeSession *string
}

func (w *qcWorld) rawRow() rawTaskRow {
	var out rawTaskRow
	require.NoError(w.t, w.pool.QueryRow(context.Background(),
		`SELECT pending_input, pending_origin, wait_on, wait_reason, claim_token, attempts,
		        lease_expires_at, stage, assignee_session
		 FROM tasks WHERE id=$1`, w.task.ID).
		Scan(&out.PendingInput, &out.PendingOrigin, &out.WaitOn, &out.WaitReason,
			&out.ClaimToken, &out.Attempts, &out.LeaseExpiresAt, &out.Stage, &out.AssigneeSession))
	return out
}

func (w *qcWorld) leaseAt() time.Time {
	var ts *time.Time
	require.NoError(w.t, w.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, w.task.ID).Scan(&ts))
	require.NotNil(w.t, ts, "the claimed row holds a lease")
	return *ts
}

// trailCount counts one action's committed trail rows for the story.
func (w *qcWorld) trailCount(action string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action=$1 AND item_id=$2`, action, w.task.ID).Scan(&n))
	return n
}

// healthWaiting finds the story's row in board_health's Waiting section
// (the manager's question surface).
// trailPayload reads the LAST board_events payload of one action for the
// story (JSON-decoded). The wait lifecycle's declaration/conversion
// events are the wait-broker's documented surface — the committed trail —
// while the QUESTION's flag event is the documented plane publication
// (the wake's silent-hole class).
func (w *qcWorld) trailPayload(action string) map[string]any {
	w.t.Helper()
	var raw string
	require.NoError(w.t, w.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE action=$1 AND item_id=$2 ORDER BY created_at DESC, id DESC LIMIT 1`,
		action, w.task.ID).Scan(&raw), "the %s event committed to the trail", action)
	var m map[string]any
	require.NoError(w.t, json.Unmarshal([]byte(raw), &m))
	return m
}

func (w *qcWorld) healthWaiting() *board.HealthWait {
	h, err := w.svc.BoardHealth(context.Background(), testUser)
	require.NoError(w.t, err)
	for i := range h.Waiting {
		if h.Waiting[i].TaskID == w.task.ID {
			return &h.Waiting[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// The shared lane bootstrap
// ---------------------------------------------------------------------------

var (
	poolOnce   sync.Once
	sharedPool *pgxpool.Pool
	poolErr    error
)

func qcPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	poolOnce.Do(func() {
		dsn := os.Getenv("TEST_DATABASE_URL")
		if dsn == "" {
			dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
		}
		sharedPool, poolErr = pgxpool.New(context.Background(), dsn)
		if poolErr != nil {
			return
		}
		poolErr = sharedPool.Ping(context.Background())
	})
	if poolErr != nil {
		t.Skipf("question/callback lifecycle suite: PostgreSQL unreachable (TEST_DATABASE_URL) — the PG board lane is the reproducible execution: %v", poolErr)
	}
	return sharedPool
}

func truncateBoard(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE`)
	require.NoError(t, err)
}

func seedUser(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'qc-suite@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, testUser)
	require.NoError(t, err, "users row must exist (FK target)")
	// The stage-personas opt-out (the pkg/board harness's legacy-suite
	// isolation): the #1939 flipped defaults would mint reviewer personas
	// on every →in_review entry — the refusal battery's forward exit must
	// be today's no-persona shape.
	_, err = pool.Exec(context.Background(), `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ($1, 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING`, testUser)
	require.NoError(t, err)
}

func newQCWorldSeed(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		 VALUES ($1, $2, $3, 'default', now(), now())`, id, testUser, "qc-ws-"+id[:8])
	require.NoError(t, err)
	return id
}

// ---------------------------------------------------------------------------
// THE MATRIX: question type × answer timing × both legs
// ---------------------------------------------------------------------------

// cellLedger is the matrix's totality ledger: every cell settles or skips
// TYPED — a red names every silent cell (the sendsettle discipline).
type cellLedger struct {
	mu    sync.Mutex
	rows  []string
	skips []string
}

func (l *cellLedger) run(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, name)
}

func (l *cellLedger) skip(name, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.skips = append(l.skips, name+": "+reason)
}

func TestHarnessQuestionCallbackLifecycle(t *testing.T) {
	pool := qcPool(t)
	var ledger cellLedger

	for _, leg := range qcLegs() {
		// -------- THE QUESTION LEG — the declared path (universal) --------
		t.Run(leg.name+"/declared/immediate_answer_manager_reclaim_wakes", func(t *testing.T) {
			ledger.run(leg.name + "/declared/immediate_answer_manager_reclaim_wakes")
			cellDeclaredImmediateManagerReclaim(t, pool, leg)
		})
		t.Run(leg.name+"/declared/immediate_answer_retraction_preserves", func(t *testing.T) {
			ledger.run(leg.name + "/declared/immediate_answer_retraction_preserves")
			cellDeclaredImmediateRetraction(t, pool, leg)
		})
		t.Run(leg.name+"/declared/delayed_answer_wait_holds", func(t *testing.T) {
			ledger.run(leg.name + "/declared/delayed_answer_wait_holds")
			cellDeclaredDelayedHold(t, pool, leg)
		})
		t.Run(leg.name+"/declared/never_answer_human_exits_hold", func(t *testing.T) {
			ledger.run(leg.name + "/declared/never_answer_human_exits_hold")
			cellDeclaredNeverHumanExitsHold(t, pool, leg)
		})
		t.Run(leg.name+"/wait_refusals/documented_classes", func(t *testing.T) {
			ledger.run(leg.name + "/wait_refusals/documented_classes")
			cellWaitRefusals(t, pool, leg)
		})
		t.Run(leg.name+"/eventwait/declarations_and_conversions", func(t *testing.T) {
			ledger.run(leg.name + "/eventwait/declarations_and_conversions")
			cellEventWaitConversions(t, pool, leg)
		})
		t.Run(leg.name+"/slotlease/parked_row_releases_slot", func(t *testing.T) {
			ledger.run(leg.name + "/slotlease/parked_row_releases_slot")
			cellParkedRowReleasesSlot(t, pool, leg)
		})

		// -------- THE REGISTRY PATH (fire-and-forget + multi-question) ----
		for _, cell := range []struct {
			name string
			body func(t *testing.T, pool *pgxpool.Pool, leg harnessLeg)
		}{
			{"registry/immediate_answer_auto_resume", cellRegistryImmediateAutoResume},
			{"registry/delayed_answer_class_transition", cellRegistryDelayedClassTransition},
			{"registry/never_answer_wait_holds", cellRegistryNeverHold},
			{"registry/multi_question_counts", cellRegistryMultiQuestionCounts},
		} {
			cell := cell
			t.Run(leg.name+"/"+cell.name, func(t *testing.T) {
				if !leg.askSurface {
					// §5 rule 5: the flag-off arm skips LOUDLY NAMING the
					// capability — pi documents no ask surface (the
					// adapter's authoritative-empty ListPending), so the
					// registry-path cells are the DECLARED absence, never
					// a silent green and never a fake failure.
					ledger.skip(leg.name+"/"+cell.name,
						"harness.ask_registry documented ABSENT for pi (the authoritative-empty ListPending — pkg/agent/pi/adapter.go's no-pending-input-surface contract)")
					t.Skipf("harness.ask_registry documented ABSENT for %s (the authoritative-empty ListPending — the pending-input coupling consults a registry this harness does not offer)", leg.name)
				}
				ledger.run(leg.name + "/" + cell.name)
				cell.body(t, pool, leg)
			})
		}
	}

	// The totality check: every leg ran every universal cell; the only
	// skips are the DOCUMENTED capability absences (each naming the flag).
	legs := qcLegs()
	universal := 7
	for _, leg := range legs {
		ran, skipped := 0, 0
		for _, r := range ledger.rows {
			if strings.HasPrefix(r, leg.name+"/") {
				ran++
			}
		}
		for _, s := range ledger.skips {
			if strings.HasPrefix(s, leg.name+"/") {
				skipped++
			}
		}
		wantSkips := 0
		wantRan := universal
		if leg.askSurface {
			wantRan += 4 // the registry-path cells run live on the ask-capable leg
		} else {
			wantSkips = 4 // ...and skip naming the capability on the leg without it
		}
		if ran != wantRan {
			t.Fatalf("matrix totality: leg %s ran %d cells, want %d (a missing cell is a silent hole)", leg.name, ran, wantRan)
		}
		if skipped != wantSkips {
			t.Fatalf("matrix totality: leg %s carries %d skips, want %d (an undocumented skip is a hidden lane)", leg.name, skipped, wantSkips)
		}
	}
}

// ---------------------------------------------------------------------------
// THE QUESTION + ANSWER + RESUME legs — the declared path
// ---------------------------------------------------------------------------

// cellDeclaredImmediateManagerReclaim: the worker asks (block-on-answer);
// the question renders for the manager on EVERY surface (the row read,
// board_health's Waiting section, the event plane); the manager ANSWERS
// via the re-claim exit; the answer WAKES (the fresh worker receives the
// token in its charter — the injected-message mechanism's mint arm); the
// resume preserves the charter (the ONE attempts reset is the DOCUMENTED
// exception).
func cellDeclaredImmediateManagerReclaim(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	charter := w.snapshotCharter()
	leaseAtClaim := w.leaseAt()

	// THE QUESTION: the worker declares board_wait{waitOn=user} — its own
	// prose, its live claim token.
	out := w.declareUser(theGoldenQuestion)

	// The row renders the question (attributable: the flag + the origin
	// + the typed dress ride the REAL stage — the row keeps in_progress
	// and its claim).
	require.True(t, out.PendingInput, "the flag set")
	require.NotNil(t, out.PendingOrigin, "the setter class stamped")
	require.Equal(t, "worker", *out.PendingOrigin, "the setter class — the retraction stays the setter's")
	require.Equal(t, "user", out.WaitOn)
	require.Equal(t, theGoldenQuestion, out.WaitReason, "the question renders VERBATIM")
	require.Equal(t, board.StageInProgress, out.Stage, "pending_input is a FLAG, not a stage — the row keeps its real stage")
	require.Equal(t, w.claim.ClaimToken, out.ClaimToken, "the claim kept (the clock suspended, the token live)")

	// The manager surfaces (the invisibility class born-red here):
	// board_health's Waiting section carries the question attributed to
	// the story; the read edge composes the prose and names the exits.
	hw := w.healthWaiting()
	require.NotNil(t, hw, "board_health's Waiting section carries the question — the manager hears it")
	require.Equal(t, "user", hw.WaitOn)
	require.Equal(t, theGoldenQuestion, hw.WaitReason)
	row := w.row()
	require.Equal(t, "user: "+theGoldenQuestion, row.WaitingOnTyped, "the composed waiting-on prose (the human is the blocker, the reason names what they hold)")
	require.Contains(t, row.PendingInputExit, "retraction", "the frozen state's read names the setter's own clear path")
	require.Contains(t, row.PendingInputExit, "board_move_stage", "...and the manager exits (the discovery needs no source-reading)")

	// The event plane (the wake's silent hole born-red here): the
	// committed question PUBLISHES post-commit with the setter-class
	// origin — a discarded publication commits a row nobody hears.
	require.Equal(t, 1, w.plane.count("pending_input_flag"), "the question reached the event plane (persist-then-publish)")
	flag := w.plane.payloadMap("pending_input_flag")
	require.Equal(t, "worker", flag["origin"], "the setter class rides the plane")
	require.Equal(t, true, flag["flag"], "the raise rides the plane")

	// THE ANSWER: the manager decides — the claim-token-less
	// manager-grade move to in_progress (the resume re-claim).
	reclaimed, err := w.svc.MoveStage(context.Background(), w.manager(), "", w.task.ShortID, board.StageInProgress, "", "")
	require.NoError(t, err)

	// The WAKE: a fresh claim minted, the fresh worker spawned (the
	// token in its charter — the injected-message mechanism's mint arm),
	// the superseded session interrupted first.
	require.Equal(t, 1, w.spawnDelta(), "the answer wakes: ONE fresh worker spawned with the fresh claim")
	require.Equal(t, 1, w.abortDelta(), "the superseded live session aborted before the fresh spawn")
	require.NotEqual(t, w.claim.ClaimToken, reclaimed.ClaimToken, "the re-claim mints a FRESH token (the parked claim is superseded)")
	require.False(t, reclaimed.PendingInput, "the re-claim exits the flag")

	// The RESUME: the flag cleared, the wait dress cleared, the ONE
	// attempts reset (the documented exception), the lease re-armed
	// (the fresh claim's liveness), the charter untouched.
	after := w.row()
	require.False(t, after.PendingInput)
	require.Empty(t, after.WaitReason)
	require.Empty(t, after.WaitingOn, "no stale waiting badge on the resumed row")
	require.Equal(t, 0, after.Attempts, "the exit is the ONE attempts reset (the DOCUMENTED reset)")
	require.Equal(t, charter.Title, after.Title, "no re-charter")
	require.Equal(t, charter.Description, after.Description)
	require.Equal(t, charter.Criteria, after.AcceptanceCriteria, "the criteria ledger survives")
	require.NotEqual(t, leaseAtClaim, w.leaseAt(), "the re-claim re-arms the lease")
	require.Equal(t, 0, w.plane.count("resume"), "the re-claim exit is a MINT arm, not a pause-resume directive")
	require.Equal(t, 2, w.trailCount("pending_input_flag"), "the raise AND the exit both audited on the trail")
	require.Equal(t, true, w.trailPayload("pending_input_flag")["reclaimed"], "the exit audits the flag side (the re-claim)")
}

// cellDeclaredImmediateRetraction: the SETTER's own un-freeze — the
// in-place preserve-case. Claim, lease ledger, identity, attempts
// untouched; no re-claim mint (the spawner SILENT — the worker continues
// its own claim); the real stage never moves (no transition row); the
// suspended clock resumes, never consumed.
func cellDeclaredImmediateRetraction(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	charter := w.snapshotCharter()
	leaseAtClaim := w.leaseAt()
	tokenAtClaim := w.claim.ClaimToken
	attemptsAtClaim := w.row().Attempts

	w.declareUser(theGoldenQuestion)
	require.Equal(t, 1, w.plane.count("pending_input_flag"), "precondition: the question raised")

	// THE ANSWER routed (the worker read it off the manager surface) —
	// the setter retracts: the same-stage move with the live token.
	out, err := w.svc.MoveStage(context.Background(), w.worker(), "", w.task.ShortID, board.StageInProgress, "", "")
	require.NoError(t, err)

	// The preserve-case: EVERYTHING the resume leg protects.
	require.False(t, out.PendingInput, "the flag cleared IN PLACE")
	require.Equal(t, tokenAtClaim, out.ClaimToken, "the claim token UNTOUCHED — no re-claim mint")
	require.Equal(t, attemptsAtClaim, out.Attempts, "the attempts ledger UNTOUCHED — no reset")
	require.Equal(t, board.StageInProgress, out.Stage, "the real stage never moved")
	require.Empty(t, out.WaitReason)
	require.Equal(t, charter.Title, out.Title, "no re-charter")
	require.Equal(t, charter.Description, out.Description)
	require.Equal(t, charter.Criteria, out.AcceptanceCriteria)

	// The wake witnesses: the spawner SILENT (the worker continues its
	// own claim — nothing re-minted), the lease RE-ARMED (the suspended
	// clock resumes, never consumed — a long park would otherwise resume
	// with a lapsed lease).
	require.Zero(t, w.spawnDelta(), "the preserve-case mints NOTHING")
	require.NotEqual(t, leaseAtClaim, w.leaseAt(), "the retraction re-arms the lease (the clock resumes, never consumed)")

	// The trail: the retraction audits its undo (the flagretract event —
	// distinct from the exits' flagclear — committed to the board's
	// event trail), and NO transition row (the real stage never moved —
	// the transitions LEDGER, not the verb's audit echo).
	var flagretractRaw string
	require.NoError(t, w.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE action='pending_input_flag' AND item_id=$1 AND payload->>'retracted'='true' ORDER BY created_at DESC LIMIT 1`,
		w.task.ID).Scan(&flagretractRaw), "the retraction audited its undo on the event trail")
	var retract map[string]any
	require.NoError(t, json.Unmarshal([]byte(flagretractRaw), &retract))
	require.Equal(t, "worker", retract["origin"], "the setter class rides the undo")
	var transitionsAfter int
	require.NoError(t, w.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_transitions WHERE task_id=$1`, w.task.ID).Scan(&transitionsAfter))
	require.Equal(t, w.transitionsAtClaim, transitionsAfter, "the retraction writes NO transition row (the real stage never moved)")
}

// cellDeclaredDelayedHold: the answer is DELAYED — the declared wait
// HOLDS across full reconciler sweeps: no resume, no flag clear, no
// reason clobber, no wedge, no sentinel (the #2203-A/B shape). The
// coupling's discriminator is the composer's prefix: a DECLARED reason
// (the worker's own prose) never matches and is never the coupling's to
// clear.
func cellDeclaredDelayedHold(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	token := w.claim.ClaimToken
	lease := w.leaseAt()

	w.declareUser(theGoldenQuestion)

	// The answer is DELAYED: two full sweeps pass (the coupling consults
	// the leg's real registry — quiet; the ladder walks).
	for i := 0; i < 2; i++ {
		res := w.sweep()
		require.Zero(t, res.PendingStaged, "the declared wait is not the coupling's to stage (the reason carries no composer prefix)")
		require.Zero(t, res.Resumes, "the declared wait is not the coupling's to clear")
	}

	// The wait HOLDS — the row sits, the claim kept, no wedge.
	row := w.rawRow()
	require.True(t, row.PendingInput, "the flag HELD")
	require.NotNil(t, row.WaitOn)
	require.Equal(t, "user", *row.WaitOn)
	require.NotNil(t, row.WaitReason)
	require.Equal(t, theGoldenQuestion, *row.WaitReason, "the worker's prose never clobbered")
	require.NotNil(t, row.ClaimToken)
	require.Equal(t, token, *row.ClaimToken, "the claim kept across the sweeps")
	require.Equal(t, board.StageInProgress, row.Stage, "no wedge — the declared wait freezes BOTH ladder arms")
	require.Equal(t, lease, w.leaseAt(), "the parked clock suspended — the sweep never consumed or re-armed it")
	require.Zero(t, w.spawnDelta(), "no mint behind the worker's back")
	require.Zero(t, w.plane.count("resume"), "no resume event")
}

// cellDeclaredNeverHumanExitsHold: the answer NEVER comes from the
// worker surface — pending_input's exits are human or manager decisions.
// Every worker-surface move on the flagged row that is NOT the setter's
// own retraction refuses WITH THE CLEAR PATHS NAMED (the frozen state is
// discoverable, the tsk-smooth-myriad-remembers discipline).
func cellDeclaredNeverHumanExitsHold(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	w.declareUser(theGoldenQuestion)

	// The forward exit (in_review) is NOT the retraction — refused, the
	// clear paths named.
	_, err := w.svc.MoveStage(context.Background(), w.worker(), "", w.task.ShortID, board.StageInReview, "evidence", "")
	require.Error(t, err)
	var guard *board.GuardError
	require.ErrorAs(t, err, &guard)
	require.Equal(t, board.GuardManagerSurface, guard.Code, "the worker surface is denied on the human exits")
	require.Contains(t, guard.Detail, "board_move_stage", "the refusal names the clear paths")
	require.Contains(t, guard.Detail, "retraction", "...the setter's own in-place clear")

	// The re-queue is equally denied (a human judgment).
	_, err = w.svc.MoveStage(context.Background(), w.worker(), "", w.task.ShortID, board.StageBacklog, "", "")
	require.Error(t, err)
	require.ErrorAs(t, err, &guard)
	require.Equal(t, board.GuardManagerSurface, guard.Code)

	// The wait HOLDS through the refusals (the row untouched by them).
	row := w.rawRow()
	require.True(t, row.PendingInput)
	require.NotNil(t, row.WaitReason)
	require.Equal(t, theGoldenQuestion, *row.WaitReason)
}

// ---------------------------------------------------------------------------
// The TIMEOUT/WAIT semantics — the documented refusal classes
// ---------------------------------------------------------------------------

// cellWaitRefusals: board_wait's refusal battery, asserted against the
// documented behavior (pkg/board/wait.go's guards, each carrying its own
// refusal prose). The in_review refusal is THE wedge class: the
// 2026-12-14 finding's terminalization wedge rides board_wait's own
// stage discipline (a reviewer's in_review claim is not a waiting
// worker) — the refusal is BY DESIGN and the suite pins its shape.
func cellWaitRefusals(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	t.Run("board_wait_from_in_review_refuses", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		// Forward exit: work done, awaiting review (no persona — the
		// stage-personas opt-out). The claim's token+lease end here.
		_, err := w.svc.MoveStage(context.Background(), w.worker(), "", w.task.ShortID, board.StageInReview, "evidence", "")
		require.NoError(t, err)
		// The wedge class: a USER-wait enters from in_progress ONLY (an
		// in_review reviewer claim may declare an EVENT-wait —
		// tsk-tonal-sitar-generates; the user-wait refusal is unchanged).
		_, err = w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, "the reviewer needs a scope call", "", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardStage, guard.Code)
		require.Contains(t, guard.Detail, "in_progress only", "the documented refusal (the reviewer's claim is not a waiting worker)")
	})

	t.Run("bad_waitOn_refuses", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, "phone", "call me", "", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardInput, guard.Code)
		require.Contains(t, guard.Detail, "waitOn must be 'user' or 'event'")
	})

	t.Run("user_wait_takes_no_condition", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, "decide", "pr_merged(2083)", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardInput, guard.Code)
		require.Contains(t, guard.Detail, "takes no condition")
	})

	t.Run("event_condition_grammar_is_closed", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		for _, cond := range []string{"merge(2083)", "pr_merged(07)", "pr_merged(abc)", "story_done(2083)", "ci_green(tsk-x)"} {
			_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, "waiting", cond, "")
			require.Error(t, err, "condition %q must refuse", cond)
			var guard *board.GuardError
			require.ErrorAs(t, err, &guard)
			require.Contains(t, guard.Detail, "primitive", "the refusal names the accepted vocabulary (never a silent guess)")
		}
	})

	t.Run("event_wait_requires_a_reason", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, "", "pr_merged(2083)", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardInput, guard.Code)
		require.Contains(t, guard.Detail, "wait_reason is required")
	})

	t.Run("declared_reason_cannot_forge_the_coupling_prefix", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, composedQuestionOnly, "", "")
		require.Error(t, err, "the composer's prefix is the coupling's RESERVED namespace — a forged reason would let the coupling clear a declared wait")
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardInput, guard.Code)
		require.Contains(t, guard.Detail, "reserved marker")
	})

	t.Run("placeholder_reason_refuses", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		// The whole-value token (the #1820 exact-match set): prose that
		// MENTIONS the token in passing is fine — the whole-value token
		// is the emission-corruption substitute, never a wait statement.
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, "tbd", "", "")
		require.Error(t, err, "a whole-value placeholder token is never a wait statement")
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardTextRejected, guard.Code)
		// The in-passing mention is FINE (the documented distinction).
		_, err = w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, "decide whether the TODO list ships with the train", "", "")
		require.NoError(t, err, "prose mentioning the token in passing is fine")
	})

	t.Run("oversized_reason_refuses_at_the_cap", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, strings.Repeat("q", 513), "", "")
		require.Error(t, err, "512 bytes is the documented cap — a reason is a pointer for humans, never a charter")
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardInput, guard.Code)
	})

	t.Run("stale_token_refuses", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		stale := w.worker()
		stale.ClaimToken = "stale-token"
		_, err := w.svc.DeclareWait(context.Background(), stale, "", w.task.ShortID, board.WaitOnUser, "any", "", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardClaimToken, guard.Code)
		require.Contains(t, guard.Detail, "live claim token")
	})

	t.Run("already_flagged_refuses_server_arbitrated", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		w.declareUser(theGoldenQuestion)
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnUser, "a second question", "", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardStage, guard.Code)
		require.Contains(t, guard.Detail, "already flagged")
	})

	t.Run("one_active_event_wait_per_story", func(t *testing.T) {
		w := newQCWorld(t, pool, leg)
		w.claimTask()
		_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, theGoldenEventWait, "pr_merged(2083)", "")
		require.NoError(t, err)
		_, err = w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, "another", "ci_green(2101)", "")
		require.Error(t, err)
		var guard *board.GuardError
		require.ErrorAs(t, err, &guard)
		require.Equal(t, board.GuardWaitDeclared, guard.Code)
		require.Contains(t, guard.Detail, "one per story")
	})
}

// cellEventWaitConversions: the event-wait's lifecycle — declare-and-sit
// (pending_input stays FALSE: an event-wait is not a flag — the lease
// hold of pkg/board/event_wait_hold.go keys on wait_on, not on the
// flag), and the two conversions (the flag
// wins over the event-wait; the event-wait wins over the flag), each
// audited on the plane.
func cellEventWaitConversions(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	token := w.claim.ClaimToken

	// The declaration: condition DATA rides the wait_declared event; the
	// row keeps in_progress UNflagged; the composed prose is bare (the
	// event-wait's reason — no "user:" prefix, the human is not the
	// blocker).
	_, err := w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, theGoldenEventWait, "pr_merged(2083)", "")
	require.NoError(t, err)
	row := w.rawRow()
	require.NotNil(t, row.WaitOn)
	require.Equal(t, "event", *row.WaitOn)
	require.NotNil(t, row.WaitReason)
	require.Equal(t, theGoldenEventWait, *row.WaitReason)
	require.False(t, row.PendingInput, "an event-wait is NOT a pending_input flag — the flag stays false")
	require.NotNil(t, row.ClaimToken)
	require.Equal(t, token, *row.ClaimToken, "the claim held")
	require.Equal(t, 1, w.trailCount("wait_declared"), "the declaration committed to the trail (the broker's documented surface)")
	decl := w.trailPayload("wait_declared")
	cond, ok := decl["condition"].(map[string]any)
	require.True(t, ok, "condition DATA in the payload (nothing executable crosses the worker surface)")
	require.Equal(t, "pr_merged", cond["primitive"])
	require.Equal(t, "2083", cond["arg"])
	require.Equal(t, "pr_merged(2083)", cond["text"], "the canonical spelling rides")

	// CONVERSION 1: the flag wins — a user-wait on an event-waiting row
	// converts (the human's question outranks the declarative wait).
	w.declareUser(theGoldenQuestion)
	row = w.rawRow()
	require.True(t, row.PendingInput)
	require.NotNil(t, row.WaitOn)
	require.Equal(t, "user", *row.WaitOn)
	require.NotNil(t, row.WaitReason)
	require.Equal(t, theGoldenQuestion, *row.WaitReason)
	require.Equal(t, 1, w.trailCount("wait_cleared"), "the conversion audited")
	require.Equal(t, "user_conversion", w.trailPayload("wait_cleared")["cleared"])

	// CONVERSION 2: the event-wait wins over the flag — declaring the
	// event-wait on a flagged row clears the flag (the coupling must not
	// re-stage a row out from under an event-wait).
	_, err = w.svc.DeclareWait(context.Background(), w.worker(), "", w.task.ShortID, board.WaitOnEvent, theGoldenEventWait, "ci_green(2101)", "")
	require.NoError(t, err)
	row = w.rawRow()
	require.False(t, row.PendingInput, "the flag cleared by the conversion")
	require.NotNil(t, row.WaitOn)
	require.Equal(t, "event", *row.WaitOn)
	require.Equal(t, 2, w.trailCount("wait_cleared"), "the second conversion audited")
	require.Equal(t, "event_conversion", w.trailPayload("wait_cleared")["cleared"])
}

// ---------------------------------------------------------------------------
// The lease/slot interaction — the 2026-12-14 lease-wedge class
// ---------------------------------------------------------------------------

// cellParkedRowReleasesSlot: the parked row RELEASES its worker slot and
// KEEPS its lease suspended — a pending_input story never starves the
// pool (the 2026-12-14 wedge finding's structural counter-arm: the slot
// gate counts the parked row FREE; the suspended lease never lapses into
// the ladder because the victims scan excludes flagged rows).
func cellParkedRowReleasesSlot(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	// A ONE-slot project: the parked story would starve the pool if the
	// gate counted it (the wedge class's exact shape).
	p, err := w.svc.CreateProject(context.Background(), w.owner(),
		board.ProjectInput{Name: "qc-one-slot", TargetWorkspaceID: w.wsID, WorkerSlots: 1, Tags: []string{}}, "")
	require.NoError(t, err)
	e, err := w.svc.CreateEpic(context.Background(), w.owner(), p.ID, "",
		board.EpicInput{Title: "qc-slot-epic", Outcome: "the slot gate sees the parked row free"}, "")
	require.NoError(t, err)
	_, err = w.pool.Exec(context.Background(), `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID)
	require.NoError(t, err)
	t1, err := w.svc.CreateTask(context.Background(), w.owner(), e.ID, "",
		board.TaskInput{Title: "the parked story", Description: "parks pending_input", Tags: []string{}, AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1", Met: false}}}, "")
	require.NoError(t, err)
	_, err = w.svc.CreateTask(context.Background(), w.owner(), e.ID, "",
		board.TaskInput{Title: "the queued story", Description: "claims through the gate", Tags: []string{}, AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1", Met: false}}}, "")
	require.NoError(t, err)
	_ = t1 // claim order is FIFO over the workspace; the cell parks whatever claims first

	// Claim story 1 (the workspace's FIFO — whichever task lands first)
	// and park it.
	c1, err := w.svc.ClaimNext(context.Background(), "qc-worker-1-"+w.wsID, w.wsID)
	require.NoError(t, err)
	require.NotNil(t, c1.Task, "the one-slot project's story claims")
	parkedID := c1.TaskID
	leaseAtClaim := leaseAt(t, pool, parkedID)
	worker := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent, ClaimToken: c1.ClaimToken}
	_, err = w.svc.DeclareWait(context.Background(), worker, "", c1.Task.ShortID, board.WaitOnUser, theGoldenQuestion, "", "")
	require.NoError(t, err)

	// The parked row RELEASES the slot: the next story claims THROUGH
	// the gate (a parked row's slot is free — the pool never starves
	// behind a question).
	c2, err := w.svc.ClaimNext(context.Background(), "qc-worker-2-"+w.wsID, w.wsID)
	require.NoError(t, err)
	require.NotNil(t, c2.Task, "the parked story's slot is FREE — the pool never starves behind a question")
	require.NotEqual(t, parkedID, c2.TaskID, "a DIFFERENT story claimed through the gate")

	// The parked lease clock is SUSPENDED: sweeps pass, the parked row's
	// lease is untouched (never consumed, never re-armed behind its
	// back), the claim kept — the flagged row is not a ladder victim.
	require.Equal(t, leaseAtClaim, leaseAt(t, pool, parkedID), "the parked clock suspended at claim value")
	for i := 0; i < 2; i++ {
		w.sweep()
	}
	require.Equal(t, leaseAtClaim, leaseAt(t, pool, parkedID), "the parked clock suspended across sweeps (the victims scan's NOT pending_input predicate)")
	parked, err := w.svc.GetTask(context.Background(), parkedID, "")
	require.NoError(t, err)
	require.True(t, parked.PendingInput, "the parked row holds its wait")
	require.Equal(t, c1.ClaimToken, parked.ClaimToken, "the parked row keeps its claim")
	require.Equal(t, board.StageInProgress, parked.Stage, "no wedge — the row sits parked")
}

// ---------------------------------------------------------------------------
// THE REGISTRY PATH — fire-and-forget + multi-question (opencode live;
// pi = the DOCUMENTED capability absence, skipped naming the flag)
// ---------------------------------------------------------------------------

// cellRegistryImmediateAutoResume: the FIRE-AND-FORGET question — the
// worker never declared; the harness raised the ask mid-turn and the
// platform's coupling stages it (the AUTOMATIC user-wait, #2127). The
// question renders attributable (the composed reason names the ask
// class, board_health carries it, the counts ride the event); the ANSWER
// routes through the harness's own ask flow (the ask RESOLVES — the
// callback); the coupling RESUMES in place: the flag clears, the lease
// re-arms, the claim/identity/attempts untouched, no mint, no re-charter.
func cellRegistryImmediateAutoResume(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	charter := w.snapshotCharter()
	assignee := w.claim.Assignee
	token := w.claim.ClaimToken
	leaseAtClaim := w.leaseAt()

	// The harness raised the question mid-turn (fire-and-forget from the
	// worker's perspective — its routes never froze; the registry holds
	// the ask).
	w.reg.setPending(assignee, []session.InputRequest{{
		ID: "ask-qc-1", SessionID: assignee, Kind: session.InputQuestion,
		Question: theGoldenQuestion, Header: "Scope", Custom: true,
		Options: []session.InputOption{{Label: "before cutoff", Description: "land it"}},
	}})

	// THE QUESTION (the coupling's auto-stage): the sweep stages the row
	// — attributable, claim-keeping, event-plane-visible.
	res := w.sweep()
	require.Equal(t, 1, res.PendingStaged, "the coupling staged the ask")
	row := w.row()
	require.True(t, row.PendingInput)
	require.NotNil(t, row.PendingOrigin, "the coupling stamps the origin")
	require.Equal(t, "worker", *row.PendingOrigin, "the coupling stages WORKER-origin (the auto-stage keeps the claim)")
	require.Equal(t, "user", row.WaitOn)
	require.Equal(t, composedQuestionOnly, row.WaitReason, "the composer names the ask class — the operator knows what the worker is blocked on")
	require.Equal(t, token, row.ClaimToken, "the auto-stage keeps the claim (no mint)")
	require.Zero(t, w.spawnDelta(), "no mint behind the parked worker")
	require.Equal(t, assignee, row.AssigneeSession, "the identity held")
	require.Equal(t, 1, w.plane.count("pending_stage"), "the staged ask published")
	staged := w.plane.payloadMap("pending_stage")
	require.Equal(t, float64(1), staged["pending_questions"], "the ask class's count rides")
	require.Equal(t, float64(0), staged["pending_permissions"])
	hw := w.healthWaiting()
	require.NotNil(t, hw, "board_health's Waiting section carries the staged ask")
	require.Equal(t, "user", hw.WaitOn)
	require.Contains(t, hw.WaitReason, "question")

	// THE ANSWER: the ask RESOLVES through the harness's own ask flow
	// (the registry quiet — the callback landed).
	w.reg.setPending(assignee, nil)

	// THE RESUME (the coupling's resolution arm): the sweep resumes the
	// row IN PLACE — the wake is the re-armed lease + the unblocked ask,
	// never a mint.
	res = w.sweep()
	require.Equal(t, 1, res.Resumes, "the coupling resumed the resolved ask")
	row = w.row()
	require.False(t, row.PendingInput, "the flag cleared")
	require.Empty(t, row.WaitReason)
	require.Empty(t, row.WaitingOn, "no stale badge")
	require.Equal(t, token, row.ClaimToken, "the claim UNTOUCHED — the worker continues in place")
	require.Equal(t, assignee, row.AssigneeSession, "the identity UNTOUCHED")
	require.Equal(t, charter.Title, row.Title, "no re-charter")
	require.Equal(t, charter.Description, row.Description)
	require.Equal(t, charter.Criteria, row.AcceptanceCriteria)
	require.Zero(t, w.spawnDelta(), "the resume mints NOTHING — the transcript continues in the SAME session")
	require.NotEqual(t, leaseAtClaim, w.leaseAt(), "the resume re-arms the lease IN PLACE (the wake)")
	require.Equal(t, 1, w.plane.count("resume"), "the resume published")

	// The discriminator (the #2203 guard, live): after the resume, a
	// DECLARED wait on the quiet registry HOLDS — the coupling may clear
	// only its OWN parks (the composer's prefix), never the worker's
	// prose.
	w.declareUser(theGoldenQuestion)
	res = w.sweep()
	require.Zero(t, res.Resumes, "the declared wait is not the coupling's to clear")
	require.True(t, w.row().PendingInput, "the declared wait held")
}

// cellRegistryDelayedClassTransition: a DELAYED answer — the permission
// ask resolves while the question ask stays open. The coupling's refresh
// leg rewrites the reason on the CLASS TRANSITION (a resolved ask must
// not leave the board naming the wrong class until full resolution) and
// the row STAYS parked (a partial resolution is not a resume).
func cellRegistryDelayedClassTransition(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	assignee := w.claim.Assignee
	token := w.claim.ClaimToken

	w.reg.setPending(assignee, []session.InputRequest{
		{ID: "ask-perm-1", SessionID: assignee, Kind: session.InputPermission,
			Permission: "bash", Patterns: []string{"git push*"}, Always: []string{}},
		{ID: "ask-qc-2", SessionID: assignee, Kind: session.InputQuestion,
			Question: theGoldenQuestion, Header: "Scope", Custom: true},
	})
	res := w.sweep()
	require.Equal(t, 1, res.PendingStaged)
	require.Equal(t, composedPermAndQ, w.row().WaitReason, "both classes named")
	staged := w.plane.payloadMap("pending_stage")
	require.Equal(t, float64(1), staged["pending_permissions"])
	require.Equal(t, float64(1), staged["pending_questions"])

	// The DELAYED answer: the permission resolves; the question stays.
	w.reg.setPending(assignee, []session.InputRequest{
		{ID: "ask-qc-2", SessionID: assignee, Kind: session.InputQuestion,
			Question: theGoldenQuestion, Header: "Scope", Custom: true},
	})
	res = w.sweep()
	require.Zero(t, res.Resumes, "a partial resolution is NOT a resume — the row stays parked on the open ask")
	row := w.row()
	require.True(t, row.PendingInput, "still parked")
	require.Equal(t, token, row.ClaimToken, "the claim held")
	require.Equal(t, composedQuestionOnly, row.WaitReason, "the reason REFRESHED on the class transition (never the stale both-class dress)")
	require.Zero(t, w.spawnDelta(), "no mint behind the parked worker")
}

// cellRegistryNeverHold: the answer NEVER comes — the ask stays open and
// the row stays parked across sweeps: the flag held, the reason held,
// the claim held, no resume, no wedge (the flagged row is not a ladder
// victim), no mint behind the worker's back. The never-answer semantics:
// the row waits on the human THROUGH the harness ask, and only the human
// (the ask's resolution, or the manager's exits) un-parks it.
func cellRegistryNeverHold(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	assignee := w.claim.Assignee
	token := w.claim.ClaimToken
	leaseAtClaim := w.leaseAt()

	w.reg.setPending(assignee, []session.InputRequest{{
		ID: "ask-qc-3", SessionID: assignee, Kind: session.InputQuestion,
		Question: theGoldenQuestion, Header: "Scope", Custom: true,
	}})
	res := w.sweep()
	require.Equal(t, 1, res.PendingStaged, "precondition: staged")
	require.Equal(t, 0, w.plane.count("resume"), "precondition: not resumed")

	// The answer never comes: full sweeps pass.
	for i := 0; i < 2; i++ {
		res = w.sweep()
		require.Zero(t, res.Resumes, "an unresolved ask never auto-resumes")
		require.Zero(t, res.PendingStaged, "the re-stage is idempotent (the parked row is not re-staged per sweep)")
	}

	row := w.row()
	require.True(t, row.PendingInput, "the flag HELD")
	require.Equal(t, composedQuestionOnly, row.WaitReason, "the composed reason held")
	require.Equal(t, token, row.ClaimToken, "the claim held")
	require.Equal(t, assignee, row.AssigneeSession, "the identity held")
	require.Equal(t, leaseAtClaim, w.leaseAt(), "the parked clock suspended (the coupling's stage write never touches the lease)")
	require.Equal(t, board.StageInProgress, row.Stage, "no wedge — the parked row is not a ladder victim")
	require.Zero(t, w.spawnDelta(), "no mint behind the parked worker")
}

// cellRegistryMultiQuestionCounts: MULTI-question — several asks open at
// once (two questions + one permission). The counts ride the staged
// event's payload and the composed reason names BOTH classes; the
// per-ask filter composes the per-session answer (the registry is
// global; another session's asks must not leak into this story's dress).
func cellRegistryMultiQuestionCounts(t *testing.T, pool *pgxpool.Pool, leg harnessLeg) {
	w := newQCWorld(t, pool, leg)
	w.claimTask()
	assignee := w.claim.Assignee

	w.reg.setPending(assignee, []session.InputRequest{
		{ID: "ask-q1", SessionID: assignee, Kind: session.InputQuestion,
			Question: theGoldenQuestion, Header: "Scope", Custom: true},
		{ID: "ask-q2", SessionID: assignee, Kind: session.InputQuestion,
			Question: "which relay region serves the nightly?", Header: "Fleet", Custom: true},
		{ID: "ask-p1", SessionID: assignee, Kind: session.InputPermission,
			Permission: "bash", Patterns: []string{"kubectl*"}, Always: []string{}},
		// A FOREIGN session's ask: the registry is global — the consult
		// filters by session (the per-ask filter composes the
		// per-session answer).
		{ID: "ask-foreign", SessionID: "sess-someone-else", Kind: session.InputQuestion,
			Question: "another worker's question", Header: "Other", Custom: true},
	})
	res := w.sweep()
	require.Equal(t, 1, res.PendingStaged)
	staged := w.plane.payloadMap("pending_stage")
	require.Equal(t, float64(2), staged["pending_questions"], "the story's own counts — the foreign ask filtered")
	require.Equal(t, float64(1), staged["pending_permissions"])
	require.Equal(t, composedPermAndQ, w.row().WaitReason, "both classes composed")
}

// leaseAt reads one task's parked lease (the suspension witness).
func leaseAt(t *testing.T, pool *pgxpool.Pool, taskID string) time.Time {
	t.Helper()
	var ts *time.Time
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, taskID).Scan(&ts))
	require.NotNil(t, ts, "the claimed row holds a lease")
	return *ts
}
