// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// The registry's adopter (session anti-entropy ID1). An observation of
// a session with no row — a message, a title or parent event, a
// context-usage frame, a busy snapshot row, a phrase translation —
// never mints the row. The id is queued here instead; the adopter
// probes the harness BY ID and Creates the row (types.SessionEvidenceProbed,
// with the parent the harness reports) only on a live verdict. A gone or
// indeterminate verdict writes nothing: an id the harness does not hold
// (a stale /seen URL, a foreign-harness id, a deleted session) never
// gets a row. ID4 extends this into the reconcile pass's list-driven
// adoption; this queue covers the event-driven births.

// AdoptVerdict is the adopter probe's verdict.
type AdoptVerdict uint8

const (
	// AdoptIndeterminate: transport error, 5xx, untyped 4xx, an empty
	// answer — never creates.
	AdoptIndeterminate AdoptVerdict = iota
	// AdoptLive: the harness holds the session.
	AdoptLive
	// AdoptGone: the harness definitively does not hold the session.
	AdoptGone
)

// AdoptProbeResult is one by-id harness probe's answer. Parent and Title
// are the harness's own fields for a live session.
type AdoptProbeResult struct {
	Verdict AdoptVerdict
	Parent  string
	Title   string
}

// AdoptProbe probes the harness for one session by id.
type AdoptProbe func(ctx context.Context, workspaceID, sessionID string) AdoptProbeResult

// adoptHint carries what the queuing observation knew (a SESSION_UPDATED
// event's parent and title); the probe's own fields win.
type adoptHint struct {
	parent string
	title  string
}

type adoptJob struct {
	workspaceID string
	sessionID   string
	hint        adoptHint
}

const (
	// adoptQueueCap bounds the pending probes; a full queue drops the
	// newest id (the next observation re-queues it).
	adoptQueueCap = 256
	// adoptCooldown coalesces repeat observations of one unknown id
	// (every SSE frame of a new session observes it) into one probe.
	adoptCooldown = 30 * time.Second
	// adoptSeenCap bounds the coalescing map.
	adoptSeenCap = 4096
	// adoptProbeTimeout bounds one probe plus its Create.
	adoptProbeTimeout = 10 * time.Second
)

// adoptOutcomes counts the adopter's dispositions.
var adoptOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "session_registry_adopt_total",
	Help: "Session-registry adopter dispositions for observed ids with no row (queued, coalesced, dropped_queue_full, unwired, created, gone, deferred, tombstoned, error).",
}, []string{"outcome"})

// registryCreates counts registry row births by evidence (or refusal)
// and origin class.
var registryCreates = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "session_registry_create_total",
	Help: "Session-registry Create calls by result (created/pod/listed/probed evidence, or no_evidence, tombstoned, error) and origin class.",
}, []string{"result", "origin"})

// AdoptOutcomeForTest reads an adopter disposition counter.
func AdoptOutcomeForTest(outcome string) prometheus.Counter {
	return adoptOutcomes.WithLabelValues(outcome)
}

// RegistryCreateForTest reads a Create counter.
func RegistryCreateForTest(result, origin string) prometheus.Counter {
	return registryCreates.WithLabelValues(result, originLabel(origin))
}

func originLabel(origin string) string {
	if origin == "" {
		return "user"
	}
	return origin
}

// SetAdopter wires the adopter's by-id harness probe. Nil (or never
// called) leaves unknown ids unadopted (counted as "unwired"). Must be
// called before Start.
func (s *Service) SetAdopter(p AdoptProbe) {
	s.adoptProbe = p
}

// enqueueAdopt queues an unknown id for one probe, coalescing repeats
// inside adoptCooldown. Never blocks.
func (s *Service) enqueueAdopt(workspaceID, sessionID string, hint adoptHint) {
	if s.adoptProbe == nil {
		adoptOutcomes.WithLabelValues("unwired").Inc()
		return
	}
	key := workspaceID + "\x00" + sessionID
	now := time.Now()
	s.adoptMu.Lock()
	if at, ok := s.adoptSeen[key]; ok && now.Sub(at) < adoptCooldown {
		s.adoptMu.Unlock()
		adoptOutcomes.WithLabelValues("coalesced").Inc()
		return
	}
	if len(s.adoptSeen) >= adoptSeenCap {
		for k, at := range s.adoptSeen {
			if now.Sub(at) >= adoptCooldown {
				delete(s.adoptSeen, k)
			}
		}
		if len(s.adoptSeen) >= adoptSeenCap {
			s.adoptSeen = map[string]time.Time{}
		}
	}
	s.adoptSeen[key] = now
	s.adoptMu.Unlock()
	select {
	case s.adoptQ <- adoptJob{workspaceID: workspaceID, sessionID: sessionID, hint: hint}:
		adoptOutcomes.WithLabelValues("queued").Inc()
	default:
		s.adoptMu.Lock()
		delete(s.adoptSeen, key)
		s.adoptMu.Unlock()
		adoptOutcomes.WithLabelValues("dropped_queue_full").Inc()
	}
}

// adopt runs the queued probes until Stop.
func (s *Service) adopt() {
	defer s.wg.Done()
	for {
		select {
		case job := <-s.adoptQ:
			s.adoptOne(job)
		case <-s.closeC:
			return
		}
	}
}

// Adopt is the synchronous adopter for a caller that holds a claim on a
// session and needs its identity now (the board's #2470 index-gap sweep,
// which runs before the phantom-reap verdict): the existing row's phrase
// when there is one, else one by-id harness probe and, on a live
// verdict, the registry's Create with the harness's parent. A gone or
// indeterminate verdict, a tombstone, or an unwired probe answer "" and
// write nothing — a claim on a session the harness does not hold never
// mints a row (the #2470 re-mint is gone).
func (s *Service) Adopt(ctx context.Context, workspaceID, sessionID string) string {
	if s.db == nil || workspaceID == "" || sessionID == "" {
		return ""
	}
	if shortID, ok := s.knownRegistered(workspaceID, sessionID); ok {
		return shortID
	}
	obsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	shortID, err := s.db.EnsureSessionPhrase(obsCtx, workspaceID, sessionID)
	cancel()
	if err == nil {
		s.markRegistered(workspaceID, sessionID, shortID)
		return shortID
	}
	if !errors.Is(err, types.ErrSessionUnknown) {
		s.observeMiss(workspaceID, sessionID, adoptHint{}, err)
		return ""
	}
	if s.adoptProbe == nil {
		adoptOutcomes.WithLabelValues("unwired").Inc()
		return ""
	}
	adoptCtx, cancel := context.WithTimeout(ctx, adoptProbeTimeout)
	defer cancel()
	return s.adoptWith(adoptCtx, adoptJob{workspaceID: workspaceID, sessionID: sessionID})
}

// adoptOne probes one queued id and Creates its row on a live verdict.
func (s *Service) adoptOne(job adoptJob) {
	ctx, cancel := context.WithTimeout(context.Background(), adoptProbeTimeout)
	defer cancel()
	s.adoptWith(ctx, job)
}

// adoptWith runs one probe and, on a live verdict, the Create; returns
// the created row's short id ("" when nothing was created).
func (s *Service) adoptWith(ctx context.Context, job adoptJob) string {
	res := s.adoptProbe(ctx, job.workspaceID, job.sessionID)
	switch res.Verdict {
	case AdoptGone:
		adoptOutcomes.WithLabelValues("gone").Inc()
		return ""
	case AdoptLive:
	default:
		adoptOutcomes.WithLabelValues("deferred").Inc()
		return ""
	}
	parent := res.Parent
	if parent == "" {
		parent = job.hint.parent
	}
	shortID, err := s.Create(ctx, job.workspaceID, job.sessionID, types.SessionBirth{
		Evidence: types.SessionEvidenceProbed,
		Parent:   parent,
	})
	switch {
	case errors.Is(err, types.ErrSessionTombstoned):
		adoptOutcomes.WithLabelValues("tombstoned").Inc()
		return ""
	case err != nil:
		adoptOutcomes.WithLabelValues("error").Inc()
		return ""
	}
	adoptOutcomes.WithLabelValues("created").Inc()
	title := res.Title
	if title == "" {
		title = job.hint.title
	}
	if title != "" {
		if err := s.db.UpsertSessionTitle(ctx, job.workspaceID, job.sessionID, title); err != nil && s.logger != nil {
			s.logger.Debug("session registry: adopted row title write failed",
				"workspaceID", job.workspaceID, "sessionID", job.sessionID, "error", err.Error())
		}
	}
	return shortID
}
