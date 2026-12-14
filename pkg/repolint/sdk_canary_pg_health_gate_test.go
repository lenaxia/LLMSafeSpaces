// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint_test

// The 2026-12-14 SDK Integration (live API canaries) lane triage
// (tsk-spatial-deckhand-invokes): thirteen red sdk-canary jobs in one
// day, every one of them carrying the postgres service container's
// `FATAL: role "root" does not exist` lines — read by triage as "the
// container boots failing / never becomes ready" (the task's charter
// evidence says exactly that). The job logs disprove it: 91 FATAL
// lines per job, one every --health-interval (5s) across the WHOLE job
// lifetime (job 151632485391: 12:14:05→12:21:41, initdb completed at
// 12:14:01, all 26 API canary suites ran against the container) — the
// signature of the unauthenticated health probe, not a boot failure:
//
//   - The gate is `--health-cmd pg_isready` (no -U). Docker runs the
//     health command inside the container as its default user (root),
//     and pg_isready names the CURRENT OS USER in its startup packet
//     when no -U is given. Postgres logs one `FATAL: role "root" does
//     not exist` per probe — 91/job of triage-redirecting noise — and
//     still answers pg_isready "accepting connections" (exit 0), so
//     the gate passes and the job proceeds.
//   - The POSTGRES_* init env was correctly wired the whole time
//     (initdb created role llmsafespaces; the API and migrations
//     connected). The "container started without its init env" race
//     did NOT happen today — but nothing in the config would CATCH it:
//     a probe that never names the real role passes even if the role
//     was never created.
//
// The day's actual red was the MCP stdio scanner bug
// (tools/list: EOF reading response — ErrTooLong mislabeled as EOF,
// fixed on main in 35bfe32ab); the lane never failed to reach its
// canaries. What the lane DID lack is a gate that verifies the init
// CONTRACT (role + database accept an authenticated connection) rather
// than bare TCP-up, plus visible FATAL-free logs so the next triage
// reads the real failure.
//
// Fix (ci.yml sdk-canary job):
//   1. service health gate: `pg_isready -U llmsafespaces -d
//      llmsafespaces` (the role-pinned probe — FATAL-free once initdb
//      created the role, and it fails the container if the init env is
//      ever lost), with --health-start-period so initdb's temp-server
//      window on a slow runner does not burn the retry budget;
//   2. an explicit authenticated pre-flight step (psql SELECT 1 as
//      llmsafespaces, fail-loud) BEFORE "Run DB migrations" — the
//      verified-ready gate the canaries and migrations actually run
//      behind.
//
// These pins hold the invariant STRUCTURALLY (yaml-parsed, not
// line-grep): reverting the health-cmd to bare pg_isready reddens
// them; deleting the --health-start-period reddens them; deleting the
// authenticated pre-flight step, moving it after the migrations, or
// dropping the POSTGRES_USER/POSTGRES_DB wiring reddens them.

import (
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sdkCanaryJobKey = "sdk-canary"

// sdkCanaryWorkflowShape is the slice of ci.yml the pins read. Steps
// keep Name+Run only; services keep the fields the gate contract
// needs. Structural, spelling-proof: re-ordering fields or switching
// the folded-scalar spelling cannot evade the checks.
type sdkCanaryWorkflowShape struct {
	Jobs map[string]struct {
		Name     string `yaml:"name"`
		Services map[string]struct {
			Image   string            `yaml:"image"`
			Env     map[string]string `yaml:"env"`
			Options string            `yaml:"options"`
		} `yaml:"services"`
		Steps []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// loadSDKCanaryJob parses ci.yml and returns the sdk-canary job shape.
func loadSDKCanaryJob(t *testing.T) (sdkCanaryWorkflowShape, struct {
	Name     string `yaml:"name"`
	Services map[string]struct {
		Image   string            `yaml:"image"`
		Env     map[string]string `yaml:"env"`
		Options string            `yaml:"options"`
	} `yaml:"services"`
	Steps []struct {
		Name string `yaml:"name"`
		Run  string `yaml:"run"`
	} `yaml:"steps"`
}) {
	t.Helper()
	var wf sdkCanaryWorkflowShape
	if err := yaml.Unmarshal([]byte(readWorkflow(t, ciPath)), &wf); err != nil {
		t.Fatalf("ci.yml does not parse: %v", err)
	}
	job, ok := wf.Jobs[sdkCanaryJobKey]
	if !ok {
		t.Fatalf("ci.yml no longer defines the %s job — the SDK Integration (live API canaries) lane moved? Update the pin to its new address.", sdkCanaryJobKey)
	}
	return wf, job
}

// stepIndexByName returns the index of the first step whose Name
// contains want, or -1.
func stepIndexByName(t *testing.T, job struct {
	Name     string `yaml:"name"`
	Services map[string]struct {
		Image   string            `yaml:"image"`
		Env     map[string]string `yaml:"env"`
		Options string            `yaml:"options"`
	} `yaml:"services"`
	Steps []struct {
		Name string `yaml:"name"`
		Run  string `yaml:"run"`
	} `yaml:"steps"`
}, want string) int {
	t.Helper()
	for i, s := range job.Steps {
		if strings.Contains(s.Name, want) {
			return i
		}
	}
	return -1
}

// TestSDKCanary_PostgresHealthGateAuthenticatesAsTheInitRole: the
// service-level gate must probe as the role the image's init contract
// creates (POSTGRES_USER), never as the container's OS user. The bare
// `pg_isready` spelling produced the role-root FATAL noise that
// misdirected the 2026-12-14 triage — reverting to it reddens this
// pin, as does deleting the retry budget or the start-period.
func TestSDKCanary_PostgresHealthGateAuthenticatesAsTheInitRole(t *testing.T) {
	_, job := loadSDKCanaryJob(t)
	pg, ok := job.Services["postgres"]
	if !ok {
		t.Fatal("the sdk-canary job lost its postgres service container — the canaries run against a live API backed by real Postgres")
	}

	// The init contract the gate verifies: POSTGRES_USER + POSTGRES_DB
	// are what initdb creates; if either is dropped the API's
	// LLMSAFESPACES_DATABASE_* wiring (and the gate's -U probe target)
	// points at a role that never exists.
	if pg.Env["POSTGRES_USER"] != "llmsafespaces" || pg.Env["POSTGRES_DB"] != "llmsafespaces" {
		t.Errorf("sdk-canary postgres service lost its POSTGRES_USER/POSTGRES_DB init contract (user=%q db=%q) — initdb would not create the role the API and the health gate authenticate as", pg.Env["POSTGRES_USER"], pg.Env["POSTGRES_DB"])
	}

	// Extract the health-cmd value from the options string, whatever
	// quoting it uses.
	m := regexp.MustCompile(`--health-cmd[= ]("([^"]*)"|'([^']*)'|(\S+))`).FindStringSubmatch(pg.Options)
	if m == nil {
		t.Fatalf("sdk-canary postgres service has NO --health-cmd — the job's gate is gone: GHA starts the job the moment the container runs, so a not-yet-ready postgres races the migrations and the canaries")
	}
	healthCmd := m[2] + m[3] + m[4]
	if !strings.Contains(healthCmd, "pg_isready") {
		t.Errorf("sdk-canary postgres health-cmd %q is not a pg_isready probe — the gate must verify the server accepts connections", healthCmd)
	}
	if !strings.Contains(healthCmd, "-U llmsafespaces") {
		t.Errorf("sdk-canary postgres health-cmd %q does not probe as the init role (-U llmsafespaces missing) — the bare pg_isready spelling probes as the container's OS user root and logs one `FATAL: role \"root\" does not exist` per probe (91/job on 2026-12-14), the noise that misdirected the lane triage; it also passes even if initdb never created the role", healthCmd)
	}
	if !strings.Contains(pg.Options, "--health-start-period") {
		t.Error("sdk-canary postgres service lost --health-start-period — initdb's temp-server window on a slow runner burns --health-retries probes and can mark the container unhealthy before the real server ever listens")
	}
	if !strings.Contains(pg.Options, "--health-retries") {
		t.Error("sdk-canary postgres service lost --health-retries — the default retry budget is 3 probes and the start-period absorbance does not extend it")
	}
}

// TestSDKCanary_AuthenticatedPreFlightGatePrecedesMigrations: the
// explicit verified-ready gate (psql SELECT 1 as llmsafespaces — a FULL
// authentication, unlike pg_isready which never completes auth) must
// sit BEFORE "Run DB migrations", so migrations and every canary run
// behind a postgres whose role+db+password contract is proven. Deleting
// the step, un-authenticating it, or moving it after the migrations
// reddens this pin.
func TestSDKCanary_AuthenticatedPreFlightGatePrecedesMigrations(t *testing.T) {
	_, job := loadSDKCanaryJob(t)

	migrationsIdx := stepIndexByName(t, job, "Run DB migrations")
	if migrationsIdx < 0 {
		t.Fatal("the sdk-canary job no longer names a \"Run DB migrations\" step — the migration seam moved; re-point this pin")
	}

	gateIdx := -1
	for i := 0; i < migrationsIdx; i++ {
		run := job.Steps[i].Run
		isAuthProbe := strings.Contains(run, "psql") &&
			strings.Contains(run, "-U llmsafespaces") &&
			strings.Contains(run, "PGPASSWORD") &&
			strings.Contains(run, "SELECT 1")
		if isAuthProbe {
			gateIdx = i
			break
		}
	}
	if gateIdx < 0 {
		t.Fatalf("no authenticated postgres pre-flight gate (PGPASSWORD + psql -U llmsafespaces + SELECT 1) before the \"Run DB migrations\" step — the canaries and migrations can run against a postgres whose init contract never happened; the verified-ready gate is REQUIRED before the lane executes")
	}

	gate := job.Steps[gateIdx]
	if !strings.Contains(gate.Run, "exit 1") {
		t.Errorf("the postgres pre-flight gate (step %q) does not fail loud on a broken contract — a silent gate is worse than none: migrations would race a broken postgres anyway", gate.Name)
	}
}
