// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// ask_notify_worker.go — #2152's delivery worker (API-side): the
// at-least-once engine over the asknotify store. Three arms per pass:
//
//   - EXPIRY: ExpireDue terminalizes past-TTL records; the LOUD class
//     (undeliverable — never a silent drop) escalates: a board_events
//     row when the ask's session holds a board claim (the
//     recordBoardWatchdogEvent discipline — deterministic id, ON
//     CONFLICT no-op), the session-alerts row + SSE workspace.alert
//     (the D6 surface), and the ask_outbox health line (wired beside
//     this worker). One escalation per record (the expiry flip is
//     atomic; the run-watchdog's dedup shape). The board-event leg's
//     failure direction is Warned + counted (expvar) — a dropped
//     audit row is never silent, and the record is terminal after
//     the flip so nothing retries it (the review round-1 robustness
//     finding).
//   - WEBHOOK: the owner-configured endpoint (user setting
//     notifyAskWebhookURL) is POSTed one JSON payload per pending
//     record, retried with asknotify's backoff until delivered, acked
//     (HTTP 2xx), or the TTL clock escalates. The URL is guarded at
//     settings-WRITE time AND per pass at delivery time (the review
//     round-1 SSRF finding): an internal destination (loopback /
//     link-local / RFC-1918 / cluster-internal, literal or via
//     hostname resolution) is refused — no HTTP attempt, no ledger
//     booking, a Warn + a counter. The POST's DIAL is pinned to the
//     same ranges (the round-2 rebinding leg): the webhook client's
//     transport resolves through this file and re-checks every
//     address it would dial, so a nameserver answering public to the
//     per-pass guard and internal at dial time (TTL-0 rebinding)
//     never connects — the dial can only reach an address the
//     guard's own rules would admit.
//   - DIGEST: every digest interval, a per-workspace "waiting on you"
//     summary (pending asks + the board's Waiting[] rows) sent via
//     email (provider-configured) and/or the webhook. Strict
//     once-per-state-change: the digest fires only when a record has
//     never been digest-delivered or the waiting shape changed since
//     the last SENT digest — never per snapshot (the zombie
//     re-presentation class the amendment calls out).
//
// Multi-replica: every store mutation is an atomic Lua transition —
// two replicas racing a webhook POST may double-send (at-least-once,
// exactly the amendment's contract) but cannot double-escalate or
// double-book a terminal state.
//
// The worker's seams are narrow interfaces (test-injectable; the
// handlers package owns the mint/ack/resolve call sites — this file
// owns the background delivery only).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// askNotifyInterval is the delivery pass cadence (the sweep rhythm's
// 30s class — bounded work per pass, no sleep-polling: one tick, one
// bounded pass).
const askNotifyInterval = 30 * time.Second

// askNotifyDigestInterval is the digest arm's cadence: the periodic
// summary bound (#2152's digest channel). 10 minutes — the "waiting on
// you" reminder rhythm, an order past the snapshot flight cadence the
// state-change dedup exists to suppress.
const askNotifyDigestInterval = 10 * time.Minute

// askWebhookTimeout bounds one webhook POST.
const askWebhookTimeout = 5 * time.Second

// The worker's "never silent" counters (/debug/vars, the
// presence-watchdog pattern): the loud-expiry board-event leg's
// failure direction (a dropped escalation audit row would otherwise
// vanish — the record is terminal after the expiry flip, so nothing
// retries it) and the SSRF guard's refusal direction (a misaimed
// webhook URL would otherwise read as a silently-dead channel).
var (
	askNotifyEscalationBoardFailures expvar.Int
	askNotifyWebhookRefused          expvar.Int
)

func init() {
	expvar.Publish("asknotify_escalation_board_event_failures_total", &askNotifyEscalationBoardFailures)
	expvar.Publish("asknotify_webhook_refused_total", &askNotifyWebhookRefused)
}

// askWebhookLookup resolves a webhook hostname for the per-pass
// destination check (var so the rebinding posture is pinnable without
// network in tests).
var askWebhookLookup = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// askWebhookDialResolve resolves a hostname at DIAL time for the
// webhook POSTs' transport (var so the DNS-rebinding shape — a
// nameserver that answers the guard's query and the dial's query
// DIFFERENTLY — is pinnable without network in tests).
var askWebhookDialResolve = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// askWebhookDialContext is the webhook POSTs' TCP dial (the round-2
// SSRF residual's enforcement point): the per-pass guard resolves
// the webhook hostname ONCE, but the POST's transport — if left at a
// zero-DialContext client — resolves independently at dial time. An
// authoritative nameserver answering TTL-0 (deterministic, not a
// timing race) PUBLIC to the guard's query and INTERNAL to the
// dial's would land the POST on RFC1918/link-local/loopback from the
// API pod, regaining the round-1 status-code oracle via the delivery
// ledger. This dialer therefore owns the resolution AND re-checks
// every address it would dial against settings.IsInternalIP — the
// identical ranges the write-time and per-pass guards use (one
// source of truth, no drift): any internal answer refuses the dial
// before a connection is made. SNI/Host are preserved (the
// transport's TLS layer binds them to the URL's hostname — only the
// TCP dial is owned here).
func askWebhookDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		if settings.IsInternalIP(ip) {
			return nil, fmt.Errorf("webhook dial to internal address %s refused (SSRF guard: the dial is pinned to the guard's ranges)", host)
		}
		// A public literal destination: dial it directly (it never
		// needed resolution).
		d := net.Dialer{Timeout: askWebhookTimeout}
		return d.DialContext(ctx, network, addr)
	}
	addrs, err := askWebhookDialResolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("webhook dial: resolve %s: %w", host, err)
	}
	var safe []string
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			continue // not an address: never dialed as one
		}
		if settings.IsInternalIP(ip) {
			return nil, fmt.Errorf("hostname %q resolves to a private/internal address (%s) at dial time: SSRF not allowed (DNS rebinding guard)", host, a)
		}
		safe = append(safe, a)
	}
	if len(safe) == 0 {
		return nil, fmt.Errorf("webhook dial: %s resolved to no usable address", host)
	}
	// Dial an address this dialer resolved and validated (never
	// re-resolve through the net package — the rebinding window stays
	// closed at the moment of dial, not just at the moment of check).
	d := net.Dialer{Timeout: askWebhookTimeout}
	return d.DialContext(ctx, network, net.JoinHostPort(safe[0], port))
}

// askWebhookGuardDefault is the per-pass destination check (the
// #2152 review's SSRF finding): the static rules first (scheme,
// internal IP literals, loopback/cluster names — shared with the
// settings-write guard, one source of truth), then hostname
// resolution — a name that ANSWERS on an internal address is
// refused too (a public-at-write-time name can be repointed later;
// the pass-level check is re-read every pass). A DNS failure is not
// a refusal: the POST will fail naturally and book its attempt.
func askWebhookGuardDefault(ctx context.Context, raw string) error {
	if raw == "" {
		return nil // the channel-off state: nothing to guard
	}
	if err := settings.ValidateAskWebhookURL(raw); err != nil {
		return err
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return fmt.Errorf("not a valid URL")
	}
	host := u.Hostname()
	if host == "" || net.ParseIP(host) != nil {
		return nil // literal: the static guard already judged it
	}
	addrs, err := askWebhookLookup(ctx, host)
	if err != nil {
		return nil // unresolvable is not internal — the POST fails loudly on its own
	}
	for _, addr := range addrs {
		if ip := net.ParseIP(addr); ip != nil && settings.IsInternalIP(ip) {
			return fmt.Errorf("hostname %q resolves to a private/internal address (%s): SSRF not allowed", host, addr)
		}
	}
	return nil
}

// askNotifyEscalator is the escalation leg's seam (app-wired: the
// ProxyHandler's SSE alert + session-alerts row). One call per LOUD
// expired record.
type askNotifyEscalator interface {
	PublishAskNotifyEscalation(workspaceID string, rec asknotify.Record)
}

// askNotifyOwnerConfig reads the owner-side channel config: the
// webhook URL (empty = channel off) and the digest-email toggle.
type askNotifyOwnerConfig interface {
	WebhookURL(ctx context.Context, userID string) string
	DigestEmail(ctx context.Context, userID string) bool
}

// askNotifyBoardWaiting renders the workspace's board Waiting[] lines
// for the digest (nil board = no lines).
type askNotifyBoardWaiting interface {
	BoardHealthInWorkspace(ctx context.Context, workspaceID string) (*board.Health, error)
}

// askNotifyEmailer is the digest email seam.
type askNotifyEmailer interface {
	SendAskDigest(ctx context.Context, to, workspaceID string, lines []string) error
}

// askNotifyDB answers the workspace→owner map (the webhook/digest
// config reads key on the workspace's USER).
type askNotifyDB interface {
	ListAllWorkspaceOwners(ctx context.Context) (map[string]string, error)
}

// askNotifyUserDB resolves a user's email (the digest's destination).
type askNotifyUserDB interface {
	GetUser(ctx context.Context, userID string) (*types.User, error)
}

// askNotifyWorker is the loop owner.
type askNotifyWorker struct {
	store   *asknotify.Service
	pool    *pgxpool.Pool
	esc     askNotifyEscalator
	cfg     askNotifyOwnerConfig
	waiting askNotifyBoardWaiting
	emailer askNotifyEmailer
	emailOn bool // provider != noop (app-wired; the digest email leg's precondition)
	owners  askNotifyDB
	userDB  askNotifyUserDB
	// phraseFor resolves a harness session id to its board phrase (the
	// tasks.assignee_session key space); nil = harness ids only.
	phraseFor func(workspaceID, sessionID string) string
	// webhookGuard is the per-pass destination check (the SSRF
	// finding's delivery-time leg — the setting is re-read every
	// pass, so the guard is too); nil-guard at construction → the
	// default (static + resolution). Test-injectable seam (the
	// retry-mechanics pins run against a local server).
	webhookGuard func(ctx context.Context, rawURL string) error
	// webhookDial is the webhook POSTs' TCP dial (both POST sites: the
	// per-record arm and the digest). The dial owns the hostname
	// resolution — a zero-DialContext transport would resolve
	// independently at dial time. nil → askWebhookDialContext; the
	// delivery-mechanics pins inject a permissive stand-in (their
	// local server is a loopback literal).
	webhookDial func(ctx context.Context, network, addr string) (net.Conn, error)
	// webhookClient is the shared webhook client (one Transport for
	// the worker's lifetime — a per-pass Transport would leak idle
	// connections; the dial seam is baked in at construction).
	webhookClient *http.Client
	interval      time.Duration
	digest        time.Duration
	logger        interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}
	// lastDigest throttles the digest arm per worker (the state-change
	// hash in the store dedups per workspace; this bounds the pass
	// frequency).
	lastDigest time.Time
	mu         sync.Mutex
}

// askNotifyWorkerDeps is the app-assembly wiring (all seams optional —
// a nil seam degrades that arm loudly, never panics).
type askNotifyWorkerDeps struct {
	Store   *asknotify.Service
	Pool    *pgxpool.Pool
	Esc     askNotifyEscalator
	Cfg     askNotifyOwnerConfig
	Waiting askNotifyBoardWaiting
	Emailer askNotifyEmailer
	// EmailOn is the app-wired precondition (provider != noop); the
	// digest email leg is inert without it.
	EmailOn   bool
	Owners    askNotifyDB
	UserDB    askNotifyUserDB
	PhraseFor func(workspaceID, sessionID string) string
	// WebhookGuard overrides the per-pass destination check (the
	// delivery-mechanics pins inject a permissive stand-in; the
	// destination policy itself is pinned by the refused-target
	// tests).
	WebhookGuard func(ctx context.Context, rawURL string) error
	// WebhookDial overrides the webhook POSTs' TCP dial (the
	// delivery-mechanics pins inject a permissive stand-in; the
	// dial-time destination policy is pinned by the rebinding test).
	WebhookDial func(ctx context.Context, network, addr string) (net.Conn, error)
	Logger      interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}
}

func newAskNotifyWorker(d askNotifyWorkerDeps) *askNotifyWorker {
	lg := d.Logger
	if lg == nil {
		lg = noopAskNotifyLogger{}
	}
	guard := d.WebhookGuard
	if guard == nil {
		guard = askWebhookGuardDefault
	}
	dial := d.WebhookDial
	if dial == nil {
		dial = askWebhookDialContext
	}
	return &askNotifyWorker{
		store:        d.Store,
		pool:         d.Pool,
		esc:          d.Esc,
		cfg:          d.Cfg,
		waiting:      d.Waiting,
		emailer:      d.Emailer,
		emailOn:      d.EmailOn,
		owners:       d.Owners,
		userDB:       d.UserDB,
		phraseFor:    d.PhraseFor,
		webhookGuard: guard,
		webhookDial:  dial,
		webhookClient: &http.Client{
			Timeout: askWebhookTimeout,
			// One Transport for the worker's lifetime, its dial owned by
			// the seam above (a zero-Transport client would dial through
			// http.DefaultTransport, resolving the hostname without this
			// file's involvement).
			Transport: &http.Transport{
				DialContext:     dial,
				MaxIdleConns:    4,
				IdleConnTimeout: 60 * time.Second,
			},
		},
		interval: askNotifyInterval,
		digest:   askNotifyDigestInterval,
		logger:   lg,
	}
}

// noopAskNotifyLogger keeps a nil Logger inert.
type noopAskNotifyLogger struct{}

func (noopAskNotifyLogger) Warn(string, ...any) {}
func (noopAskNotifyLogger) Info(string, ...any) {}

func (w *askNotifyWorker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.pass(ctx)
		}
	}
}

func (w *askNotifyWorker) pass(ctx context.Context) {
	workspaces, err := w.store.Workspaces(ctx)
	if err != nil {
		w.logger.Warn("asknotify: workspaces scan failed", "error", err.Error())
		return
	}
	if len(workspaces) == 0 {
		return
	}
	var owners map[string]string
	if w.owners != nil {
		owners, err = w.owners.ListAllWorkspaceOwners(ctx)
		if err != nil {
			owners = map[string]string{} // degraded: webhook/digest skip; expiry still escalates
		}
	}
	now := time.Now().UTC()
	for _, ws := range workspaces {
		w.expiryArm(ctx, ws, now)
		w.webhookArm(ctx, ws, owners, now)
	}
	w.digestArm(ctx, workspaces, owners, now)
}

// expiryArm terminalizes past-TTL records and escalates the LOUD class.
func (w *askNotifyWorker) expiryArm(ctx context.Context, workspaceID string, now time.Time) {
	expired, err := w.store.ExpireDue(ctx, workspaceID, now)
	if err != nil {
		w.logger.Warn("asknotify: expiry pass failed", "workspace", workspaceID, "error", err.Error())
		return
	}
	for _, rec := range expired {
		if !rec.Loud {
			continue // delivered+acked: quiet aging (the inbox convention)
		}
		// The board-event leg's outcome rides the escalation log line —
		// the previously-unconditional "loud escalation" Warn now names
		// whether the board row landed (its failure is also
		// independently Warned + counted by
		// warnEscalationBoardEvent: never a silent drop).
		boardErr := w.escalateBoardEvent(ctx, workspaceID, rec.Record)
		boardLeg := "written"
		if boardErr != nil {
			boardLeg = "failed: " + boardErr.Error()
		}
		if w.esc != nil {
			w.esc.PublishAskNotifyEscalation(workspaceID, rec.Record)
		}
		w.logger.Warn("asknotify: ask expired undeliverable (loud escalation)",
			"workspace", workspaceID, "session", rec.SessionID, "ask", rec.ID,
			"kind", rec.Kind, "age", now.Sub(rec.CreatedAt).Round(time.Second).String(),
			"board_event", boardLeg)
	}
}

// escalateBoardEvent writes the board_events audit row when the ask's
// session holds a board claim (the worker-ask case that killed tasks
// during this program): the assignee linkage (tasks.assignee_session
// is the PHRASE; the ask carries the harness id — resolve, then match).
// Deterministic event id keyed on the ask: one row per record per
// expiry (the run-watchdog's FaultMarker discipline).
//
// The #2152 review's robustness finding: this leg previously
// swallowed every failure on bare returns — the board-event surface
// could silently drop while expiryArm logged "loud escalation"
// unconditionally, and nothing retries a terminal record. Every
// failure path now Warns, ticks the
// asknotify_escalation_board_event_failures_total counter, and
// returns the error so the expiry log names the leg's outcome (the
// presence-watchdog's warn+expvar pattern — never a silent drop).
func (w *askNotifyWorker) escalateBoardEvent(ctx context.Context, workspaceID string, rec asknotify.Record) error {
	if w.pool == nil || rec.SessionID == "" {
		return nil // no claim seam wired: nothing to write, not a failure
	}
	// session_index is not reachable here without a cycle; the tasks
	// table's assignee is the phrase — match BOTH id spaces the
	// pending-coupling writes (the phrase and, for legacy rows, the
	// harness id).
	phrase := ""
	if resolver := w.phraseFor; resolver != nil {
		phrase = resolver(workspaceID, rec.SessionID)
	}
	rows, err := w.pool.Query(ctx, `
		SELECT t.id, t.project_id FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.assignee_session = ANY($2)`, workspaceID, []string{rec.SessionID, phrase})
	if err != nil {
		w.warnEscalationBoardEvent(workspaceID, rec, "task lookup", err)
		return fmt.Errorf("board-event escalation: task lookup: %w", err)
	}
	defer rows.Close()
	type task struct{ id, project string }
	var tasks []task
	for rows.Next() {
		var t task
		if err := rows.Scan(&t.id, &t.project); err != nil {
			w.warnEscalationBoardEvent(workspaceID, rec, "task-row scan", err)
			return fmt.Errorf("board-event escalation: task-row scan: %w", err)
		}
		tasks = append(tasks, t)
	}
	// The round-2 residual: pgx v5 surfaces mid-iteration failures
	// ONLY through Err() — a connection dropped mid-results reads as
	// "the loop ended" (zero claimed tasks), which a bare return would
	// treat as "no board row needed" while the expiry log claims
	// board_event=written: the exact silent-drop shape the round-1
	// finding closed, reopened one level deeper (the repo's own
	// convention checks every scan loop — pkg/board/reads.go). Checked
	// BEFORE the zero-tasks early return: an empty-or-partial-but-
	// errored result is a failure, never "no claim".
	if err := rows.Err(); err != nil {
		w.warnEscalationBoardEvent(workspaceID, rec, "task rows", err)
		return fmt.Errorf("board-event escalation: task rows: %w", err)
	}
	if len(tasks) == 0 {
		return nil // the ask's session claims no task: no board row (the SSE/alert leg still fires)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].id < tasks[j].id })
	t := tasks[0]
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		w.warnEscalationBoardEvent(workspaceID, rec, "begin tx", err)
		return fmt.Errorf("board-event escalation: begin tx: %w", err)
	}
	evtID := fmt.Sprintf("asknotify:expire:%s", rec.ID)
	if err := recordBoardWatchdogEvent(ctx, tx, t.project, evtID, "notify_undeliverable", t.id, map[string]any{
		"task_id":    t.id,
		"ask_id":     rec.ID,
		"session_id": rec.SessionID,
		"kind":       rec.Kind,
		"summary":    rec.Summary,
		"age":        time.Since(rec.CreatedAt).Round(time.Second).String(),
		"channels":   channelLedger(rec.Channels),
	}); err != nil {
		_ = tx.Rollback(ctx)
		w.warnEscalationBoardEvent(workspaceID, rec, "insert row", err)
		return fmt.Errorf("board-event escalation: insert row: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		w.warnEscalationBoardEvent(workspaceID, rec, "commit", err)
		return fmt.Errorf("board-event escalation: commit: %w", err)
	}
	return nil
}

// warnEscalationBoardEvent is the board-event leg's failure surface —
// the aggregate-warn + expvar tick (the presence-watchdog pattern):
// the Warn names the record that lost its board row (an operator can
// find the task by ask id), the counter keeps the drop countable on
// /debug/vars.
func (w *askNotifyWorker) warnEscalationBoardEvent(workspaceID string, rec asknotify.Record, leg string, err error) {
	askNotifyEscalationBoardFailures.Add(1)
	w.logger.Warn("asknotify: loud escalation DROPPED its board-event leg (the audit row is never retried — the record is terminal)",
		"workspace", workspaceID, "ask", rec.ID, "session", rec.SessionID, "leg", leg, "error", err.Error())
}

func channelLedger(channels map[string]*asknotify.ChannelState) map[string]any {
	out := map[string]any{}
	for name, ch := range channels {
		if ch == nil {
			continue
		}
		out[name] = map[string]any{
			"attempts":  ch.Attempts,
			"delivered": ch.Delivered,
			"acked":     ch.Acked,
			"lastError": ch.LastError,
		}
	}
	return out
}

// webhookAskPayload is the per-record POST body (the owner-configured
// endpoint contract: one JSON object per ask).
type webhookAskPayload struct {
	Type        string    `json:"type"`
	WorkspaceID string    `json:"workspace_id"`
	SessionID   string    `json:"session_id"`
	AskID       string    `json:"ask_id"`
	Kind        string    `json:"kind"`
	Summary     string    `json:"summary"`
	CreatedAt   time.Time `json:"created_at"`
}

// webhookArm delivers pending records to the workspace owner's
// configured webhook endpoint: at-least-once with backoff, acked by a
// 2xx, bounded by MaxAttempts and the TTL escalation.
func (w *askNotifyWorker) webhookArm(ctx context.Context, workspaceID string, owners map[string]string, now time.Time) {
	owner := owners[workspaceID]
	if owner == "" || w.cfg == nil {
		return
	}
	url := w.cfg.WebhookURL(ctx, owner)
	if url == "" {
		return
	}
	// The per-pass destination guard (the SSRF finding's enforcement
	// point: the setting is re-read every pass, so the guard runs on
	// every pass — a URL that slipped an older write-time check, or a
	// name repointed at the internal network since, is refused HERE).
	// Refusal = no HTTP attempt and no ledger booking (an invalid
	// channel claims no delivery — the TTL clock escalates loudly if
	// the record is otherwise undeliverable) + a Warn + the
	// webhook-refused counter, so a misaimed URL never reads as a
	// silently-dead channel.
	if err := w.webhookGuard(ctx, url); err != nil {
		askNotifyWebhookRefused.Add(1)
		w.logger.Warn("asknotify: webhook refused — internal destination not allowed (SSRF guard)",
			"workspace", workspaceID, "error", err.Error())
		return
	}

	records, err := w.store.ListPending(ctx, workspaceID)
	if err != nil {
		w.logger.Warn("asknotify: webhook list failed", "workspace", workspaceID, "error", err.Error())
		return
	}
	client := w.webhookClient
	for _, rec := range records {
		ch := rec.Channels[asknotify.ChannelWebhook]
		if ch != nil && (ch.Delivered || ch.Acked) {
			continue // at-least-once achieved on this channel
		}
		if ch != nil && ch.Attempts >= asknotify.MaxAttempts {
			continue // bounded retries; the TTL clock escalates
		}
		if ch != nil && !ch.NextAttemptAt.IsZero() && now.Before(ch.NextAttemptAt) {
			continue // backoff window
		}
		w.webhookDeliver(ctx, client, url, workspaceID, rec, now)
	}
}

func (w *askNotifyWorker) webhookDeliver(ctx context.Context, client *http.Client, url, workspaceID string, rec asknotify.Record, now time.Time) {
	attempts := 1
	if ch := rec.Channels[asknotify.ChannelWebhook]; ch != nil {
		attempts = ch.Attempts + 1
	}
	body, err := json.Marshal(webhookAskPayload{
		Type: "ask", WorkspaceID: workspaceID, SessionID: rec.SessionID,
		AskID: rec.ID, Kind: rec.Kind, Summary: rec.Summary, CreatedAt: rec.CreatedAt,
	})
	if err != nil {
		return
	}
	if err := postWebhookJSONBytes(ctx, client, url, body); err != nil {
		_ = w.store.Book(ctx, workspaceID, rec.ID, asknotify.ChannelWebhook, asknotify.AttemptResult{
			Attempts: attempts, LastAttemptAt: now, LastError: err.Error(), NextAttemptAt: now.Add(asknotify.NextBackoff(attempts)),
		})
		return
	}
	// 2xx is the webhook's ack — delivered AND acked in one booking.
	_ = w.store.Book(ctx, workspaceID, rec.ID, asknotify.ChannelWebhook, asknotify.AttemptResult{
		Attempts: attempts, LastAttemptAt: now, Delivered: true, DeliveredAt: now, Acked: true,
	})
}

// postWebhookJSON POSTs one JSON payload; non-2xx is an error (the
// owner's endpoint acked with a failure).
func postWebhookJSON(ctx context.Context, client *http.Client, url string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return postWebhookJSONBytes(ctx, client, url, body)
}

func postWebhookJSONBytes(ctx context.Context, client *http.Client, url string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return errors.New("bad endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// digestArm sends the per-workspace "waiting on you" summary. Strict
// once-per-state-change: fires only when (a) some pending record has
// never been digest-delivered (a NEW ask), or (b) the digest shape —
// pending IDs + board Waiting[] rows — changed since the last SENT
// digest. Never per snapshot.
func (w *askNotifyWorker) digestArm(ctx context.Context, workspaces []string, owners map[string]string, now time.Time) {
	w.mu.Lock()
	due := now.Sub(w.lastDigest) >= w.digest
	w.mu.Unlock()
	if !due {
		return
	}
	for _, ws := range workspaces {
		w.digestWorkspace(ctx, ws, owners, now)
	}
	w.mu.Lock()
	w.lastDigest = now
	w.mu.Unlock()
}

func (w *askNotifyWorker) digestWorkspace(ctx context.Context, workspaceID string, owners map[string]string, now time.Time) {
	records, err := w.store.ListPending(ctx, workspaceID)
	if err != nil {
		// The round-3 residual: every other arm in this file warns its
		// equivalent store failure (the pass scan, the expiry read, the
		// webhook list) — a dead store must not read as a silently-dead
		// digest channel. The pass is skipped this round; the next pass
		// retries.
		w.logger.Warn("asknotify: digest list failed", "workspace", workspaceID, "error", err.Error())
		return
	}
	var undelivered []asknotify.Record
	for _, rec := range records {
		ch := rec.Channels[asknotify.ChannelDigest]
		if ch == nil || !ch.Delivered {
			undelivered = append(undelivered, rec)
		}
	}
	var waitingLines []string
	if w.waiting != nil {
		if h, err := w.waiting.BoardHealthInWorkspace(ctx, workspaceID); err == nil && h != nil {
			for _, wt := range h.Waiting {
				line := fmt.Sprintf("%s (%s) — waiting on %s", wt.ShortID, wt.Title, wt.WaitOn)
				if wt.WaitReason != "" {
					line += ": " + wt.WaitReason
				}
				waitingLines = append(waitingLines, line)
			}
		}
	}
	if len(undelivered) == 0 && len(waitingLines) == 0 {
		return
	}
	// The state-change gate: the ask side carries its own strict-once
	// state (the record's digest-delivered flag — a NEW ask always
	// fires, a failed send retries because the record stays
	// undelivered); the WAITING side dedups on its own shape (new
	// board rows fire, an unchanged board never re-fires — the zombie
	// re-presentation class, never per snapshot). The shape therefore
	// fingerprints ONLY the waiting lines: folding the ask IDs in
	// would make every post-delivery pass compare against a shape that
	// no longer matches (the delivered asks left it) and re-fire
	// forever.
	shape := waitingShape(waitingLines)
	if len(undelivered) == 0 {
		changed, err := w.store.DigestChanged(ctx, workspaceID, shape)
		if err != nil {
			// The state read failed — indistinguishable from "unchanged"
			// to the flow below, but NOT to the operator: warned, never
			// swallowed (a failed read must not read as a settled board).
			w.logger.Warn("asknotify: digest state read failed", "workspace", workspaceID, "error", err.Error())
			return
		}
		if !changed {
			return // unchanged waiting shape: not a failure, just no state change
		}
	}
	owner := owners[workspaceID]
	if owner == "" || w.cfg == nil {
		return
	}
	var lines []string
	for _, rec := range undelivered {
		age := now.Sub(rec.CreatedAt).Round(time.Minute)
		lines = append(lines, fmt.Sprintf("[%s] %s — asked %s ago", rec.Kind, digestSummary(rec), age))
	}
	lines = append(lines, waitingLines...)

	// The digest is a RENDERING of the outbox — every transport that
	// can carry it is attempted; the record's digest channel is booked
	// by the outcome (delivered on any success, the failure observable
	// otherwise). No transport at all ⇒ the pass is a no-op and the
	// channel stays un-attempted (never loud: an unconfigured channel
	// claims no delivery).
	webhookURL := w.cfg.WebhookURL(ctx, owner)
	if webhookURL != "" {
		// The digest's webhook leg rides the same per-pass destination
		// guard (the SSRF finding named both POST sites): refused → the
		// webhook leg is skipped for this digest (the email leg still
		// carries it), no attempt booked against the webhook.
		if err := w.webhookGuard(ctx, webhookURL); err != nil {
			askNotifyWebhookRefused.Add(1)
			w.logger.Warn("asknotify: digest webhook refused — internal destination not allowed (SSRF guard)",
				"workspace", workspaceID, "error", err.Error())
			webhookURL = ""
		}
	}
	emailWanted := w.cfg.DigestEmail(ctx, owner) && w.emailer != nil && w.emailOn
	if webhookURL == "" && !emailWanted {
		return
	}
	var sendErrs []string
	sent := false
	if emailWanted {
		if email := w.userEmail(ctx, owner); email != "" {
			if err := w.emailer.SendAskDigest(ctx, email, workspaceID, lines); err != nil {
				sendErrs = append(sendErrs, "email: "+err.Error())
			} else {
				sent = true
			}
		}
	}
	if webhookURL != "" {
		if err := postWebhookJSON(ctx, w.webhookClient, webhookURL, map[string]any{
			"type":         "ask_digest",
			"workspace_id": workspaceID,
			"asks":         lines,
		}); err != nil {
			sendErrs = append(sendErrs, "webhook: "+err.Error())
		} else {
			sent = true
		}
	}
	if !sent {
		if len(undelivered) > 0 {
			// The attempt is observable (the digest channel's ledger):
			// attempts=1 per state (the digest's retry cadence is the
			// pass clock; a stuck failure reads here and escalates at
			// TTL).
			_ = w.store.Book(ctx, workspaceID, undelivered[0].ID, asknotify.ChannelDigest, asknotify.AttemptResult{
				Attempts: 1, LastAttemptAt: now, LastError: strings.Join(sendErrs, "; "), Delivered: false,
			})
		}
		// The failure is loud REGARDLESS of what rides the digest (the
		// round-2 residual): a waiting-only digest (zero undelivered
		// records — the board's waiting lines are the whole payload)
		// warned nowhere and booked nowhere, so a permanently broken
		// channel retried silently every digest interval. The Warn is
		// hoisted out of the undelivered guard — every send failure is
		// observable, never a silently-dead channel.
		w.logger.Warn("asknotify: digest send failed", "workspace", workspaceID, "errors", strings.Join(sendErrs, "; "))
		return
	}
	for _, rec := range undelivered {
		_ = w.store.Book(ctx, workspaceID, rec.ID, asknotify.ChannelDigest, asknotify.AttemptResult{
			Attempts: 1, LastAttemptAt: now, Delivered: true, DeliveredAt: now, Acked: true,
		})
	}
	if err := w.store.MarkDigestSent(ctx, workspaceID, shape); err != nil {
		// The digest WAS sent; the marker was not recorded. Observable
		// (the next pass may re-fire the digest — at-least-once, the
		// outbox's contract), never silent.
		w.logger.Warn("asknotify: digest state write failed (the digest re-fires next pass)",
			"workspace", workspaceID, "error", err.Error())
	}
}

func digestSummary(rec asknotify.Record) string {
	if rec.Summary != "" {
		return rec.Summary
	}
	return rec.ID
}

// waitingShape fingerprints the board's waiting rows (the digest's
// state-change marker; the ask side's marker is each record's own
// digest-delivered state).
func waitingShape(waiting []string) string {
	var b strings.Builder
	for _, l := range waiting {
		fmt.Fprintf(&b, "w:%s;", l)
	}
	return b.String()
}

func (w *askNotifyWorker) userEmail(ctx context.Context, userID string) string {
	if w.userDB == nil {
		return ""
	}
	u, err := w.userDB.GetUser(ctx, userID)
	if err != nil || u == nil {
		return ""
	}
	return u.Email
}
