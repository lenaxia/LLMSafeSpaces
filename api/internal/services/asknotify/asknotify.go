// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package asknotify implements the ask-notification outbox (#2152, the
// binding amendment): every surfaced ask mints a DURABLE notification
// record, delivery is at-least-once per channel with retry/backoff and
// observable attempt state, ack clears, resolution clears (the #2155
// inbox-terminalization dependency — a resolved ask never re-notifies),
// and TTL expiry is LOUD (never a silent drop — the #1844 dropped-event
// class; age-based fault detection with one escalation per record is the
// monitoring shape).
//
// Storage layout (per workspace, mirroring the inbox so the two stores
// share construction and lifecycle):
//
//	asknotify:{ws}            HASH — ask ID → JSON Record; whole-key TTL
//	                             bounds abandoned workspaces (TTL +
//	                             slack, refreshed on every write).
//	asknotify-digest:{ws}     STRING — the digest channel's state-change
//	                             hash (last sent shape). Dash prefix on
//	                             purpose: it must NOT match the store
//	                             SCAN's asknotify:* pattern.
//
// Atomicity: mint, resolve, ack, and attempt-booking are Lua scripts —
// duplicate emissions are single-insert (dedup keyed by ask ID across
// ALL statuses: a terminal record blocks re-mint, which is what makes
// "duplicate emissions produce one notification" hold past resolution),
// and multi-replica workers race to atomic transitions, so exactly one
// replica books an attempt, resolves, acks, or expires each record.
//
// JSON precision discipline: the mutation scripts round-trip records
// through cjson, whose numbers are doubles — recordedNs (UnixNano, past
// 2^53) would silently lose precision. It is therefore stored as a JSON
// string (the ,string tag), which round-trips exactly. No other numeric
// field rides the record.
package asknotify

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

// Ask kinds (mirroring the inbox's local enums — the store carries no
// dependency on it, same discipline as the outbox).
const (
	KindQuestion   = "question"
	KindPermission = "permission"
)

// Delivery channels. Browser is the SSE leg (delivered at mint — the
// live ask event; acked when a connected tab renders it); webhook is
// the owner-configured endpoint leg (attempted with retry/backoff by
// the delivery worker); digest is the periodic summary leg (delivered
// when a digest carrying the record was sent successfully).
const (
	ChannelBrowser = "browser"
	ChannelWebhook = "webhook"
	ChannelDigest  = "digest"
)

// Record statuses. Pending is the only mutable state; resolved, acked,
// and expired are terminal and immutable — the inbox's two-exits
// discipline extended to the outbox.
const (
	StatusPending  = "pending"
	StatusAcked    = "acked"
	StatusResolved = "resolved"
	StatusExpired  = "expired"
)

// Tunables (vars for tests).
var (
	// TTL bounds how long a pending notification record lives before
	// expiry. 24h matches the inbox bound: an ask the user ignored for
	// a day is a dead end the transcript already closed — but unlike
	// the inbox's quiet age-out, an expiry without proof the human was
	// reached escalates LOUDLY (board event + health line).
	TTL = 24 * time.Hour

	// KeySlack is added to TTL for the whole-key Redis expiry so the
	// record outlives its logical expiry window (observable on the
	// list/health surfaces for diagnosis) instead of vanishing with
	// the key.
	KeySlack = 6 * time.Hour

	// BackoffBase and BackoffCap bound per-channel retry backoff:
	// base * 2^(attempt-1), capped. 1m..15m keeps a failing webhook
	// retried ~10 times inside the TTL window without hammering it.
	BackoffBase = time.Minute
	BackoffCap  = 15 * time.Minute

	// MaxAttempts bounds per-channel delivery attempts before the
	// worker stops retrying and lets the TTL clock decide (the record
	// stays undelivered; expiry escalates loudly).
	MaxAttempts = 10
)

// ChannelState is one channel's delivery ledger: attempt count, the
// backoff schedule, the last error, and the ack. The observable the
// acceptance shape demands — "attempts + ack state observable" — is
// exactly this struct on the record.
type ChannelState struct {
	Attempts      int       `json:"attempts"`
	Delivered     bool      `json:"delivered,omitempty"`
	DeliveredAt   time.Time `json:"deliveredAt,omitempty"`
	Acked         bool      `json:"acked,omitempty"`
	NextAttemptAt time.Time `json:"nextAttemptAt,omitempty"`
	LastAttemptAt time.Time `json:"lastAttemptAt,omitempty"`
	LastError     string    `json:"lastError,omitempty"`
}

// Record is one ask-notification entry. recordedNs is a JSON string on
// purpose (the package doc's precision discipline — cjson round-trips
// strings exactly, numbers only to double precision).
type Record struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionID"`
	Kind      string    `json:"kind"`
	Summary   string    `json:"summary,omitempty"`
	Status    string    `json:"status"`
	CreatedNs int64     `json:"recordedNs,string"`
	CreatedAt time.Time `json:"recordedAt"`

	ResolvedAt time.Time `json:"resolvedAt,omitempty"`
	ExpiredAt  time.Time `json:"expiredAt,omitempty"`
	// Escalated marks the loud-expiry write (one per record — the
	// run-watchdog's dedup discipline): the expiry pass sets it with
	// the status flip so a replayed pass cannot double-escalate.
	Escalated bool `json:"escalated,omitempty"`
	// Loud is the expiry classification: some channel never delivered
	// or the browser leg was never acked — the notification never
	// provably reached a human (never a silent drop). Set with the
	// expired flip; the quiet arm (all delivered + browser acked) ages
	// out like the inbox's bound.
	Loud     bool                     `json:"loud,omitempty"`
	Channels map[string]*ChannelState `json:"channels"`
}

// Stats is the health-line projection for one workspace: what is
// pending, how old, and how many loud expirations sit in the retention
// window (the escalated rows the line names).
type Stats struct {
	WorkspaceID string    `json:"workspace_id"`
	Pending     int       `json:"pending"`
	Oldest      time.Time `json:"oldest,omitempty"`
	Acked       int       `json:"acked,omitempty"`
	Expired     int       `json:"expired"`
	LoudExpired int       `json:"loud_expired"`
}

var (
	// ErrInvalid is a malformed call: empty IDs or a status outside the
	// pending entry contract.
	ErrInvalid = errors.New("asknotify: invalid record")
)

func key(workspaceID string) string {
	return fmt.Sprintf("asknotify:%s", workspaceID)
}

func digestKey(workspaceID string) string {
	return fmt.Sprintf("asknotify-digest:%s", workspaceID)
}

// mintScript atomically mints one notification record. KEYS[1] = the
// workspace hash. ARGV: 1 = ask ID, 2 = payload, 3 = TTL seconds.
// Returns 1 when minted, 0 when ANY record with the same ask ID
// already exists (dedup keyed by ask ID across all statuses — the
// duplicate-emission pin; a terminal record still blocks re-mint,
// which is what makes "resolved never re-notifies" hold).
var mintScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if existing then
  return 0
end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[3]))
return 1
`)

// terminalScript atomically terminalizes a pending record in place:
// sets the status and the named timestamp field (resolvedAt or
// expiredAt). Terminal and absent records are no-ops. KEYS[1] = the
// workspace hash. ARGV: 1 = ask ID, 2 = now (RFC3339Nano), 3 = status,
// 4 = timestamp field name, 5 = TTL seconds. Returns 1 when the record
// transitioned, 0 otherwise.
var terminalScript = redis.NewScript(`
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
rec['status'] = ARGV[3]
rec[ARGV[4]] = ARGV[2]
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[5]))
return 1
`)

// ackScript marks one channel acked and flips the record to acked when
// EVERY channel carries an ack (the browser tab confirmed the render;
// a webhook's 2xx; a digest's successful send). KEYS[1] = the
// workspace hash. ARGV: 1 = ask ID, 2 = channel, 3 = acked status,
// 4 = TTL seconds. Returns 1 when the record became fully acked, 0
// otherwise (including: no-op on a terminal record).
var ackScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], ARGV[1])
if not existing then
  return 0
end
if not string.find(existing, '"status":"pending"', 1, true) then
  return 0
end
local ok, rec = pcall(cjson.decode, existing)
if not ok or type(rec) ~= 'table' or type(rec.channels) ~= 'table' then
  return 0
end
local ch = rec.channels[ARGV[2]]
if ch == nil then
  ch = {}
  rec.channels[ARGV[2]] = ch
end
ch['acked'] = true
local all = true
for _, v in pairs(rec.channels) do
  if not v.acked then
    all = false
    break
  end
end
local patched = cjson.encode(rec)
if all then
  patched = string.gsub(patched, '"status":"pending"', '"status":"' .. ARGV[3] .. '"', 1)
end
redis.call('HSET', KEYS[1], ARGV[1], patched)
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[4]))
if all then return 1 end
return 0
`)

// bookScript records one channel attempt outcome atomically. KEYS[1] =
// the workspace hash. ARGV: 1 = ask ID, 2 = channel, 3 = JSON delta
// (the AttemptResult fields), 4 = TTL seconds. The channel entry is
// created when absent (the worker seeds lazily — a webhook configured
// after mint gets its ledger on first attempt). Booking onto a
// terminal record is a no-op (returns 0) — a resolved ask cannot be
// resurrected by a late delivery result.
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
if rec.channels == nil then
  rec.channels = {}
end
local ok2, delta = pcall(cjson.decode, ARGV[3])
if not ok2 or type(delta) ~= 'table' then
  return 0
end
local cur = rec.channels[ARGV[2]]
if cur == nil then
  cur = {}
  rec.channels[ARGV[2]] = cur
end
for k, v in pairs(delta) do
  cur[k] = v
end
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[4]))
return 1
`)

// expireScript atomically terminalizes a pending record as expired,
// carrying the loud classification onto the persisted record (the
// health line and escalation surfaces read it back). KEYS[1] = the
// workspace hash. ARGV: 1 = ask ID, 2 = now (RFC3339Nano), 3 = loud
// ("1"/"0"), 4 = TTL seconds. Returns 1 when the record transitioned.
var expireScript = redis.NewScript(`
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
if ARGV[3] == '1' then
  rec['loud'] = true
  rec['escalated'] = true
end
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode(rec))
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[4]))
return 1
`)

// Service is the ask-notification store. Borrowed client, lifecycle
// owned by the caller (the inbox/outbox construction).
type Service struct {
	client *redis.Client
}

// New returns the asknotify service, or nil when there is no Redis
// client (notifications disabled — the inbox's convention).
func New(client *redis.Client) *Service {
	if client == nil {
		return nil
	}
	return &Service{client: client}
}

func validateRecord(workspaceID string, rec Record) error {
	if workspaceID == "" || rec.ID == "" || rec.SessionID == "" {
		return fmt.Errorf("%w: empty workspace, ask, or session ID", ErrInvalid)
	}
	if rec.Status != StatusPending {
		return fmt.Errorf("%w: records enter as pending, got %q", ErrInvalid, rec.Status)
	}
	if rec.CreatedAt.IsZero() {
		return fmt.Errorf("%w: zero CreatedAt", ErrInvalid)
	}
	return nil
}

// Mint records one ask notification. Duplicate emissions (the same ask
// ID, any status) are single-insert no-ops — the dedup pin. created
// reports whether this call minted the record.
func (s *Service) Mint(ctx context.Context, workspaceID string, rec Record) (bool, error) {
	if err := validateRecord(workspaceID, rec); err != nil {
		return false, err
	}
	if rec.Channels == nil {
		rec.Channels = map[string]*ChannelState{}
	}
	// The browser channel's delivery IS the mint: the live-ask SSE
	// event (usageBridge.InputRequested) or the whileAway re-present
	// (emitInboxOnlyRecords) publishes at the same call site that
	// mints — delivered is seeded true, the ack is the tab's confirm.
	if _, ok := rec.Channels[ChannelBrowser]; !ok {
		rec.Channels[ChannelBrowser] = &ChannelState{Delivered: true, DeliveredAt: rec.CreatedAt}
	}
	rec.CreatedNs = rec.CreatedAt.UnixNano()
	payload, err := json.Marshal(rec)
	if err != nil {
		return false, fmt.Errorf("asknotify: marshal record: %w", err)
	}
	n, err := mintScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		rec.ID, string(payload), int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("asknotify: mint: %w", err)
	}
	return n == 1, nil
}

// Resolve terminalizes a pending record (the ask was answered,
// dismissed, or died): the record never re-notifies. Absent and
// already-terminal records are no-op successes — resolution events are
// droppable and duplicated, never authoritative re-opens.
func (s *Service) Resolve(ctx context.Context, workspaceID, askID string) (bool, error) {
	return s.terminalize(ctx, workspaceID, askID, StatusResolved, "resolvedAt")
}

func (s *Service) terminalize(ctx context.Context, workspaceID, askID, status, tsField string) (bool, error) {
	if workspaceID == "" || askID == "" {
		return false, fmt.Errorf("%w: empty workspace or ask ID", ErrInvalid)
	}
	n, err := terminalScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		askID, time.Now().UTC().Format(time.RFC3339Nano), status, tsField,
		int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("asknotify: terminalize: %w", err)
	}
	return n == 1, nil
}

// Ack marks one channel acked. When every channel carries an ack the
// record terminalizes as acked (cleared — the delivery guarantee is
// met). Returns done=true when this ack completed the record.
func (s *Service) Ack(ctx context.Context, workspaceID, askID, channel string) (bool, error) {
	if workspaceID == "" || askID == "" || channel == "" {
		return false, fmt.Errorf("%w: empty workspace, ask, or channel", ErrInvalid)
	}
	n, err := ackScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		askID, channel, StatusAcked, int((TTL + KeySlack).Seconds())).Int()
	if err != nil {
		return false, fmt.Errorf("asknotify: ack: %w", err)
	}
	return n == 1, nil
}

// AttemptResult is one channel-attempt outcome the worker books.
type AttemptResult struct {
	Attempts      int       `json:"attempts"`
	Delivered     bool      `json:"delivered"`
	DeliveredAt   time.Time `json:"deliveredAt"`
	NextAttemptAt time.Time `json:"nextAttemptAt"`
	LastAttemptAt time.Time `json:"lastAttemptAt"`
	LastError     string    `json:"lastError"`
	Acked         bool      `json:"acked"`
}

// Book records one channel attempt outcome (atomically; no-op on a
// terminal record — a resolved ask cannot be resurrected by a late
// delivery result).
func (s *Service) Book(ctx context.Context, workspaceID, askID, channel string, res AttemptResult) error {
	if workspaceID == "" || askID == "" || channel == "" {
		return fmt.Errorf("%w: empty workspace, ask, or channel", ErrInvalid)
	}
	delta, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("asknotify: marshal delta: %w", err)
	}
	if _, err := bookScript.Run(ctx, s.client,
		[]string{key(workspaceID)},
		askID, channel, string(delta), int((TTL + KeySlack).Seconds())).Result(); err != nil {
		return fmt.Errorf("asknotify: book: %w", err)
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

// ExpiredRecord is one TTL expiry with its loud classification.
type ExpiredRecord struct {
	Record
	Loud bool
}

// ExpireDue terminalizes pending records past the TTL and returns
// them. Loud=true when the notification never provably reached a
// human: a channel that was ATTEMPTED and never delivered (tried and
// failed — #1844's dropped-event class), or the browser leg was never
// acked (no connected tab ever confirmed the render). Channels never
// attempted (a transport never configured) claim no delivery and do
// not count — only promises broken are loud. All-delivered +
// browser-acked records age out quietly (the inbox convention). The
// status flip is atomic — one replica escalates per record.
func (s *Service) ExpireDue(ctx context.Context, workspaceID string, now time.Time) ([]ExpiredRecord, error) {
	records, err := s.listWorkspaceAll(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var out []ExpiredRecord
	for _, rec := range records {
		if rec.Status != StatusPending {
			continue
		}
		if now.Sub(rec.CreatedAt) < TTL {
			continue
		}
		loud := false
		for _, ch := range rec.Channels {
			if ch != nil && ch.Attempts > 0 && !ch.Delivered {
				loud = true
			}
		}
		if br := rec.Channels[ChannelBrowser]; br == nil || !br.Acked {
			loud = true
		}
		loudFlag := "0"
		if loud {
			loudFlag = "1"
		}
		if n, err := expireScript.Run(ctx, s.client,
			[]string{key(workspaceID)},
			rec.ID, now.UTC().Format(time.RFC3339Nano), loudFlag,
			int((TTL + KeySlack).Seconds())).Int(); err != nil {
			return nil, fmt.Errorf("asknotify: expire: %w", err)
		} else if n == 1 {
			rec.Status = StatusExpired
			rec.ExpiredAt = now.UTC()
			rec.Loud = loud
			rec.Escalated = loud
			out = append(out, ExpiredRecord{Record: rec, Loud: loud})
		}
	}
	return out, nil
}

// ListPending returns the workspace's non-terminal records, oldest
// first (the digest's ask section and the REST observability surface).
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
		return nil, fmt.Errorf("asknotify: list: %w", err)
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
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// Workspaces returns every workspace carrying notification records
// (SCAN-based; the delivery worker's perimeter).
func (s *Service) Workspaces(ctx context.Context) ([]string, error) {
	var out []string
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, "asknotify:*", 100).Result()
		if err != nil {
			return nil, fmt.Errorf("asknotify: workspaces scan: %w", err)
		}
		for _, k := range keys {
			out = append(out, strings.TrimPrefix(k, "asknotify:"))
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
		case StatusAcked:
			st.Acked++
		case StatusExpired:
			st.Expired++
			if rec.Loud {
				st.LoudExpired++
			}
		}
	}
	return st, nil
}

// DigestChanged reports whether the digest channel's state-change hash
// differs from the last SENT digest (strict once-per-state-change: the
// digest fires on new asks or a changed board-waiting shape, never per
// snapshot). best=false (missing key) means "never sent".
func (s *Service) DigestChanged(ctx context.Context, workspaceID, shape string) (bool, error) {
	last, err := s.client.Get(ctx, digestKey(workspaceID)).Result()
	if err == redis.Nil {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("asknotify: digest state read: %w", err)
	}
	return last != shape, nil
}

// MarkDigestSent records the sent digest's shape (the state-change
// hash for the next DigestChanged consult).
func (s *Service) MarkDigestSent(ctx context.Context, workspaceID, shape string) error {
	if err := s.client.Set(ctx, digestKey(workspaceID), shape, TTL+KeySlack).Err(); err != nil {
		return fmt.Errorf("asknotify: digest state write: %w", err)
	}
	return nil
}
