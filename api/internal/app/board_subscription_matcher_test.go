// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_subscription_matcher_test.go — design 0076 §11's BACKEND pins,
// over miniredis + the REAL matcher wiring (the real boardsubwake
// outbox, the real flip latches, the real matcher and worker
// constructors) with the registry/sender seams faked:
//
//   (a) ONE SEMANTICS — progress never wakes (a non-terminal stage
//       change mints nothing, for anyone); a story's failure wakes its
//       direct subscriber exactly once with §6's shape
//   (b) THE DUPLICATE-EVENT PIN (#2257's shape simulated): re-run the
//       matcher / restart the worker mid-record / re-POST the same
//       event id ⇒ no second wake — with the born-red negative
//       control: the naive at-least-once shape (no boundary key)
//       double-delivers
//   (c) terminal transitions wake AND remove the entity's own edges
//       (the containing epic's/project's edges SURVIVE — they watch the
//       entity, not the story)
//   (d) no subscriber ⇒ no enqueue, and the consult is one indexed miss
//   (e) the epic's completed flip wakes the epic's AND the containing
//       project's subscribers (the one terminal visible above its own
//       edge); the drained flip is retired (progress never wakes)
//   (f) actor==subscriber ⇒ no record (on the direct edge AND on every
//       containing edge — §8 rides the whole fan-out)
//   (g) the dead-subscriber 404 ⇒ record terminal + edges dropped +
//       the loud warn
//   (h) THE CLASS-LEVEL BORN-RED PIN (2026-12-13's owner ruling):
//       TestBoardSubscriptionMatcher_WakeClasses — parametrized over
//       the event classes (every failure terminus, every user-question
//       park, the done terminals) and the entity nesting (story in
//       epic in project): exceptions wake the story's, the containing
//       epic's, AND the containing project's subscribers (each wake
//       carrying the story's identity, exactly one per subscriber);
//       done wakes ONLY the story's direct subscribers; the events
//       filter narrows but never excludes exceptions. The pre-fix code
//       (main 0d575da0d) fails every propagation leg — containing
//       subscribers receive nothing.
//
// The pins use STRING LITERALS for the wake-set names ("failed",
// "question", "done", "gaps", "completed") so the file compiles against
// the pre-fix tree unchanged — the born-red run drops it there and
// watches the propagation legs redden.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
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
	epicProject map[string]string                   // epicID → projectID (the consult's epic→project arm)
	epics       map[string]board.EpicFlipState      // epicID → current state
	projects    map[string]string                   // projectID → status
	shorts      map[string]string                   // "kind:id" → short id
	scopes      map[string]boardBusScope            // projectID → scope
	flips       []board.FlipEntity

	consults        int // EdgesForEntity calls (pin d: one indexed miss)
	laneConsults    int // ManagerLaneEdges calls (the pressure notice's consult)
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
		epicProject:     map[string]string{},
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
	// The containing-project arms (the 2026-12-13 ruling's consult):
	// resolved off the TASK row for a story event, off the EPIC row for
	// an epic event — one read finds every watch edge above the entity.
	if project := d.taskProject[entityID]; project != "" {
		out = append(out, d.edges[project]...)
	} else if project := d.epicProject[entityID]; project != "" {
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

func (d *fakeMatcherDB) DropDeadSubscriber(ctx context.Context, _, subscriber string) (board.DeadSubscriberDrop, error) {
	n, err := d.DeleteSubscriberEdges(ctx, subscriber)
	return board.DeadSubscriberDrop{EdgesDropped: n}, err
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
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.projects[projectID], nil
}

func (d *fakeMatcherDB) EpicIDOfTask(ctx context.Context, taskID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.taskEpic[taskID], nil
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
	d.mu.Lock()
	defer d.mu.Unlock()
	sc, ok := d.scopes[projectID]
	if !ok {
		return boardBusScope{}, fmt.Errorf("no scope for project %s", projectID)
	}
	return sc, nil
}

func (d *fakeMatcherDB) DistinctFlipEntities(ctx context.Context) ([]board.FlipEntity, error) {
	return d.flips, nil
}

// ManagerLaneEdges mirrors the store's manager-lane read: every project
// edge on a non-archived project scoped to the workspace, and every
// epic edge on an epic inside one (story edges excluded).
func (d *fakeMatcherDB) ManagerLaneEdges(ctx context.Context, workspaceID string) ([]board.SubscriptionEdge, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.laneConsults++
	inWorkspace := func(projectID string) bool {
		sc, ok := d.scopes[projectID]
		return ok && sc.workspaceID == workspaceID && d.projects[projectID] != board.ProjectArchived
	}
	ids := make([]string, 0, len(d.edges))
	for id := range d.edges {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []board.SubscriptionEdge{}
	for _, id := range ids {
		for _, e := range d.edges[id] {
			switch e.EntityKind {
			case board.SubEntityProject:
				if inWorkspace(e.EntityID) {
					out = append(out, e)
				}
			case board.SubEntityEpic:
				if inWorkspace(d.epicProject[e.EntityID]) {
					out = append(out, e)
				}
			}
		}
	}
	return out, nil
}

func (d *fakeMatcherDB) addEdge(kind, entityID, subscriber string, events []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.edges[entityID] = append(d.edges[entityID], board.SubscriptionEdge{
		EntityID: entityID, EntityKind: kind, Subscriber: subscriber, Events: events,
	})
}

// The set* helpers route the tests' state writes through the fake's
// mutex — the matcher's drainer consults these maps concurrently, and
// an unlocked write is a data race (the -race lane caught exactly
// that).
func (d *fakeMatcherDB) setTaskEpic(taskID, epicID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.taskEpic[taskID] = epicID
}

func (d *fakeMatcherDB) setTaskProject(taskID, projectID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.taskProject[taskID] = projectID
}

func (d *fakeMatcherDB) setEpicProject(epicID, projectID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.epicProject[epicID] = projectID
}

func (d *fakeMatcherDB) setShort(kind, entityID, short string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shorts[kind+":"+entityID] = short
}

func (d *fakeMatcherDB) setProjectStatus(projectID, status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.projects[projectID] = status
}

func (d *fakeMatcherDB) setEpicState(st board.EpicFlipState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.epics[st.EpicID] = st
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

// recordsFor returns every record minted for one event id.
func (h *matcherHarness) recordsFor(t *testing.T, eventID string) []boardsubwake.Record {
	t.Helper()
	var out []boardsubwake.Record
	for _, rec := range h.records(t) {
		if rec.EventID == eventID {
			out = append(out, rec)
		}
	}
	return out
}

// requireRecordsFor waits until exactly n records exist for one event id.
func (h *matcherHarness) requireRecordsFor(t *testing.T, eventID string, n int, msg string) []boardsubwake.Record {
	t.Helper()
	var out []boardsubwake.Record
	require.Eventually(t, func() bool {
		out = h.recordsFor(t, eventID)
		return len(out) == n
	}, 3*time.Second, 10*time.Millisecond, msg)
	return out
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

// taskActionEvent renders one committed task row of any other action
// with a raw JSON payload (the reconcile/verdict/flag event shapes).
func taskActionEvent(eventID, taskID, action, payload string) board.Event {
	return board.Event{
		ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: taskID,
		Action:    action,
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(payload),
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

// nest wires the standard nesting (task-1 in epic-1 in prj-1) and the
// subscriber set of the class pin: one story-only, one epic-only, one
// project-only, and one session holding ALL THREE edges (the dedupe
// leg).
func (h *matcherHarness) nest() {
	h.db.setTaskEpic("task-1", "epic-1")
	h.db.setTaskProject("task-1", "prj-1")
	h.db.setEpicProject("epic-1", "prj-1")
	h.db.setShort("task", "task-1", "tsk-crimson-finch-blooms")
	h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")
	h.db.addEdge("task", "task-1", "ses-story", nil)
	h.db.addEdge("epic", "epic-1", "ses-epic", nil)
	h.db.addEdge("project", "prj-1", "ses-project", nil)
	h.db.addEdge("task", "task-1", "ses-multi", nil)
	h.db.addEdge("epic", "epic-1", "ses-multi", nil)
	h.db.addEdge("project", "prj-1", "ses-multi", nil)
}

// requireEdgeSurvives asserts an entity's edges are still present.
func (h *matcherHarness) requireEdgeSurvives(t *testing.T, entityID, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges[entityID]) > 0
	}, 100*time.Millisecond, 10*time.Millisecond, msg)
}

// --- (a) ONE SEMANTICS: progress never wakes; a failure wakes once ----------------

func TestBoardSubscriptionMatcher_ProgressNeverWakes(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.db.setShort("task", "task-1", "tsk-crimson-finch-blooms")

	// A non-terminal stage change — progress: NO wake, for anyone (the
	// story's own subscriber included; stage_changed is excluded by
	// design, the in_review entry with it).
	h.pub(stageEvent("evt-move", "in_progress", "in_review"))
	time.Sleep(200 * time.Millisecond) // the drainer ran
	assert.Len(t, h.records(t), 0, "progress never wakes — not even the story's own subscriber")
	assert.Equal(t, 1, h.next.count(), "the wrapped leg saw the event regardless")
	h.db.mu.Lock()
	consults := h.db.consults
	h.db.mu.Unlock()
	assert.Equal(t, 1, consults, "the consult still ran (flip evaluation)")

	// A story's failure — the exception class: the story's own
	// subscriber wakes exactly once with §6's shape.
	h.pub(stageEvent("evt-fail", "in_progress", "failed"))
	h.requireRecordCount(t, 1, "one failure mints exactly one wake record")
	rec := h.records(t)[0]
	assert.Equal(t, "ses-alpha", rec.Subscriber)
	assert.Equal(t, "evt-fail", rec.EventID)
	assert.Equal(t, "failed", rec.Event)
	assert.Equal(t, "in_progress", rec.From)
	assert.Equal(t, "failed", rec.To)
	assert.Equal(t, "user-1", rec.OwnerUserID)

	// The worker delivers exactly once, with §6's shape.
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-alpha") == 1 }, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, h.sender.postCount(), "one POST (the fake sender counts)")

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
	assert.Equal(t, "failed", payload["to"])
	assert.Equal(t, map[string]any{"kind": "user", "session": "ses-actor"}, payload["actor"])
	assert.Equal(t, "evt-fail", payload["eventId"])
	assert.Contains(t, text, "BOARD WAKE: task tsk-crimson-finch-blooms moved in_progress → failed (by ses-actor).")
	assert.Contains(t, text, "No reply required unless you want to act on it. Event id: evt-fail")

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

// TestBoardSubscriptionMatcher_SessionHungFilterGovernsDirectEdge:
// session_hung joined the EXCEPTION class on main after the amendment
// (a hang is a problem you must act on wherever it happens), so a
// direct story edge that opted OUT via the events filter still wakes —
// the filter may narrow terminals and interference, never exceptions
// (the charter sentence). The containing epic's subscriber wakes with
// the story identity either way.
func TestBoardSubscriptionMatcher_SessionHungExceptionNeverExcludable(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-done-only", []string{board.SubEventDone})
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.taskEpic["task-1"] = "epc-1"
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(sessionHungEvent("d6-hung-3"))

	h.requireRecordCount(t, 2, "the exception bypasses the direct edge's filter; the epic edge wakes too")
	subs := map[string]bool{}
	for _, rec := range h.records(t) {
		subs[rec.Subscriber] = true
		assert.Equal(t, board.SubEventSessionHung, rec.Event)
	}
	assert.True(t, subs["ses-done-only"] && subs["ses-epic"],
		"the done-only edge CANNOT opt out of the exception class; the epic edge wakes")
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

		h.pub(stageEvent("evt-1", "in_progress", "failed"))
		h.pub(stageEvent("evt-1", "in_progress", "failed")) // the redelivered event id

		h.requireRecordCount(t, 1, "a redelivered event id mints no second record")
	})

	t.Run("restart the worker mid-record — the re-POST no-ops at the admission", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)

		h.pub(stageEvent("evt-1", "in_progress", "failed"))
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
		h.pub(stageEvent("evt-1", "in_progress", "failed"))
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

// --- (c) terminal transitions wake AND remove (the entity's OWN edges) ----------

func TestBoardSubscriptionMatcher_TerminalWakesAndRemoves(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)

	// done is a terminal arm: the wake mints with the done name…
	h.pub(stageEvent("evt-done", "in_review", "done"))
	h.requireRecordCount(t, 1, "the terminal transition wakes")
	rec := h.records(t)[0]
	assert.Equal(t, "done", rec.Event)
	assert.Equal(t, "done", rec.To)

	// …and the STORY's edges are GONE (mint, then delete — the §8
	// order).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["task-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the terminal arm deleted the entity's edges")

	// A later event on the same entity enqueues nothing.
	h.pub(stageEvent("evt-after", "done", "in_review"))
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 1, "a later event on a terminalized entity enqueues nothing (no edges)")

	// The failed arm behaves identically for the story's own edges
	// (both termini wake then unsubscribe the story) — and the
	// containing entities' edges SURVIVE (they watch the entity, not
	// the story).
	h.db.setTaskEpic("task-1", "epic-1")
	h.db.setTaskProject("task-1", "prj-1")
	h.db.addEdge("task", "task-1", "ses-beta", nil)
	h.db.addEdge("epic", "epic-1", "ses-epic", nil)
	h.db.addEdge("project", "prj-1", "ses-project", nil)
	h.pub(stageEvent("evt-fail", "in_progress", "failed"))
	require.Eventually(t, func() bool { return len(h.recordsFor(t, "evt-fail")) == 3 }, 3*time.Second, 10*time.Millisecond,
		"the failed exception wakes the story's AND both containing entities' subscribers")
	for _, rec := range h.recordsFor(t, "evt-fail") {
		assert.Equal(t, "failed", rec.Event)
		assert.Equal(t, "task", rec.EntityKind)
		assert.Equal(t, "task-1", rec.EntityID)
	}
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["task-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the failed arm removed the STORY's edges too")
	h.requireEdgeSurvives(t, "epic-1", "the containing epic's edges survive the story's terminal sweep")
	h.requireEdgeSurvives(t, "prj-1", "the containing project's edges survive the story's terminal sweep")
}

func TestBoardSubscriptionMatcher_ProjectArchiveStopsWakes(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-alpha", nil)
	h.db.setProjectStatus("prj-1", "archived")

	// archive_project is terminal: the wake mints (the archived event)…
	h.pub(projectEvent("archive_project", "archived"))
	h.requireRecordCount(t, 1, "the archive wakes the project's watchers")
	rec := h.records(t)[0]
	assert.Equal(t, "archived", rec.Event)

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

	// An event-wait declaration (worker domain) never wakes either —
	// not even the story's own subscriber.
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.db.mu.Lock()
	h.db.consults = 0
	h.db.mu.Unlock()
	h.pub(taskActionEvent("evt-wait", "task-1", "wait_declared", `{"task_id":"task-1","wait_on":"event","condition":{}}`))
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 0, "event-wait declarations are worker-domain — never a wake")
}

// --- (e) the completed flip wakes the epic's AND the project's subscribers -------

func TestBoardSubscriptionMatcher_CompletedFlipWakesEpicAndProject(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.setTaskEpic("task-1", "epic-1")
	h.db.setTaskProject("task-1", "prj-1")
	h.db.setEpicProject("epic-1", "prj-1")
	h.db.addEdge("epic", "epic-1", "ses-epic", nil)
	h.db.addEdge("project", "prj-1", "ses-project", nil)
	h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")

	// The subscribe-time latch init (the registry observer's work):
	// the subscriber's expectation is "the NEXT transition".
	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active"})
	require.NoError(t, err)

	// A non-terminal stage change while the epic still holds non-done
	// stories: no flip fire, no wake (progress never wakes — the
	// drained flip is retired).
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active", Drained: false})
	h.pub(stageEvent("evt-move1", "backlog", "in_progress"))
	h.requireFlipReadsAtLeast(t, 1)
	assert.Len(t, h.records(t), 0, "not drained: no flip, no wake — progress never wakes")

	// The LAST story lands done: the epic completes — the completed
	// flip wakes the epic's AND the containing project's subscribers
	// (the acceptance contract's explicit rule), each record carrying
	// the EPIC's identity.
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "completed", Drained: true})
	h.pub(stageEvent("evt-done1", "in_progress", "done"))
	completed := h.requireRecordsFor(t, "flip:evt-done1:epic_completed", 2,
		"the completed flip wakes the epic's AND the project's subscribers")
	for _, rec := range completed {
		assert.Equal(t, "completed", rec.Event)
		assert.Equal(t, "epic", rec.EntityKind)
		assert.Equal(t, "epic-1", rec.EntityID)
		assert.Equal(t, "epi-quiet-harbor-lilts", rec.EntityShortID)
	}
	subs := map[string]bool{}
	for _, rec := range completed {
		subs[rec.Subscriber] = true
	}
	assert.True(t, subs["ses-epic"] && subs["ses-project"], "both the epic and the project subscriber woke")
	// The drained flip minted NOTHING (retired — progress).
	for _, rec := range h.records(t) {
		assert.NotContains(t, rec.EventID, "epic_drained", "the drained flip is retired as a wake")
	}
	// The story's done did NOT mint a local wake either (no story edges
	// armed) — and no other records exist.
	assert.Len(t, h.records(t), 2, "exactly the two completed wakes")

	// The epic's edges are GONE (terminal: mint, then delete); the
	// PROJECT's edges survive (they watch the project, not the epic).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["epic-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the completed flip removed the epic's edges")
	h.requireEdgeSurvives(t, "prj-1", "the project's edges survive the epic's terminal")

	// While latched, further events on the completed epic fire nothing —
	// even for a stray edge re-armed after the terminal sweep (the
	// sweep owns strays; the latch holds).
	h.db.addEdge("epic", "epic-1", "ses-stray", nil)
	h.pub(stageEvent("evt-move2", "done", "done"))
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, h.records(t), 2, "completed fires ONCE on the flip — not again while latched")
}

func TestBoardSubscriptionMatcher_CompletedFlipReachesProjectWithoutEpicEdges(t *testing.T) {
	h := newMatcherHarness(t)
	// The gap shape (the round-0 finding): ONLY the containing project
	// is watched — the epic has ZERO subscribers, the story has no
	// edges (the orchestrator shape: one project-level watch over
	// everything). The flip arm must still deliver the epic's
	// completed terminal to the project's subscriber, resolving the
	// epic off the row itself (EpicIDOfTask).
	h.db.setTaskEpic("task-1", "epic-1")
	h.db.setTaskProject("task-1", "prj-1")
	h.db.setEpicProject("epic-1", "prj-1")
	h.db.addEdge("project", "prj-1", "ses-project", nil)

	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active"})
	require.NoError(t, err)

	// A non-terminal stage change initializes the flip latch (the boot
	// posture: a first observation cannot attest a transition) — the
	// project watcher hears nothing (progress never wakes).
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", Status: "active", Drained: false})
	h.pub(stageEvent("evt-move1", "backlog", "in_progress"))
	h.requireFlipReadsAtLeast(t, 1)
	assert.Len(t, h.records(t), 0, "not drained: no flip, no wake — progress never wakes")

	// The LAST story lands done with the epic's state completed: the
	// flip consult resolves ZERO epic edges but the containing
	// project's — the completed STILL reaches the project's
	// subscriber, carrying the EPIC's identity.
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", Status: "completed", Drained: true})
	h.pub(stageEvent("evt-done1", "in_progress", "done"))
	completed := h.requireRecordsFor(t, "flip:evt-done1:epic_completed", 1,
		"the completed flip reaches the project's subscriber with zero epic edges")
	assert.Equal(t, "ses-project", completed[0].Subscriber)
	assert.Equal(t, "completed", completed[0].Event)
	assert.Equal(t, "epic", completed[0].EntityKind)
	assert.Equal(t, "epic-1", completed[0].EntityID)
	assert.Len(t, h.records(t), 1, "exactly the one completed wake")

	// The project's edges survive (the epic's terminal is not the
	// project's — nothing swept).
	h.requireEdgeSurvives(t, "prj-1", "the project's edges survive the epic's terminal")
}

// --- (f) actor==subscriber ⇒ no record (§8 rule 1) -------------------------------

func TestBoardSubscriptionMatcher_ActorSelfSuppression(t *testing.T) {
	t.Run("direct edge: actor==subscriber ⇒ no record", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-actor", nil) // the ACTING session
		h.db.addEdge("task", "task-1", "ses-colleague", nil)

		h.pub(stageEvent("evt-1", "in_progress", "failed"))

		time.Sleep(200 * time.Millisecond)
		recs := h.recordsFor(t, "evt-1")
		require.Len(t, recs, 1, "only the colleague's record — you know your own write")
		assert.Equal(t, "ses-colleague", recs[0].Subscriber)
	})

	t.Run("the fan-out: the acting session's containing epic/project edges self-suppress", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.setTaskEpic("task-1", "epic-1")
		h.db.setTaskProject("task-1", "prj-1")
		// The ACTING session holds the containing epic's AND project's
		// edges; a colleague holds the same epic.
		h.db.addEdge("epic", "epic-1", "ses-actor", nil)
		h.db.addEdge("project", "prj-1", "ses-actor", nil)
		h.db.addEdge("epic", "epic-1", "ses-colleague", nil)

		h.pub(stageEvent("evt-1", "in_progress", "failed"))

		time.Sleep(200 * time.Millisecond)
		recs := h.recordsFor(t, "evt-1")
		require.Len(t, recs, 1, "the actor's containing edges suppress; the colleague wakes exactly once")
		assert.Equal(t, "ses-colleague", recs[0].Subscriber)
		assert.Equal(t, "failed", recs[0].Event)
	})
}

// --- (g) the dead-subscriber 404 ⇒ drop + warn (§8) ------------------------------

func TestBoardWakeWorker_DeadSubscriberDropsLoudly(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.sender.mu.Lock()
	h.sender.dead["ses-alpha"] = true // archived/reaped: the POST 404s
	h.sender.mu.Unlock()

	h.pub(stageEvent("evt-1", "in_progress", "failed"))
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
	// no wake-up turns ever again): assert via the second record's
	// delivery pass — the drop fires on every dead delivery. The drop
	// counter and the loud warn ride the DELIVERY GOROUTINE, not the
	// record's terminal write, so both are awaited here: the terminal
	// record alone does not prove the side effects landed (the CI-load
	// flake: an unguarded read raced the goroutine and saw 0 — the
	// 2026-12-17 full-suite race run).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		dropped := h.db.subscriberDrops["ses-alpha"]
		h.db.mu.Unlock()
		return dropped >= 1 && h.lg.warnsContaining("provably dead subscriber") > 0
	}, 3*time.Second, 10*time.Millisecond, "the dead subscriber's every board edge dropped (the loss is LOUD — warn + drop counter both landed)")
	assert.Equal(t, 0, h.sender.inboxCount("ses-alpha"), "nothing lands into a dead session")
}

func TestBoardWakeWorker_AmbiguousFailureBacksOff(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.pub(stageEvent("evt-1", "in_progress", "failed"))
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

// --- (h) THE CLASS-LEVEL BORN-RED PIN (2026-12-13's owner ruling) ----------------
//
// The propagation contract, parametrized over the event classes and the
// entity nesting (story in epic in project):
//
//   - every EXCEPTION (a story's failed — each of its terminus shapes —
//     and a story's question — each of its user-wait park shapes) wakes
//     the story's, the containing epic's, AND the containing project's
//     subscribers, each wake carrying the STORY's identity;
//   - the TERMINAL done wakes ONLY the story's direct subscribers;
//   - a session holding overlapping edges receives exactly ONE wake per
//     transition;
//   - the events filter narrows but NEVER excludes exceptions.
//
// The pre-fix code (main 0d575da0d, the per-kind closed vocabulary)
// fails every propagation leg: containing-entity subscribers receive
// nothing, and question events wake nobody at all.
func TestBoardSubscriptionMatcher_WakeClasses(t *testing.T) {
	type eventCase struct {
		name     string
		event    func(id string) board.Event
		want     string // the wake-set name
		wantFrom string
		wantTo   string
		wantEx   string // "" ⇒ no exception propagation (terminal, local)
	}
	cases := []eventCase{
		{"failed: worker self-fail",
			func(id string) board.Event { return stageEventFor(id, "task-1", "in_progress", "failed") },
			"failed", "in_progress", "failed", "exception"},
		{"failed: attempts-exhausted escalation (the reconciler's payload shape)",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "escalate", `{"task_id":"task-1","stage":"in_review","failure_count":3,"exhausted":true}`)
			},
			"failed", "in_review", "failed", "exception"},
		{"failed: engine exhaustion terminus (the engine's payload shape)",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "escalate", `{"task_id":"task-1","attempts":3,"exhausted":true,"stage":"backlog"}`)
			},
			"failed", "backlog", "failed", "exception"},
		{"failed: wedge verdict",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "wedge", `{"task_id":"task-1","nudge_id":"n-1","verdict":"wedge"}`)
			},
			"failed", "", "failed", "exception"},
		{"failed: cooldown entry (depose)",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "depose", `{"task_id":"task-1","from_stage":"in_progress","requeued":true,"salvage":{}}`)
			},
			"failed", "in_progress", "cooldown", "exception"},
		{"question: the flag-op user-wait",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "pending_input_flag", `{"task_id":"task-1","flag":true,"origin":"worker"}`)
			},
			"question", "", "question", "exception"},
		{"question: ask-loop escalation",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "ask_loop_escalation", `{"task_id":"task-1","origin":"ask_loop","ask_episodes":3}`)
			},
			"question", "", "question", "exception"},
		{"question: stuck-turn owner question",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "stuck_turn_escalation", `{"task_id":"task-1","origin":"stuck_turn","wait_reason":"stuck past ceiling"}`)
			},
			"question", "", "question", "exception"},
		{"question: pendingCoupling auto-stage",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "pending_stage", `{"task_id":"task-1","wait_reason":"ask: permission","pending_permissions":1}`)
			},
			"question", "", "question", "exception"},
		{"question: drift-review park",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "drift_review", `{"task_id":"task-1","pr":42}`)
			},
			"question", "", "question", "exception"},
		{"done: move_stage",
			func(id string) board.Event { return stageEventFor(id, "task-1", "in_review", "done") },
			"done", "in_review", "done", ""},
		{"done: review verdict pass",
			func(id string) board.Event {
				return taskActionEvent(id, "task-1", "review_verdict", `{"verdict":"approve","applied":true,"transition":"done","taskStage":"in_review","resulting_stage":"done"}`)
			},
			"done", "in_review", "done", ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newMatcherHarness(t)
			h.nest()

			h.pub(tc.event("evt-1"))

			if tc.wantEx == "exception" {
				// "Failures and questions wake you wherever they happen":
				// the story's, the epic's, and the project's subscribers
				// — four sessions (the multi-edge session dedupes to
				// ONE), every wake carrying the STORY's identity.
				recs := h.requireRecordsFor(t, "evt-1", 4, "exception wakes story + epic + project subscribers")
				counts := map[string]int{}
				for _, rec := range recs {
					counts[rec.Subscriber]++
					assert.Equal(t, tc.want, rec.Event, "the wake-set name rides every record")
					assert.Equal(t, "task", rec.EntityKind, "the wake carries the STORY's kind")
					assert.Equal(t, "task-1", rec.EntityID)
					assert.Equal(t, "tsk-crimson-finch-blooms", rec.EntityShortID)
					assert.Equal(t, tc.wantFrom, rec.From)
					assert.Equal(t, tc.wantTo, rec.To)
				}
				for _, s := range []string{"ses-story", "ses-epic", "ses-project", "ses-multi"} {
					assert.Equal(t, 1, counts[s], "%s woke exactly once", s)
				}
			} else {
				// "done wakes you only on the thing you subscribed to":
				// ONLY the story's direct subscribers (ses-story and the
				// multi-edge session's story edge) — the epic's and the
				// project's subscribers receive NOTHING.
				recs := h.requireRecordsFor(t, "evt-1", 2, "done wakes only the story's direct subscribers")
				counts := map[string]int{}
				for _, rec := range recs {
					counts[rec.Subscriber]++
					assert.Equal(t, tc.want, rec.Event)
					assert.Equal(t, "task", rec.EntityKind)
					assert.Equal(t, "task-1", rec.EntityID)
				}
				assert.Equal(t, 1, counts["ses-story"])
				assert.Equal(t, 1, counts["ses-multi"])
				assert.NotContains(t, counts, "ses-epic")
				assert.NotContains(t, counts, "ses-project")
			}
		})
	}

	t.Run("dedupe: a second transition wakes every watcher again (per-transition, not a latch)", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.nest()
		// A second story in the SAME epic/project: its exception wakes
		// the epic's and project's subscribers again — the propagation
		// is per-transition, never a once-per-entity latch.
		h.db.addEdge("task", "task-2", "ses-story", nil)
		h.db.setTaskEpic("task-2", "epic-1")
		h.db.setTaskProject("task-2", "prj-1")
		h.db.setShort("task", "task-2", "tsk-second-story-lilts")

		h.pub(stageEventFor("evt-1", "task-1", "in_progress", "failed"))
		h.requireRecordsFor(t, "evt-1", 4, "the first story's failure wakes all four")
		h.pub(taskActionEvent("evt-2", "task-2", "pending_input_flag", `{"task_id":"task-2","flag":true,"origin":"worker"}`))
		recs := h.requireRecordsFor(t, "evt-2", 4, "the second story's question wakes all four again")
		for _, rec := range recs {
			assert.Equal(t, "question", rec.Event)
			if rec.Subscriber == "ses-story" {
				assert.Equal(t, "tsk-second-story-lilts", rec.EntityShortID, "the SECOND story's identity rides its own wake")
			}
		}
	})

	t.Run("the events filter narrows but never excludes exceptions", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.setTaskEpic("task-1", "epic-1")
		h.db.setTaskProject("task-1", "prj-1")
		h.db.setEpicProject("epic-1", "prj-1")
		h.db.setShort("task", "task-1", "tsk-crimson-finch-blooms")
		h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")
		// A story edge narrowed to done-only; an epic edge narrowed to
		// completed-only; a project edge narrowed to failed-only.
		h.db.addEdge("task", "task-1", "ses-done-only", []string{"done"})
		h.db.addEdge("epic", "epic-1", "ses-completed-only", []string{"completed"})
		h.db.addEdge("project", "prj-1", "ses-failed-only", []string{"failed"})

		// The story FAILS: an exception — every edge wakes regardless
		// of its filter (the filter may never opt out of exceptions).
		h.pub(stageEvent("evt-fail", "in_progress", "failed"))
		recs := h.requireRecordsFor(t, "evt-fail", 3, "exceptions bypass every events filter")
		subs := map[string]bool{}
		for _, rec := range recs {
			subs[rec.Subscriber] = true
			assert.Equal(t, "failed", rec.Event)
		}
		assert.True(t, subs["ses-done-only"] && subs["ses-completed-only"] && subs["ses-failed-only"],
			"the done-only, completed-only, and failed-only edges ALL woke on the failure")

		// The story lands DONE: a terminal — filterable. The story's
		// done-only edge wakes (done is listed); the epic's and the
		// project's narrowed edges receive NOTHING (done is local to
		// the story anyway, and terminals respect the filter).
		// Re-arm (the terminus swept it) — but only AFTER the sweep has
		// landed. handle() mints the failure's wakes FIRST and deletes
		// the entity's edges SECOND (§8 order, board_subscription_matcher.go
		// `if cls.terminal`), so the 3 records above are visible while
		// the delete is still pending on the drainer goroutine. Re-arming
		// in that window lets the late sweep eat the new edge and the
		// done below wakes nobody (the -race flake on PR #2608). Order
		// on the sweep's own signal, not a sleep.
		require.Eventually(t, func() bool { return fakeDeleteCount(h.db, "task-1") >= 1 },
			3*time.Second, 5*time.Millisecond, "the failure's terminal sweep landed before the re-arm")
		h.db.addEdge("task", "task-1", "ses-done-only", nil)
		h.pub(stageEvent("evt-done", "in_progress", "done"))
		recs = h.requireRecordsFor(t, "evt-done", 1, "the terminal wakes only the edge that listed it")
		assert.Equal(t, "ses-done-only", recs[0].Subscriber)
		assert.Equal(t, "done", recs[0].Event)
	})

	t.Run("epic wrap-up gaps: the epic's question wakes the epic's and the project's subscribers", func(t *testing.T) {
		h := newMatcherHarness(t)
		// The wrap-up verdict is recorded on the epic's instrument row
		// (task-1); the question is the EPIC's — its identity rides the
		// wake, and the epic's + the containing project's subscribers
		// wake. The instrument row's own edges do not (engine
		// machinery).
		h.db.setTaskEpic("task-1", "epic-1")
		h.db.setTaskProject("task-1", "prj-1")
		h.db.setEpicProject("epic-1", "prj-1")
		h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")
		h.db.addEdge("task", "task-1", "ses-instrument", nil)
		h.db.addEdge("epic", "epic-1", "ses-epic", nil)
		h.db.addEdge("project", "prj-1", "ses-project", nil)

		h.pub(taskActionEvent("evt-gaps", "task-1", "wrapup_verdict",
			`{"verdict":"gaps","gap_refs":["tsk-gap-one"],"epic_id":"epic-1"}`))

		recs := h.requireRecordsFor(t, "evt-gaps", 2, "the gaps question wakes the epic's and the project's subscribers")
		subs := map[string]bool{}
		for _, rec := range recs {
			subs[rec.Subscriber] = true
			assert.Equal(t, "gaps", rec.Event)
			assert.Equal(t, "epic", rec.EntityKind, "the wake carries the EPIC's identity — the epic is asking")
			assert.Equal(t, "epic-1", rec.EntityID)
			assert.Equal(t, "epi-quiet-harbor-lilts", rec.EntityShortID)
		}
		assert.True(t, subs["ses-epic"] && subs["ses-project"], "both the epic and the project subscriber woke")
		assert.NotContains(t, subs, "ses-instrument", "the instrument row's own edges are engine machinery — not woken")
	})

	t.Run("the epic's completed terminal also wakes the project's subscribers", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.setTaskEpic("task-1", "epic-1")
		h.db.setTaskProject("task-1", "prj-1")
		h.db.setEpicProject("epic-1", "prj-1")
		h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")
		h.db.addEdge("epic", "epic-1", "ses-epic", nil)
		h.db.addEdge("project", "prj-1", "ses-project", []string{"completed"})

		latches := newBoardFlipLatches(h.client)
		_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active", Drained: true})
		require.NoError(t, err)
		h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "completed", Drained: true})

		// The wrap-up verdict PASS completes the epic: the flip mints
		// the completed terminal to the epic's AND the project's edges.
		h.pub(taskActionEvent("evt-pass", "task-1", "wrapup_verdict", `{"verdict":"pass","epic_id":"epic-1"}`))
		recs := h.requireRecordsFor(t, "flip:evt-pass:epic_completed", 2, "the completed flip wakes epic + project subscribers")
		subs := map[string]bool{}
		for _, rec := range recs {
			subs[rec.Subscriber] = true
			assert.Equal(t, "completed", rec.Event)
			assert.Equal(t, "epic", rec.EntityKind)
		}
		assert.True(t, subs["ses-epic"] && subs["ses-project"], "the project subscriber woke on the epic's completion")
		// No gaps record minted (the verdict was pass), no story-local
		// record (the instrument row is machinery).
		assert.Len(t, h.records(t), 2)
	})
}

// --- the epic lifecycle wake renders the honest from (interference) -------------

func TestBoardSubscriptionMatcher_EpicLifecycleWakeRendersFrom(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("epic", "epic-1", "ses-alpha", nil)
	h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")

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
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "paused"})
	h.pub(evt)

	h.requireRecordCount(t, 1, "the epic lifecycle wake minted")
	rec := h.records(t)[0]
	assert.Equal(t, "paused", rec.Event)
	assert.Equal(t, "active", rec.From, "the honest from (the status latch)")
	assert.Equal(t, "paused", rec.To)

	// The latch followed the event: the next wake's from is paused.
	evt2 := evt
	evt2.ID = "evt-activate"
	evt2.Action = "epic_activate"
	evt2.Payload = []byte(`{"id":"epic-1","status":"active"}`)
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "active"})
	h.pub(evt2)
	require.Eventually(t, func() bool { return len(h.records(t)) == 2 }, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, "paused", h.records(t)[1].From, "the from-latch advances with every observed status")
}

// --- the completed flip is terminal for the epic (§8) ----------------------------

func TestBoardSubscriptionMatcher_CompletedFlipIsTerminal(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.setTaskEpic("task-1", "epic-1")
	h.db.addEdge("epic", "epic-1", "ses-alpha", nil)
	h.db.setShort("epic", "epic-1", "epi-quiet-harbor-lilts")

	latches := newBoardFlipLatches(h.client)
	_, err := latches.InitEpicIfAbsent(context.Background(), "ws-1", "epic-1", epicFlipLatch{Status: "active", Drained: true})
	require.NoError(t, err)

	// The wrap-up verdict completes the epic: the completed flip mints…
	h.db.setEpicState(board.EpicFlipState{EpicID: "epic-1", ShortID: "epi-quiet-harbor-lilts", Status: "completed", Drained: true})
	verdict := board.Event{
		ID: "evt-verdict", ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    "wrapup_verdict",
		Actor:     []byte(`{"kind":"user","session_id":"ses-actor"}`),
		Payload:   []byte(`{"verdict":"pass","settled":true,"epic_completed":true,"epic_id":"epic-1"}`),
		CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}
	h.pub(verdict)

	h.requireRecordCount(t, 1, "the completed flip minted")
	rec := h.records(t)[0]
	assert.Equal(t, "flip:evt-verdict:epic_completed", rec.EventID)
	assert.Equal(t, "completed", rec.Event)

	// …and the epic's edges are GONE (terminal: mint, then delete).
	require.Eventually(t, func() bool {
		h.db.mu.Lock()
		defer h.db.mu.Unlock()
		return len(h.db.edges["epic-1"]) == 0
	}, 3*time.Second, 10*time.Millisecond, "the completed flip removed the epic's edges")

	// A later event enqueues no FLIP for the epic (the mint-then-delete
	// left it edge-less; a stray edge re-added here fires no flip — the
	// sweep owns strays, and admission refuses re-subscribing to a
	// completed epic). The story's done is LOCAL now: the stray epic
	// edge receives NOTHING (done wakes only the story's own edges).
	h.db.mu.Lock()
	h.db.edges["epic-1"] = append(h.db.edges["epic-1"], board.SubscriptionEdge{EntityID: "epic-1", EntityKind: "epic", Subscriber: "ses-beta"})
	h.db.consults = 0
	h.db.mu.Unlock()
	h.pub(stageEvent("evt-late", "done", "done"))
	time.Sleep(150 * time.Millisecond)
	for _, rec := range h.records(t) {
		if rec.Subscriber == "ses-beta" {
			assert.NotContains(t, rec.EventID, "flip:", "no flip wakes mint for edges that arrived after the epic terminalized — the sweep owns strays")
			assert.NotEqual(t, "done", rec.Event, "the story's done terminal is local — the stray epic edge receives nothing")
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
}

func TestBoardWakeWorker_AttemptLeaseSerializesReplicas(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-alpha", nil)
	h.pub(stageEvent("evt-1", "in_progress", "failed"))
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

// --- the gated sender (the attempt-lease pin's parking seam) ---------------------

type gatedWakeSender struct {
	inner  *wakeFakeSender
	gate   chan struct{}
	parked chan struct{}

	mu    sync.Mutex
	calls int
}

func (g *gatedWakeSender) callsCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *gatedWakeSender) ResolveSessionRef(ctx context.Context, workspaceID, ref string) (string, error) {
	return ref, nil
}

func (g *gatedWakeSender) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	select {
	case g.parked <- struct{}{}:
	default:
	}
	<-g.gate // parked mid-forward until the test opens the gate
	return g.inner.Send(ctx, userID, workspaceID, sessionID, text, opts)
}

func (g *gatedWakeSender) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	return nil
}

func (g *gatedWakeSender) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return nil
}

// userWaitRewakeEvent builds the standing user-wait's re-delivery event
// (the 2026-12-20 freeze class): a worker-declared waitOn='user' whose
// entry wake was the only event it ever emitted — five days of silence
// while the human was absent. The re-wake re-delivers the standing
// question per window bucket.
func userWaitRewakeEvent(eventID string) board.Event {
	return board.Event{
		ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    board.ActionUserWaitRewake,
		Actor:     []byte(`{"kind":"system","surface":"reconciler"}`),
		Payload:   []byte(`{"task_id":"task-1","short_id":"tsk-crimson-finch-blooms","session_id":"ses-frozen-worker","wait_on":"user","wait_reason":"decide the rollout window","wait_age_seconds":156000,"origin":"worker","policy":"notify_only","detail":"user-wait standing 156000s: decide the rollout window — waiting on a human who has not returned (notify-only — the manager may decide, reassign, or bound the wait)"}`),
		CreatedAt: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
	}
}

// TestBoardSubscriptionMatcher_UserWaitRewakeFansOutToContainingEdges:
// the standing question re-delivers on the SAME #2311 fan-out semantics
// the entry wake rode — the story's own subscribers AND the containing
// epic's AND project's (the manager lane) — with the story identity on
// every wake and exactly ONE record per subscriber (the mint dedup).
func TestBoardSubscriptionMatcher_UserWaitRewakeFansOutToContainingEdges(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-direct", nil)
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.addEdge("project", "prj-1", "ses-project", nil)
	h.db.taskEpic["task-1"] = "epc-1"
	h.db.taskProject["task-1"] = "prj-1"
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(userWaitRewakeEvent("rewake-1"))

	h.requireRecordCount(t, 3, "one wake per subscriber — direct, epic, project")
	shorts := map[string]string{}
	for _, rec := range h.records(t) {
		shorts[rec.Subscriber] = rec.EntityShortID
		assert.Equal(t, board.SubEventQuestion, rec.Event, "the standing ask re-delivers in the question vocabulary")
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

// TestBoardSubscriptionMatcher_UserWaitRewakeExceptionNeverExcludable:
// the standing question rides the EXCEPTION class — a direct story edge
// that opted OUT via the events filter still wakes (the filter may
// narrow terminals and interference, never exceptions; the charter
// sentence). The manager cannot have filtered away a freeze.
func TestBoardSubscriptionMatcher_UserWaitRewakeExceptionNeverExcludable(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-done-only", []string{board.SubEventDone})
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.taskEpic["task-1"] = "epc-1"
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"

	h.pub(userWaitRewakeEvent("rewake-2"))

	h.requireRecordCount(t, 2, "the filter-immune direct edge + the containing epic's subscriber")
	for _, rec := range h.records(t) {
		assert.Equal(t, board.SubEventQuestion, rec.Event)
	}
	h.pass(t)
}

// TestBoardSubscriptionMatcher_UserWaitRewakeNonTaskAckedUnread: a
// non-task re-wake event is machinery noise — acked unread, zero wakes
// (the matcher's cost discipline).
func TestBoardSubscriptionMatcher_UserWaitRewakeNonTaskAckedUnread(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-direct", nil)
	evt := userWaitRewakeEvent("rewake-3")
	evt.ItemKind = "epic"

	h.pub(evt)

	h.requireRecordCount(t, 0, "non-task re-wakes wake nobody")
	h.pass(t)
}
