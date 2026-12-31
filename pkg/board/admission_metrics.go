// admission_metrics.go — design 0082 §4.8 / §11 S1: the seat census and
// the starvation signal as metrics, on today's flat caps.
//
// Both gauges are refreshed once per reconciler sweep (every replica
// runs the sweep, so every replica reports the same values; the alert
// reads max by workspace). Read-only: nothing here feeds an admission
// decision. The owner-keyed SQL lives here, not in reconciler.go
// (TestKill_SourceLevelOwnershipPins).

package board

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	// ClaimsInFlightMetricName — live story claims (slotOccupancyWhere,
	// the census every cap counts) by owner, workspace, project, class.
	ClaimsInFlightMetricName = "llmsafespaces_board_claims_in_flight"
	// ReadyStarvedStoriesMetricName — ready stories waiting longer than
	// ReadyStarvedAfter while their own project has free slots (the
	// 2026-12-29 incident's signature), by workspace.
	ReadyStarvedStoriesMetricName = "llmsafespaces_board_ready_starved_stories"

	// ClaimClassLegacy is the class label every claim carries until the
	// admission controller (design 0082 S2) records a class per claim.
	ClaimClassLegacy = "legacy"

	// DefaultReadyStarvedAfter is N in the starvation gauge (§4.8).
	DefaultReadyStarvedAfter = 15 * time.Minute
)

var (
	claimsInFlight = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: ClaimsInFlightMetricName,
		Help: "Live story claims (the census the project-slot, per-owner and per-instance caps count: in_progress, claim token, live lease, not parked) by owner, workspace, project and class (design 0082 §4.8). class is 'legacy' until the admission controller records one per claim. Refreshed every board sweep.",
	}, []string{"owner", "workspace", "project", "class"})

	readyStarvedStories = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: ReadyStarvedStoriesMetricName,
		Help: "Ready board stories (claimable by every structural gate) waiting longer than N (default 15m) while their own project has free worker slots, by target workspace (design 0082 §4.8 — the 2026-12-29 incident's signature: a cap outside the project holds the seat). Read the story's waiting_reasons for who holds it. Refreshed every board sweep.",
	}, []string{"workspace"})

	admissionGaugeMu   sync.Mutex
	claimsInFlightSeen = map[[4]string]bool{}
	readyStarvedSeen   = map[string]bool{}
)

// ClaimsInFlightGauge / ReadyStarvedStoriesGauge expose the gauges for
// tests and dashboards (the LeaseRenewals accessor pattern).
func ClaimsInFlightGauge() *prometheus.GaugeVec      { return claimsInFlight }
func ReadyStarvedStoriesGauge() *prometheus.GaugeVec { return readyStarvedStories }

func (c EngineConfig) readyStarvedAfterOrDefault() time.Duration {
	if c.ReadyStarvedAfter <= 0 {
		return DefaultReadyStarvedAfter
	}
	return c.ReadyStarvedAfter
}

// claimsInFlightSQL groups the live story claims by owner, workspace and
// project — slotOccupancyWhere, the one predicate the slot gate and the
// claim-cap census count.
const claimsInFlightSQL = `
	SELECT p.user_id::text, COALESCE(p.target_workspace_id::text, ''), p.id::text, count(*)
	FROM tasks ti JOIN projects p ON p.id = ti.project_id
	WHERE ` + slotOccupancyWhere + `
	GROUP BY 1, 2, 3`

// readyStarvedSQL counts, per target workspace, the stories the drive's
// structural predicates (eligibleProjectsSQL + candidateSQL, engine.go:
// active unpaused project out of slot cooldown, active epic, an
// unblocked unpaused unparked backlog story out of its retry backoff)
// would serve, that became ready more than $1 seconds ago, in a project
// whose live story claims are below worker_slots. "Ready since" is the
// later of the backlog entry and the retry backoff's end.
const readyStarvedSQL = `
	SELECT COALESCE(p.target_workspace_id::text, ''), count(*)
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	JOIN epics e ON e.id = t.epic_id
	WHERE t.kind = 'story'
	  AND t.stage = 'backlog' AND NOT t.is_blocked AND NOT t.paused
	  AND NOT t.pending_input
	  AND (t.cooldown_until IS NULL OR t.cooldown_until < now())
	  AND e.status = 'active'
	  AND p.status = 'active' AND NOT p.paused
	  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
	  AND GREATEST(t.stage_entered_at, COALESCE(t.cooldown_until, t.stage_entered_at))
	      <= now() - make_interval(secs => $1)
	  AND (SELECT count(*) FROM tasks ts
	       WHERE ts.project_id = p.id
	         AND ` + slotOccupancyWhere + `
	       ) < p.worker_slots
	GROUP BY 1`

// ReadyStarvedCounts runs the starvation census (workspace → count of
// starved stories). Exported for the incident-replay pins.
func (s *Service) ReadyStarvedCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.q().Query(ctx, readyStarvedSQL, s.cfg.readyStarvedAfterOrDefault().Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var ws string
		var n int
		if err := rows.Scan(&ws, &n); err != nil {
			return nil, err
		}
		out[ws] = n
	}
	return out, rows.Err()
}

// RefreshAdmissionGauges recomputes both gauges. A series whose labels
// vanished since the last refresh is deleted (a drained project must
// not report its last count forever). A census failure leaves that
// gauge at its previous values and returns the error.
func (s *Service) RefreshAdmissionGauges(ctx context.Context) error {
	inFlight := map[[4]string]int{}
	rows, err := s.q().Query(ctx, claimsInFlightSQL)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k [4]string
		var n int
		if err := rows.Scan(&k[0], &k[1], &k[2], &n); err != nil {
			rows.Close()
			return err
		}
		k[3] = ClaimClassLegacy
		inFlight[k] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	starved, err := s.ReadyStarvedCounts(ctx)
	if err != nil {
		return err
	}

	admissionGaugeMu.Lock()
	defer admissionGaugeMu.Unlock()
	for k := range claimsInFlightSeen {
		if _, ok := inFlight[k]; !ok {
			claimsInFlight.DeleteLabelValues(k[0], k[1], k[2], k[3])
			delete(claimsInFlightSeen, k)
		}
	}
	for k, n := range inFlight {
		claimsInFlight.WithLabelValues(k[0], k[1], k[2], k[3]).Set(float64(n))
		claimsInFlightSeen[k] = true
	}
	for ws := range readyStarvedSeen {
		if _, ok := starved[ws]; !ok {
			readyStarvedStories.DeleteLabelValues(ws)
			delete(readyStarvedSeen, ws)
		}
	}
	for ws, n := range starved {
		readyStarvedStories.WithLabelValues(ws).Set(float64(n))
		readyStarvedSeen[ws] = true
	}
	return nil
}
