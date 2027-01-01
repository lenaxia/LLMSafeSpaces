// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// resume_merged.go — the resume-time merged-PR hold (owner report,
// thread 149: story 28 got a fresh worker after its work had merged).
//
// A resumed story whose row re-enters the FIFO pool (backlog, or an
// in_progress row whose lease already lapsed — the sweep requeues it)
// is checked against the PR the board RECORDED for it before the pause
// lifts. If that PR is merged, the resume refuses with
// GuardAlreadyMerged and the story STAYS paused: no worker re-does work
// that already landed. The manager either closes the story as done or
// re-runs it explicitly (ResumeOptions.Rerun — never the default).
//
// The recorded PR, in the board's own structured records only (the
// RC2 anchor discipline: never free-text guessing):
//
//   - the story's pr:N tag (the RC2 anchor);
//   - the last depose's salvage pointer PR (a number, #N, or a
//     .../pull/N URL);
//   - the story's latest event-wait reference (wait_declared with a
//     pr_merged(N) or ci_green(N) condition).
//
// No record, or no PR host installed (WithPRDriftSource unset — the
// RC2 dark-run), keeps today's behavior: the resume lifts the pause
// and the row re-enters the pool. A host error on a recorded PR is
// logged and treated as unknown (today's behavior) — the host's
// outage never wedges a manager's resume.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ResumeOptions carries ResumeTask's explicit manager choices.
type ResumeOptions struct {
	// Rerun dispatches the story even when its recorded PR is merged —
	// the explicit re-run lever (default false: a merged story is held
	// paused).
	Rerun bool
}

// PR record sources (the hold's audit + refusal name which one matched).
const (
	prRecordTag     = "tag"
	prRecordSalvage = "salvage"
	prRecordWait    = "wait"
)

type prRecord struct {
	Number int
	Source string
}

// resumeReentersPool reports whether lifting the pause hands the row
// to the claim pool: a backlog story, or an in_progress story whose
// lease lapsed (the sweep requeues it to backlog). A live held claim
// simply continues its own session — no fresh dispatch, no hold.
func resumeReentersPool(t *Task, now time.Time) bool {
	if t.Kind == TaskKindWrapup {
		return false
	}
	switch t.Stage {
	case StageBacklog:
		return true
	case StageInProgress:
		return t.LeaseExpiresAt == nil || !t.LeaseExpiresAt.After(now)
	}
	return false
}

// parseSalvagePR extracts a PR number from a salvage pointer's PR
// field: "2101", "#2101", or a URL ending in /pull/2101 (optionally
// with a trailing path, query, or fragment). Anything else is no record.
func parseSalvagePR(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if i := strings.LastIndex(s, "/pull/"); i >= 0 {
		s = s[i+len("/pull/"):]
		if j := strings.IndexAny(s, "/?#"); j >= 0 {
			s = s[:j]
		}
	} else {
		s = strings.TrimPrefix(s, "#")
	}
	if !isPRNumber(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// recordedPRs lists the distinct PR numbers the board recorded for the
// story, in precedence order (tag, salvage, latest wait reference).
func (s *Service) recordedPRs(ctx context.Context, t *Task) ([]prRecord, error) {
	var out []prRecord
	seen := map[int]bool{}
	add := func(n int, src string) {
		if n > 0 && !seen[n] {
			seen[n] = true
			out = append(out, prRecord{Number: n, Source: src})
		}
	}
	if n, ok := prAnchor(t.Tags); ok {
		add(n, prRecordTag)
	}
	if t.Salvage != nil {
		if n, ok := parseSalvagePR(t.Salvage.PR); ok {
			add(n, prRecordSalvage)
		}
	}
	var primitive, arg string
	err := s.q().QueryRow(ctx, `
		SELECT COALESCE(payload->'condition'->>'primitive',''), COALESCE(payload->'condition'->>'arg','')
		FROM board_events
		WHERE project_id=$1 AND item_kind='task' AND item_id=$2 AND action='wait_declared'
		ORDER BY created_at DESC LIMIT 1`, t.ProjectID, t.ID).Scan(&primitive, &arg)
	switch {
	case err == pgx.ErrNoRows:
	case err != nil:
		return out, err
	case (primitive == "pr_merged" || primitive == "ci_green") && isPRNumber(arg):
		n, _ := strconv.Atoi(arg)
		add(n, prRecordWait)
	}
	return out, nil
}

// mergedPRHold answers the resume-time question: is one of the story's
// recorded PRs merged? nil = no hold (no record, no host, host error,
// nothing merged — today's behavior).
func (s *Service) mergedPRHold(ctx context.Context, t *Task) *mergedHold {
	if s.drift == nil {
		return nil
	}
	recs, err := s.recordedPRs(ctx, t)
	if err != nil {
		slog.WarnContext(ctx, "board: resume merged-PR check could not read the wait record (resume proceeds)",
			"task", t.ShortID, "error", err.Error())
	}
	for _, r := range recs {
		pr, err := s.drift.GetPullRequest(ctx, r.Number)
		if err != nil {
			slog.WarnContext(ctx, "board: resume merged-PR check: PR host unavailable (resume proceeds)",
				"task", t.ShortID, "pr", r.Number, "source", r.Source, "error", err.Error())
			continue
		}
		if pr.Merged {
			return &mergedHold{PR: r.Number, Source: r.Source, URL: pr.URL}
		}
	}
	return nil
}

type mergedHold struct {
	PR     int
	Source string
	URL    string
}

func (h *mergedHold) detail(shortID string) string {
	ref := "#" + strconv.Itoa(h.PR)
	if h.URL != "" {
		ref += " (" + h.URL + ")"
	}
	return fmt.Sprintf("%s's recorded PR %s (from its %s record) is already merged — the story stays paused so no worker re-does landed work. "+
		"Close it as done, or resume with rerun=true to dispatch a fresh worker anyway", shortID, ref, h.Source)
}

// recordResumeHold writes the hold's audit event (resume_held_merged):
// the durable reason the story stayed paused. Best-effort — the refusal
// itself is the authority; a failed audit write is logged.
func (s *Service) recordResumeHold(ctx context.Context, actor Actor, t *Task, h *mergedHold) {
	payload := map[string]any{"task_id": t.ID, "pr": h.PR, "pr_source": h.Source, "paused": true}
	if h.URL != "" {
		payload["pr_url"] = h.URL
	}
	tx, err := s.store.pool.Begin(ctx)
	if err == nil {
		var evt Event
		evt, err = recordEventTx(ctx, tx, t.ProjectID, uuidNew(), "resume_held_merged", "task", t.ID, actor, payload)
		if err == nil {
			err = s.commitPublishing(ctx, tx, evt)
		} else {
			_ = tx.Rollback(ctx)
		}
	}
	if err != nil {
		b, _ := json.Marshal(payload)
		slog.WarnContext(ctx, "board: resume_held_merged audit write failed (the refusal stands)",
			"task", t.ShortID, "payload", string(b), "error", err.Error())
	}
}
