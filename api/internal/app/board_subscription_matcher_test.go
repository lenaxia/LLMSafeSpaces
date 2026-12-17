// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_subscription_matcher_test.go — design 0076 §11's BACKEND pins,
// over miniredis + the REAL matcher wiring (the real boardsubwake
// outbox, the real flip latches, the real matcher and worker
// constructors) with the registry/sender seams faked:
//
//   (a) one stage change + one subscriber ⇒ exactly ONE wake record
//       and ONE POST (the fake sender counts)
//   (b) THE DUPLICATE-EVENT PIN (#2257's shape simulated): re-run the
//       matcher / restart the worker mid-record / re-POST the same
//       event id ⇒ no second wake — with the born-red negative
//       control: the naive at-least-once shape (no boundary key)
//       double-delivers
//   (c) terminal transitions wake AND remove (a later event enqueues
//       nothing)
//   (d) no subscriber ⇒ no enqueue, and the consult is one indexed miss
//   (e) drained fires once on the flip (and re-arms for the re-drain)
//   (f) actor==subscriber ⇒ no record
//   (g) the dead-subscriber 404 ⇒ record terminal + edges dropped +
//       the loud warn

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// --- fixtures ---------------------------------------------------------------

// fakeMatcherDB is the in-memory registry + entity-state seam.
type fakeMatcherDB struct {
	mu          sync.Mutex
	edges       map[string][]board.SubscriptionEdge // entityID → edges
	taskEpic    map[string]string                   // taskID → epicID
	taskProject map[string]string                   // taskID → projectID (the consult's containing-project arm)
	epics       map[string]board.EpicFlipState      // epicID → current state
	projects    map[string]string                   // projectID → status
	shorts      map[string]string                   // "kind:id" → short id
	scopes      map[string]boardBusScope            // projectID → scope
	flips       []board.FlipEntity

	consults        int // EdgesForEntity calls (pin d: one indexed miss)
	flipReads       int // EpicFlipState reads (the async drainer's observation point)
	entityDeletes   map[string]int
	subscriberDrops map[string]int
	sweepCalls      int
	workspaces      []string
}

func newFakeMatcherDB() *fakeMatcherDB {
	return &fakeMatcherDB{
		edges:           map[string][]board.SubscriptionEdge{},
		taskEpic:        map[string]string{},
		taskProject:     map[string]string{},
		epics:           map[string]board.EpicFlipState{},
		projects:        map[string]string{},
		shorts:          map[string]string{},
		scopes:          map[string]boardBusScope{"prj-1": {owner: "user-1", workspaceID: "ws-1"}},
		entityDeletes:   map[string]int{},
		subscriberDrops: map[string]int{},
		workspaces:      []string{"ws-1"},
	}
}

func (d *fakeMatcherDB) EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]board.SubscriptionEdge, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.consults++
	out := append([]board.SubscriptionEdge{}, d.edges[entityID]...)
	epic := epicHint
	if epic == "" {
		epic = d.taskEpic[entityID]
	}
	if epic != "" {
		out = append(out, d.edges[epic]...)
	}
	// The containing-project arm (2026-12-13's hierarchical fan-out):
	// the SQL resolves it off the TASK row's project_id — a task
	// event's consult carries its project's watch edges in the same
	// read.
	if project := d.taskProject[entityID]; project != "" {
		out = append(out, d.edges[project]...)
	}
	return out, nil
}

func (d *fakeMatcherDB) DeleteEntityEdges(ctx context.Context, entityID string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := int64(len(d.edges[entityID]))
	delete(d.edges, entityID)
	d.entityDeletes[entityID]++
	return n, nil
}

func (d *fakeMatcherDB) DeleteSubscriberEdges(ctx context.Context, subscriber string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var n int64
	for id, edges := range d.edges {
		kept := edges[:0]
		for _, e := range edges {
			if e.Subscriber == subscriber {
				n++
			} else {
				kept = append(kept, e)
			}
		}
		d.edges[id] = kept
	}
	d.subscriberDrops[subscriber]++
	return n, nil
}

func (d *fakeMatcherDB) SweepOrphanEdges(ctx context.Context) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepCalls++
	return 0, nil
}

func (d *fakeMatcherDB) DiscoverWorkspaces(ctx context.Context) ([]string, error) {
	return d.workspaces, nil
}

func (d *fakeMatcherDB) EpicFlipState(ctx context.Context, epicID string) (board.EpicFlipState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flipReads++
	st, ok := d.epics[epicID]
	if !ok {
		return board.EpicFlipState{}, fmt.Errorf("no epic %s", epicID)
	}
	return st, nil
}

func (d *fakeMatcherDB) ProjectStatusOf(ctx context.Context, projectID string) (string, error) {
	return d.projects[projectID], nil
}

func (d *fakeMatcherDB) EntityShortID(ctx context.Context, kind, entityID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if short, ok := d.shorts[kind+":"+entityID]; ok {
		return short, nil
	}
	return entityID, nil
}

func (d *fakeMatcherDB) ScopeForProject(ctx context.Context, projectID string) (boardBusScope, error) {
	sc, ok := d.scopes[projectID]
	if !ok {
		return boardBusScope{}, fmt.Errorf("no scope for project %s", projectID)
	}
	return sc, nil
}

func (d *fakeMatcherDB) DistinctFlipEntities(ctx context.Context) ([]board.FlipEntity, error) {
	return d.flips, nil
}

func (d *fakeMatcherDB) addEdge(kind, entityID, subscriber string, events []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.edges[entityID] = append(d.edges[entityID], board.SubscriptionEdge{
		EntityID: entityID, EntityKind: kind, Subscriber: subscriber, Events: events,
	})
}

// recordingLogger captures Warn/Info for the loud-pin assertions.
type recordingLogger struct {
	mu    sync.Mutex
	warns []string
}

func (l *recordingLogger) Warn(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, msg+" "+fmt.Sprint(args...))
}

func (l *recordingLogger) Info(msg string, args ...any) {}

func (l *recordingLogger) warnsContaining(needle string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, w := range l.warns {
		if strings.Contains(w, needle) {
			n++
		}
	}
	return n
}

// wakeFakeSender is the V1 delivery seam: a raw-passthrough resolver
// and a POST recorder whose ADMISSION mirrors the agentd's
// session-message boundary (design §7.1): a per-session recent-key
// ledger — a Send whose DedupKey was already admitted returns 200 and
// enqueues NOTHING.
type wakeFakeSender struct {
	mu        sync.Mutex
	posts     []wakeFakePost
	inbox     map[string][]string // session → landed messages
	admission map[string]map[string]bool
	dead      map[string]bool // sessions that 404 (archived/reaped)
	failNext  map[string]error
}

type wakeFakePost struct {
	UserID, WorkspaceID, Session, Text, DedupKey string
}

func newWakeFakeSender() *wakeFakeSender {
	return &wakeFakeSender{
		inbox:     map[string][]string{},
		admission: map[string]map[string]bool{},
		dead:      map[string]bool{},
		failNext:  map[string]error{},
	}
}

func (s *wakeFakeSender) ResolveSessionRef(ctx context.Context, workspaceID, ref string) (string, error) {
	return ref, nil // subscribers are canonical raw ids — passthrough
}

func (s *wakeFakeSender) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	s.mu.Lock()
	if err, ok := s.failNext[sessionID]; ok {
		delete(s.failNext, sessionID)
		s.mu.Unlock()
		return nil, err // one-shot failure (the ambiguous arm)
	}
	if s.dead[sessionID] {
		s.mu.Unlock()
		return nil, &agent.SessionNotFoundError{Err: &agent.HTTPStatusError{Op: "POST /session/" + sessionID + "/message", Status: 404, Body: "session gone"}}
	}
	if opts.DedupKey != "" {
		seen, ok := s.admission[sessionID]
		if !ok {
			seen = map[string]bool{}
			s.admission[sessionID] = seen
		}
		if seen[opts.DedupKey] {
			// The #2257 no-op: 200, enqueues nothing.
			s.posts = append(s.posts, wakeFakePost{UserID: userID, WorkspaceID: workspaceID, Session: sessionID, Text: text, DedupKey: opts.DedupKey})
			s.mu.Unlock()
			return &session.Message{}, nil
		}
		seen[opts.DedupKey] = true
	}
	s.posts = append(s.posts, wakeFakePost{UserID: userID, WorkspaceID: workspaceID, Session: sessionID, Text: text, DedupKey: opts.DedupKey})
	s.inbox[sessionID] = append(s.inbox[sessionID], text)
	s.mu.Unlock()
	return &session.Message{}, nil
}

func (s *wakeFakeSender) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	return nil
}

// Release satisfies the #2265-era boardV1Sender surface (the
// auto-archive's pod-side stop leg); the wake worker never calls it —
// the fake is a no-op.
func (s *wakeFakeSender) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return nil
}

func (s *wakeFakeSender) inboxCount(session string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inbox[session])
}

func (s *wakeFakeSender) postCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

// matcherHarness is one full wiring: real outbox + real latches + real
// matcher + real worker over the fakes.
type matcherHarness struct {
	mr     *miniredis.Miniredis
	client *redis.Client
	outbox *boardsubwake.Service
	db     *fakeMatcherDB
	lg     *recordingLogger
	m      *boardSubscriptionMatcher
	pub    board.EventPublisher
	sender *wakeFakeSender
	worker *boardWakeWorker
	next   *v1Spy
}

func newMatcherHarness(t *testing.T) *matcherHarness {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	outbox := boardsubwake.New(client)
	db := newFakeMatcherDB()
	lg := &recordingLogger{}
	spy := &v1Spy{}
	m := newBoardSubscriptionMatcher(context.Background(), boardSubscriptionMatcherDeps{
		Next:    spy.publisher,
		DB:      db,
		Outbox:  outbox,
		Latches: newBoardFlipLatches(client),
		Logger:  lg,
	})
	require.NotNil(t, m)
	sender := newWakeFakeSender()
	worker := newBoardWakeWorker(boardWakeWorkerDeps{
		Store:  outbox,
		DB:     db,
		Sender: sender,
		Logger: lg,
	})
	require.NotNil(t, worker)
	return &matcherHarness{
		mr: mr, client: client, outbox: outbox, db: db, lg: lg,
		m: m, pub: m.Publisher(), sender: sender, worker: worker, next: spy,
	}
}

func (h *matcherHarness) records(t *testing.T) []boardsubwake.Record {
	t.Helper()
	recs, err := h.outbox.List(context.Background(), "ws-1")
	require.NoError(t, err)
	return recs
}

func (h *matcherHarness) requireRecordCount(t *testing.T, n int, msg string) {
	t.Helper()
	require.Eventually(t, func() bool { return len(h.records(t)) == n },
		3*time.Second, 10*time.Millisecond, msg)
}

// requireFlipReadsAtLeast waits until the matcher's flip evaluations
// have READ the epic state at least n times, returning the current
// count — the async drainer's own observation point. A
// recordCount==0 assert cannot order a state mutation (0 is
// trivially true before the drainer even picked the event up); the
// read counter can: a mutation after read n is invisible to every
// evaluation that already ran.
func (h *matcherHarness) requireFlipReadsAtLeast(t *testing.T, n int) int {
	t.Helper()
	var cur int
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		cur = h.db.flipReads
		return cur >= n
	}, 3*time.Second, 5*time.Millisecond, "the flip evaluation read the state")
	return cur
}

func (h *matcherHarness) pass(t *testing.T) {
	t.Helper()
	h.worker.pass(context.Background())
}

// stageEvent renders one committed move_stage row for task-1.
func stageEvent(eventID, from, to string) board.Event {
	return stageEventFor(eventID, "task-1", from, to)
}

// stageEventFor renders one committed move_stage row for the named task.
func stageEventFor(eventID, taskID, from, to string) board.Event {
	return board.Event{
		ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: taskID,
		Action:    "move_stage",
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(fmt.Sprintf(`{"task_id":%q,"from_stage":%q,"resulting_stage":%q}`, taskID, from, to)),
		CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}
}

// generationEvent builds the empty-turn breaker's audit event (the
// matcher's wake input — the 2026-12-13 incident shape).
func generationEvent(eventID, policy string) board.Event {
	return board.Event{
		ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    board.ActionGenerationUnhealthy,
		Actor:     []byte(`{"kind":"system","surface":"generation_breaker"}`),
		Payload:   []byte(fmt.Sprintf(`{"task_id":"task-1","short_id":"tsk-crimson-finch-blooms","policy":%q,"class":"%s","cause":"provider/generation unhealthy: 429"}`, policy, map[string]string{"escalate": "unknown", "cooldown": "retryable"}[policy])),
		CreatedAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
	}
}

// sessionHungEvent builds the D6 sweep's audit event (the matcher's
// wake input — the 2026-12-14 incident shape: seven notify-only log
// lines across 2.5h, zero wakes; the payload carries the session
// identity, the hang metrics, and the claim's story, with the rendered
// detail line the subscriber body reads verbatim).
func sessionHungEvent(eventID string) board.Event {
	return board.Event{
		ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    board.ActionSessionHung,
		Actor:     []byte(`{"kind":"system","surface":"reconciler"}`),
		Payload:   []byte(`{"task_id":"task-1","short_id":"tsk-crimson-finch-blooms","session_id":"ses-hung-worker","oldest_busy_seconds":7354,"last_progress_seconds":7388,"policy":"notify_only","detail":"hung worker session ses-hung-worker: busy 7354s, no message progress 7388s (notify-only)"}`),
		CreatedAt: time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC),
	}
}

func projectEvent(action, to string) board.Event {
	return board.Event{
		ID: "evt-" + action, ProjectID: "prj-1", ItemKind: "project", ItemID: "prj-1",
		Action:    action,
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(fmt.Sprintf(`{"id":"prj-1","status":%q}`, to)),
		CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}
}

// --- (a) one stage change, one subscriber ⇒ one record, one POST -----------------

func TestBoardSubscriptionMatcher_OneStageChangeOneWake(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(stageEvent("evt-1", "in_progress", "in_review"))

	h.requireRecordCount(t, 1, "one stage change mints exactly one wake record")
	rec := h.records(t)[0]
	assert.Equal(t, "ses-alpha", rec.Subscriber)
	assert.Equal(t, "evt-1", rec.EventID)
	assert.Equal(t, board.SubEventStageChanged, rec.Event)
	assert.Equal(t, "in_progress", rec.From)
	assert.Equal(t, "in_review", rec.To)
	assert.Equal(t, "user-1", rec.OwnerUserID)

	// The wrapped leg saw the event (the matcher WRAPS the chain, never
	// replaces it).
	assert.Equal(t, 1, h.next.count())

	// The worker delivers exactly once.
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-alpha") == 1 }, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, h.sender.postCount(), "one POST (the fake sender counts)")

	// The delivered body is §6's shape: the v1 sentinel + the advisory prose.
	h.sender.mu.Lock()
	text := h.sender.inbox["ses-alpha"][0]
	h.sender.mu.Unlock()
	assert.True(t, strings.HasPrefix(text, "<!-- lsp:agent-message-v1 {"), "the v1 sentinel prefix")
	var payload map[string]any
	line := strings.SplitN(strings.TrimSuffix(strings.Split(text, "\n")[0], " -->"), "<!-- lsp:agent-message-v1 ", 2)
	require.NoError(t, json.Unmarshal([]byte(line[1]), &payload))
	assert.Equal(t, "board-wake", payload["mode"])
	assert.Equal(t, "task", payload["entity"])
	assert.Equal(t, "tsk-crimson-finch-blooms", payload["entityId"])
	assert.Equal(t, "in_progress", payload["from"])
	assert.Equal(t, "in_review", payload["to"])
	assert.Equal(t, map[string]any{"kind": "user", "session": "ses-actor"}, payload["actor"])
	assert.Equal(t, "evt-1", payload["eventId"])
	assert.Contains(t, text, "BOARD WAKE: task tsk-crimson-finch-blooms moved in_progress → in_review (by ses-actor).")
	assert.Contains(t, text, "No reply required unless you want to act on it. Event id: evt-1")

	// The record terminalized delivered.
	require.Eventually(t, func() bool {
		recs := h.records(t)
		return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
	}, 3*time.Second, 10*time.Millisecond)
}

// --- (b) THE duplicate-event pin (#2257 simulated) -------------------------------

// TestBoardSubscriptionMatcher_GenerationUnhealthyEscalateWakesWithStoryIdentity:
// the breaker's ESCALATE park wakes the task's subscribers with the
// story identity (the short id on the record AND the delivered body) —
// the AC's "subscriber wakes with story identity" leg.
func TestBoardSubscriptionMatcher_GenerationUnhealthyEscalateWakesWithStoryIdentity(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(generationEvent("gen-esc-1", "escalate"))

	h.requireRecordCount(t, 1, "the escalation park mints exactly one wake record")
	rec := h.records(t)[0]
	assert.Equal(t, board.SubEventGenerationUnhealthy, rec.Event)
	assert.Equal(t, "tsk-crimson-finch-blooms", rec.EntityShortID, "the story identity rides the record")
	assert.Equal(t, "ses-alpha", rec.Subscriber)

	// The delivered body names the story (the identity the orchestrator
	// reads) and the park shape.
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-alpha") == 1 }, 3*time.Second, 10*time.Millisecond)
	h.sender.mu.Lock()
	text := h.sender.inbox["ses-alpha"][0]
	h.sender.mu.Unlock()
	assert.Contains(t, text, "tsk-crimson-finch-blooms")
	assert.Contains(t, text, board.SubEventGenerationUnhealthy)
}

// TestBoardSubscriptionMatcher_GenerationUnhealthyCooldownStaysQuiet:
// the self-healing cooldown blip is ACKED UNREAD — no consult, no
// record, no delivery (the three-level 429 discipline: wakes fire on
// persistent escalation, never on a self-healing blip).
func TestBoardSubscriptionMatcher_GenerationUnhealthyCooldownStaysQuiet(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)

	h.pub(generationEvent("gen-cool-1", "cooldown"))
	h.pass(t)

	h.requireRecordCount(t, 0, "a self-healing cooldown blip never wakes")
	assert.Equal(t, 0, h.db.consults, "the blip is acked unread — zero matcher cost")
	assert.Equal(t, 0, h.sender.postCount(), "nothing delivered")
}

// TestBoardSubscriptionMatcher_SessionHungWakesWithStoryIdentityAndHangFacts:
// the D6 sweep's audit event wakes the story's subscribers with the
// story identity AND the hang facts (the record's detail renders
// verbatim — the subscriber reads the hung session and the metrics
// without a board read). The 2026-12-14 incident's ask: the escalation
// must WAKE the manager, not log.
func TestBoardSubscriptionMatcher_SessionHungWakesWithStoryIdentityAndHangFacts(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(sessionHungEvent("d6-hung-1"))

	h.requireRecordCount(t, 1, "the hang escalation mints exactly one wake record")
	rec := h.records(t)[0]
	assert.Equal(t, board.SubEventSessionHung, rec.Event)
	assert.Equal(t, "tsk-crimson-finch-blooms", rec.EntityShortID, "the story identity rides the record")
	assert.Equal(t, "ses-alpha", rec.Subscriber)
	assert.Equal(t, "hung worker session ses-hung-worker: busy 7354s, no message progress 7388s (notify-only)", rec.Detail, "the hang facts ride the record verbatim")

	// The delivered body names the story, the event, the hung session,
	// and the metrics — everything a manager needs to act, no board read.
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-alpha") == 1 }, 3*time.Second, 10*time.Millisecond)
	h.sender.mu.Lock()
	text := h.sender.inbox["ses-alpha"][0]
	h.sender.mu.Unlock()
	assert.Contains(t, text, "BOARD WAKE: task tsk-crimson-finch-blooms session_hung (by system).")
	assert.Contains(t, text, "ses-hung-worker")
	assert.Contains(t, text, "7354")
	assert.Contains(t, text, "7388")
}

// TestBoardSubscriptionMatcher_SessionHungFansOutToContainingEdges: the
// #2311 fan-out semantics — an epic/project watch is a watch of its
// stories, so the hang wake rides the story's identity to the containing
// epic's AND project's subscribers (the events filter does not gate the
// story vocabulary), while the multi-edge subscriber receives exactly
// ONE wake (the mint dedup, the direct edge's record first).
func TestBoardSubscriptionMatcher_SessionHungFansOutToContainingEdges(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-direct", nil)
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.addEdge("project", "prj-1", "ses-project", nil)
	h.db.taskEpic["task-1"] = "epc-1"
	h.db.taskProject["task-1"] = "prj-1"
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(sessionHungEvent("d6-hung-2"))

	h.requireRecordCount(t, 3, "one wake per subscriber — direct, epic, project")
	shorts := map[string]string{}
	for _, rec := range h.records(t) {
		shorts[rec.Subscriber] = rec.EntityShortID
		assert.Equal(t, board.SubEventSessionHung, rec.Event)
		assert.Equal(t, "task", rec.EntityKind, "the wake's entity context is the STORY, never the containing entity")
	}
	assert.Equal(t, "tsk-crimson-finch-blooms", shorts["ses-epic"], "the epic subscriber wakes with the story identity")
	assert.Equal(t, "tsk-crimson-finch-blooms", shorts["ses-project"], "the project subscriber wakes with the story identity")

	h.pass(t)
	require.Eventually(t, func() bool {
		return h.sender.inboxCount("ses-direct") == 1 && h.sender.inboxCount("ses-epic") == 1 && h.sender.inboxCount("ses-project") == 1
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, 3, h.sender.postCount())
}

// TestBoardSubscriptionMatcher_SessionHungFilterGovernsDirectEdge: a
// direct story edge that opted OUT of session_hung (the events filter)
// stays quiet, while the containing epic's subscriber still wakes — the
// filter governs the entity's OWN events only (the §5 posture the
// propagation arm pins).
func TestBoardSubscriptionMatcher_SessionHungFilterGovernsDirectEdge(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-done-only", []string{board.SubEventDone})
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.taskEpic["task-1"] = "epc-1"

	h.pub(sessionHungEvent("d6-hung-3"))

	h.requireRecordCount(t, 1, "the filtered-out direct edge never mints; the epic edge does")
	assert.Equal(t, "ses-epic", h.records(t)[0].Subscriber)
}

// TestBoardSubscriptionMatcher_SessionHungNonTaskAckedUnread: a
// session_hung row on any other item kind attests nothing — acked
// unread, zero matcher cost (the classify discipline).
func TestBoardSubscriptionMatcher_SessionHungNonTaskAckedUnread(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)

	evt := sessionHungEvent("d6-hung-4")
	evt.ItemKind = "epic"
	evt.ItemID = "epc-1"
	h.pub(evt)
	h.pass(t)

	h.requireRecordCount(t, 0, "a non-task session_hung row never wakes")
	assert.Equal(t, 0, h.db.consults, "acked unread — zero matcher cost")
}

func TestBoardSubscriptionMatcher_DuplicateEventNoSecondWake(t *testing.T) {
	t.Run("re-run the matcher — the mint dedup blocks the second record", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)

		h.pub(stageEvent("evt-1", "in_progress", "in_review"))
		h.pub(stageEvent("evt-1", "in_progress", "in_review")) // the redelivered event id

		h.requireRecordCount(t, 1, "a redelivered event id mints no second record")
	})

	t.Run("restart the worker mid-record — the re-POST no-ops at the admission", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)

		h.pub(stageEvent("evt-1", "in_progress", "in_review"))
		h.requireRecordCount(t, 1, "the wake minted")

		// Pass 1: the POST lands, the ack books. Wait for BOTH: the
		// send observed AND the record's delivered status — the ack is
		// the delivery goroutine's last store, and a reset racing it
		// gets overwritten (delivered without a second POST — the
		// race-detector run's observed red).
		h.pass(t)
		require.Eventually(t, func() bool {
			if h.sender.inboxCount("ses-alpha") != 1 {
				return false
			}
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 10*time.Millisecond, "pass 1 delivered and acked")

		// Simulate the worker dying between the successful POST and the
		// ack: the durable record returns to its pre-ack pending shape
		// (the last-mile window, §7.1). The next pass RE-POSTS (at-least-
		// once); the boundary key must make the landing a no-op.
		resetToPendingPreAttempt(t, h, "ses-alpha:evt-1")
		// Repeated passes: the first delivery's goroutine clears its
		// in-flight mark and releases its attempt lease AFTER the send
		// lands — a single immediate pass can hit that window and skip
		// (the CI coverage runner's observed red). The loop is the
		// deterministic ordering: a pass that finds the record claimed
		// elsewhere defers to the next tick.
		require.Eventually(t, func() bool {
			h.pass(t)
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 50*time.Millisecond, "the re-POST re-acks the record")
		assert.Equal(t, 1, h.sender.inboxCount("ses-alpha"),
			"the re-admitted key no-ops: the session sees exactly ONE message (the boundary key, #2257)")
		assert.Equal(t, 2, h.sender.postCount(), "the retry DID re-POST (at-least-once) — the admission no-oped it")
	})

	t.Run("born-red control — the naive at-least-once shape double-delivers", func(t *testing.T) {
		// The negative control: the SAME wiring with the boundary key
		// omitted (boardWakeSendDedupKeys=false simulates the naive
		// implementation) — the re-POST lands a SECOND message. This leg
		// proves the pin reddens exactly the defect #2257 named: "its
		// retry created a NEW send each time."
		prev := boardWakeSendDedupKeys
		boardWakeSendDedupKeys = false
		defer func() { boardWakeSendDedupKeys = prev }()

		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.pub(stageEvent("evt-1", "in_progress", "in_review"))
		h.requireRecordCount(t, 1, "the wake minted")
		h.pass(t)
		// Same combined wait as the first leg: the ack must land before
		// the reset (a racing late ack would overwrite it and the
		// double-delivery leg would never run).
		require.Eventually(t, func() bool {
			if h.sender.inboxCount("ses-alpha") != 1 {
				return false
			}
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 10*time.Millisecond, "pass 1 delivered and acked")

		resetToPendingPreAttempt(t, h, "ses-alpha:evt-1")
		// Same repeated-pass ordering as the first leg (the goroutine's
		// in-flight/lease window).
		require.Eventually(t, func() bool {
			h.pass(t)
			return h.sender.inboxCount("ses-alpha") == 2
		}, 3*time.Second, 50*time.Millisecond,
			"WITHOUT the boundary key the mid-record restart double-delivers — the naive at-least-once shape the pin exists to catch")
	})
}

// resetToPendingPreAttempt rewrites the durable record as the crash
// left it: pending, no attempts, no next-attempt (the worker died
// between the successful POST and the ack — the last-mile window).
func resetToPendingPreAttempt(t *testing.T, h *matcherHarness, recKey string) {
	t.Helper()
	raw, err := h.client.HGet(context.Background(), "boardsubwake:ws-1", recKey).Result()
	require.NoError(t, err)
	var rec boardsubwake.Record
	require.NoError(t, json.Unmarshal([]byte(raw), &rec))
	rec.Status = boardsubwake.StatusPending
	rec.Channel = &boardsubwake.ChannelState{}
	b, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, h.client.HSet(context.Background(), "boardsubwake:ws-1", recKey, string(b)).Err())
}

// --- (c) terminal transitions wake AND remove ------------------------------------

func TestBoardSubscriptionMatcher_TerminalWakesAndRemoves(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)

	// done is a terminal arm: the wake mints with the done refinement…
	h.pub(stageEvent("evt-done", "in_review", "done"))
	h.requireRecordCount(t, 1, "the terminal transition wakes")
	rec := h.records(t)[0]
	assert.Equal(t, board.SubEventDone, rec.Event)
	assert.Equal(t, "done", rec.To)

	// …and the edges are GONE (mint, then delete — the §8 order).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["task-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the terminal arm deleted the entity's edges")

	// A later event on the same entity enqueues nothing.
	h.pub(stageEvent("evt-after", "done", "in_review"))
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 1, "a later event on a terminalized entity enqueues nothing (no edges)")

	// The failed arm behaves identically (both terminal arms wake then
	// unsubscribe).
	h.db.addEdge("task", "task-1", "ses-beta", nil)
	h.pub(stageEvent("evt-fail", "in_progress", "failed"))
	require.Eventually(t, func() bool { return len(h.records(t)) == 2 }, 3*time.Second, 10*time.Millisecond,
		"the failed terminal arm wakes")
	recs := h.records(t)
	var failRec *boardsubwake.Record
	for i := range recs {
		if recs[i].EventID == "evt-fail" {
			failRec = &recs[i]
		}
	}
	require.NotNil(t, failRec)
	assert.Equal(t, board.SubEventFailed, failRec.Event)
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["task-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the failed arm removed the edges too")
}

func TestBoardSubscriptionMatcher_ProjectArchiveStopsWakes(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-alpha", nil)
	h.db.projects["prj-1"] = "archived"

	// archive_project is terminal: the wake mints (the archived event)…
	h.pub(projectEvent("archive_project", "archived"))
	h.requireRecordCount(t, 1, "the archive wakes the project's watchers")
	rec := h.records(t)[0]
	assert.Equal(t, board.SubEventArchived, rec.Event)

	// …then the project's edges die.
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["prj-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "archived projects stop all wakes: the edges are gone")

	// A later lifecycle event enqueues nothing.
	h.pub(projectEvent("unarchive_project", "active"))
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 1, "no edges — no further wakes")
}

// --- (d) no subscriber ⇒ no enqueue, one indexed miss ----------------------------

func TestBoardSubscriptionMatcher_NoSubscriberNoEnqueue(t *testing.T) {
	h := newMatcherHarness(t)
	// No edges anywhere.

	h.pub(stageEvent("evt-1", "in_progress", "in_review"))
	time.Sleep(150 * time.Millisecond) // the drainer ran

	h.db.mu.Lock()
	consults := h.db.consults
	h.db.mu.Unlock()
	assert.Equal(t, 1, consults, "no-subscriber cost: ONE indexed consult (the miss)")
	assert.Len(t, h.records(t), 0, "no edges ⇒ no enqueue")
	assert.Equal(t, 1, h.next.count(), "the wrapped leg saw the event regardless")

	// Unknown actions never even consult (ack unread).
	h.db.mu.Lock()
	h.db.consults = 0
	h.db.mu.Unlock()
	unknown := stageEvent("evt-x", "a", "b")
	unknown.Action = "criteria_met"
	h.pub(unknown)
	time.Sleep(150 * time.Millisecond)
	h.db.mu.Lock()
	consults = h.db.consults
	h.db.mu.Unlock()
	assert.Zero(t, consults, "a non-wake, non-flip action is acked unread — zero matcher cost")
}

// --- (e) drained fires once on the flip (§5b) ------------------------------------

func TestBoardSubscriptionMatcher_DrainedFiresOnceOnFlip(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.taskEpic["task-1"] = "epic-1"
	h.db.addEdge("epic", "epic-1", "ses-alpha", nil)
	h.db.shorts["epic:epic-1"] = "epi-quiet-harbor-lilts"

	// The subscribe-time latch init (the registry observer's work):
	// the subscriber's expectation is "the NEXT transition".
	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active"})
	require.NoError(t, err)

	// The epic watcher ALSO receives the story vocabulary (the 2026-12-13
	// hierarchical fan-out), so the flip pin counts FLIP-shaped records
	// specifically — the story wakes ride the same edge beside them.
	flipRecords := func() []boardsubwake.Record {
		var out []boardsubwake.Record
		for _, rec := range h.records(t) {
			if strings.HasPrefix(rec.EventID, "flip:") {
				out = append(out, rec)
			}
		}
		return out
	}
	requireFlipCount := func(t *testing.T, n int, msg string) {
		t.Helper()
		require.Eventually(t, func() bool { return len(flipRecords()) == n },
			3*time.Second, 10*time.Millisecond, msg)
	}

	// A non-terminal stage change while the epic still holds non-done
	// stories: no flip fire — but the epic watcher receives the story's
	// own stage_changed wake (the fan-out).
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active", Drained: false}
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-move1", "backlog", "in_progress"))
	h.requireRecordCount(t, 1, "not drained: no flip — one story wake to the epic watcher")
	require.Equal(t, board.SubEventStageChanged, h.records(t)[0].Event)
	require.Len(t, flipRecords(), 0, "not drained: no flip")
	// ORDER: wait for evt-move1's evaluation to READ the not-drained
	// state before mutating it (the async drainer's single-goroutine
	// ordering makes the read the mutation's fence).
	reads := h.requireFlipReadsAtLeast(t, 1)

	// The LAST story lands done: the drain predicate flips true — the
	// flip fires once, under its deterministic id (beside the story's
	// own done wake).
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active", Drained: true}
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-done1", "in_progress", "done"))
	requireFlipCount(t, 1, "the drain flip fires")
	var flip boardsubwake.Record
	for _, rec := range flipRecords() {
		flip = rec
	}
	assert.Equal(t, "flip:evt-done1:epic_drained", flip.EventID, "the deterministic flip id")
	assert.Equal(t, board.SubEventDrained, flip.Event)
	assert.Equal(t, "epic", flip.EntityKind)
	assert.Equal(t, "epi-quiet-harbor-lilts", flip.EntityShortID)

	// While latched, further events on the drained epic fire nothing —
	// the story wakes ride on, the flips do not.
	h.pub(stageEvent("evt-move2", "done", "done"))
	reads = h.requireFlipReadsAtLeast(t, reads+1)
	requireFlipCount(t, 1, "drained fires ONCE on the flip — not again while latched")

	// A gap-filed story un-drains (the latch re-arms)…
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active", Drained: false}
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-gap", "done", "backlog"))
	h.requireFlipReadsAtLeast(t, reads+1)
	// ORDER, second half: the read counter observes the evaluation's
	// START; its CAS (the latch write) lands after. A mutation racing
	// that window lets the NEXT evaluation see the stale true latch and
	// skip its own win — wait for the RE-ARMED latch itself (drained
	// false) before flipping the state.
	require.Eventually(t, func() bool {
		latch, present, err := latches.Epic(context.Background(), "ws-1", "epic-1")
		return err == nil && present && !latch.Drained
	}, 3*time.Second, 5*time.Millisecond, "the un-drain re-arm committed to the latch")
	requireFlipCount(t, 1, "the un-drain re-arm fires nothing")

	// …and the re-drain fires again under the NEW trigger's id.
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active", Drained: true}
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-done2", "backlog", "done"))
	requireFlipCount(t, 2, "a re-drain after a gap-filed story is a NEW, legitimate wake")
	assert.Equal(t, "flip:evt-done2:epic_drained", flipRecords()[1].EventID)
}

// --- (f) actor==subscriber ⇒ no record (§8 rule 1) -------------------------------

func TestBoardSubscriptionMatcher_ActorSelfSuppression(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-actor", nil) // the subscriber IS the actor

	evt := stageEvent("evt-1", "in_progress", "in_review")
	h.pub(evt)

	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 0, "actor==subscriber ⇒ no record — you know your own write")
}

// --- (g) the dead-subscriber 404 ⇒ drop + warn (§8) ------------------------------

func TestBoardWakeWorker_DeadSubscriberDropsLoudly(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.sender.mu.Lock()
	h.sender.dead["ses-alpha"] = true // archived/reaped: the POST 404s
	h.sender.mu.Unlock()

	h.pub(stageEvent("evt-1", "in_progress", "in_review"))
	h.requireRecordCount(t, 1, "the wake minted")

	h.pass(t)

	require.Eventually(t, func() bool {
		recs := h.records(t)
		return len(recs) == 1 && recs[0].Status == boardsubwake.StatusExpired && recs[0].Drop == boardsubwake.DropDeadSubscriber
	}, 3*time.Second, 10*time.Millisecond, "the dead-subscriber record terminalizes expired immediately (no backoff burn)")

	// The loud warn (never a silent drop) — the detached delivery
	// goroutine books the outcome in a FIXED chain: the record's
	// terminal Drop → the subscriber's edge delete → the warn. The
	// terminal state is observable while the rest of the chain is
	// still in flight — CI caught BOTH trailing immediate reads racing
	// it on the loaded -race suite (the dropped counter AND the warn
	// read zero with the terminal already visible). The warn itself is
	// the anchor: warn-visible ⇒ the edge delete already ran (it
	// precedes the warn in the same goroutine).
	require.Eventually(t, func() bool { return h.lg.warnsContaining("provably dead subscriber") > 0 },
		3*time.Second, 5*time.Millisecond, "the loss is LOUD")

	// The subscriber's EVERY board edge dropped (a dead session takes
	// no wake-up turns ever again) — read behind the warn anchor.
	h.db.mu.Lock()
	dropped := h.db.subscriberDrops["ses-alpha"]
	h.db.mu.Unlock()
	assert.GreaterOrEqual(t, dropped, 1, "the dead subscriber's every board edge dropped")
	assert.Equal(t, 0, h.sender.inboxCount("ses-alpha"), "nothing lands into a dead session")
}

// --- the worker's ambiguous arm: backoff, not a drop -----------------------------

func TestBoardWakeWorker_AmbiguousFailureBacksOff(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.pub(stageEvent("evt-1", "in_progress", "in_review"))
	h.requireRecordCount(t, 1, "the wake minted")

	// A 503 (pod restarting): ambiguous — the bounded wait, never a drop.
	h.sender.mu.Lock()
	h.sender.failNext["ses-alpha"] = &agent.HTTPStatusError{Op: "POST /session/ses-alpha/message", Status: 503, Body: "unavailable"}
	h.sender.mu.Unlock()
	h.pass(t)

	require.Eventually(t, func() bool {
		recs := h.records(t)
		return len(recs) == 1 && recs[0].Channel != nil && recs[0].Channel.Attempts == 1
	}, 3*time.Second, 10*time.Millisecond, "the attempt booked")

	rec := h.records(t)[0]
	assert.Equal(t, boardsubwake.StatusPending, rec.Status, "ambiguous failures wait — the edge survives")
	assert.False(t, rec.Channel.NextAttemptAt.IsZero(), "the backoff schedule is set")
	assert.NotEmpty(t, rec.Channel.LastError)

	// The backoff window holds the next pass: no second attempt yet.
	h.pass(t)
	time.Sleep(150 * time.Millisecond)
	recs := h.records(t)
	require.Len(t, recs, 1)
	assert.Equal(t, 1, recs[0].Channel.Attempts, "the backoff window holds the retry")
}

// --- the events filter (§5's closed vocabulary) ----------------------------------

func TestBoardSubscriptionMatcher_EventsFilterRefines(t *testing.T) {
	h := newMatcherHarness(t)
	// One subscriber wants only terminal arms; another wants only
	// non-terminal movement.
	h.db.addEdge("task", "task-1", "ses-done-only", []string{board.SubEventDone})
	h.db.addEdge("task", "task-1", "ses-stage-only", []string{board.SubEventStageChanged})

	h.pub(stageEvent("evt-1", "in_progress", "in_review")) // non-terminal
	h.requireRecordCount(t, 1, "only the stage_changed edge woke")
	assert.Equal(t, "ses-stage-only", h.records(t)[0].Subscriber)

	// done/failed are REFINEMENTS of stage_changed: a done transition
	// wakes edges listing EITHER (the terminal arm includes the
	// refinement); a non-terminal transition wakes only stage_changed
	// edges (§5).
	h.db.mu.Lock()
	h.db.edges["task-1"] = append(h.db.edges["task-1"], board.SubscriptionEdge{EntityID: "task-1", EntityKind: "task", Subscriber: "ses-done-only", Events: []string{board.SubEventDone}})
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-2", "in_review", "done"))
	require.Eventually(t, func() bool { return len(h.records(t)) == 3 }, 3*time.Second, 10*time.Millisecond,
		"the terminal wake fans to BOTH refinements (done + stage_changed)")
	// Per-event assertion (the done event's OWN records — not the
	// earlier non-terminal wake's): both the done-only edge and the
	// stage_changed edge receive the terminal wake.
	terminalSubscribers := map[string]bool{}
	for _, rec := range h.records(t) {
		if rec.EventID == "evt-2" {
			terminalSubscribers[rec.Subscriber] = true
		}
	}
	assert.True(t, terminalSubscribers["ses-done-only"], "the done refinement woke the done-only edge")
	assert.True(t, terminalSubscribers["ses-stage-only"], "the done transition ALSO woke the stage_changed edge — refinements include the base")
}

// --- the hierarchical fan-out (2026-12-13): a story's transition wakes
// its containing epic's AND project's subscribers -------------------------
//
// The propagation contract, parametrized over the STORY vocabulary's
// event kinds and the subscriber nesting shapes:
//
//   - every story transition (stage_changed, done, failed) wakes the
//     containing epic's and project's subscribers exactly once each,
//     with the wake carrying the STORY's identity (entity kind/id/short
//     id, from/to, event id) — never a new event kind (the closed
//     vocabulary stays closed: the wake IS the story's wake);
//   - a subscriber holding a direct story edge AND containing-entity
//     edges dedupes to exactly ONE record per transition (the direct
//     edge wins the {subscriber}:{eventID} key);
//   - the containing edge's lifecycle events filter does NOT gate the
//     story vocabulary (an epic/project watch is a watch of its
//     stories — the filter governs the entity's OWN lifecycle events);
//   - the propagation is per-transition (a second story's transition
//     wakes again) and the containing edges survive the story's
//     terminal sweep.
func TestBoardSubscriptionMatcher_HierarchicalPropagation(t *testing.T) {
	cases := []struct {
		name     string
		from, to string
		event    string
	}{
		{"stage_changed", "in_progress", "in_review", board.SubEventStageChanged},
		{"done", "in_review", board.StageDone, board.SubEventDone},
		{"failed", "in_progress", board.StageFailed, board.SubEventFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/containing-epic-and-project-watchers-wake-with-story-identity", func(t *testing.T) {
			// The nesting: story task-1 in epic-1 in project prj-1. The
			// consult resolves the epic (taskEpic) and the project
			// (taskProject) — the SQL's two subqueries.
			h := newMatcherHarness(t)
			h.db.taskEpic["task-1"] = "epic-1"
			h.db.taskProject["task-1"] = "prj-1"
			h.db.addEdge("epic", "epic-1", "ses-epic", nil)
			h.db.addEdge("project", "prj-1", "ses-project", nil)
			h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

			h.pub(stageEvent("evt-1", tc.from, tc.to))

			h.requireRecordCount(t, 2, "each containing-entity subscriber woke exactly once")
			bySub := map[string]boardsubwake.Record{}
			for _, rec := range h.records(t) {
				bySub[rec.Subscriber] = rec
			}
			require.Contains(t, bySub, "ses-epic", "the epic watcher woke")
			require.Contains(t, bySub, "ses-project", "the project watcher woke")
			for _, sub := range []string{"ses-epic", "ses-project"} {
				rec := bySub[sub]
				assert.Equal(t, tc.event, rec.Event, "the story's classified event kind")
				assert.Equal(t, "evt-1", rec.EventID)
				assert.Equal(t, "task", rec.EntityKind, "the wake carries the STORY's identity")
				assert.Equal(t, "task-1", rec.EntityID)
				assert.Equal(t, "tsk-crimson-finch-blooms", rec.EntityShortID)
				assert.Equal(t, tc.from, rec.From)
				assert.Equal(t, tc.to, rec.To)
				assert.Equal(t, "ws-1", rec.WorkspaceID)
			}
			// The terminal sweep deletes the STORY's edges only — the
			// containing edges survive (they watch the entity, not the
			// story).
			h.db.mu.Lock()
			_, epicSwept := h.db.entityDeletes["epic-1"]
			_, projectSwept := h.db.entityDeletes["prj-1"]
			h.db.mu.Unlock()
			assert.False(t, epicSwept, "the epic's edges are not the story's to delete")
			assert.False(t, projectSwept, "the project's edges are not the story's to delete")

			// The delivered body carries the story's identity to the
			// containing subscriber (§6's shape, entity context = the
			// story — pinned once on the epic watcher).
			h.pass(t)
			require.Eventually(t, func() bool { return h.sender.inboxCount("ses-epic") == 1 },
				3*time.Second, 10*time.Millisecond)
			h.sender.mu.Lock()
			text := h.sender.inbox["ses-epic"][0]
			h.sender.mu.Unlock()
			assert.Contains(t, text, "BOARD WAKE: task tsk-crimson-finch-blooms moved "+tc.from+" → "+tc.to,
				"the containing subscriber's wake names the story")
		})

		t.Run(tc.name+"/dedupe-multi-edge-subscriber-wakes-exactly-once", func(t *testing.T) {
			h := newMatcherHarness(t)
			h.db.taskEpic["task-1"] = "epic-1"
			h.db.taskProject["task-1"] = "prj-1"
			// ses-multi holds ALL THREE edges (story + epic + project);
			// ses-lone holds only the project edge (the born-red leg: a
			// containing-only subscriber the pre-fix consult never saw).
			h.db.addEdge("task", "task-1", "ses-multi", nil)
			h.db.addEdge("epic", "epic-1", "ses-multi", nil)
			h.db.addEdge("project", "prj-1", "ses-multi", nil)
			h.db.addEdge("project", "prj-1", "ses-lone", nil)
			h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

			h.pub(stageEvent("evt-1", tc.from, tc.to))

			h.requireRecordCount(t, 2, "ses-multi exactly ONE wake (the direct edge wins), ses-lone its own")
			for _, rec := range h.records(t) {
				if rec.Subscriber == "ses-multi" {
					assert.Equal(t, "evt-1", rec.EventID, "the deduped record is the transition's own id")
				}
			}
			count := func(sub string) int {
				n := 0
				for _, rec := range h.records(t) {
					if rec.Subscriber == sub {
						n++
					}
				}
				return n
			}
			assert.Equal(t, 1, count("ses-multi"), "no N-fold wakes for the multi-edge subscriber")
			assert.Equal(t, 1, count("ses-lone"), "the project-only subscriber woke")

			// Exactly ONE delivered message per subscriber.
			h.pass(t)
			require.Eventually(t, func() bool {
				return h.sender.inboxCount("ses-multi") == 1 && h.sender.inboxCount("ses-lone") == 1
			}, 3*time.Second, 10*time.Millisecond)
			assert.Equal(t, 2, h.sender.postCount())
		})

		t.Run(tc.name+"/narrowed-lifecycle-filter-still-receives-story-wake", func(t *testing.T) {
			h := newMatcherHarness(t)
			h.db.taskEpic["task-1"] = "epic-1"
			h.db.taskProject["task-1"] = "prj-1"
			// The epic edge narrowed to the drained flip; the project edge
			// narrowed to archiving. The story vocabulary propagates
			// REGARDLESS — the filter governs the entity's own lifecycle
			// events only (there is no story event name in the
			// epic/project filter vocabulary to opt in with).
			h.db.addEdge("epic", "epic-1", "ses-epic-drains", []string{board.SubEventDrained})
			h.db.addEdge("project", "prj-1", "ses-project-archives", []string{board.SubEventArchived})

			h.pub(stageEvent("evt-1", tc.from, tc.to))

			h.requireRecordCount(t, 2, "both narrowed containing edges received the story wake")
			for _, rec := range h.records(t) {
				assert.Equal(t, tc.event, rec.Event, "the STORY's event kind, not the edge's filter terms")
				assert.Equal(t, "task", rec.EntityKind)
			}
		})
	}

	t.Run("propagation-is-per-transition-second-story-wakes-again", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.taskEpic["task-1"] = "epic-1"
		h.db.taskEpic["task-2"] = "epic-1"
		h.db.taskProject["task-1"] = "prj-1"
		h.db.taskProject["task-2"] = "prj-1"
		h.db.addEdge("epic", "epic-1", "ses-epic", nil)
		h.db.addEdge("project", "prj-1", "ses-project", nil)
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.shorts["task:task-2"] = "tsk-amber-falcon-glides"

		h.pub(stageEvent("evt-1", "backlog", "in_progress"))
		h.requireRecordCount(t, 2, "first story's transition wakes both containing watchers")

		// A second story's transition in the SAME epic/project wakes
		// again (the propagation is per-transition, not a once-per-epic
		// latch — and the first story's terminal sweep never touched the
		// containing edges).
		h.pub(stageEventFor("evt-2", "task-2", "in_progress", "in_review"))
		h.requireRecordCount(t, 4, "second story's transition wakes both watchers again")
		byEvent := map[string][]string{}
		for _, rec := range h.records(t) {
			byEvent[rec.EventID] = append(byEvent[rec.EventID], rec.EntityID)
		}
		assert.Equal(t, []string{"task-2", "task-2"}, byEvent["evt-2"],
			"the second transition's wakes carry THAT story's identity")
	})

	t.Run("epic-own-lifecycle-does-not-propagate-to-project-watchers", func(t *testing.T) {
		// The v1 propagation set is the STORY vocabulary: an epic's own
		// lifecycle transition wakes the epic's direct edges (existing
		// semantics) but is NOT re-broadcast to the containing project —
		// the project edge's own vocabulary governs the project's own
		// lifecycle. Boundary pinned so the fan-out's scope stays closed.
		h := newMatcherHarness(t)
		h.db.addEdge("epic", "epic-1", "ses-epic", nil)
		h.db.addEdge("project", "prj-1", "ses-project", nil)

		evt := board.Event{
			ID: "evt-epic-pause", ProjectID: "prj-1", ItemKind: "epic", ItemID: "epic-1",
			Action:    "epic_pause",
			Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
			Payload:   []byte(`{"id":"epic-1","status":"paused"}`),
			CreatedAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
		}
		h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", Status: "paused"}
		h.pub(evt)

		require.Eventually(t, func() bool { return len(h.records(t)) == 1 }, 3*time.Second, 10*time.Millisecond,
			"only the epic's direct edge woke")
		assert.Equal(t, "ses-epic", h.records(t)[0].Subscriber, "the project watcher did NOT wake")
	})
}

// --- the epic lifecycle wake renders the latched from ----------------------------

func TestBoardSubscriptionMatcher_EpicLifecycleWakeRendersFrom(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("epic", "epic-1", "ses-alpha", nil)
	h.db.shorts["epic:epic-1"] = "epi-quiet-harbor-lilts"

	// The latched from (the last-observed status): active.
	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active"})
	require.NoError(t, err)

	evt := board.Event{
		ID: "evt-pause", ProjectID: "prj-1", ItemKind: "epic", ItemID: "epic-1",
		Action:    "epic_pause",
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(`{"id":"epic-1","status":"paused"}`),
		CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "paused"}
	h.db.mu.Unlock()
	h.pub(evt)

	h.requireRecordCount(t, 1, "the epic lifecycle wake minted")
	rec := h.records(t)[0]
	assert.Equal(t, board.SubEventPaused, rec.Event)
	assert.Equal(t, "active", rec.From, "the honest from (the status latch)")
	assert.Equal(t, "paused", rec.To)

	// The latch followed the event: the next wake's from is paused.
	evt2 := evt
	evt2.ID = "evt-activate"
	evt2.Action = "epic_activate"
	evt2.Payload = []byte(`{"id":"epic-1","status":"active"}`)
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active"}
	h.db.mu.Unlock()
	h.pub(evt2)
	require.Eventually(t, func() bool { return len(h.records(t)) == 2 }, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, "paused", h.records(t)[1].From, "the from-latch advances with every observed status")
}

// --- the completed flip is terminal for the epic (§8) ----------------------------

func TestBoardSubscriptionMatcher_CompletedFlipIsTerminal(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.taskEpic["task-1"] = "epic-1"
	h.db.addEdge("epic", "epic-1", "ses-alpha", nil)
	h.db.shorts["epic:epic-1"] = "epi-quiet-harbor-lilts"

	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active", Drained: true})
	require.NoError(t, err)

	// The wrap-up verdict completes the epic: the completed flip mints…
	h.db.mu.Lock()
	h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "completed", Drained: true}
	h.db.mu.Unlock()
	verdict := board.Event{
		ID: "evt-verdict", ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    "wrapup_verdict",
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(`{"settled":true,"epic_completed":true}`),
		CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}
	h.pub(verdict)

	h.requireRecordCount(t, 1, "the completed flip minted")
	rec := h.records(t)[0]
	assert.Equal(t, "flip:evt-verdict:epic_completed", rec.EventID)
	assert.Equal(t, board.SubEventCompleted, rec.Event)

	// …and the epic's edges are GONE (terminal: mint, then delete).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["epic-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the completed flip removed the epic's edges")

	// A later event enqueues no FLIP for the epic (the mint-then-delete
	// left it edge-less; a stray edge re-added here fires no flip — the
	// sweep owns strays). The story wake itself rides to the stray epic
	// edge (the hierarchical fan-out — an epic watch is a watch of its
	// stories; the sweep deletes terminal-entity edges on its next pass
	// and admission refuses re-subscribing to a completed epic).
	h.db.mu.Lock()
	h.db.edges["epic-1"] = append(h.db.edges["epic-1"], board.SubscriptionEdge{EntityID: "epic-1", EntityKind: "epic", Subscriber: "ses-beta"})
	h.db.mu.Unlock()
	h.db.mu.Lock()
	h.db.consults = 0
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-late", "done", "done"))
	time.Sleep(150 * time.Millisecond)
	for _, rec := range h.records(t) {
		if rec.Subscriber == "ses-beta" {
			assert.NotContains(t, rec.EventID, "flip:", "no flip wakes mint for edges that arrived after the epic terminalized — the sweep owns strays")
		}
	}
}

// --- the worker's rate bound (§8 rule 4) -----------------------------------------

func TestBoardWakeWorker_RateBoundHoldsTheStorm(t *testing.T) {
	h := newMatcherHarness(t)
	h.sender.mu.Lock()
	h.sender.inbox["ses-alpha"] = nil
	h.sender.mu.Unlock()

	limiter := newBoardWakeRateLimiter()
	allowed := 0
	for i := 0; i < 100; i++ {
		if limiter.allow("ses-alpha") {
			allowed++
		}
	}
	assert.Equal(t, 60, allowed, "60/h whole-burst: the 60th attempt is the last free one")

	// A second subscriber has its own bucket.
	assert.True(t, limiter.allow("ses-beta"))
}

// --- review round 0: the flip latch's atomic compare-and-set --------------------

func TestFlipLatch_CASFireOnceAcrossRacers(t *testing.T) {
	h := newMatcherHarness(t)
	latches := newBoardFlipLatches(h.client)
	ctx := context.Background()

	// A latched-not-drained epic (the subscribe-time init): the
	// subscriber's expectation is "the NEXT transition".
	_, err := latches.InitEpicIfAbsent(ctx, "ws-1", "epic-1", epicFlipLatch{Status: "active"})
	require.NoError(t, err)

	// Two racers — two API replicas draining near-simultaneous
	// triggers for the same drained epic (review round 0's finding:
	// the read-modify-write shape let both mint) — CAS the same
	// observed state. Exactly one may win the false→true transition.
	type casResult struct {
		won bool
		err error
	}
	results := make(chan casResult, 2)
	for i := 0; i < 2; i++ {
		go func() {
			v, err := latches.CASEpic(ctx, "ws-1", "epic-1", epicFlipLatch{Drained: true, Status: "active"})
			results <- casResult{won: v.WonDrained, err: err}
		}()
	}
	won := 0
	for i := 0; i < 2; i++ {
		r := <-results
		require.NoError(t, r.err)
		if r.won {
			won++
		}
	}
	assert.Exactly(t, 1, won, "exactly one racer wins the drained flip — the loser's trigger mints nothing")

	// The committed view is the observed state (one write).
	latch, present, err := latches.Epic(ctx, "ws-1", "epic-1")
	require.NoError(t, err)
	assert.True(t, present)
	assert.True(t, latch.Drained)
	assert.False(t, latch.Completed)

	// A later observation of the SAME state wins nothing (the
	// re-delivered/no-op leg).
	v3, err := latches.CASEpic(ctx, "ws-1", "epic-1", epicFlipLatch{Drained: true, Status: "active"})
	require.NoError(t, err)
	assert.False(t, v3.WonDrained)

	// The completed flip is its own transition (TERMINAL) with the
	// prior latched status as the wake's honest from.
	v4, err := latches.CASEpic(ctx, "ws-1", "epic-1", epicFlipLatch{Drained: true, Completed: true, Status: board.EpicCompleted})
	require.NoError(t, err)
	assert.True(t, v4.WonCompleted)
	assert.Equal(t, "active", v4.PriorStatus)

	// The absent-latch leg initializes from the observed state, no
	// fire (the lazy boot/subscribe posture).
	v0, err := latches.CASEpic(ctx, "ws-1", "epic-2", epicFlipLatch{Drained: true, Status: "active"})
	require.NoError(t, err)
	assert.True(t, v0.Initialized)
	assert.False(t, v0.WonDrained)
	assert.False(t, v0.WonCompleted)
	latch2, present2, err := latches.Epic(ctx, "ws-1", "epic-2")
	require.NoError(t, err)
	assert.True(t, present2)
	assert.True(t, latch2.Drained)
}

// --- review round 1: the cross-replica attempt lease ------------------------------

// gatedWakeSender parks the FIRST Send until its gate closes (the
// winner's mid-forward window), then passes every later Send through
// to the inner sender. calls counts every Send; parked signals the
// park (the in-flight window is open).
type gatedWakeSender struct {
	inner  *wakeFakeSender
	gate   chan struct{}
	parked chan struct{}
	mu     sync.Mutex
	calls  int
	first  bool
}

func (g *gatedWakeSender) ResolveSessionRef(ctx context.Context, workspaceID, ref string) (string, error) {
	return g.inner.ResolveSessionRef(ctx, workspaceID, ref)
}

func (g *gatedWakeSender) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	g.mu.Lock()
	g.calls++
	first := !g.first
	g.first = true
	g.mu.Unlock()
	if first {
		g.parked <- struct{}{}
		<-g.gate
	}
	return g.inner.Send(ctx, userID, workspaceID, sessionID, text, opts)
}

func (g *gatedWakeSender) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	return g.inner.Abort(ctx, userID, workspaceID, sessionID)
}

func (g *gatedWakeSender) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return g.inner.Release(ctx, userID, workspaceID, sessionID)
}

func (g *gatedWakeSender) callsCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func TestBoardWakeWorker_AttemptLeaseSerializesReplicas(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.pub(stageEvent("evt-1", "in_progress", "in_review"))
	h.requireRecordCount(t, 1, "the wake minted")

	// TWO replicas' workers over the SAME outbox and ONE gated sender:
	// worker A's first POST parks mid-forward (the exact window the
	// round-1 finding describes — the winner in flight, the loser's
	// pass due).
	gate := make(chan struct{})
	parked := make(chan struct{}, 1)
	gated := &gatedWakeSender{inner: h.sender, gate: gate, parked: parked}
	workerA := newBoardWakeWorker(boardWakeWorkerDeps{Store: h.outbox, DB: h.db, Sender: gated, Logger: h.lg})
	workerB := newBoardWakeWorker(boardWakeWorkerDeps{Store: h.outbox, DB: h.db, Sender: gated, Logger: h.lg})
	require.NotNil(t, workerA)
	require.NotNil(t, workerB)

	workerA.pass(context.Background())
	<-parked // A's POST is mid-forward

	// B's pass while A's POST is in flight: the attempt lease holds —
	// B must NOT post. (The pre-lease shape: B no-ops at the
	// admission, maps handled to SUCCESS, and acks the record
	// delivered while A is still mid-forward — if A then fails, the
	// wake is lost with a delivered ack.)
	workerB.pass(context.Background())
	// The absence assertion must give B's goroutine its window: the
	// pre-lease shape would land B's no-op POST within milliseconds.
	require.Never(t, func() bool { return gated.callsCount() > 1 },
		250*time.Millisecond, 5*time.Millisecond, "the lease serialized the replicas — B never posted while A's POST was in flight")
	assert.Equal(t, 1, gated.callsCount())
	recs := h.records(t)
	require.Len(t, recs, 1)
	assert.Equal(t, boardsubwake.StatusPending, recs[0].Status, "no early ack while the winner is mid-forward")

	// A's forward FAILS (the child-restart 502 class): the attempt
	// books, the lease releases, the record stays pending — the retry
	// is the worker's own, never a lost wake.
	h.sender.mu.Lock()
	h.sender.failNext["ses-alpha"] = &agent.HTTPStatusError{Op: "POST /session/ses-alpha/message", Status: 503, Body: "unavailable"}
	h.sender.mu.Unlock()
	close(gate)
	require.Eventually(t, func() bool {
		recs := h.records(t)
		return len(recs) == 1 && recs[0].Channel != nil && recs[0].Channel.Attempts == 1
	}, 3*time.Second, 10*time.Millisecond, "the failed attempt booked (ambiguous — the bounded wait)")

	// Force the record due (the backoff window compressed away) and
	// let B deliver: the lease is free, B claims and lands the wake.
	require.NoError(t, h.outbox.Book(context.Background(), "ws-1", recs[0].Key, boardsubwake.AttemptResult{
		Attempts:      1,
		LastAttemptAt: time.Now().UTC().Add(-time.Minute),
		NextAttemptAt: time.Now().UTC().Add(-time.Minute),
	}))
	// Repeated passes until the lease is observed free and B delivers
	// (A's deferred release lands asynchronously after its booking).
	require.Eventually(t, func() bool {
		workerB.pass(context.Background())
		recs := h.records(t)
		return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
	}, 3*time.Second, 50*time.Millisecond, "the retry delivered")

	assert.Equal(t, 2, gated.callsCount(), "two POSTs total: the failed attempt + the successful retry")
	assert.Equal(t, 1, h.sender.inboxCount("ses-alpha"), "EXACTLY ONE wake landed")
}
