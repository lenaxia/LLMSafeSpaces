// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// dbKeyStoreAdapter is an in-memory KeyStore used by app-level wiring
// tests so they don't need a Postgres instance. It is NOT used in
// production: app.New refuses to start if pgxpool initialisation fails.
//
// Concurrency: guarded by a mutex so future tests running with
// t.Parallel() do not race; correctness is otherwise irrelevant
// because every call within a single goroutine reads/writes the same
// map atomically under the lock.
type dbKeyStoreAdapter struct {
	mu      sync.Mutex
	memKeys map[string]*secrets.UserKeyRecord
}

func (a *dbKeyStoreAdapter) GetUserKey(_ context.Context, userID string) (*secrets.UserKeyRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.memKeys == nil {
		return nil, nil
	}
	r, ok := a.memKeys[userID]
	if !ok {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (a *dbKeyStoreAdapter) CreateUserKey(_ context.Context, record *secrets.UserKeyRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.memKeys == nil {
		a.memKeys = make(map[string]*secrets.UserKeyRecord)
	}
	cp := *record
	a.memKeys[record.UserID] = &cp
	return nil
}

func (a *dbKeyStoreAdapter) UpdateWrappedDEK(_ context.Context, userID string, wrappedDEK []byte, salt []byte, keyVersion int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.memKeys == nil {
		return nil
	}
	r, ok := a.memKeys[userID]
	if !ok {
		return nil
	}
	r.WrappedDEK = wrappedDEK
	r.Salt = salt
	r.KeyVersion = keyVersion
	return nil
}

// dbSecretStoreAdapter is an in-memory SecretStore used by app-level
// wiring tests. NOT used in production: app.New refuses to start if
// pgxpool initialisation fails, which would otherwise be the only
// caller of this adapter.
//
// Concurrency: guarded by a mutex so future tests running with
// t.Parallel() do not race. The audit slice is bounded so a long test
// run does not grow without bound.
type dbSecretStoreAdapter struct {
	mu        sync.Mutex
	secrets   map[string]*secrets.UserSecret
	bindings  map[string][]string
	autoBound map[string]map[string]struct{} // workspace -> auto (bind_source=global_default) secret ids
	revisions map[string]adapterRevisionRow
	audit     []*secrets.AuditEntry
}

type adapterRevisionRow struct {
	seq  int64
	hash string
}

// maxAdapterAuditEntries caps the in-memory audit slice. Production
// uses pg-backed audit storage so this only affects test-suite memory
// footprint; without the cap a long test run accumulates audit entries
// without bound.
const maxAdapterAuditEntries = 4096

// init lazy-initializes maps. Caller must already hold a.mu.
func (a *dbSecretStoreAdapter) init() {
	if a.secrets == nil {
		a.secrets = make(map[string]*secrets.UserSecret)
		a.bindings = make(map[string][]string)
		a.autoBound = make(map[string]map[string]struct{})
	}
}

func (a *dbSecretStoreAdapter) CreateSecret(_ context.Context, secret *secrets.UserSecret) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	for _, s := range a.secrets {
		if s.UserID == secret.UserID && s.Name == secret.Name {
			return &duplicateErr{secret.Name}
		}
	}
	if secret.ID == "" {
		secret.ID = generateID()
	}
	cp := *secret
	a.secrets[secret.ID] = &cp
	return nil
}

func (a *dbSecretStoreAdapter) GetSecret(_ context.Context, userID, secretID string) (*secrets.UserSecret, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	s, ok := a.secrets[secretID]
	if !ok || s.UserID != userID {
		return nil, nil
	}
	cp := *s
	return &cp, nil
}

func (a *dbSecretStoreAdapter) GetSecretByName(_ context.Context, userID, name string) (*secrets.UserSecret, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	for _, s := range a.secrets {
		if s.UserID == userID && s.Name == name {
			cp := *s
			return &cp, nil
		}
	}
	return nil, nil
}

func (a *dbSecretStoreAdapter) ListSecrets(_ context.Context, userID string) ([]*secrets.UserSecret, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	var result []*secrets.UserSecret
	for _, s := range a.secrets {
		if s.UserID == userID {
			cp := *s
			result = append(result, &cp)
		}
	}
	return result, nil
}

func (a *dbSecretStoreAdapter) ListGlobalDefaultSecrets(_ context.Context, userID string) ([]*secrets.UserSecret, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	var result []*secrets.UserSecret
	for _, s := range a.secrets {
		if s.UserID == userID && s.GlobalDefault {
			cp := *s
			result = append(result, &cp)
		}
	}
	return result, nil
}

func (a *dbSecretStoreAdapter) UpdateSecret(_ context.Context, secret *secrets.UserSecret) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	if _, ok := a.secrets[secret.ID]; !ok {
		return &notFoundErr{secret.ID}
	}
	cp := *secret
	a.secrets[secret.ID] = &cp
	return nil
}

func (a *dbSecretStoreAdapter) ReEncryptUserSecrets(ctx context.Context, userID string, newKeyVersion int, transform func([]byte) ([]byte, error), commit func(context.Context) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	updates := make(map[string][]byte)
	for id, s := range a.secrets {
		if s.UserID != userID {
			continue
		}
		newCT, err := transform(s.Ciphertext)
		if err != nil {
			return err
		}
		updates[id] = newCT
	}
	if commit != nil {
		// Drop the lock so commit's downstream callbacks can re-enter
		// the adapter without deadlocking. The mutation phase below
		// re-acquires and re-validates each id (a concurrent
		// DeleteSecret during the unlocked window could have removed
		// rows from a.secrets — without re-validation we'd nil-deref
		// on the next line).
		a.mu.Unlock()
		err := commit(ctx)
		a.mu.Lock()
		if err != nil {
			return err
		}
	}
	for id, newCT := range updates {
		s, ok := a.secrets[id]
		if !ok || s == nil {
			// Concurrent DeleteSecret removed this row during the
			// commit-callback window. Skip silently — the secret no
			// longer exists, so nothing to re-encrypt.
			continue
		}
		s.Ciphertext = newCT
		s.KeyVersion = newKeyVersion
	}
	return nil
}

func (a *dbSecretStoreAdapter) DeleteSecret(_ context.Context, userID, secretID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	s, ok := a.secrets[secretID]
	if !ok || s.UserID != userID {
		return &notFoundErr{secretID}
	}
	delete(a.secrets, secretID)
	for wsID, sids := range a.bindings {
		var filtered []string
		for _, sid := range sids {
			if sid != secretID {
				filtered = append(filtered, sid)
			}
		}
		a.bindings[wsID] = filtered
	}
	return nil
}

func (a *dbSecretStoreAdapter) SetBindings(_ context.Context, workspaceID string, secretIDs []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	a.bindings[workspaceID] = secretIDs
	// A manual replace-set is the user's explicit claim over the whole
	// set: any prior auto rows for this workspace are gone with it.
	// (The reconcile loop re-asserts current global defaults on its
	// next pass.)
	delete(a.autoBound, workspaceID)
	return nil
}

func (a *dbSecretStoreAdapter) AddBindings(_ context.Context, workspaceID string, secretIDs []string) error {
	if len(secretIDs) == 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	existing := a.bindings[workspaceID]
	seen := make(map[string]struct{}, len(existing)+len(secretIDs))
	for _, id := range existing {
		seen[id] = struct{}{}
	}
	for _, id := range secretIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		existing = append(existing, id)
	}
	a.bindings[workspaceID] = existing
	return nil
}

// SyncGlobalDefaultBindings mirrors the PgSecretStore contract for the
// in-memory dev-mode store: insert missing auto rows, remove auto rows
// whose secret is not in secretIDs, never touch manual rows. A secret
// whose row pre-exists as manual is shadowed exactly as ON CONFLICT DO
// NOTHING shadows it in Postgres: the row stays manual forever, so a
// later flag flip can never remove it.
func (a *dbSecretStoreAdapter) SyncGlobalDefaultBindings(_ context.Context, workspaceID string, secretIDs []string) ([]string, []string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	want := make(map[string]struct{}, len(secretIDs))
	for _, sid := range secretIDs {
		want[sid] = struct{}{}
	}
	auto := a.autoBound[workspaceID]
	if auto == nil {
		auto = make(map[string]struct{})
	}
	existing := a.bindings[workspaceID]
	inList := make(map[string]struct{}, len(existing))
	for _, sid := range existing {
		inList[sid] = struct{}{}
	}

	var added, removed []string
	next := existing[:0:0]
	for _, sid := range existing {
		if _, isAuto := auto[sid]; isAuto {
			if _, isWant := want[sid]; !isWant {
				delete(auto, sid)
				removed = append(removed, sid)
				continue
			}
		}
		next = append(next, sid)
	}
	for sid := range want {
		if _, ok := inList[sid]; !ok {
			// Only rows the sync itself inserts become auto — a
			// pre-existing manual row is the stronger claim.
			next = append(next, sid)
			auto[sid] = struct{}{}
			added = append(added, sid)
		}
	}
	if len(next) > 0 {
		a.bindings[workspaceID] = next
	} else {
		delete(a.bindings, workspaceID)
	}
	if len(auto) > 0 {
		a.autoBound[workspaceID] = auto
	} else {
		delete(a.autoBound, workspaceID)
	}
	return added, removed, nil
}

func (a *dbSecretStoreAdapter) GetBindings(_ context.Context, workspaceID string) ([]*secrets.UserSecret, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	sids := a.bindings[workspaceID]
	var result []*secrets.UserSecret
	for _, sid := range sids {
		if s, ok := a.secrets[sid]; ok {
			cp := *s
			result = append(result, &cp)
		}
	}
	return result, nil
}

func (a *dbSecretStoreAdapter) GetBindingsForSecret(_ context.Context, secretID string) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	var ws []string
	for wsID, sids := range a.bindings {
		for _, sid := range sids {
			if sid == secretID {
				ws = append(ws, wsID)
			}
		}
	}
	return ws, nil
}

func (a *dbSecretStoreAdapter) LogAudit(_ context.Context, entry *secrets.AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.audit = append(a.audit, entry)
	// Bound the slice — drop oldest when we exceed the cap. The cap
	// is large enough for any realistic test run but small enough to
	// keep memory bounded in long-running suites.
	if len(a.audit) > maxAdapterAuditEntries {
		drop := len(a.audit) - maxAdapterAuditEntries
		a.audit = a.audit[drop:]
	}
	return nil
}

func (a *dbSecretStoreAdapter) QueryAudit(_ context.Context, userID string, _ secrets.AuditQuery) ([]*secrets.AuditEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var result []*secrets.AuditEntry
	for _, e := range a.audit {
		if e.UserID == userID {
			result = append(result, e)
		}
	}
	return result, nil
}

// --- CredentialStore + RevisionStore surface (in-memory, for wiring
// tests that exercise ForceRevokeSecret / manifest paths) ---

func (a *dbSecretStoreAdapter) GetWorkspaceCredentials(context.Context, string) ([]secrets.CredentialBinding, error) {
	return nil, nil
}

func (a *dbSecretStoreAdapter) UpsertFreeTierCredential(context.Context, []byte) error { return nil }

func (a *dbSecretStoreAdapter) UpsertBedrockCredential(context.Context, []byte) error { return nil }

func (a *dbSecretStoreAdapter) RemoveBedrockCredential(context.Context) error { return nil }

func (a *dbSecretStoreAdapter) SeedWorkspaceCredentials(context.Context, string, string, *string) error {
	return nil
}

func (a *dbSecretStoreAdapter) BindCredentialToAllUserWorkspaces(context.Context, string, string) error {
	return nil
}

func (a *dbSecretStoreAdapter) HasUserProviderCredential(context.Context, string, string) (bool, error) {
	return false, nil
}

func (a *dbSecretStoreAdapter) GetWorkspaceMCPServers(context.Context, string) ([]secrets.MCPServerBindingRow, error) {
	return nil, nil
}

func (a *dbSecretStoreAdapter) CurrentRevision(_ context.Context, workspaceID string) (int64, string, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revisions == nil {
		return 0, "", false, nil
	}
	row, ok := a.revisions[workspaceID]
	if !ok {
		return 0, "", false, nil
	}
	return row.seq, row.hash, true, nil
}

func (a *dbSecretStoreAdapter) EnsureRevision(_ context.Context, workspaceID, manifestHash string) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revisions == nil {
		a.revisions = make(map[string]adapterRevisionRow)
	}
	if row, ok := a.revisions[workspaceID]; ok && row.hash == manifestHash {
		return row.seq, nil
	}
	next := a.revisions[workspaceID].seq + 1
	a.revisions[workspaceID] = adapterRevisionRow{seq: next, hash: manifestHash}
	return next, nil
}

type duplicateErr struct{ name string }

func (e *duplicateErr) Error() string { return "duplicate secret: " + e.name }
func (e *duplicateErr) Unwrap() error { return secrets.ErrDuplicateSecret }

type notFoundErr struct{ id string }

func (e *notFoundErr) Error() string { return "not found: " + e.id }
func (e *notFoundErr) Unwrap() error { return secrets.ErrSecretNotFound }

func generateID() string {
	b := make([]byte, 16)
	// crypto/rand.Read is documented to never fail on Linux/macOS in
	// practice, but if entropy is somehow unavailable we'd produce
	// id collisions. Panic rather than silently degrading.
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("generateID: crypto/rand.Read failed: %v", err))
	}
	return fmt.Sprintf("%x", b)
}
