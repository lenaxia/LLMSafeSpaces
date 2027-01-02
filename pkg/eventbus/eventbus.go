// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package eventbus — the workspace event bus (design 0072): one Redis
// Stream per workspace, many independent consumer groups.
//
// The bus is a FORMALIZATION of the frame stream, not a replacement:
// the sessionstate authority remains the event source; the producer
// maps its derived events onto a topic vocabulary and appends them to
// the workspace's stream; every consumer (notifier, lease nudge, and
// later audit / SSE) subscribes with its OWN consumer group and reads
// independently — Redis Streams groups give ack/pending/redelivery
// (at-least-once) and last-delivered resume (replay) per group, which
// is exactly the outbox machinery the point-to-point delivery layer
// hand-rolled in subscriptions v1 (design 0071 §4.5), now free.
//
// Topic vocabulary — a CONVENTION, not an enum (design 0072 §2): the
// named shapes below are the launch set; new topics join by
// agreement between one producer and its consumers, never by editing
// this package's switch statements. Topics are dot-separated segments:
//
//	session.{id}.idle            a session's turn settled idle
//	session.{id}.error           a session's turn ended in error
//	task.{id}.stage_changed      a board task changed stage
//	task.{id}.stamped            the assignee stamp landed (spawn|backfill)
//	board.{project_id}.event     one committed board_events row (SSE join)
//	lease.{task_id}.nudged       the nudge ladder sent its sentinel
//	lease.{task_id}.wedge_verdict the ladder ruled a claim wedged
//	lease.{task_id}.renewed      a ladder rung answered alive (S4:
//	                             the observation plane's renewal
//	                             decisions, source-tagged)
//	lease.{task_id}.reclaimed    the ladder reclaimed a lapsed claim
//	                             (S4: the lapse verdicts and reclaims
//	                             the 2026-10-30 incident had to
//	                             reconstruct by forensics)
//
// Subscriptions are topic PATTERNS with `*` (any ONE segment) and a
// trailing `**` (one or more remaining segments): "session.*.idle"
// matches every session's idle; "*" alone matches nothing (use an
// empty pattern list — the ConsumeOptions default — to take all
// topics).
//
// The delivery edge stays SessionSend (design 0072 §1): the bus routes
// to CONSUMERS, and a consumer that must wake a session translates
// into the session-message machinery itself — the harness-specific
// edge the bus deliberately does not abstract.
package eventbus

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StreamKey is the per-workspace stream: one key, one totally ordered
// log, every consumer group reading its own cursor off it. Scoped by
// workspace so a pod (or the API) can only ever append to and read
// its own workspace's events.
func StreamKey(workspaceID string) string {
	return "workspace:" + workspaceID + ":events"
}

// Event field names. The topic and publish time ride every entry; a
// topic's consumers own the rest of the schema (the convention above).
const (
	FieldTopic = "topic"
	FieldAt    = "at"
)

// Settle kinds — the suffix of the session settle topics.
const (
	SettleIdle  = "idle"
	SettleError = "error"
)

// Event is one bus message: a topic, a publish time, and a flat
// string payload (Redis stream entries are field/value strings;
// structured values serialize as JSON by convention).
type Event struct {
	Topic   string
	At      time.Time
	Payload map[string]string
}

// Validate refuses an unpublishable event at the seam instead of
// round-tripping Redis for the error: empty topic, or a payload
// colliding with the reserved field names.
func (e Event) Validate() error {
	if strings.TrimSpace(e.Topic) == "" {
		return fmt.Errorf("eventbus: event has no topic")
	}
	if strings.ContainsAny(e.Topic, " \t\n\r") {
		return fmt.Errorf("eventbus: topic %q contains whitespace", e.Topic)
	}
	for k := range e.Payload {
		if k == FieldTopic || k == FieldAt {
			return fmt.Errorf("eventbus: payload field %q is reserved", k)
		}
	}
	return nil
}

// ---- Topic builders (the launch vocabulary) ----

// SessionSettleTopic is session.{id}.idle | session.{id}.error — one
// per derived busy→settle edge (the #1574 derived-busy definition the
// notifier folds; kind is SettleIdle or SettleError).
func SessionSettleTopic(sessionID, kind string) string {
	return "session." + sessionID + "." + kind
}

// TaskStageTopic is task.{id}.stage_changed.
func TaskStageTopic(taskID string) string {
	return "task." + taskID + ".stage_changed"
}

// TaskStampedTopic is task.{id}.stamped — the assignee stamp landing
// on the board row (design 0072 S6: the stamp is an event class of
// its own; it writes no board_events row, so the bus entry IS its
// only event surface).
func TaskStampedTopic(taskID string) string {
	return "task." + taskID + ".stamped"
}

// BoardEventTopic is board.{project_id}.event — the SSE-join carrier:
// one entry per COMMITTED board_events row (design 0072 §9.2), with
// the row and its scope (owner + workspace, resolved at publish) in
// the payload so the SSE consumer fans out with no per-delivery
// project lookup (the retired leg of S6).
func BoardEventTopic(projectID string) string {
	return "board." + projectID + ".event"
}

// GroupSSEPrefix is the API-side SSE consumer group's prefix (design
// 0072 §9.2). The group name is PER-REPLICA (sse-<hostname>): every
// API replica's group receives every entry, so each replica's
// in-process broker is fed from the join — per-project order follows
// stream order within each group (the v1 single-drainer parity), and
// a subscriber on ANY replica sees the event, not just the
// writer-replica's (strictly better than the point-to-point leg it
// retires). Groups are destroyed on graceful shutdown; a crashed
// replica's leftover group is exactly the stalled-group shape S3's
// detector flags.
const GroupSSEPrefix = "sse"

// LeaseNudgeTopic is lease.{task_id}.nudged — payload: task (the
// board task's raw id), task_short_id, nudge_id, assignee (the
// session the sentinel addresses).
func LeaseNudgeTopic(taskID string) string {
	return "lease." + taskID + ".nudged"
}

// LeaseWedgeTopic is lease.{task_id}.wedge_verdict.
func LeaseWedgeTopic(taskID string) string {
	return "lease." + taskID + ".wedge_verdict"
}

// LeaseRenewedTopic is lease.{task_id}.renewed — payload: task (the
// board task's raw id), task_short_id, assignee, source
// (heartbeat_response | movement | post_nudge_reaction | busy_gate —
// WHICH rung of the ladder answered alive; design 0072 S4).
func LeaseRenewedTopic(taskID string) string {
	return "lease." + taskID + ".renewed"
}

// LeaseReclaimedTopic is lease.{task_id}.reclaimed — payload: task,
// task_short_id, assignee ("" when none was recorded), reason
// (lease_lapse | dead_evidence | nudge_delivery_failed |
// lapse_no_assignee | persona_lapse | persona_config_cleared),
// failure_count. Design 0072 S4.
func LeaseReclaimedTopic(taskID string) string {
	return "lease." + taskID + ".reclaimed"
}

// LeaseDeferredTopic is lease.{task_id}.deferred (#2420 class 2, the
// #2043/#2128 renewal plane's S4 vocabulary) — payload: task,
// task_short_id, assignee, reason (renewal_write_exhausted |
// consult_degraded — WHY the decision was held), source (the rung
// that DECIDED the renewal — the decision was sound, the plane was
// not). Design 0072 S4 + design 0080 §1.2.
func LeaseDeferredTopic(taskID string) string {
	return "lease." + taskID + ".deferred"
}

// ---- Lease payload builders (design 0072 S4) ----
//
// The payload contract for the lease family, as constructors — the
// API's publisher and agentd's consumer/tests share them, so the
// producer↔consumer agreement is code, not copy-paste (the sentinel
// BODY cannot cross the api/agentd split — pkg/board drags pgx — but
// the payload maps can; this is the byte-parity test's backstop).

// QuietWakeReason is the quiet-threshold wake's arm attribution as it
// crosses the nudged payload's "reason" key — the literal of
// board.NudgeReasonQuietWake (pkg/eventbus cannot import pkg/board:
// pgx). The API's nudger passes board.NudgePayload.Reason through
// LeaseNudgePayload; the agentd consumer keys its directive prose on
// this value (quiet_wake → the CONTINUE prose, everything else → the
// heartbeat RESPOND-first default). The test suites on BOTH sides pin
// the two literals equal, so a pkg/board drift cannot silently
// re-route the quiet wake onto the heartbeat arm.
const QuietWakeReason = "quiet_wake"

// LeaseNudgePayload builds the nudged event's payload. reason carries
// the ladder arm that armed the nudge (board.NudgePayload.Reason — ""
// = the ordinary quietness rung, "quiet_wake" = the quiet-threshold
// wake): the pod-side consumer keys its directive prose on it, so the
// arm attribution must survive the api→agentd hop (the v1 direct-send
// fallback carries the reason in its composed body; the bus leg would
// otherwise render the heartbeat prose for EVERY arm — the
// quiet-wake-says-heartbeat drift the payload parity exists to prevent).
func LeaseNudgePayload(task, taskShortID, nudgeID, assignee, reason string) map[string]string {
	return map[string]string{
		"task": task, "task_short_id": taskShortID, "nudge_id": nudgeID, "assignee": assignee, "reason": reason,
	}
}

// LeaseRenewPayload builds the renewed event's payload (source: which
// ladder rung answered alive — heartbeat_response | movement |
// post_nudge_reaction | busy_gate).
func LeaseRenewPayload(task, taskShortID, assignee, source string) map[string]string {
	return map[string]string{
		"task": task, "task_short_id": taskShortID, "assignee": assignee, "source": source,
	}
}

// LeaseWedgePayload builds the wedge_verdict event's payload
// (evidence: the machine verdict's summary — why this is a verdict,
// not a guess).
func LeaseWedgePayload(task, taskShortID, assignee, nudgeID, evidence string) map[string]string {
	return map[string]string{
		"task": task, "task_short_id": taskShortID, "assignee": assignee,
		"nudge_id": nudgeID, "verdict": "wedged", "evidence": evidence,
	}
}

// LeaseReclaimPayload builds the reclaimed event's payload.
func LeaseReclaimPayload(task, taskShortID, assignee, reason string, failureCount int32) map[string]string {
	return map[string]string{
		"task": task, "task_short_id": taskShortID, "assignee": assignee,
		"reason": reason, "failure_count": strconv.FormatInt(int64(failureCount), 10),
	}
}

// LeaseDeferredPayload builds the deferred event's payload (#2420
// class 2): reason names WHY the decision was held (the transport
// plane's failure, never a verdict), source names the rung that
// decided it.
func LeaseDeferredPayload(task, taskShortID, assignee, reason, source string) map[string]string {
	return map[string]string{
		"task": task, "task_short_id": taskShortID, "assignee": assignee,
		"reason": reason, "source": source,
	}
}

// ParseSessionSettle extracts (session id, settle kind) from a
// session.{id}.{kind} topic. ok is false for any other shape.
func ParseSessionSettle(topic string) (sessionID, kind string, ok bool) {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 || parts[0] != "session" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// ParseLease extracts (task id, arm) from a lease.{task_id}.{arm}
// topic. ok is false for any other shape.
func ParseLease(topic string) (taskID, arm string, ok bool) {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 || parts[0] != "lease" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// ParseTask extracts (task id, arm) from a task.{id}.{arm} topic —
// the twin of ParseLease for the board-plane family
// (stage_changed | stamped). ok is false for any other shape.
func ParseTask(topic string) (taskID, arm string, ok bool) {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 || parts[0] != "task" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// ParseBoardEvent extracts the project id from a
// board.{project_id}.event topic. ok is false for any other shape.
func ParseBoardEvent(topic string) (projectID string, ok bool) {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 || parts[0] != "board" || parts[1] == "" || parts[2] != "event" {
		return "", false
	}
	return parts[1], true
}

// ---- Board payload builders (design 0072 S6) ----
//
// The same constructor discipline as the lease family: the API's
// publisher, the API's own SSE consumer, and every future subscriber
// (subscribe_events, the audit plane) share the payload contract as
// code.

// Board event payload field names (flat strings — the row's JSON
// blobs ride as JSON-by-convention string fields).
const (
	FieldBoardEventID    = "id"
	FieldBoardItemKind   = "item_kind"
	FieldBoardItemID     = "item_id"
	FieldBoardAction     = "action"
	FieldBoardActor      = "actor"
	FieldBoardPayload    = "payload"
	FieldBoardCreatedAt  = "created_at"
	FieldBoardOwner      = "owner"
	FieldBoardWorkspace  = "workspace"
	FieldBoardShortID    = "task_short_id"
	FieldStageFrom       = "from"
	FieldStageTo         = "to"
	FieldStageActor      = "actor_session"
	FieldStageSource     = "source"
	FieldStampAssignee   = "assignee"
	FieldStampOrigin     = "origin"
	FieldStampLagSeconds = "lag_seconds"
)

// BoardEventPayload builds the board.{project}.event payload: the
// committed board_events row (id/kind/item/action/actor/payload/
// created_at — actor and payload are JSON blobs carried verbatim)
// plus the SSE scope resolved at PUBLISH time (owner + workspace) so
// the consumer fans out without a per-delivery project lookup.
func BoardEventPayload(id, itemKind, itemID, action, actorJSON, payloadJSON, createdAt, owner, workspaceID, taskShortID string) map[string]string {
	return map[string]string{
		FieldBoardEventID:   id,
		FieldBoardItemKind:  itemKind,
		FieldBoardItemID:    itemID,
		FieldBoardAction:    action,
		FieldBoardActor:     actorJSON,
		FieldBoardPayload:   payloadJSON,
		FieldBoardCreatedAt: createdAt,
		FieldBoardOwner:     owner,
		FieldBoardWorkspace: workspaceID,
		FieldBoardShortID:   taskShortID,
	}
}

// TaskStagePayload builds the task.{id}.stage_changed payload — the
// design's §2 vocabulary shape (task, from, to) plus the carrying
// context (project, short id, the acting session, the actor class,
// the board_events id for correlation with board.{project}.event).
// source is the row's ACTOR kind (user | system) — server-derived,
// never the caller-supplied event id (a requestId is client-chosen;
// classifying on its prefix would let a client forge the field).
func TaskStagePayload(task, taskShortID, projectID, from, to, actorSession, source, eventID string) map[string]string {
	return map[string]string{
		"task": task, FieldBoardShortID: taskShortID, "project_id": projectID,
		FieldStageFrom: from, FieldStageTo: to,
		FieldStageActor: actorSession, FieldStageSource: source,
		FieldBoardEventID: eventID,
	}
}

// TaskStampPayload builds the task.{id}.stamped payload (origin:
// spawn | backfill; lag_seconds: claim mint → stamp landing, one
// clock domain, server-side; owner + workspace: the SSE scope
// resolved at publish, same as BoardEventPayload).
func TaskStampPayload(task, taskShortID, projectID, assignee, origin string, lagSeconds float64, owner, workspaceID string) map[string]string {
	return map[string]string{
		"task": task, FieldBoardShortID: taskShortID, "project_id": projectID,
		FieldStampAssignee: assignee, FieldStampOrigin: origin,
		FieldStampLagSeconds: strconv.FormatFloat(lagSeconds, 'f', -1, 64),
		FieldBoardOwner:      owner, FieldBoardWorkspace: workspaceID,
	}
}

// Match answers whether a topic satisfies a pattern. Segments are
// dot-separated; "*" matches exactly one segment; "**" as the FINAL
// segment matches one or more remaining segments. A pattern must
// address whole segments ("session.a*" is not a prefix glob).
func Match(pattern, topic string) bool {
	if pattern == "" {
		return false
	}
	p := strings.Split(pattern, ".")
	t := strings.Split(topic, ".")
	for i, ps := range p {
		if ps == "**" {
			// Only meaningful as the last segment; here it means the
			// topic has at least one segment left (i < len(t)).
			return i < len(t)
		}
		if i >= len(t) {
			return false
		}
		if ps != "*" && ps != t[i] {
			return false
		}
	}
	return len(p) == len(t)
}

// MatchAny answers whether any pattern matches (an empty list matches
// EVERYTHING — the ConsumeOptions default subscribe-all).
func MatchAny(patterns []string, topic string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if Match(p, topic) {
			return true
		}
	}
	return false
}

// Message is one delivered event plus its delivery identity: the
// stream entry id (the durability cursor consumers ack) and the
// delivery attempt (1 = first delivery; redeliveries count up — the
// poison-cap input).
type Message struct {
	ID       string
	Event    Event
	Attempts int64
}

// DeliveryOutcome labels one dispatch outcome — the consume-side
// health vocabulary (S3): every entry a group's loop touches resolves
// to exactly one of these, and the observer seam turns them into
// counters without the transport knowing Prometheus exists.
type DeliveryOutcome string

const (
	// DeliveryDelivered: the handler ran and returned nil; the entry
	// was acked — the healthy consume.
	DeliveryDelivered DeliveryOutcome = "delivered"
	// DeliveryFiltered: the entry matched no subscription pattern and
	// was acked unread (the group cursor must still advance).
	DeliveryFiltered DeliveryOutcome = "filtered"
	// DeliveryPoison: the entry exceeded MaxAttempts and was
	// acked-and-dropped (at-least-once must not mean forever).
	DeliveryPoison DeliveryOutcome = "poison"
	// DeliveryHandlerError: the handler failed; the entry stays
	// pending for redelivery (the reclaim is the retry).
	DeliveryHandlerError DeliveryOutcome = "handler_error"
	// DeliveryAckError: the handler ran but the ACK failed — the entry
	// will redeliver as a duplicate (benign by contract, visible here
	// because an invisible one is undebuggable).
	DeliveryAckError DeliveryOutcome = "ack_error"
)

// DeliveryEvent is one observed dispatch, handed to
// ConsumeOptions.OnDelivery after the outcome is settled. Attempts is
// the durable delivery count (1 = first delivery; >1 = a redelivery
// — the at-least-once machinery working, or overworking).
type DeliveryEvent struct {
	Group    string
	Consumer string
	Topic    string
	Attempts int64
	Outcome  DeliveryOutcome
}

// Handler processes one message. Returning nil ACKS the entry (it is
// never redelivered to this group). Returning an error LEAVES it
// pending: after MinIdle it is reclaimed and redelivered —
// at-least-once, duplicates tolerated by contract. Handlers run on
// the consumer loop's goroutine: process synchronously or own the
// fan-out; returning before the work is durable forfeits the retry.
type Handler func(ctx context.Context, msg Message) error

// Consumer-group identities in production today (design 0072 §3);
// the set is open — a new consumer joins by picking an unused group
// name and reading.
const (
	GroupNotifier = "notifier"
	GroupLease    = "lease"
)

// Bus is the transport seam: publish one event, consume a group.
// Implementations must be safe for concurrent use.
type Bus interface {
	// Publish appends one event to the workspace stream. The returned
	// id is the stream entry id (the ack cursor's unit).
	Publish(ctx context.Context, ev Event) (string, error)
	// Consume runs one consumer of a group until ctx ends (or the
	// transport fails unrecoverably — the returned error says which).
	// The group is created if absent, at StartAt's position.
	Consume(ctx context.Context, opts ConsumeOptions, h Handler) error
}

// Start positions for a NEW consumer group (existing groups resume at
// their own last-delivered id — Redis keeps it; these only matter at
// creation).
const (
	// StartLive positions a new group at the stream's end: only
	// events published AFTER the group exists are delivered. The
	// default — a notifier woken by history would re-notify.
	StartLive = "$"
	// StartReplay positions a new group at the stream's start: the
	// retained window (bounded by MAXLEN) is delivered first, then
	// live — the retained-message equivalent: a late subscriber sees
	// what it missed.
	StartReplay = "0-0"
)
