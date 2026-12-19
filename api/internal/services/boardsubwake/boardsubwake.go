// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package boardsubwake implements the board-subscription wake outbox
// (design 0076 §7 — the #2152 ask-notification PATTERN reused, the
// package not imported): every matcher-minted board wake lands here
// first, and an at-least-once worker delivers it into the subscriber's
// session over the V1 session-message seam.
//
// Storage layout (per workspace, the asknotify shape):
//
//	boardsubwake:{ws}   HASH — record key "{subscriber}:{eventID}" →
//	                           JSON Record; whole-key TTL bounds
//	                           abandoned workspaces (TTL + slack,
//	                           refreshed on every write).
//	boardsub-flip:{ws}  (NOT this package — the matcher's flip latch
//	                           hash; dash prefix so this store's SCAN
//	                           pattern boardsubwake:* never sees it).
//
// Atomicity: mint, ack, drop, and attempt-booking are Lua scripts —
// minting is single-insert (dedup keyed by {subscriber}:{eventID}
// across ALL statuses: a terminal record blocks re-mint, which is what
// makes "a redelivered event id produces one wake" hold past
// resolution), and multi-replica workers race to atomic transitions,
// so exactly one replica books an attempt, acks, or drops each record.
//
// JSON precision discipline (asknotify's): the mutation scripts
// round-trip records through cjson, whose numbers are doubles —
// createdNs (UnixNano, past 2^53) would silently lose precision, so it
// is stored as a JSON string (the ,string tag). No other numeric
// field rides the record.
package boardsubwake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
)

// Record statuses. Pending is the only mutable state; delivered and
// expired are terminal and immutable — a terminal record blocks
// re-mint (the duplicate-event pin's second belt).
const (
	StatusPending   = "pending"
	StatusDelivered = "delivered"
	StatusExpired   = "expired"
)

// Drop reasons (the terminalized record's classification — the
// observability surfaces read it back).
const (
	DropDeadSubscriber = "dead_subscriber"
	DropTTL            = "ttl"
)

// Tunables (vars for tests).
var (
	// TTL bounds how long a pending wake record lives before expiry.
	// 24h matches the asknotify bound: a wake the worker could not
	// deliver for a day is a dead end — advisory wakes expire LOUDLY
	// (warn + expvar; no email escalation — asks are human-blocking,
	// wakes are advisory: "a lost wake-up is the failure that matters,
	// so verify critical outcomes via board_list", design 0071).
	TTL = 24 * time.Hour

	// KeySlack is added to TTL for the whole-key Redis expiry so the
	// record outlives its logical expiry window (observable on the
	// list surface for diagnosis) instead of vanishing with the key.
	KeySlack = 6 * time.Hour

	// BackoffBase and BackoffCap bound per-record retry backoff:
	// base * 2^(attempt-1), capped. 1m..15m keeps a failing delivery
	// retried ~10 times inside the TTL window without hammering it.
	BackoffBase = time.Minute
	BackoffCap  = 15 * time.Minute

	// MaxAttempts bounds per-record delivery attempts before the
	// worker stops retrying and lets the TTL clock decide (the record
	// stays undelivered; expiry escalates loudly).
	MaxAttempts = 10
)

// ChannelState is the delivery ledger (the asknotify shape): attempt
// count, the backoff schedule, the last error, and the ack. The
// observable the acceptance shape demands — "attempts + ack state
// observable" — is exactly this struct on the record. One channel:
// the V1 session-message POST.
type ChannelState struct {
	Attempts      int       `json:"attempts"`
	Delivered     bool      `json:"delivered,omitempty"`
	DeliveredAt   time.Time `json:"deliveredAt,omitempty"`
	Acked         bool      `json:"acked,omitempty"`
	NextAttemptAt time.Time `json:"nextAttemptAt,omitempty"`
	LastAttemptAt time.Time `json:"lastAttemptAt,omitempty"`
	LastError     string    `json:"lastError,omitempty"`
}

// Record is one pending wake. The matcher mints it with the full
// compose payload (the worker's POST renders from it alone — no board
// reads on the delivery path). CreatedNs is a JSON string on purpose
// (the package doc's precision discipline).
type Record struct {
	// Key is the hash field: "{subscriber}:{eventID}" — carried inside
	// the record so the worker's book/ack/drop calls never re-derive it.
	Key string `json:"key"`

	Subscriber    string `json:"subscriber"`
	EventID       string `json:"eventID"` // the stable event id (the dedup key end to end)
	Event         string `json:"event"`   // the wake-set name (failed, question, gaps, done, completed, …)
	EntityKind    string `json:"entityKind"`
	EntityID      string `json:"entityID"`      // canonical uuid
	EntityShortID string `json:"entityShortID"` // display address (the agent-facing short id)
	From          string `json:"from,omitempty"`
	To            string `json:"to,omitempty"`
	ActorKind     string `json:"actorKind,omitempty"`
	ActorSession  string `json:"actorSession,omitempty"`
	// Detail is the event's rendered detail line (optional): the writer
	// owns the wording, the compose renders it verbatim (the D6
	// session-hung wake's session identity + hang metrics ride it —
	// the subscriber body reads them without a board read).
	Detail      string `json:"detail,omitempty"`
	WorkspaceID string `json:"workspaceID"`
	ProjectID   string `json:"projectID"`
	OwnerUserID string `json:"ownerUserID"` // the adapter's addressing user (the project's owner)

	Status    string    `json:"status"`
	CreatedNs int64     `json:"createdNs,string"`
	CreatedAt time.Time `json:"createdAt"`

	Channel *ChannelState `json:"channel,omitempty"`

	TerminalAt time.Time `json:"terminalAt,omitempty"`
	ExpiredAt  time.Time `json:"expiredAt,omitempty"`
	// Drop is the expiry classification: "dead_subscriber" (the
	// provably-dead 4xx drop) or "ttl" (the age-out). Read back by the
	// observability surfaces.
	Drop string `json:"drop,omitempty"`
}

// Stats is the health-line projection for one workspace.
type Stats struct {
	WorkspaceID string    `json:"workspace_id"`
	Pending     int       `json:"pending"`
	Oldest      time.Time `json:"oldest,omitempty"`
	Delivered   int       `json:"delivered,omitempty"`
	Expired     int       `json:"expired"`
}

var (
	// ErrInvalid is a malformed call: empty ids or a non-pending entry.
	ErrInvalid = errors.New("boardsubwake: invalid record")
)

func key(workspaceID string) string {
	return fmt.Sprintf("boardsubwake:%s", workspaceID)
}

// RecordKey renders the hash field for one (subscriber, event) pair.
func RecordKey(subscriber, eventID string) string {
	return subscriber + ":" + eventID
}

// mintScript atomically mints one wake record. KEYS[1] = the workspace
// hash. ARGV: 1 = record key, 2 = payload, 3 = TTL seconds. Returns 1
// when minted, 0 when ANY record with the same key already exists
// (dedup across ALL statuses — the duplicate-event pin; a terminal
// record still blocks re-mint, which is what makes "a redelivered
// event id produces one wake" hold past delivery).
var mintScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if existing then
  return 0
end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[3]))
return 1
`)

// ackScript terminalizes a pending record as delivered (a 2xx from the
// V1 POST): status flip + the channel's delivered/acked ledger in one
// transition. Terminal and absent records are no-ops (returns 0).
// KEYS[1] = the workspace hash. ARGV: 1 = record key, 2 = now
// (RFC3339Nano), 3 = TTL seconds. Returns 1 when the record
// transitioned.
var ackScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if not existing then
  return 0
end
if not string.find(existing, '"status":"pending"', 1, true) then
  return 0
end
local ok, rec = pcall(cjson.decode, existing)
if not ok or type(rec) ~= 'table' then
  return 0
end
rec['status'] = 'delivered'
rec['terminalAt'] = ARGV[2]
if rec.channel == nil then
  rec.channel = {}
end
rec.channel['delivered'] = true
rec.channel['deliveredAt'] = ARGV[2]
rec.channel['acked'] = true
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[3]))
return 1
`)

// dropScript terminalizes a pending record as expired immediately (the
// dead-subscriber 4xx class — no backoff burn into a void) or at TTL
// (the expiry pass — LOUD, never a silent drop). KEYS[1] = the
// workspace hash. ARGV: 1 = record key, 2 = now (RFC3339Nano),
// 3 = drop reason, 4 = TTL seconds. Returns 1 when the record
// transitioned.
var dropScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if not existing then
  return 0
end
if not string.find(existing, '"status":"pending"', 1, true) then
  return 0
end
local ok, rec = pcall(cjson.decode, existing)
if not ok or type(rec) ~= 'table' then
  return 0
end
rec['status'] = 'expired'
rec['expiredAt'] = ARGV[2]
rec['terminalAt'] = ARGV[2]
rec['drop'] = ARGV[3]
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[4]))
return 1
`)

// bookScript records one attempt outcome atomically (the backoff
// ledger). KEYS[1] = the workspace hash. ARGV: 1 = record key, 2 = the
// AttemptResult delta JSON, 3 = TTL seconds. Booking onto a terminal
// record is a no-op (returns 0) — a delivered/expired record cannot be
// resurrected by a late attempt result.
var bookScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if not existing then
  return 0
end
if not string.find(existing, '"status":"pending"', 1, true) then
  return 0
end
local ok, rec = pcall(cjson.decode, existing)
if not ok or type(rec) ~= 'table' then
  return 0
end
local cur = rec.channel
if rec.channel == nil then
  rec.channel = {}
  cur = rec.channel
end
local ok2, delta = pcall(cjson.decode, ARGV[2])
if not ok2 or type(delta) ~= 'table' then
  return 0
end
for k, v in pairs(delta) do
  cur[k] = v
end
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[3]))
return 1
`)

// Service is the wake outbox store. Borrowed client, lifecycle owned
// by the caller (the asknotify convention).
type Service struct {
	client *redis.Client
}

// New returns the boardsubwake service, or nil when there is no Redis
// client (wakes disabled — the matcher is never wired without it).
func New(client *redis.Client) *Service {
	if client == nil {
		return nil
	}
	return &Service{client: client}
}

func validateRecord(workspaceID string, rec Record) error {
	if workspaceID == "" || rec.Key == "" || rec.Subscriber == "" || rec.EventID == "" {
		return fmt.Errorf("%w: empty workspace, key, subscriber, or event ID", ErrInvalid)
	}
	if rec.Key != RecordKey(rec.Subscriber, rec.EventID) {
		return fmt.Errorf("%w: key %q is not {subscriber}:{eventID}", ErrInvalid, rec.Key)
	}
	if rec.Status != StatusPending {
		return fmt.Errorf("%w: records enter as pending, got %q", ErrInvalid, rec.Status)
	}
	if rec.CreatedAt.IsZero() {
		return fmt.Errorf("%w: zero CreatedAt", ErrInvalid)
	}
	return nil
}

// Mint records one wake. Duplicate emissions (the same
// {subscriber, eventID}, any status) are single-insert no-ops — the
// duplicate-event pin. created reports whether this call minted the
// record.
func (s *Service) Mint(ctx context.Context, workspaceID string, rec Record) (bool, error) {
	if err := validateRecord(workspaceID, rec); err != nil {
		return false, err
	}
	if rec.Channel == nil {
		rec.Channel = &ChannelState{}
	}
	rec.CreatedNs = rec.CreatedAt.UnixNano()
	payload, err := json.Marshal(rec)
	if err != nil {
		return false, fmt.Errorf("boardsubwake: marshal record: %w", err)
	}
	n, err := mintScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		rec.Key, string(payload), int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: mint: %w", err)
	}
	return n == 1, nil
}

// Ack terminalizes a pending record as delivered (the POST's 2xx —
// delivered AND acked in one booking; the V1 POST is the only channel,
// so its 2xx completes the record). Returns done=true when this call
// completed the record.
func (s *Service) Ack(ctx context.Context, workspaceID, recKey string) (bool, error) {
	if workspaceID == "" || recKey == "" {
		return false, fmt.Errorf("%w: empty workspace or record key", ErrInvalid)
	}
	n, err := ackScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		recKey, time.Now().UTC().Format(time.RFC3339Nano),
		int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: ack: %w", err)
	}
	return n == 1, nil
}

// Drop terminalizes a pending record as expired immediately (the
// dead-subscriber class) — no backoff burn into a void. Absent and
// already-terminal records are no-op successes.
func (s *Service) Drop(ctx context.Context, workspaceID, recKey, reason string) (bool, error) {
	if workspaceID == "" || recKey == "" {
		return false, fmt.Errorf("%w: empty workspace or record key", ErrInvalid)
	}
	n, err := dropScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		recKey, time.Now().UTC().Format(time.RFC3339Nano), reason,
		int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: drop: %w", err)
	}
	return n == 1, nil
}

// AttemptResult is one delivery attempt's outcome the worker books.
type AttemptResult struct {
	Attempts      int       `json:"attempts"`
	Delivered     bool      `json:"delivered"`
	DeliveredAt   time.Time `json:"deliveredAt"`
	LastAttemptAt time.Time `json:"lastAttemptAt"`
	LastError     string    `json:"lastError"`
	// NextAttemptAt schedules the retry (the backoff arm); a
	// successful attempt books without it.
	NextAttemptAt time.Time `json:"nextAttemptAt,omitempty"`
}

// Book records one attempt outcome (atomically; no-op on a terminal
// record — a delivered/expired record cannot be resurrected by a late
// attempt result).
func (s *Service) Book(ctx context.Context, workspaceID, recKey string, res AttemptResult) error {
	if workspaceID == "" || recKey == "" {
		return fmt.Errorf("%w: empty workspace or record key", ErrInvalid)
	}
	delta, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("boardsubwake: marshal delta: %w", err)
	}
	if _, err := bookScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		recKey, string(delta), int((TTL + KeySlack).Seconds())).Result(); err != nil {
		return fmt.Errorf("boardsubwake: book: %w", err)
	}
	return nil
}

// NextBackoff returns the retry delay after the given attempt count
// (1-based): base * 2^(attempt-1), capped. Pure — pinned by tests.
func NextBackoff(attempts int) time.Duration {
	if attempts < 1 {
		return BackoffBase
	}
	d := BackoffBase
	for i := 1; i < attempts && d < BackoffCap; i++ {
		d *= 2
	}
	if d > BackoffCap {
		d = BackoffCap
	}
	return d
}

// leaseKey renders the cross-replica attempt lease key for one
// record. The DASH form (boardsubwake-lease:…) stays outside the
// outbox's boardsubwake:* key family — the flip-latch store's
// discipline (a lease key must never surface in the outbox's own
// scans).
func leaseKey(workspaceID, recKey string) string {
	return fmt.Sprintf("boardsubwake-lease:%s:%s", workspaceID, recKey)
}

// ClaimAttempt takes one record's cross-replica attempt lease (SET NX
// EX): true = this caller owns the record's next POST, false = another
// replica's worker holds it (skip this pass — never POST beside it).
// Design §7 sanctions multi-replica double-attempts, but the loser's
// POST would be refused at the session-message admission with the
// synthetic handled envelope while the winner is still mid-forward —
// and the loser maps that to SUCCESS and acks the record delivered,
// so a subsequent failure of the winner's own forward loses the wake
// with a delivered ack (the review-round-1 robustness finding: the
// exact lost-wake class round 0's un-admit leg exists to prevent,
// reached through a different door). The lease closes that door: one
// POSTer per record at a time, process-agnostic. The TTL bounds a
// crashed holder (a live holder releases on every booked outcome —
// a failed attempt's backoff window, not the lease, governs the
// retry).
func (s *Service) ClaimAttempt(ctx context.Context, workspaceID, recKey string, ttl time.Duration) (bool, error) {
	if workspaceID == "" || recKey == "" {
		return false, fmt.Errorf("%w: empty workspace or record key", ErrInvalid)
	}
	ok, err := s.client.SetNX(ctx, leaseKey(workspaceID, recKey), "1", ttl).Result()
	if err != nil {
		return false, fmt.Errorf("boardsubwake: attempt lease: %w", err)
	}
	return ok, nil
}

// ReleaseAttempt drops the attempt lease (best-effort, bounded): the
// attempt's outcome is booked — success is terminal, failure's
// backoff owns the retry — so no holder outlives its attempt.
func (s *Service) ReleaseAttempt(ctx context.Context, workspaceID, recKey string) {
	if workspaceID == "" || recKey == "" {
		return
	}
	_ = s.client.Del(ctx, leaseKey(workspaceID, recKey)).Err()
}

// ExpireDue terminalizes pending records past the TTL and returns
// them (the LOUD class — the worker WARNs and ticks expvar for every
// one; advisory wakes take no email escalation). The status flip is
// atomic — one replica expires each record.
func (s *Service) ExpireDue(ctx context.Context, workspaceID string, now time.Time) ([]Record, error) {
	records, err := s.listWorkspaceAll(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, rec := range records {
		if rec.Status != StatusPending {
			continue
		}
		if now.Sub(rec.CreatedAt) < TTL {
			continue
		}
		if n, err := dropScript.Run(ctx, s.client,
			[]string{key(workspaceID)},
			rec.Key, now.UTC().Format(time.RFC3339Nano), DropTTL,
			int((TTL + KeySlack).Seconds())).Int(); err != nil {
			return nil, fmt.Errorf("boardsubwake: expire: %w", err)
		} else if n == 1 {
			rec.Status = StatusExpired
			rec.ExpiredAt = now.UTC()
			rec.TerminalAt = now.UTC()
			rec.Drop = DropTTL
			out = append(out, rec)
		}
	}
	return out, nil
}

// ListPending returns the workspace's pending records, oldest first.
func (s *Service) ListPending(ctx context.Context, workspaceID string) ([]Record, error) {
	return s.listStatus(ctx, workspaceID, StatusPending)
}

// List returns every record regardless of status (the observability
// surface: attempts + ack state for records inside the key TTL).
func (s *Service) List(ctx context.Context, workspaceID string) ([]Record, error) {
	return s.listWorkspaceAll(ctx, workspaceID)
}

func (s *Service) listStatus(ctx context.Context, workspaceID, status string) ([]Record, error) {
	all, err := s.listWorkspaceAll(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, rec := range all {
		if rec.Status == status {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (s *Service) listWorkspaceAll(ctx context.Context, workspaceID string) ([]Record, error) {
	if workspaceID == "" {
		return nil, fmt.Errorf("%w: empty workspace ID", ErrInvalid)
	}
	all, err := s.client.HGetAll(ctx, key(workspaceID)).Result()
	if err != nil {
		return nil, fmt.Errorf("boardsubwake: list: %w", err)
	}
	out := make([]Record, 0, len(all))
	for _, payload := range all {
		var rec Record
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Key < out[j].Key
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// Workspaces returns every workspace carrying wake records
// (SCAN-based; the delivery worker's perimeter).
func (s *Service) Workspaces(ctx context.Context) ([]string, error) {
	var out []string
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, "boardsubwake:*", 100).Result()
		if err != nil {
			return nil, fmt.Errorf("boardsubwake: workspaces scan: %w", err)
		}
		for _, k := range keys {
			out = append(out, strings.TrimPrefix(k, "boardsubwake:"))
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	sort.Strings(out)
	return out, nil
}

// StatsFor renders the health-line projection for one workspace.
func (s *Service) StatsFor(ctx context.Context, workspaceID string) (Stats, error) {
	records, err := s.listWorkspaceAll(ctx, workspaceID)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{WorkspaceID: workspaceID}
	for _, rec := range records {
		switch rec.Status {
		case StatusPending:
			st.Pending++
			if st.Oldest.IsZero() || rec.CreatedAt.Before(st.Oldest) {
				st.Oldest = rec.CreatedAt
			}
		case StatusDelivered:
			st.Delivered++
		case StatusExpired:
			st.Expired++
		}
	}
	return st, nil
}
