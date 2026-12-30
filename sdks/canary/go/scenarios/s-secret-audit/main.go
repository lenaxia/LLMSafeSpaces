// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Canary scenario: S-SECRET-AUDIT
// Tests the secret audit log endpoint.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	canary "github.com/lenaxia/llmsafespaces/sdks/canary/go"
)

// Bounded wait for the async audit writer: the audit log is eventually
// consistent (see docs/api/rest.md, "Audit log").
const (
	auditWait = 10 * time.Second
	auditPoll = 250 * time.Millisecond
)

func Handler(w http.ResponseWriter, r *http.Request) {
	run := canary.NewRunner("secret-audit", "go-sdk")
	cfg := canary.ConfigFromEnv()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	runSecretAudit(ctx, run, cfg)
	run.WriteHTTP(w)
}

func main() {
	run := canary.NewRunner("secret-audit", "go-sdk")
	cfg := canary.ConfigFromEnv()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runSecretAudit(ctx, run, cfg)
	res := run.Print()
	if res.Failed > 0 {
		os.Exit(1)
	}
}

func runSecretAudit(ctx context.Context, run *canary.Runner, cfg canary.Config) {
	if cfg.Password == "" {
		run.OK("skipped (LLMSAFESPACES_PASSWORD not set — JWT login required for DEK-dependent operations)")
		return
	}
	c := cfg.JWTClient()

	// Create a secret to generate an audit entry
	s, err := c.Secrets.CreateWithMetadata(ctx, "canary-audit-probe", "env-secret", "auditval", map[string]string{"var_name": "CANARY_VAR"})
	if run.AssertNoError(err, "create-for-audit: no error") {
		defer func() { _ = c.Secrets.Delete(context.Background(), s.ID) }()
	}

	// P1: Audit log accessible and returns entries array
	entries, err := c.Secrets.GetAuditLog(ctx)
	if run.AssertNoError(err, "get-audit: no error") {
		run.Assert(entries != nil, "get-audit: entries non-nil", "")

		// P2: After creating, log contains an entry for our secret
		// Bounded poll: AsyncAuditLogger (pkg/secrets/pg_secret_store.go)
		// persists entries from a background goroutine, so the entry may
		// not be visible when we read immediately after create.
		if s != nil {
			found := false
			deadline := time.Now().Add(auditWait)
			for {
				entries, err = c.Secrets.GetAuditLog(ctx)
				if err == nil {
					for i := range entries {
						if entries[i].SecretID == s.ID {
							found = true
							run.Assert(entries[i].Action != "", "audit-entry: action field", "")
							run.Assert(entries[i].UserID != "", "audit-entry: userId field", "")
							break
						}
					}
				}
				if found || time.Now().After(deadline) {
					break
				}
				time.Sleep(auditPoll)
			}
			run.Assert(found, "get-audit: entry for created secret present", fmt.Sprintf("not visible within %s", auditWait))
		}
	}

	// N1: No auth
	status, _, _ := canary.RawDo(ctx, "GET", cfg.APIURL+"/api/v1/secrets/audit", "", nil)
	run.Assert(status == 401, "audit-no-auth: 401", "")
}
