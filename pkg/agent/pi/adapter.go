// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// adapter.go — the API-server-side agent.Adapter for pi
// (earendil-works/pi, RPC mode). The full interface (pkg/agent
// adapter.go) minus the declared gaps:
//
//   - ListPending / AnswerQuestion / ReplyPermission / RejectInput: pi
//     has no built-in permission system ("Pi does not include a
//     built-in permission system for restricting filesystem, process,
//     network, or credential access", README) — the §1.5 scoping
//     ruling: NO ask/permission affordances (Capabilities advertises
//     none; ListPending is an authoritative empty; the reply methods
//     are typed not-supported). The sandbox is the boundary.
//   - No instance-dispose: credential rotation is restart-based
//     (matches the restartRequired flow; models.json `!command` keys
//     are the hot-reload exception, owned by the ConfigWriter seam).
//
// Construction (S5 wiring): NewAdapter(transport, logger). Platform
// wiring builds the Transport per workspace (the registry-driven
// construction story) and hands the adapter to systemnotices.Wrap,
// which stays harness-neutral (it embeds the interface).
//
// Sessions map 1:1 onto pi child processes (the process-per-session
// ruling, §1.4): the platform mints the id, the transport pins the
// child via --session-id, and the persisted .jsonl is the store —
// which is why CountMessages, VerifyDelivery and ListSessions answer
// from the file while pi is down.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"go.uber.org/zap"
)

// ErrInputNotSupported is the typed verdict for the ask/permission
// surface pi cannot carry (§1.5 ruling): callers that reach it despite
// Capabilities advertising no ask affordances get a definitive
// not-supported, never a hang or a silent no-op.
var ErrInputNotSupported = errors.New("pi: no in-band question/permission surface (permission-less harness; sandbox is the boundary)")

// Adapter is the pi implementation of agent.Adapter.
type Adapter struct {
	transport Transport
	logger    *zap.Logger
	runtime   *piAgentRuntime

	ringsMu sync.Mutex
	rings   map[ringKey]*historyRing

	// provider-429 first line of defense (2026-12-13 incident): the
	// bounded retry policy (nil = agent.Default429Policy() — env-resolved)
	// and the notice sink the retry loop emits each wait through (nil =
	// inert — the notice is logged, the retry proceeds).
	policy429 *agent.Provider429Policy
	notice429 agent.NoticeSink
}

// AdapterOption configures the adapter at construction (additive — the
// positional form stays byte-compatible).
type AdapterOption func(*Adapter)

// With429Policy injects the provider-429 retry policy (tests inject a
// fake-clock policy; production construction leaves it unset for the
// env-resolved default).
func With429Policy(p *agent.Provider429Policy) AdapterOption {
	return func(a *Adapter) {
		if p != nil {
			a.policy429 = p
		}
	}
}

// With429NoticeSink wires the retry-notice surface: each bounded retry
// emits the normalized notice part (agent.NoticePart — the same shape
// the opencode leg emits) through it, so the wait is visible and
// intentional on the session surface, never a hang.
func With429NoticeSink(sink agent.NoticeSink) AdapterOption {
	return func(a *Adapter) {
		a.notice429 = sink
	}
}

// Admission429Budget reports the provider-429 retry loop's worst-case
// wait reserve (agent.Provider429Policy.WorstCaseWaitBudget): the
// board-path delivery driver widens the DEFAULT admission budget by it
// so an instructed wait (the incident's "Try again in 300 seconds")
// fits INSIDE the send's deadline instead of dying mid-wait — the
// pi leg's Admit reaches the retry loop through Send under the driver's
// ctx (the admitter-retry-wait-3min-truncation finding, PR #2314
// review r3).
func (a *Adapter) Admission429Budget() time.Duration {
	return agent.Effective429Policy(a.policy429).WorstCaseWaitBudget()
}

// Compile-time interface assertion — the same posture as the opencode
// seam (and the systemnotices wrapper type-asserts nothing: it embeds).
var _ agent.Adapter = (*Adapter)(nil)

// InvalidatePassword forwards the workspace-password invalidation to
// the transport when it carries the memo (PodTransport — the
// phase-change invalidation hook; see PodTransport.InvalidatePassword).
// The loopback transport holds no memo — the structural assertion
// no-ops there.
func (a *Adapter) InvalidatePassword(workspaceID string) {
	if inv, ok := a.transport.(interface{ InvalidatePassword(workspaceID string) }); ok {
		inv.InvalidatePassword(workspaceID)
	}
}

// NewAdapter constructs the pi adapter over one workspace transport
// seam. The transport is per-workspace by construction (S5 wiring);
// sharing one adapter across workspaces is legal only when the
// transport multiplexes them. Options are additive (the provider-429
// policy defaults to the env-resolved agent.Default429Policy()).
func NewAdapter(t Transport, logger *zap.Logger, opts ...AdapterOption) *Adapter {
	if logger == nil {
		logger = zap.NewNop()
	}
	a := &Adapter{
		transport: t,
		logger:    logger,
		runtime:   &piAgentRuntime{},
		rings:     map[ringKey]*historyRing{},
	}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// --- Sessions -----------------------------------------------------------

// CreateSession mints the platform id (pi's charset: letters, numbers,
// `.`, `_`, `-` — the platform uses the UUID-safe subset), spawns the
// pinned child via the transport, and sets the display name.
func (a *Adapter) CreateSession(ctx context.Context, userID, workspaceID, title string) (*session.Session, error) {
	id := newSessionID()
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	c, err := a.transport.CreateSession(ctx, userID, workspaceID, id)
	if err != nil {
		return nil, err
	}
	if title != "" {
		if _, err := call(ctx, c, cmdSetSessionName(title)); err != nil {
			// Name-setting is best-effort at create: the session
			// exists, the title can be re-set via RenameSession.
			a.logger.Warn("pi create session: set name failed", zap.String("session", id), zap.Error(err))
		}
	}
	st, err := a.state(ctx, c)
	if err != nil {
		return nil, err
	}
	// The child is pinned to the minted id (--session-id); trust it
	// over the state echo (a stale/disagreeing echo cannot redefine
	// the platform's session identity).
	st.SessionID = id
	return sessionFromState(st, workspaceID, title), nil
}

// GetSession answers from get_state (the live child) — the platform
// view of one session.
func (a *Adapter) GetSession(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	st, err := a.state(ctx, c)
	if err != nil {
		return nil, err
	}
	title := st.SessionName
	if title == "" {
		// tsk-spurious-wagon-types: an unnamed session's title is the
		// first user message — the same fallback ListSessions applies
		// (sum.title()). get_state alone answered "" here, so the API's
		// post-send title fetch never synced a title for an interactive
		// pi session and its sidebar row stayed "New chat". Best-effort:
		// an unreadable file leaves the title empty, never fails the read.
		title = a.fileTitle(ctx, userID, workspaceID, sessionID)
	}
	s := sessionFromState(st, workspaceID, title)
	// Context usage is best-effort (stats are a second RPC; omission
	// is normal right after compaction — tokens/percent go null).
	if stats, serr := a.stats(ctx, c); serr == nil && stats != nil && stats.ContextUsage != nil {
		s.ContextUsage = contextUsageFromStats(stats.ContextUsage)
	}
	return s, nil
}

// fileTitle is the persisted file's first user message (the fallback
// for a session get_state reports unnamed — a session_info name would
// have surfaced as sessionName); "" when the file is absent or
// unreadable. Early-exit scan: this runs after every send.
func (a *Adapter) fileTitle(ctx context.Context, userID, workspaceID, sessionID string) string {
	rc, err := a.transport.OpenSessionFile(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return ""
	}
	defer func() { _ = rc.Close() }()
	return scanFirstUserText(rc)
}

// ListSessions scans the session dir (pi has no list-sessions RPC;
// "sessions are found by scanning the session dir", session-format.md)
// and derives each view from the persisted file — works while pi is
// down. The row's model is the file's own truth too: the latest
// model_change on the active branch, folded at zero attach cost
// (#2227 — Session.Model was empty before, deadening every
// context-limit consumer). A session with a live streaming child is
// busy by definition (work happens only in a child); the file scan
// cannot see streaming state, so rows report idle unless the transport
// knows better — the design-0055 authority for busy state is the
// supervisor's statusz, not this list.
func (a *Adapter) ListSessions(ctx context.Context, userID, workspaceID string) ([]session.Session, error) {
	metas, err := a.transport.ListSessionFiles(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]session.Session, 0, len(metas))
	for _, meta := range metas {
		id := meta.ID
		if id == "" {
			id = sessionIDFromName(meta.Name)
		}
		if id == "" {
			continue
		}
		if err := validateSessionID(id); err != nil {
			continue
		}
		s := session.Session{
			ID:          id,
			WorkspaceID: workspaceID,
			Status:      session.StatusIdle,
		}
		if !meta.ModifiedAt.IsZero() {
			t := meta.ModifiedAt.UTC()
			s.Time = &session.TimeRange{StartedAt: t}
		}
		// Title/created need the file body: stream it. A file that
		// vanishes mid-scan (deleted between list and open) is skipped,
		// not fatal.
		rc, err := a.transport.OpenSessionFile(ctx, userID, workspaceID, id)
		if err != nil {
			if errors.Is(err, agent.ErrSessionNotFound) {
				continue
			}
			a.logger.Warn("pi list sessions: open failed", zap.String("session", id), zap.Error(err))
			out = append(out, s)
			continue
		}
		sum, err := scanSessionFile(rc)
		_ = rc.Close()
		if err != nil && sum != nil && len(sum.Entries) == 0 {
			// Read died before any entry: keep the row shell.
			a.logger.Warn("pi list sessions: scan failed", zap.String("session", id), zap.Error(err))
			out = append(out, s)
			continue
		}
		s.Title = sum.title()
		s.Model = sum.model()
		if !sum.CreatedAt.IsZero() && s.Time == nil {
			s.Time = &session.TimeRange{StartedAt: sum.CreatedAt}
		}
		out = append(out, s)
	}
	// Recency order (newest first) per the interface contract.
	sortSessionsByRecency(out)
	return out, nil
}

// CountMessages answers from the persisted file — the #1481 ground
// truth, cheaper than opencode's page walk and available while pi is
// down (§5.3: "CountMessages can be answered by file scan").
func (a *Adapter) CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error) {
	msgs, err := a.fileTranscript(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return 0, err
	}
	return len(msgs), nil
}

// RenameSession is set_session_name (the name also lands in the
// session file as a session_info entry and surfaces in listings).
func (a *Adapter) RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return err
	}
	_, err = call(ctx, c, cmdSetSessionName(title))
	return err
}

// DeleteSession is the file unlink ("Sessions can be removed by
// deleting their .jsonl files", session-format.md); the transport also
// detaches any live child. A 404-class verdict is the definitive reap
// signal (agent.ErrSessionNotFound, #1479).
func (a *Adapter) DeleteSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if err := a.transport.RemoveSessionFile(ctx, userID, workspaceID, sessionID); err != nil {
		return err
	}
	a.ringsMu.Lock()
	delete(a.rings, ringKey{workspace: workspaceID, session: sessionID})
	a.ringsMu.Unlock()
	return nil
}

// --- Messaging ----------------------------------------------------------

// Send delivers a user message and waits for the session-level run to
// settle. Admission maps onto pi's queue/steer surface 1:1
// (V2Delivery queue/steer ⇔ follow_up/steer): the default send is
// `prompt`; opts.Admission=steer is the `steer` command; =queue is
// `follow_up`. A prompt accepted while streaming needs
// streamingBehavior, so the default send always sets it from the
// admission too (prompt during streaming without it is an error).
func (a *Adapter) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	msg, _, err := a.SendForDelivery(ctx, userID, workspaceID, sessionID, text, opts)
	return msg, err
}

// DeliveryDisposition is how pi took a prompt. The agentd admitter
// reads it because only some dispositions make a message durable: pi
// persists a user entry when the message is DELIVERED into a run, and
// a queued message lives only in the child's memory until then.
type DeliveryDisposition string

const (
	// DeliveryUnknown: no disposition was read (the command failed
	// before pi answered).
	DeliveryUnknown DeliveryDisposition = ""
	// DeliveryStarted: a run started with the prompt, so pi persisted
	// the user entry at the run start.
	DeliveryStarted DeliveryDisposition = DeliveryDisposition(dispositionStarted)
	// DeliveryQueued: pi holds the message in the child's in-memory
	// queue. It is NOT durable: an abort's drain, a child exit or an
	// idle reap can empty that queue before it is delivered.
	DeliveryQueued DeliveryDisposition = DeliveryDisposition(dispositionQueued)
	// DeliveryHandled: an extension or input handler consumed it; no
	// user entry will ever exist.
	DeliveryHandled DeliveryDisposition = DeliveryDisposition(dispositionHandled)
	// DeliveryDeduped: the bridge's key ledger answered for a key it
	// already forwarded to this child generation. It never reached pi
	// on this call and proves nothing about persistence.
	DeliveryDeduped DeliveryDisposition = "deduped"
	// DeliveryDedupedStarted: a deduped answer whose original forward
	// started a run, so pi persisted the user entry then. Durable.
	DeliveryDedupedStarted DeliveryDisposition = DeliveryDisposition(dispositionDedupedStarted)
)

// SendForDelivery is Send plus the disposition pi answered with. The
// settle wait is identical; the extra return lets a durable caller
// (the agentd admitter) tell "persisted" from "held in pi's memory".
// When the call fails AFTER pi accepted the prompt (the settle wait
// expired), the disposition is still reported alongside the error.
func (a *Adapter) SendForDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, DeliveryDisposition, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, DeliveryUnknown, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, DeliveryUnknown, err
	}
	if opts.Model != nil {
		if err := a.setSessionModel(ctx, c, opts.Model); err != nil {
			return nil, DeliveryUnknown, err
		}
	}

	// Subscribe BEFORE prompting (rpc.md: "Subscribe before sending a
	// prompt to avoid missing a fast completion").
	events, err := c.Events(ctx)
	if err != nil {
		return nil, DeliveryUnknown, err
	}
	disposition := DeliveryUnknown

	// attempt performs ONE full request — the identical deliver + settle
	// + authoritative-read sequence, re-issued verbatim on a retryable
	// provider 429 (the provider call happens inside the pi child; the
	// bridge's only honest retry is the same prompt again). Everything
	// the closure reads rides the ORIGINAL opts (same text, same model,
	// same dedupe key — the same request, never a re-derivation), and
	// the settle gate reads the same live subscription (pi's agent_settled
	// per run; the next attempt's settle follows its own prompt).
	attempt := func() (*session.Message, error) {
		resp, err := a.deliver(ctx, c, text, opts)
		if err != nil {
			return nil, err
		}
		disposition = DeliveryDisposition(resp)
		if resp == dispositionHandled || resp == dispositionDeduped || resp == dispositionDedupedStarted {
			// An extension/input handler consumed the prompt; no run
			// starts ("If it is handled, no run started for this prompt,
			// so don't wait for agent_settled", rpc.md). The handler's own
			// side effects (pi.sendMessage) surface in history.
			return handledMessage(), nil
		}

		// Wait for settle: agent_end alone is NOT completion (retries,
		// compaction recovery, steering and queued messages may follow) —
		// agent_settled is the only idle transition (json.md).
		settled, aborted, streamErr := waitForSettle(ctx, events)
		if streamErr != nil && !settled {
			return nil, fmt.Errorf("pi send: stream: %w", streamErr)
		}

		// The authoritative final message comes off the active branch —
		// message_end events carry it too, but the settle gate plus one
		// get_entries delta is the durable read (and refreshes the ring).
		page, err := a.historyPage(ctx, c, workspaceID, sessionID, 1)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			if aborted {
				return nil, fmt.Errorf("pi send: aborted before any assistant response")
			}
			return handledMessage(), nil
		}
		last := page[len(page)-1]
		if last.Type != session.MessageAssistant {
			// The newest transcript entry is not an assistant message
			// (steer consumed mid-run, abort, ...) — surface it verbatim;
			// callers correlate by stream position for detail.
			return &last, nil
		}
		if aborted {
			if last.Error == nil {
				last.Error = &session.Error{Code: "aborted", Message: "run aborted"}
			}
		}
		return &last, nil
	}
	if opts.Admission != "" {
		// steer/queue admissions keep their single-attempt semantics
		// byte-identical: the 429 retry is the DEFAULT prompt's defense
		// (a steer rides an in-flight run the retry loop must not re-issue).
		msg, err := attempt()
		return msg, disposition, err
	}
	// The provider-429 first line of defense: a retryable 429 waits its
	// instructed interval (bounded backoff when none parses), emits the
	// normalized notice part per retry, and re-issues THIS request; a
	// quota 429 fails fast; exhaustion returns the structured failed
	// turn (last verbatim + attempts-made) — never a silent empty turn.
	msg, err := agent.SendWith429Retry(ctx, a.policy429, sessionID, a.notice429, attempt)
	return msg, disposition, err
}

// SendAsync delivers without waiting: the disposition response is the
// acceptance verdict; the correlation id is the persisted user entry's
// id when the run started (fetched via the durable cursor — the
// #987/#1119 re-check path), else "" (queued messages persist only on
// delivery).
func (a *Adapter) SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return "", err
	}
	if opts.Model != nil {
		if err := a.setSessionModel(ctx, c, opts.Model); err != nil {
			return "", err
		}
	}
	resp, err := a.deliver(ctx, c, text, opts)
	if err != nil {
		return "", err
	}
	if resp != dispositionStarted {
		return "", nil
	}
	// Best-effort correlation id: the newest user entry at/after the
	// run start. Failure returns "" — delivery already succeeded.
	id := newestUserEntryID(ctx, c, text)
	return id, nil
}

// Abort preserves the platform's queued-input-survives contract
// (adapter.go: non-destructive abort; queued input survives and runs
// on the NEXT wake). pi's own Esc dance is clear_queue → abort →
// restore; the adapter restores by re-queueing each drained message as
// a follow_up, delivered when the agent next runs. pi 1.10 does not
// continue queued messages after an aborted run
// (AgentSession._startRun's `while (!this._agentRunAbortRequested)`),
// so the restored queue waits for the next wake.
//
// Every drained message is restored, in order, exactly once
// (tsk-level-seasoning-seizes):
//   - a SECOND clear_queue after the abort collects any message that
//     reached pi between the first drain and the abort's settle (an
//     abort racing a send: the unconditional interrupt never takes
//     the admission lock), so it is restored behind the older ones
//     instead of being left out of the drain;
//   - the restore (Requeue) runs on its own budget, retries each
//     message against a freshly attached child (a pi child restart
//     between the drain and the re-queue lands the message in the new
//     child), and returns a *RequeueError naming every message it
//     could not restore. It never only logs.
func (a *Adapter) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	held, err := a.abortAndDrain(ctx, userID, workspaceID, sessionID)
	if err == nil && agent.IsPauseAbort(ctx) {
		// The pause-mode abort (design 0082 §4.7 MF-F): the worker is
		// losing its seat, so the drained input must NOT run as a new
		// turn and is not re-queued here. It is not lost either: an
		// owner message rides an agentd ledger row that stays held until
		// pi persists it, and the pi bridge releases a drained key that
		// nobody re-queued to that row's re-drive, which delivers it.
		if len(held) > 0 {
			a.logger.Warn("pi pause-mode abort: drained queue not re-queued (ledger-backed messages are re-delivered by their held rows)",
				zap.String("session_id", sessionID), zap.Int("drained", len(held)))
		}
		return nil
	}
	if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

// AbortHold is the design 0082 MF-F pause-mode abort: the same drain →
// abort → drain as Abort, but the drained messages are NOT re-queued
// (a HALT delivered next would run them). They are returned in order
// and the caller OWNS them: it must hand them back through Requeue
// (with the RESUME delivery), and if it cannot hold them it must
// Requeue them at once. Dropping them is never allowed (§4.7).
//
// If the abort itself fails, the run goes on, so there is nothing to
// hold: the drained messages are restored here and the error returned
// with no held messages.
func (a *Adapter) AbortHold(ctx context.Context, userID, workspaceID, sessionID string) ([]string, error) {
	held, err := a.abortAndDrain(ctx, userID, workspaceID, sessionID)
	if err != nil {
		if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		return nil, err
	}
	return held, nil
}

// abortAndDrain runs clear_queue → abort → clear_queue and returns the
// drained messages in pi's order (steering before follow-up, each in
// queue order; the first drain before the second). On an abort
// failure it returns the first drain together with the error.
func (a *Adapter) abortAndDrain(ctx context.Context, userID, workspaceID, sessionID string) ([]string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	// A clear_queue failure is tolerated: the abort must still stop the
	// in-flight work, and the second drain below collects whatever the
	// first one could not.
	held, qerr := a.drainQueue(ctx, c)
	if qerr != nil {
		a.logger.Warn("pi abort: clear_queue before abort failed; draining again after it",
			zap.String("session", sessionID), zap.Error(qerr))
	}
	if _, aerr := call(ctx, c, cmdAbort()); aerr != nil {
		return held, aerr
	}
	late, qerr := a.drainQueue(ctx, c)
	if qerr != nil {
		a.logger.Warn("pi abort: clear_queue after abort failed; a message queued during the abort stays in pi's queue",
			zap.String("session", sessionID), zap.Error(qerr))
	}
	return append(held, late...), nil
}

// drainQueue is one clear_queue: pi empties both queues and returns
// their texts. A success whose data cannot be decoded is an error:
// pi has already emptied the queue, so the texts are gone and the
// caller must know.
func (a *Adapter) drainQueue(ctx context.Context, c SessionClient) ([]string, error) {
	data, err := call(ctx, c, cmdClearQueue())
	if err != nil {
		return nil, err
	}
	q := piQueueData{}
	if err := decodeInto(data, &q); err != nil {
		a.logger.Error("pi abort: clear_queue emptied the queue but its response did not decode; the drained messages cannot be restored",
			zap.Int("bytes", len(data)), zap.Error(err))
		return nil, fmt.Errorf("pi clear_queue: undecodable drain: %w", err)
	}
	out := make([]string, 0, len(q.Steering)+len(q.FollowUp))
	out = append(out, q.Steering...)
	out = append(out, q.FollowUp...)
	return out, nil
}

// RequeueError reports the drained messages a restore could not hand
// back to pi. Pending is in order, starting at the first failure; the
// messages before it were restored.
type RequeueError struct {
	Pending []string
	Err     error
}

func (e *RequeueError) Error() string {
	return fmt.Sprintf("pi requeue: %d drained message(s) not restored: %v", len(e.Pending), e.Err)
}

func (e *RequeueError) Unwrap() error { return e.Err }

// Requeue tunables (vars for tests).
var (
	// requeueBudget bounds one whole restore. It is detached from the
	// caller's context: an abort that used up the caller's deadline
	// must not cancel the restore of what it drained.
	requeueBudget = 30 * time.Second
	// requeueAttempts bounds the tries per message.
	requeueAttempts = 4
	// requeueBackoff is the first retry delay; it doubles per retry.
	requeueBackoff = 250 * time.Millisecond
)

// Requeue hands drained messages back to pi as follow_ups, in order.
// Each message is retried against a freshly attached child, so a child
// that restarted after the drain receives it. It stops at the first
// message that cannot be restored, so order is never broken, and
// returns a *RequeueError with that message and every later one.
//
// A follow_up whose response is lost may have been queued anyway, so a
// retry can, rarely, queue a message twice. That is the chosen side:
// a duplicate is visible and recoverable, a dropped message is not.
func (a *Adapter) Requeue(ctx context.Context, userID, workspaceID, sessionID string, texts []string) error {
	if len(texts) == 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requeueBudget)
	defer cancel()
	for i, t := range texts {
		if err := a.requeueOne(rctx, userID, workspaceID, sessionID, t); err != nil {
			pending := append([]string(nil), texts[i:]...)
			a.logger.Error("pi requeue: drained messages could not be restored",
				zap.String("session", sessionID),
				zap.Int("restored", i),
				zap.Int("pending", len(pending)),
				zap.Error(err))
			return &RequeueError{Pending: pending, Err: err}
		}
	}
	return nil
}

func (a *Adapter) requeueOne(ctx context.Context, userID, workspaceID, sessionID, text string) error {
	backoff := requeueBackoff
	var last error
	for i := 0; i < requeueAttempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(last, ctx.Err())
			case <-time.After(backoff):
			}
			backoff *= 2
		}
		c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
		if err != nil {
			last = err
			continue
		}
		if _, err := call(ctx, c, cmdFollowUp(text)); err != nil {
			last = err
			continue
		}
		return nil
	}
	return last
}

// RemoveQueued takes the first queued message match accepts out of pi's
// queue and hands every other drained message back, in order
// (tsk-windy-spectacle-speeds: the user dismissed a message pi still
// holds). pi has no remove-by-id, so this is clear_queue plus a
// re-queue of the rest; the bridge carries the re-queued messages'
// delivery keys across it exactly as for an abort's drain. It reports
// whether a message was removed. A failed re-queue returns the
// *RequeueError naming the messages that could not be restored.
func (a *Adapter) RemoveQueued(ctx context.Context, userID, workspaceID, sessionID string, match func(string) bool) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return false, err
	}
	held, err := a.drainQueue(ctx, c)
	if err != nil {
		return false, err
	}
	removed := false
	rest := make([]string, 0, len(held))
	for _, t := range held {
		if !removed && match(t) {
			removed = true
			continue
		}
		rest = append(rest, t)
	}
	if err := a.Requeue(ctx, userID, workspaceID, sessionID, rest); err != nil {
		return removed, err
	}
	return removed, nil
}

// Release stops the session's live child WITHOUT attaching or
// deleting (#2265 M1, design 0076 §3.5): unlike Abort (whose
// transport.Session attach would SPAWN the child it means to stop),
// Release routes to the bridge's release endpoint — the persisted
// .jsonl survives, the stop is the rpc.md graceful ladder (an
// in-flight turn completes), and attach-on-demand re-spawns if the
// platform ever unarchives. Idempotent.
func (a *Adapter) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return a.transport.Release(ctx, userID, workspaceID, sessionID)
}

// deliver sends the text with the admission-mapped command and returns
// the disposition.
func (a *Adapter) deliver(ctx context.Context, c SessionClient, text string, opts session.SendOpts) (piDisposition, error) {
	var (
		cmd     map[string]any
		wantCmd = true
	)
	switch opts.Admission {
	case session.AdmissionSteer:
		cmd = cmdSteer(text)
	case session.AdmissionQueue:
		cmd = cmdFollowUp(text)
	default:
		cmd = cmdPrompt(text, "followUp", nil)
		wantCmd = false
	}
	if opts.DedupKey != "" {
		// #2257 (design 0076 §7.1): the send's client dedup key rides the
		// command — the bridge admission's idempotency belt for retried
		// sends (a retry that lands after a successful turn no-ops at the
		// agentd, never creates a sibling).
		cmd["dedupeKey"] = opts.DedupKey
	}
	data, err := call(ctx, c, cmd)
	if err != nil {
		return "", err
	}
	d := piDispositionData{}
	if err := decodeInto(data, &d); err != nil || d.Disposition == "" {
		if wantCmd {
			return "", fmt.Errorf("pi %s: response carried no disposition", commandName(cmd))
		}
		return dispositionStarted, nil
	}
	if d.Deduped {
		// The bridge's synthetic answer for a key it already forwarded
		// (pi_bridge_dedupe.go): nothing reached pi on this call.
		if d.Forwarded == dispositionStarted {
			return dispositionDedupedStarted, nil
		}
		return dispositionDeduped, nil
	}
	return d.Disposition, nil
}

// SetSessionModel is set_model — under pi the session IS the model
// holder (one active session per child), so this and SetModel are the
// same call.
func (a *Adapter) SetSessionModel(ctx context.Context, userID, workspaceID, sessionID string, m *session.ModelRef) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if m == nil || (m.ID == "" && m.Provider == "") {
		return nil // no-op per the interface contract
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return err
	}
	return a.setSessionModel(ctx, c, m)
}

func (a *Adapter) setSessionModel(ctx context.Context, c SessionClient, m *session.ModelRef) error {
	provider, modelID, ok := modelRefFromSplit(m)
	if !ok {
		return fmt.Errorf("pi set_model: model ref %q has no provider (need provider/model or provider+id)", m.ID)
	}
	if _, err := call(ctx, c, cmdSetModel(provider, modelID)); err != nil {
		return err
	}
	return nil
}

// SessionModelRef is the DEDICATED model read (design 0077 §2.3): the
// LIVE get_state fold sessionFromState carries (GetSession's source) —
// the live current-model truth. NEVER the sessionfile fold
// (adapter.go:140 — ListSessions' zero-attach source): the dedicated
// arm wants the live truth, and a pi-down read is an ERROR surfacing
// the caller's failure arm, never a silent nil.
func (a *Adapter) SessionModelRef(ctx context.Context, userID, workspaceID, sessionID string) (*session.ModelRef, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	st, err := a.state(ctx, c)
	if err != nil {
		return nil, err
	}
	return sessionFromState(st, workspaceID, st.SessionName).Model, nil
}

// VerifyDelivery is the #987 ambiguity oracle and #1119 promotion
// oracle, answered by scanning the persisted .jsonl — definitive both
// ways and available while pi is down (the file IS the store).
func (a *Adapter) VerifyDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (bool, bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, false, err
	}
	rc, err := a.transport.OpenSessionFile(ctx, userID, workspaceID, sessionID)
	if err != nil {
		if errors.Is(err, agent.ErrSessionNotFound) {
			// A gone session is a definitive absence for delivery
			// purposes (a re-send cannot duplicate onto a session that
			// no longer exists).
			return false, true, nil
		}
		// Unknown state: inconclusive — recheck, never re-send.
		return false, false, err
	}
	defer func() { _ = rc.Close() }()
	return verifyScan(rc, text, entryTimestampFloor(since))
}

// --- History ------------------------------------------------------------

// GetHistory returns the full active-branch transcript (root→leaf).
func (a *Adapter) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return a.historyPage(ctx, c, workspaceID, sessionID, 0)
}

// GetHistoryFromFile is the store-reader's read path (the sessionstate
// authority's MessagePresence / SessionPresenceTail evidence — the F4
// ruling, the 2026-12-19 rev-2 real-LLM verification): the SAME
// transcript GetHistory answers, read from the PERSISTED .jsonl — never
// attach-on-demand. GetHistory's first hop is transport.Session: the
// attach competes with the delivery fleet for the C1 cap slots, and
// under saturation the attach refuses ("pi fleet cap reached") — the
// store reader's evidence read failed, the [Am. 12] health gate closed
// the whole ABI surface, and the truth surface degraded exactly when
// the fleet was hottest (b7 busy-samples.log: the 503 gate flapping
// across the idle window). The file IS the store (scoping §1.4): this
// read never spawns, never attaches, never evicts — it answers from
// bytes on the PVC like CountMessages and VerifyDelivery already do,
// through the same active-branch translation the live path uses
// (file-derived and RPC-derived history agree by construction).
func (a *Adapter) GetHistoryFromFile(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return a.fileTranscript(ctx, userID, workspaceID, sessionID)
}

// GetHistoryPage returns the newest limit messages using the native
// get_entries {since} durable cursor on the steady-state path
// (history.go's replay ring; cold reads take one full fetch).
func (a *Adapter) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return a.historyPage(ctx, c, workspaceID, sessionID, limit)
}

// --- Streaming / Input --------------------------------------------------

// Stream subscribes to the session's event records and translates them
// to contract events. Unknown/malformed records are dropped silently;
// a terminal stream failure surfaces as a final error event before the
// channel closes (the scanner-error posture of the opencode SSE path).
func (a *Adapter) Stream(ctx context.Context, userID, workspaceID, sessionID string) (<-chan session.Event, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	raw, err := c.Events(ctx)
	if err != nil {
		return nil, err
	}
	ch := make(chan session.Event, 32)
	go func() {
		defer close(ch)
		tr := newStreamTranslator()
		for rec := range raw {
			if ctx.Err() != nil {
				return
			}
			if rec.Err != nil {
				e := session.Event{Type: session.EventError, Timestamp: time.Now().UTC(),
					SessionID: sessionID, Error: &session.Error{Code: "stream_error", Message: rec.Err.Error()}}
				select {
				case ch <- e:
				case <-ctx.Done():
				}
				return
			}
			for _, ev := range clientEventsOffRecord(rec.Raw, sessionID, tr) {
				select {
				case ch <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch, nil
}

// ListPending is an AUTHORITATIVE empty: pi has no question/permission
// surface at all (§1.5), which is the "endpoint not implemented"
// contract case — nil error, never an unknown-set signal.
func (a *Adapter) ListPending(ctx context.Context, userID, workspaceID, sessionID string) ([]session.InputRequest, error) {
	_ = sessionID
	return nil, nil
}

// RejectInput is not-supported: pi has no pending-input surface.
func (a *Adapter) RejectInput(ctx context.Context, userID, workspaceID, requestID string) error {
	return ErrInputNotSupported
}

// AnswerQuestion is not-supported: pi has no pending-input surface.
func (a *Adapter) AnswerQuestion(ctx context.Context, userID, workspaceID, requestID string, answers [][]string) error {
	return ErrInputNotSupported
}

// ReplyPermission is not-supported: pi has no pending-input surface.
func (a *Adapter) ReplyPermission(ctx context.Context, userID, workspaceID, requestID, reply, message string) error {
	return ErrInputNotSupported
}

// --- Models -------------------------------------------------------------

// ListAvailableModels is get_available_models over the sessionless
// control surface (models are workspace config, not per-session state;
// the catalog the control child resolves IS the workspace catalog).
func (a *Adapter) ListAvailableModels(ctx context.Context, userID, workspaceID string) ([]session.ModelInfo, error) {
	c, err := a.transport.Control(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	data, err := call(ctx, c, cmdGetAvailableModels())
	if err != nil {
		return nil, err
	}
	res := piModelsData{}
	if err := decodeInto(data, &res); err != nil {
		return nil, fmt.Errorf("pi get_available_models: decode: %w", err)
	}
	out := make([]session.ModelInfo, 0, len(res.Models))
	for _, m := range res.Models {
		out = append(out, modelObjectToInfo(m))
	}
	return out, nil
}

// ContextUsageFromEvent implements agent.Adapter: one raw event record
// in, the live occupancy out. ok=false for records without a usage
// signal or without the injected sessionId (see client_events.go).
func (a *Adapter) ContextUsageFromEvent(eventType string, rawData string) (string, *session.ContextUsage, bool) {
	if eventType != "" && eventType != evMessageUpdate {
		return "", nil, false
	}
	return contextUsageFromRecord([]byte(rawData))
}

// ClientEventsFromEvent implements agent.Adapter: one raw event record
// in, zero or more contract events out. nil for records with no
// client-facing signal (the majority — the type probe runs before any
// payload parse). This path is STATELESS per call: the per-record
// translator mints deterministic ids (pi events carry none), so ids
// correlate across records only by that determinism — the stateful
// Stream path owns real correlation.
func (a *Adapter) ClientEventsFromEvent(eventType string, rawData string) []session.Event {
	if eventType != "" && !knownEventTypes[eventType] {
		return nil
	}
	ev, ok := parseEvent([]byte(rawData))
	if !ok {
		return nil
	}
	tr := newStreamTranslator()
	tr.beginMessage() // deterministic non-empty MessageID on every emitted event
	return clientEvents(ev, "", time.Now().UTC(), tr)
}

// RetryFromEvent implements agent.Adapter: auto_retry_start/end into
// the platform retry shape (UI-shaped, rides the session.status SSE
// path).
func (a *Adapter) RetryFromEvent(eventType string, rawData string) (string, *agent.ClientRetryStatus, bool) {
	if eventType != "" && eventType != evAutoRetryStart && eventType != evAutoRetryEnd {
		return "", nil, false
	}
	return retryFromRecord([]byte(rawData), time.Now().UTC())
}

// SetModel is set_model on the named session (same surface as
// SetSessionModel under the one-active-session-per-child model).
func (a *Adapter) SetModel(ctx context.Context, userID, workspaceID, sessionID string, model session.ModelRef) error {
	return a.SetSessionModel(ctx, userID, workspaceID, sessionID, &model)
}

// --- Capabilities / Credentials -----------------------------------------

// Capabilities advertises the pi-native optional behaviors: steer (the
// steer command), queue (follow_up + the queue_update surface), and
// reasoning (set_thinking_level / thinking_level_changed). Deliberately
// absent: rewind/fork/stash (Rule 12 pass-through posture — pi has
// fork/clone/get_tree, but no platform surface exists until a typed
// shape is validated) and diff (no differ is wired on the API side).
func (a *Adapter) Capabilities() []session.Capability {
	return []session.Capability{session.CapSteer, session.CapQueue, session.CapReasoning}
}

// FormatProviderConfig implements agent.Adapter (delegates to the
// pi AgentRuntime — the credentials seam's single source of truth).
func (a *Adapter) FormatProviderConfig(providers []agent.LLMProviderData) ([]byte, error) {
	return a.runtime.FormatProviderConfig(providers)
}

// ValidateCredentials implements agent.Adapter (delegates to the pi
// AgentRuntime).
func (a *Adapter) ValidateCredentials(rawConfig []byte) (*agent.CredentialCheckResult, error) {
	return a.runtime.ValidateCredentials(rawConfig)
}

// --- Helpers ------------------------------------------------------------

// state issues get_state.
func (a *Adapter) state(ctx context.Context, c SessionClient) (*piStateData, error) {
	data, err := call(ctx, c, cmdGetState())
	if err != nil {
		return nil, err
	}
	st := piStateData{}
	if err := decodeInto(data, &st); err != nil {
		return nil, fmt.Errorf("pi get_state: decode: %w", err)
	}
	return &st, nil
}

// stats issues get_session_stats.
func (a *Adapter) stats(ctx context.Context, c SessionClient) (*piStatsData, error) {
	data, err := call(ctx, c, cmdGetStats())
	if err != nil {
		return nil, err
	}
	st := piStatsData{}
	if err := decodeInto(data, &st); err != nil {
		return nil, fmt.Errorf("pi get_session_stats: decode: %w", err)
	}
	return &st, nil
}

// fileTranscript reads the whole session file and translates the
// active branch (the while-down history/count source).
func (a *Adapter) fileTranscript(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	rc, err := a.transport.OpenSessionFile(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	sum, err := scanSessionFile(rc)
	if err != nil {
		return nil, err
	}
	return sum.transcriptMessages(), nil
}

// sessionFromState maps get_state data to the platform session view.
// isCompacting wins over isStreaming (compaction is the rarer, more
// specific state; both true means mid-compaction recovery).
func sessionFromState(st *piStateData, workspaceID, fallbackTitle string) *session.Session {
	s := &session.Session{ID: st.SessionID, WorkspaceID: workspaceID}
	s.Title = st.SessionName
	if s.Title == "" {
		s.Title = fallbackTitle
	}
	switch {
	case st.IsCompacting:
		s.Status = session.StatusCompacting
	case st.IsStreaming:
		s.Status = session.StatusBusy
	default:
		s.Status = session.StatusIdle
	}
	if st.Model != nil && st.Model.ID != "" {
		s.Model = &session.ModelRef{ID: st.Model.ID, Provider: st.Model.Provider}
	}
	return s
}

// contextUsageFromStats maps get_session_stats' contextUsage (tokens
// null right after compaction) to the contract shape.
func contextUsageFromStats(cu *piContextUsage) *session.ContextUsage {
	if cu == nil || cu.Tokens == nil || *cu.Tokens <= 0 {
		return nil
	}
	u := &session.ContextUsage{Used: *cu.Tokens}
	if cu.ContextWindow != nil {
		u.Window = *cu.ContextWindow
	}
	return u
}

// waitForSettle scans the subscription until agent_settled (the only
// idle transition) or the stream/channel dies. Returns whether settle
// arrived and whether it carried aborted=true.
func waitForSettle(ctx context.Context, events <-chan EventRecord) (settled, aborted bool, err error) {
	for {
		select {
		case <-ctx.Done():
			return false, false, ctx.Err()
		case rec, ok := <-events:
			if !ok {
				return false, false, nil
			}
			if rec.Err != nil {
				return false, false, rec.Err
			}
			ev, ok := parseEvent(rec.Raw)
			if !ok {
				continue
			}
			switch ev.Type {
			case evAgentSettled:
				return true, ev.Aborted, nil
			case evAutoRetryStart:
				// Retry backoff is part of the run: keep waiting
				// (agent_end.willRetry is the same signal class).
			}
		}
	}
}

// newestUserEntryID finds the durable entry id of the just-persisted
// user message via the cursor (best-effort; "" when it cannot be
// found — delivery already succeeded).
func newestUserEntryID(ctx context.Context, c SessionClient, text string) string {
	d, err := fetchEntries(ctx, c, "")
	if err != nil {
		return ""
	}
	for i := len(d.Entries) - 1; i >= 0; i-- {
		e := d.Entries[i]
		if e.Message != nil && e.Message.Role == "user" {
			if text == "" || e.Message.textContent() == text {
				return e.ID
			}
		}
	}
	return ""
}

// handledMessage is the Send return for a disposition=handled prompt
// (an extension consumed it; no assistant run). Honest, non-nil, and
// typed system — never a fabricated assistant response.
func handledMessage() *session.Message {
	m := session.SystemMessage("pi-handled", "prompt handled by a pi extension or input handler", nil)
	return &m
}

// clientEventsOffRecord is Stream's per-record entry: parse, stamp the
// session id, translate.
func clientEventsOffRecord(raw []byte, sessionID string, tr *streamTranslator) []session.Event {
	ev, ok := parseEvent(raw)
	if !ok {
		return nil
	}
	return clientEvents(ev, sessionID, time.Now().UTC(), tr)
}

// sortSessionsByRecency orders newest-first (mtime; zero times last).
func sortSessionsByRecency(s []session.Session) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0; j-- {
			a, b := s[j-1].Time, s[j].Time
			at, bt := time.Time{}, time.Time{}
			if a != nil {
				at = a.StartedAt
			}
			if b != nil {
				bt = b.StartedAt
			}
			if bt.IsZero() {
				break
			}
			if at.IsZero() || bt.After(at) {
				s[j-1], s[j] = s[j], s[j-1]
			} else {
				break
			}
		}
	}
}

// newSessionID mints a pi-charset-safe id (UUID v4, the shape pi
// itself mints by default).
func newSessionID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}
