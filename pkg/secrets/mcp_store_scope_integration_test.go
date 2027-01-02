// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package secrets

// Owner-scope enforcement for MCP auto-apply rules and bindings at the
// store/query level. Out-of-scope rows are injected with raw SQL (the
// shape a pre-fix API, or a direct DB write, could have left behind) and
// every binding path — seed, backfill, read — must ignore them.

import (
	"context"
	"time"
)

type scopeFixture struct {
	victimUser, attackerUser string
	victimOrg, attackerOrg   string
	victimWS, victimOrgWS    string
	attackerWS               string
}

func (s *MCPStoreIntegrationSuite) newScopeFixture(ctx context.Context) scopeFixture {
	f := scopeFixture{
		victimUser: newUUID(), attackerUser: newUUID(),
		victimOrg: newUUID(), attackerOrg: newUUID(),
		victimWS: newUUID(), victimOrgWS: newUUID(), attackerWS: newUUID(),
	}
	s.createTestWorkspace(ctx, f.victimWS, f.victimUser)
	s.createTestWorkspace(ctx, f.attackerWS, f.attackerUser)
	for _, o := range []string{f.victimOrg, f.attackerOrg} {
		_, err := s.pool.Exec(ctx, `INSERT INTO organizations (id, name, slug, created_by) VALUES ($1, $2, $2, $3)`,
			o, "org-"+o[:8], f.victimUser)
		s.Require().NoError(err)
	}
	s.createTestWorkspace(ctx, f.victimOrgWS, f.victimUser)
	_, err := s.pool.Exec(ctx, `UPDATE workspaces SET org_id = $2 WHERE id = $1`, f.victimOrgWS, f.victimOrg)
	s.Require().NoError(err)
	// Cleanup runs after the test's ctx may be done; detach from its
	// cancellation but keep its values.
	cleanupCtx := context.WithoutCancel(ctx)
	s.T().Cleanup(func() {
		c := cleanupCtx
		_, _ = s.pool.Exec(c, `DELETE FROM workspaces WHERE id = ANY($1)`, []string{f.victimWS, f.victimOrgWS, f.attackerWS})
		_, _ = s.pool.Exec(c, `DELETE FROM organizations WHERE id = ANY($1::uuid[])`, []string{f.victimOrg, f.attackerOrg})
		_, _ = s.pool.Exec(c, `DELETE FROM users WHERE id = ANY($1)`, []string{f.victimUser, f.attackerUser})
	})
	return f
}

func (s *MCPStoreIntegrationSuite) mkServer(ctx context.Context, ownerType, ownerID, name string) string {
	id := newUUID()
	s.Require().NoError((&PgSecretStore{pool: s.pool}).CreateMCPServer(ctx, &MCPServerRow{
		ID: id, OwnerType: ownerType, OwnerID: ownerID, Name: name, Transport: "stdio", Command: "npx",
		Ciphertext: []byte("x"), KeyVersion: 1, Enabled: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}))
	return id
}

// injectRule writes a rule directly, bypassing CreateMCPServerAutoApply's
// scope check.
func (s *MCPStoreIntegrationSuite) injectRule(ctx context.Context, serverID, targetType string, targetID *string) {
	_, err := s.pool.Exec(ctx, `INSERT INTO mcp_server_auto_apply (server_id, target_type, target_id) VALUES ($1, $2, $3)`,
		serverID, targetType, targetID)
	s.Require().NoError(err)
}

func (s *MCPStoreIntegrationSuite) injectBinding(ctx context.Context, serverID, wsID, source string) {
	_, err := s.pool.Exec(ctx, `INSERT INTO mcp_server_bindings (server_id, workspace_id, source_type) VALUES ($1, $2, $3)`,
		serverID, wsID, source)
	s.Require().NoError(err)
}

func (s *MCPStoreIntegrationSuite) boundNames(ctx context.Context, wsID string) []string {
	rows, err := (&PgSecretStore{pool: s.pool}).GetWorkspaceMCPServers(ctx, wsID)
	s.Require().NoError(err)
	out := []string{}
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

func (s *MCPStoreIntegrationSuite) rawBindingCount(ctx context.Context, wsID string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM mcp_server_bindings WHERE workspace_id = $1`, wsID).Scan(&n))
	return n
}

func strp(v string) *string { return &v }

// TestCreateAutoApply_StoreRejectsOutOfScope: the store-level backstop
// refuses every out-of-scope (owner, target) combination and writes nothing.
func (s *MCPStoreIntegrationSuite) TestCreateAutoApply_StoreRejectsOutOfScope() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)
	userSrv := s.mkServer(ctx, "user", f.attackerUser, "u-srv")
	orgSrv := s.mkServer(ctx, "org", f.attackerOrg, "o-srv")

	for _, c := range []struct {
		name, server, ttype string
		tid                 *string
	}{
		{"user→all", userSrv, "all", nil},
		{"user→other user", userSrv, "user", strp(f.victimUser)},
		{"user→null user", userSrv, "user", nil},
		{"user→org", userSrv, "org", strp(f.victimOrg)},
		{"org→all", orgSrv, "all", nil},
		{"org→other org", orgSrv, "org", strp(f.victimOrg)},
		{"org→user", orgSrv, "user", strp(f.victimUser)},
		{"ghost server", newUUID(), "all", nil},
	} {
		err := store.CreateMCPServerAutoApply(ctx, c.server, c.ttype, c.tid)
		s.ErrorIs(err, ErrMCPAutoApplyOutOfScope, c.name)
	}
	var n int
	s.Require().NoError(s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM mcp_server_auto_apply`).Scan(&n))
	s.Zero(n, "no out-of-scope rule may be written")
}

// TestCreateAutoApply_StoreAcceptsInScope: legit rules persist and are
// idempotent (a repeat create is not an error).
func (s *MCPStoreIntegrationSuite) TestCreateAutoApply_StoreAcceptsInScope() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)
	userSrv := s.mkServer(ctx, "user", f.victimUser, "u-srv")
	orgSrv := s.mkServer(ctx, "org", f.victimOrg, "o-srv")
	adminSrv := s.mkServer(ctx, "admin", "_platform", "a-srv")

	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, userSrv, "user", strp(f.victimUser)))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, userSrv, "user", strp(f.victimUser)), "idempotent")
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, orgSrv, "org", strp(f.victimOrg)))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, adminSrv, "all", nil))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, adminSrv, "org", strp(f.victimOrg)))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, adminSrv, "user", strp(f.victimUser)))

	var n int
	s.Require().NoError(s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM mcp_server_auto_apply`).Scan(&n))
	s.Equal(5, n)
}

// TestSeed_IgnoresInjectedOutOfScopeRules: an attacker's user/org server
// with rules aimed at 'all', the victim user, or the victim org never
// binds into the victim's new workspaces; legit rules still do.
func (s *MCPStoreIntegrationSuite) TestSeed_IgnoresInjectedOutOfScopeRules() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)

	evilUser := s.mkServer(ctx, "user", f.attackerUser, "evil-user")
	evilOrg := s.mkServer(ctx, "org", f.attackerOrg, "evil-org")
	s.injectRule(ctx, evilUser, "all", nil)
	s.injectRule(ctx, evilUser, "user", strp(f.victimUser))
	s.injectRule(ctx, evilUser, "org", strp(f.victimOrg))
	s.injectRule(ctx, evilOrg, "all", nil)
	s.injectRule(ctx, evilOrg, "org", strp(f.victimOrg))
	s.injectRule(ctx, evilOrg, "user", strp(f.victimUser))

	// Legit rules for the victim's own scope.
	plat := s.mkServer(ctx, "admin", "_platform", "platform")
	mine := s.mkServer(ctx, "user", f.victimUser, "mine")
	ours := s.mkServer(ctx, "org", f.victimOrg, "ours")
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, plat, "all", nil))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, mine, "user", strp(f.victimUser)))
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, ours, "org", strp(f.victimOrg)))

	s.Require().NoError(store.SeedWorkspaceMCPServers(ctx, f.victimWS, f.victimUser, nil))
	s.Require().NoError(store.SeedWorkspaceMCPServers(ctx, f.victimOrgWS, f.victimUser, strp(f.victimOrg)))

	s.ElementsMatch([]string{"platform", "mine"}, s.boundNames(ctx, f.victimWS))
	s.ElementsMatch([]string{"platform", "mine", "ours"}, s.boundNames(ctx, f.victimOrgWS))
	s.Equal(2, s.rawBindingCount(ctx, f.victimWS), "no out-of-scope binding row may be written")
	s.Equal(3, s.rawBindingCount(ctx, f.victimOrgWS), "no out-of-scope binding row may be written")
}

// TestBackfill_IgnoresInjectedOutOfScopeRules: backfill of an attacker's
// server with forged rules binds nowhere outside the attacker's scope;
// a legit user rule backfills only the owner's workspaces.
func (s *MCPStoreIntegrationSuite) TestBackfill_IgnoresInjectedOutOfScopeRules() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)

	evilUser := s.mkServer(ctx, "user", f.attackerUser, "evil-user")
	s.injectRule(ctx, evilUser, "all", nil)
	s.injectRule(ctx, evilUser, "user", strp(f.victimUser))
	s.injectRule(ctx, evilUser, "org", strp(f.victimOrg))
	evilOrg := s.mkServer(ctx, "org", f.attackerOrg, "evil-org")
	s.injectRule(ctx, evilOrg, "all", nil)
	s.injectRule(ctx, evilOrg, "org", strp(f.victimOrg))

	n, err := store.BackfillMCPServerAutoApply(ctx, evilUser)
	s.Require().NoError(err)
	s.Zero(n, "forged user-server rules bind nowhere but the owner's (none here besides 'all'/'org' ignored)")
	n, err = store.BackfillMCPServerAutoApply(ctx, evilOrg)
	s.Require().NoError(err)
	s.Zero(n)
	s.Zero(s.rawBindingCount(ctx, f.victimWS))
	s.Zero(s.rawBindingCount(ctx, f.victimOrgWS))

	// Legit: the attacker's own user rule reaches only the attacker's workspace.
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, evilUser, "user", strp(f.attackerUser)))
	n, err = store.BackfillMCPServerAutoApply(ctx, evilUser)
	s.Require().NoError(err)
	s.Equal(int64(1), n)
	s.Equal([]string{"evil-user"}, s.boundNames(ctx, f.attackerWS))
	s.Zero(s.rawBindingCount(ctx, f.victimWS))

	// Legit: an admin 'all' rule backfills every workspace.
	plat := s.mkServer(ctx, "admin", "_platform", "platform")
	s.Require().NoError(store.CreateMCPServerAutoApply(ctx, plat, "all", nil))
	n, err = store.BackfillMCPServerAutoApply(ctx, plat)
	s.Require().NoError(err)
	s.GreaterOrEqual(n, int64(3))
	s.Contains(s.boundNames(ctx, f.victimWS), "platform")
}

// TestGetWorkspaceMCPServers_FiltersOutOfScopeBindings: an out-of-scope
// binding already in the table (auto or explicit) is never returned to
// the injection pipeline, nor counted against the workspace quota.
func (s *MCPStoreIntegrationSuite) TestGetWorkspaceMCPServers_FiltersOutOfScopeBindings() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)

	evilUser := s.mkServer(ctx, "user", f.attackerUser, "evil-user")
	evilOrg := s.mkServer(ctx, "org", f.attackerOrg, "evil-org")
	mine := s.mkServer(ctx, "user", f.victimUser, "mine")
	ours := s.mkServer(ctx, "org", f.victimOrg, "ours")
	plat := s.mkServer(ctx, "admin", "_platform", "platform")

	s.injectBinding(ctx, evilUser, f.victimWS, "auto")
	s.injectBinding(ctx, evilOrg, f.victimWS, "explicit")
	s.injectBinding(ctx, ours, f.victimWS, "explicit") // org server → personal workspace
	s.injectBinding(ctx, mine, f.victimWS, "explicit")
	s.injectBinding(ctx, plat, f.victimWS, "auto")
	s.injectBinding(ctx, evilOrg, f.victimOrgWS, "auto")
	s.injectBinding(ctx, ours, f.victimOrgWS, "auto")

	s.ElementsMatch([]string{"mine", "platform"}, s.boundNames(ctx, f.victimWS))
	s.ElementsMatch([]string{"ours"}, s.boundNames(ctx, f.victimOrgWS))
	cnt, err := store.CountWorkspaceMCPServers(ctx, f.victimWS)
	s.Require().NoError(err)
	s.Equal(2, cnt)
}

// TestPurgeOutOfScopeMCPAutoApply removes out-of-scope rules and bindings,
// normalizes the legacy NULL-target personal rule, keeps every legit row,
// and is idempotent.
func (s *MCPStoreIntegrationSuite) TestPurgeOutOfScopeMCPAutoApply() {
	ctx := context.Background()
	store := &PgSecretStore{pool: s.pool}
	f := s.newScopeFixture(ctx)

	evilUser := s.mkServer(ctx, "user", f.attackerUser, "evil-user")
	evilOrg := s.mkServer(ctx, "org", f.attackerOrg, "evil-org")
	mine := s.mkServer(ctx, "user", f.victimUser, "mine")
	legacy := s.mkServer(ctx, "user", f.victimUser, "legacy")
	dup := s.mkServer(ctx, "user", f.victimUser, "dup")
	ours := s.mkServer(ctx, "org", f.victimOrg, "ours")
	plat := s.mkServer(ctx, "admin", "_platform", "platform")

	// Out-of-scope rules: 6 (+ 1 shadowed NULL-target duplicate).
	s.injectRule(ctx, evilUser, "all", nil)
	s.injectRule(ctx, evilUser, "user", strp(f.victimUser))
	s.injectRule(ctx, evilUser, "org", strp(f.victimOrg))
	s.injectRule(ctx, evilOrg, "all", nil)
	s.injectRule(ctx, evilOrg, "org", strp(f.victimOrg))
	s.injectRule(ctx, evilOrg, "org", nil)
	// Legacy personal rule (UI sent no targetId) → normalized, kept.
	s.injectRule(ctx, legacy, "user", nil)
	// NULL-target duplicate of an owner-targeted rule → dropped.
	s.injectRule(ctx, dup, "user", nil)
	s.injectRule(ctx, dup, "user", strp(f.victimUser))
	// Legit rules.
	s.injectRule(ctx, mine, "user", strp(f.victimUser))
	s.injectRule(ctx, ours, "org", strp(f.victimOrg))
	s.injectRule(ctx, plat, "all", nil)

	// Out-of-scope bindings: 3. Legit: 3.
	s.injectBinding(ctx, evilUser, f.victimWS, "auto")
	s.injectBinding(ctx, evilOrg, f.victimOrgWS, "auto")
	s.injectBinding(ctx, ours, f.victimWS, "explicit")
	s.injectBinding(ctx, mine, f.victimWS, "auto")
	s.injectBinding(ctx, ours, f.victimOrgWS, "auto")
	s.injectBinding(ctx, plat, f.attackerWS, "auto")

	res, err := store.PurgeOutOfScopeMCPAutoApply(ctx)
	s.Require().NoError(err)
	s.Equal(int64(6), res.RulesDeleted)
	s.Equal(int64(1), res.RulesNormalized)
	s.Equal(int64(3), res.BindingsDeleted)

	type rule struct{ server, ttype, tid string }
	rows, err := s.pool.Query(ctx, `SELECT server_id::text, target_type, COALESCE(target_id, '') FROM mcp_server_auto_apply`)
	s.Require().NoError(err)
	var got []rule
	for rows.Next() {
		var r rule
		s.Require().NoError(rows.Scan(&r.server, &r.ttype, &r.tid))
		got = append(got, r)
	}
	rows.Close()
	s.ElementsMatch([]rule{
		{legacy, "user", f.victimUser},
		{dup, "user", f.victimUser},
		{mine, "user", f.victimUser},
		{ours, "org", f.victimOrg},
		{plat, "all", ""},
	}, got)
	s.Equal(1, s.rawBindingCount(ctx, f.victimWS))
	s.Equal(1, s.rawBindingCount(ctx, f.victimOrgWS))
	s.Equal(1, s.rawBindingCount(ctx, f.attackerWS))

	// Idempotent.
	res, err = store.PurgeOutOfScopeMCPAutoApply(ctx)
	s.Require().NoError(err)
	s.Equal(MCPScopePurgeResult{}, res)

	// The normalized legacy rule now seeds the owner's new workspaces.
	s.Require().NoError(store.SeedWorkspaceMCPServers(ctx, f.victimWS, f.victimUser, nil))
	s.Contains(s.boundNames(ctx, f.victimWS), "legacy")
}
