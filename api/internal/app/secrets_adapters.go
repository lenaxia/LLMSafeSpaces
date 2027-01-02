// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"golang.org/x/crypto/bcrypt"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/agentpush"
	"github.com/lenaxia/llmsafespaces/api/internal/services/secretsreconcile"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/types"

	gcpKMS "cloud.google.com/go/kms/apiv1"
	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"google.golang.org/api/option"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// workspaceOwnerVerifierAdapter and its local OrgMembershipChecker interface
// were removed in design 0041 Story 2. WorkspaceAccessMiddleware is now the
// single ownership gate for every /:id workspace route (including bindings,
// env, and the API-side reload-secrets route), and the user provider-credential bind/unbind
// routes — which live outside /:id — are wired directly against
// workspace.Service.ResolveWorkspace + CheckOwnership in app.New. The old
// adapter lacked the D5 creator-membership re-check that CheckOwnership
// carries, so consolidating onto the canonical path also closes that gap.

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

type apiKeyStoreAdapter struct {
	db interfaces.DatabaseService
}

func (a *apiKeyStoreAdapter) ListAPIKeysWithDecrypt(ctx context.Context, userID string) ([]*secrets.APIKeyRecord, error) {
	keys, err := a.db.ListAPIKeysWithDecrypt(ctx, userID)
	if err != nil {
		return nil, err
	}
	var records []*secrets.APIKeyRecord
	for _, k := range keys {
		records = append(records, &secrets.APIKeyRecord{
			ID:            k.ID,
			WrappedDEK:    k.WrappedDEK,
			KekSalt:       k.KekSalt,
			KeyCiphertext: k.KeyCiphertext,
			DecryptAccess: k.DecryptAccess,
		})
	}
	return records, nil
}

func (a *apiKeyStoreAdapter) UpdateAPIKeyDEK(ctx context.Context, keyID string, wrappedDEK, kekSalt []byte, synced bool) error {
	return a.db.UpdateAPIKeyDEK(ctx, keyID, wrappedDEK, kekSalt, synced)
}

// bcryptPasswordUpdater updates the bcrypt hash on password reset.
type bcryptPasswordUpdater struct {
	db interfaces.DatabaseService
}

func (u *bcryptPasswordUpdater) UpdatePasswordHash(ctx context.Context, userID string, newPassword []byte) error {
	hash, err := bcrypt.GenerateFromPassword(newPassword, 12)
	if err != nil {
		return err
	}
	hashStr := string(hash)
	return u.db.UpdateUser(ctx, userID, types.UserUpdates{PasswordHash: &hashStr})
}

// newPurposeProvider constructs a per-purpose RootKeyProvider from the master
// KEK via deriveServerKey (US-50.2). Each purpose string ("provider-credentials",
// "org-credentials") produces a cryptographically independent key via HKDF. Used
// at boot to wire handlers and services with provider-bound encrypt/decrypt.
// Returns nil when deriveServerKey yields no key (master secret not configured).
//
// US-57.1 D7: when KMS is configured for this purpose, returns a
// CompositeProvider with the KMS provider as primary and the local static
// provider as fallback (for legacy rows during migration).
//
// Fail-closed: when RootKeyProvider is explicitly "aws-kms" but KMS
// construction fails (bad credentials, missing ARN, network error), this
// function returns nil — NOT a silent fallback to local. The caller
// (app.New) must refuse to boot when a security-critical provider is
// nil, preventing the operator from unknowingly running without KMS
// protection they explicitly configured.
func newPurposeProvider(cfg *config.Config, log *logger.Logger, purpose string) secrets.RootKeyProvider {
	if cfg == nil || (cfg.Security.RootKeyProvider != "aws-kms" && cfg.Security.RootKeyProvider != "gcp-kms") {
		return newLocalPurposeProvider(purpose)
	}
	// KMS is explicitly configured — fail-closed on any error.
	kmsPurpose := kmsPurposeMap[purpose]
	local := newLocalPurposeProvider(purpose)

	var kmsProv secrets.RootKeyProvider
	switch cfg.Security.RootKeyProvider {
	case "aws-kms":
		keyArn := cfg.Security.KMS.AWS.KeyArns[kmsPurpose]
		if keyArn == "" {
			log.Error("AWS KMS enabled but no key ARN configured for purpose — refusing to boot",
				nil, "purpose", purpose, "kmsPurpose", kmsPurpose)
			return nil
		}
		var err error
		kmsProv, err = newAWSKMSProvider(cfg, keyArn)
		if err != nil {
			log.Error("failed to initialize AWS KMS provider — refusing to boot",
				err, "purpose", purpose, "keyArn", keyArn)
			return nil
		}
	case "gcp-kms":
		keyName := cfg.Security.KMS.GCP.KeyNames[kmsPurpose]
		if keyName == "" {
			log.Error("GCP KMS enabled but no key name configured for purpose — refusing to boot",
				nil, "purpose", purpose, "kmsPurpose", kmsPurpose)
			return nil
		}
		var err error
		kmsProv, err = newGPCKMSProvider(cfg, keyName)
		if err != nil {
			log.Error("failed to initialize GCP KMS provider — refusing to boot",
				err, "purpose", purpose, "keyName", keyName)
			return nil
		}
	default:
		log.Error("unknown KMS provider type — refusing to boot",
			nil, "provider", cfg.Security.RootKeyProvider)
		return nil
	}

	composite, err := buildKMSProvider(kmsProv, local)
	if err != nil {
		log.Error("failed to construct composite provider — refusing to boot",
			err, "purpose", purpose)
		return nil
	}
	return composite
}

// buildKMSProvider constructs the final RootKeyProvider for a KMS-primary
// deployment. When `local` (the legacy fallback for pre-KMS rows) is
// non-nil, the result is a CompositeProvider that routes Decrypt by
// ciphertext prefix — primary handles new KMS writes, fallback handles
// legacy un-prefixed and lkms:v1:-prefixed rows during/after migration.
//
// When `local` is nil (the operator has unmounted the master-secret file
// after running migrate-kek to completion — Epic 57 US-57.2 workflow
// step 7), the result is the bare KMS provider. Wrapping it in a
// primary-only CompositeProvider would be a no-op (Encrypt already
// delegates to primary; Decrypt routes only by the primary's prefix).
// Returning the bare provider also avoids the legacy-fallback path
// entirely, which matters because NewCompositeProvider now refuses a
// nil fallback — that guard turns the post-migration cleanup step into
// a boot-time error rather than a runtime panic on the first legacy
// row. The Audit* methods on MigrationCoordinator are the safe-to-
// remove-fallback gate; this branch is what makes removal work once
// that gate passes.
func buildKMSProvider(kmsProv, local secrets.RootKeyProvider) (secrets.RootKeyProvider, error) {
	if local == nil {
		// Primary-only — no legacy rows to decrypt.
		return kmsProv, nil
	}
	return secrets.NewCompositeProvider(kmsProv, local)
}

// kmsPurposeMap translates the internal purpose strings used by
// deriveServerKey to the key-ARN map keys in KMSConfig.KeyArns (D4).
var kmsPurposeMap = map[string]string{
	"provider-credentials": "providerCredentials",
	"org-credentials":      "orgCredentials",
	"master-kek":           "masterKek",
}

// newLocalPurposeProvider is the pre-US-57.1 implementation of
// newPurposeProvider — HKDF-derived static key per purpose. Retained
// as the fallback path for non-KMS deployments and as the composite's
// fallback provider during KMS migration.
func newLocalPurposeProvider(purpose string) secrets.RootKeyProvider {
	key := deriveServerKey(purpose)
	if key == nil {
		return nil
	}
	p, err := secrets.NewStaticKeyProvider(key)
	if err != nil {
		return nil
	}
	return p
}

// newAWSKMSProvider constructs an AWSKMSProvider from the config's AWS
// credentials file and region. Shared across all per-purpose KMS
// providers — each gets its own instance with a different key ARN.
func newAWSKMSProvider(cfg *config.Config, keyArn string) (*secrets.AWSKMSProvider, error) {
	awsCfg, err := awsConfig.LoadDefaultConfig(context.Background(),
		awsConfig.WithRegion(cfg.Security.KMS.AWS.Region),
		awsConfig.WithSharedCredentialsFiles([]string{cfg.Security.KMS.AWS.CredentialsFile}),
	)
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}
	client := kms.NewFromConfig(awsCfg)
	return secrets.NewAWSKMSProvider(client, keyArn), nil
}

// newGPCKMSProvider constructs a GPCKMSProvider from the config's GCP
// service-account JSON file. Each per-purpose KMS provider gets its own
// instance with a different key resource name.
func newGPCKMSProvider(cfg *config.Config, keyName string) (*secrets.GPCKMSProvider, error) {
	credsOpt := option.WithAuthCredentialsFile(option.ServiceAccount, cfg.Security.KMS.GCP.CredentialsFile)
	client, err := gcpKMS.NewKeyManagementClient(context.Background(), credsOpt)
	if err != nil {
		return nil, fmt.Errorf("creating GCP KMS client: %w", err)
	}
	return secrets.NewGPCKMSProvider(client, keyName), nil
}

func newRootKeyProvider(cfg *config.Config, log *logger.Logger) secrets.RootKeyProvider {
	provider := cfg.Security.RootKeyProvider
	switch provider {
	case "aws-kms", "gcp-kms":
		// US-57.1/57.3 D7: KMS-backed root key provider. The "master-kek"
		// purpose maps to the KMS key from the config; the local static
		// provider is the fallback for legacy rows.
		return newPurposeProvider(cfg, log, "master-kek")
	case "sealed":
		if cfg.Security.SealedKeyPath == "" || cfg.Security.PassphrasePath == "" {
			log.Error("sealed root key provider requires both sealedKeyPath and passphrasePath", nil)
			return nil
		}
		p, err := secrets.NewSealedKeyProvider(cfg.Security.SealedKeyPath, cfg.Security.PassphrasePath)
		if err != nil {
			log.Error("failed to initialize sealed root key provider", err)
			return nil
		}
		return p
	case "static", "":
		mk := dekMasterKey()
		if mk == nil {
			return nil
		}
		p, err := secrets.NewStaticKeyProvider(mk)
		if err != nil {
			log.Error("failed to initialize static root key provider", err)
			return nil
		}
		if !cfg.Security.SkipMasterKeyWarning {
			log.Warn("using static root key provider — intended for development only; use the sealed provider in production (see pkg/secrets/README.md)")
		}
		return p
	default:
		log.Error("unknown root key provider", nil, "provider", provider)
		return nil
	}
}

// Env vars holding the master KEK. The file-path var (US-50.1) is preferred so
// the KEK is never exposed via /proc/1/environ; the value vars are retained for
// one release as a deprecated fallback for non-Helm deployments.
const (
	masterSecretFileEnv   = "LLMSAFESPACES_MASTER_SECRET_FILE"
	masterSecretValueEnv  = "LLMSAFESPACES_MASTER_SECRET"
	masterSecretLegacyEnv = "LLMSAFESPACES_DEK_MASTER_KEY"
)

// dekMasterKey derives the DEK cache encryption key from the master secret.
// Uses HKDF with purpose-specific context so each derived key is independent.
func dekMasterKey() []byte {
	return deriveServerKey("dek-cache")
}

// decodeMasterRaw turns a raw secret string into key material bytes. A valid
// even-length hex string is decoded to bytes; anything else is used as raw
// bytes (Helm randAlphaNum, base64, etc.). Returns nil only for an empty
// string. It does NOT enforce a minimum length so that callers (the file
// loader + validateMasterSecret) can distinguish "present but too short"
// from "missing" for precise diagnostics. Side-effect-free.
func decodeMasterRaw(raw string) []byte {
	if raw == "" {
		return nil
	}
	if decoded, err := hex.DecodeString(raw); err == nil {
		return decoded // valid hex path
	}
	return []byte(raw) // raw bytes path
}

// decodeMasterMaterial turns a raw secret string into key material suitable
// for HKDF/AES-256-GCM: decodeMasterRaw plus the 32-byte minimum. Returns nil
// if empty or shorter than 32 bytes. Side-effect-free.
func decodeMasterMaterial(raw string) []byte {
	m := decodeMasterRaw(raw)
	if len(m) < 32 { // AES-256-GCM requires 32 bytes minimum
		return nil
	}
	return m
}

// loadMasterSecretMaterials reads the master KEK from the file mount(s)
// referenced by LLMSAFESPACES_MASTER_SECRET_FILE (US-50.1). The value is a
// colon-separated list of paths so a rotation window (US-50.4/US-50.5) can
// mount old + new key files at once; the entries are returned in file order
// with the LAST file treated as the highest (active) version.
//
// Each file holds a single value — the key material as either hex (>=64 chars)
// or raw bytes (>=32 bytes), whitespace-trimmed. Files that are missing or
// unreadable are skipped. A file that is PRESENT but decodes to fewer than 32
// bytes (including empty/whitespace-only content) is INCLUDED as a short or
// nil entry so validateMasterSecret can report the precise diagnostic and the
// system fails closed — never silently continuing with an earlier key during a
// rotation window where the active file was mis-mounted.
//
// Returns nil when the env var is unset. Side-effect-free (no logging):
// validateMasterSecret in app.go is responsible for startup diagnostics.
func loadMasterSecretMaterials() [][]byte {
	pathList := os.Getenv(masterSecretFileEnv)
	if pathList == "" {
		return nil
	}
	var out [][]byte
	for _, p := range strings.Split(pathList, ":") {
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p) //nolint:gosec // G703: path is operator-configured (Helm-mounted Secret volume via LLMSAFESPACES_MASTER_SECRET_FILE), not user input
		if err != nil {
			continue // missing/unreadable file: skip (validateMasterSecret reports the empty result)
		}
		// Always append the decoded material, even when nil (empty file): presence
		// must be preserved so an empty/short active file fails closed at validation
		// rather than being silently dropped (which would fall back to an earlier key).
		out = append(out, decodeMasterRaw(strings.TrimSpace(string(data))))
	}
	return out
}

// activeMasterSecret returns the master KEK material to derive purpose keys
// from. The file mount (US-50.1) is preferred; the active key is the highest
// version (last file). If no file material is available it falls back to the
// legacy value env vars (LLMSAFESPACES_MASTER_SECRET then LLMSAFESPACES_DEK_MASTER_KEY)
// for one release. Returns nil when no usable source is configured.
// Side-effect-free.
func activeMasterSecret() []byte {
	if materials := loadMasterSecretMaterials(); len(materials) > 0 {
		active := materials[len(materials)-1]
		if len(active) >= 32 {
			return active
		}
		// Active file material is too short — a misconfiguration validateMasterSecret
		// reports at boot; return nil here so callers fail closed rather than derive
		// from a weak key.
		return nil
	}
	if raw := os.Getenv(masterSecretValueEnv); raw != "" {
		return decodeMasterMaterial(raw)
	}
	if raw := os.Getenv(masterSecretLegacyEnv); raw != "" {
		return decodeMasterMaterial(raw)
	}
	return nil
}

// deriveServerKey derives a 32-byte purpose-scoped key from the master KEK
// using HKDF-SHA256. Each purpose string produces an independent key.
//
// Source preference (US-50.1): file mount (LLMSAFESPACES_MASTER_SECRET_FILE)
// first, then the legacy value env vars as a one-release fallback.
//
// Returns nil if no usable source is configured or the material decodes below
// the 32-byte AES-256-GCM minimum.
//
// This function is intentionally side-effect-free (no logging). It is passed
// by reference as secrets.AdminKeyDeriver; callers that need diagnostics must
// inspect the sources independently (see validateMasterSecret in app.go).
// The derivation itself is secrets.DeriveServerKey — the single HKDF export
// shared with the rotate-kek / migrate-kek CLIs (issue #832), pinned
// byte-for-byte by the golden fixtures in pkg/secrets/testdata.
func deriveServerKey(purpose string) []byte {
	master := activeMasterSecret()
	if master == nil {
		return nil
	}
	return secrets.DeriveServerKey(master, purpose)
}

// k8sWorkspaceGetterAdapter adapts the K8s client to the handlers.WorkspaceGetter interface.
type k8sWorkspaceGetterAdapter struct {
	client    *kubernetes.Client
	namespace string
}

func (a *k8sWorkspaceGetterAdapter) GetWorkspace(ctx context.Context, id string) (*v1.Workspace, error) {
	v1Client, err := a.client.LlmsafespacesV1()
	if err != nil {
		return nil, fmt.Errorf("initialize LLMSafespacesV1 client: %w", err)
	}
	return v1Client.Workspaces(a.namespace).Get(ctx, id, metav1.GetOptions{})
}

// workspaceCRDListerClient is the list-capable seam the reconcile
// loop's Active-workspace enumeration needs.
type workspaceCRDListerClient interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1.WorkspaceList, error)
}

// k8sWorkspaceListerAdapter satisfies workspaceCRDListerClient via the
// shared Kubernetes client.
type k8sWorkspaceListerAdapter struct {
	client    *kubernetes.Client
	namespace string
}

func (a *k8sWorkspaceListerAdapter) List(ctx context.Context, opts metav1.ListOptions) (*v1.WorkspaceList, error) {
	v1Client, err := a.client.LlmsafespacesV1()
	if err != nil {
		return nil, fmt.Errorf("initialize LLMSafespacesV1 client: %w", err)
	}
	return v1Client.Workspaces(a.namespace).List(ctx, opts)
}

// activeWorkspaceListPageSize bounds each CRD list page (paginated so a
// 1,000+ fleet never produces one giant apiserver response).
const activeWorkspaceListPageSize = 500

// k8sActiveWorkspaceLister enumerates Active workspaces for the
// secretsreconcile loop. Phase is NOT field-selectable on status, so
// pages are listed and filtered in memory; pagination follows
// ListMeta.Continue so the full fleet is walked regardless of size.
type k8sActiveWorkspaceLister struct {
	client    workspaceCRDListerClient
	namespace string
	logger    pkginterfaces.LoggerInterface
}

func (l *k8sActiveWorkspaceLister) ListActiveWorkspaces(ctx context.Context) ([]secretsreconcile.ActiveWorkspace, error) {
	var out []secretsreconcile.ActiveWorkspace
	opts := metav1.ListOptions{Limit: activeWorkspaceListPageSize}
	for {
		list, err := l.client.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list workspaces (namespace %s): %w", l.namespace, err)
		}
		for i := range list.Items {
			ws := &list.Items[i]
			if ws.Status.Phase != v1.WorkspacePhaseActive {
				continue
			}
			out = append(out, secretsreconcile.ActiveWorkspace{
				WorkspaceID: ws.Name,
				OwnerUserID: ws.Spec.Owner.UserID,
				SpawnedRev:  spawnedRevOf(ws),
			})
		}
		if list.Continue == "" {
			return out, nil
		}
		opts.Continue = list.Continue
	}
}

func spawnedRevOf(ws *v1.Workspace) string {
	if ws.Status.SecretsDelivery == nil {
		return ""
	}
	return ws.Status.SecretsDelivery.SpawnedRev
}

// reconcileNotifyAdapter adapts *agentpush.Service to the
// secretsreconcile.Notifier seam (same dependency-inversion shape as
// wsAgentPusherAdapter): the reconcile package declares the interface
// it needs and stays independent of agentpush.
type reconcileNotifyAdapter struct {
	pusher *agentpush.Service
}

func (a *reconcileNotifyAdapter) Notify(ctx context.Context, userID, workspaceID string) error {
	_, err := a.pusher.Notify(ctx, userID, workspaceID)
	return err
}

// workspaceCRDGetter is the minimal interface needed by secretsPodIPResolver.
// Defined here (rather than reusing handlers.WorkspaceGetter) to keep the
// dependency direction one-way: app depends on handlers, not the other way.
type workspaceCRDGetter interface {
	GetWorkspace(ctx context.Context, id string) (*v1.Workspace, error)
}

// dbOwnerLookup is the minimal interface needed to verify workspace ownership
// for the secrets reload path. We require the database lookup (rather than
// trusting the CRD's spec.owner) because the API treats PostgreSQL as the
// authority for ownership at the API layer.
type dbOwnerLookup interface {
	GetWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
}

// secretsPodIPResolver resolves the pod IP for a workspace owned by a given
// user. Returns ("", nil) if the workspace is not owned by the caller, is
// not Active, has no PodIP yet, or the apiserver/DB is transiently
// unavailable. The handler treats every empty result as errNoRunningPod
// (409 Conflict) so the response shape is uniform across "you don't own
// this workspace" / "doesn't exist" / "DB is having a bad day" — this is
// deliberate: we do not want to leak workspace existence cross-user via
// status-code differences.
//
// Transient-failure errors (DB or apiserver blips) are still observable
// to operators because the resolver logs them at Warn before returning
// empty. Without that log a Postgres outage would produce silent 409s
// across the fleet with no signal in the API logs (Finding 2 in worklog
// 0094 follow-up audit).
//
// This adapter exists because handlers.SecretsHandler.SetPodIPResolver was
// never called from app.New — see Bug 1 in worklog 0085. Without it the
// API-side reload-secrets endpoint returned 503 unconditionally and SetBindings'
// auto-push silently failed.
type secretsPodIPResolver struct {
	crd    workspaceCRDGetter
	db     dbOwnerLookup
	logger pkginterfaces.LoggerInterface
}

func newSecretsPodIPResolver(crd workspaceCRDGetter, db dbOwnerLookup, logger pkginterfaces.LoggerInterface) *secretsPodIPResolver {
	return &secretsPodIPResolver{crd: crd, db: db, logger: logger}
}

func (r *secretsPodIPResolver) GetWorkspacePodIP(ctx context.Context, userID, workspaceID string) (string, error) {
	if userID == "" || workspaceID == "" {
		return "", nil
	}

	// Ownership check: if the middleware has already validated ownership for
	// this workspace (all HTTP routes on idGroup), trust its decision — it
	// includes the D5 creator-membership and D6 org-admin checks that the
	// legacy meta.UserID comparison below lacks. For non-HTTP callers (none
	// today, but defensively), fall through to the DB-based check.
	if cm, ok := types.WorkspaceMetaFromCtx(ctx); !ok || cm == nil || cm.ID != workspaceID {
		if r.db != nil {
			meta, err := r.db.GetWorkspace(ctx, workspaceID)
			if err != nil {
				if r.logger != nil {
					r.logger.Warn("secretsPodIPResolver: DB lookup failed; downgrading to no-running-pod",
						"workspaceID", workspaceID, "error", err.Error())
				}
				return "", nil
			}
			if meta == nil || meta.UserID != userID {
				return "", nil
			}
		}
	}

	ws, err := r.crd.GetWorkspace(ctx, workspaceID)
	if err != nil {
		// Workspace CR missing or apiserver error — caller treats as
		// "no running pod"; do not surface raw K8s errors upstream.
		// Logged at Debug because CR-not-found is the common case for
		// freshly-created or terminating workspaces.
		if r.logger != nil {
			r.logger.Debug("secretsPodIPResolver: CRD lookup failed",
				"workspaceID", workspaceID, "error", err.Error())
		}
		return "", nil
	}
	if ws == nil || ws.Status.Phase != v1.WorkspacePhaseActive {
		return "", nil
	}
	return ws.Status.PodIP, nil
}

// credentialSeeder is the narrow interface for free-tier credential seeding.
type credentialSeeder interface {
	UpsertFreeTierCredential(ctx context.Context, ciphertext []byte) error
	BackfillFreeTierBindings(ctx context.Context) (int64, error)
}

// ensureFreeTierCredential upserts the platform free-tier opencode credential
// at API startup and backfills bindings for existing workspaces. Idempotent.
func ensureFreeTierCredential(ctx context.Context, seeder credentialSeeder, provider secrets.RootKeyProvider, logger pkginterfaces.LoggerInterface) error {
	if provider == nil {
		return fmt.Errorf("admin RootKeyProvider not configured; skipping free-tier credential seed")
	}
	// Epic 55 plaintext shape: kind + slug instead of provider. The slug
	// MUST match the value the DAL inserts into provider_credentials.slug
	// (see UpsertFreeTierCredential's INSERT in pkg/secrets/pg_credential_store.go)
	// so the column-level identity and the encrypted-blob identity agree.
	// LLMProviderData.Validate() rejects the credential at materialize time
	// otherwise, with `kind is required` — see TestEnsureFreeTierCredential_PlaintextHasKindAndSlug.
	plaintext := []byte(`{"kind":"opencode","slug":"opencode-free-tier","apiKey":"public"}`)
	ciphertext, err := provider.Encrypt(ctx, plaintext)
	if err != nil {
		return fmt.Errorf("encrypt free-tier key: %w", err)
	}
	if err := seeder.UpsertFreeTierCredential(ctx, ciphertext); err != nil {
		return fmt.Errorf("upsert free-tier credential: %w", err)
	}
	// Backfill existing workspaces that lack the free-tier binding.
	backfilled, err := seeder.BackfillFreeTierBindings(ctx)
	if err != nil {
		logger.Warn("free-tier backfill failed (non-fatal)", "error", err.Error())
	} else if backfilled > 0 {
		logger.Info("free-tier backfill complete", "workspacesBackfilled", backfilled)
	}
	return nil
}

// bedrockCredentialSeeder is the narrow interface for admin/org-level
// Bedrock-via-IRSA credential seeding — distinct from credentialSeeder
// (the free-tier interface) because the enable flag can also turn the
// credential back OFF, which the free-tier path has no equivalent for.
type bedrockCredentialSeeder interface {
	UpsertBedrockCredential(ctx context.Context, ciphertext []byte) error
	RemoveBedrockCredential(ctx context.Context) error
}

// bedrockSettingsReader is the narrow interface ensureBedrockCredential
// needs from *settings.InstanceService — just enough to read the one
// gating flag, so the test double below does not need a full fake
// InstanceService + InstanceStore.
type bedrockSettingsReader interface {
	GetBool(ctx context.Context, key string) (bool, error)
}

// bedrockEnabledSettingKey is the admin/org-level enable flag
// (bedrock-irsa-design-sketch.md §2 "Enable flag", §4 rollout step 4:
// "land the admin/org-level 'Bedrock enabled' setting... off by
// default"). See pkg/settings/schema.go's credentials.bedrockEnabled
// definition for the full rationale.
const bedrockEnabledSettingKey = "credentials.bedrockEnabled"

// ensureBedrockCredential reconciles the platform Bedrock-via-IRSA admin
// credential against the credentials.bedrockEnabled instance setting at
// API startup, mirroring ensureFreeTierCredential's shape (admin-owned
// credential, upserted idempotently) but with a genuine on/off lifecycle
// the free-tier credential does not need: the flag starts false (design's
// "off by default"), and flipping it back to false must actually revoke
// the workspaces' Bedrock binding, not just stop offering new ones — hence
// RemoveBedrockCredential rather than merely skipping the upsert.
//
// Per decision #3/#9 in the implementation task (no APIKey stored; the
// pod's own IRSA identity is the credential; the IAM policy's model-ARN
// list is the source of truth for ModelAllowlist): the seeded
// LLMProviderData sets IsIRSABacked=true, leaves APIKey empty, and
// populates Models/ModelAllowlist directly from
// secrets.BedrockInvokeModelIDs (the single source of truth shared with
// llmsafespaces-aws-cdk's IAM policy) — auto-derived at the one point
// this credential is ever written, so the "two allowlists" can never
// drift (bedrock-irsa-design-sketch.md §2).
//
// Slug is literally "amazon-bedrock", NOT an arbitrary identifier —
// this is load-bearing, verified against both harnesses' real pinned
// upstream source (opencode v1.18.10's packages/opencode/src/provider/
// provider.ts:295 reads `config.provider?.["amazon-bedrock"]` by exact
// key; pi v1.8.0's packages/ai/src/providers/amazon-bedrock.ts registers
// `createProvider({id: "amazon-bedrock", ...})` and every credential/
// region-resolution path in bedrock-converse-stream.ts is reached only
// through that provider object, keyed by that same id in the Models
// registry). Slug is also the literal provider-map key both harnesses'
// writers use (pkg/agent/opencode/configwriter.go's cfg.Provider[p.Slug],
// pkg/agent/pi/configwriter.go's providers[p.ID]) — any other slug value
// would render as an unrelated, unknown custom provider and neither
// harness's native SigV4/AWS-SDK-credential-chain logic would ever
// engage, silently breaking Bedrock-via-IRSA for both harnesses despite
// every other field being correct.
// resolveBedrockInvokeModelIDs returns the real, currently-enabled Bedrock
// model allowlist. CDK/IAM is the single source of truth for this list
// (user decision 2026-12-22: it has to be defined somewhere, and the IAM
// policy's resource ARNs are the real, AWS-enforced boundary) — this
// function reads it from BEDROCK_INVOKE_MODEL_IDS, a JSON array the
// cluster-config ConfigMap carries (llmsafespaces-aws-cdk's
// ClusterStack.bedrockInvokeModelIds -> PlatformStack's ConfigMap write ->
// helm/values.yaml's bedrock.invokeModelIds -> this env var), rather than
// a second, hand-synced Go slice that can silently drift from what IAM
// actually permits — exactly the failure mode a 2026-12-22 live incident
// hit (the app's own BedrockInvokeModelIDs slice was updated in source
// but the IAM-granting CDK change and the app's compiled binary landed on
// different deploy cadences, so the two were briefly, invisibly
// inconsistent).
//
// Falls back to secrets.BedrockInvokeModelIDs (the historical hardcoded
// list) when the env var is unset or fails to parse — a cluster running
// an ops-prod values file from before this change exists, or a local/dev
// environment with no ConfigMap wiring at all, must not silently lose
// Bedrock access. The fallback is logged at Warn so an operator notices
// the ConfigMap wiring is missing, rather than assuming the dynamic path
// is already in effect.
// resolveBedrockInvokeModelIDs reads the CDK/IAM-derived Bedrock model
// allowlist from BEDROCK_INVOKE_MODEL_IDS, a comma-separated list of
// model IDs (NOT JSON — see the 2026-12-23 incident this format change
// fixes, below), falling back to the hardcoded secrets.BedrockInvokeModelIDs
// slice when the env var is unset, empty, or every entry is blank.
//
// Comma-separated, not JSON: the ConfigMap value was originally
// JSON.stringify'd in CDK (a genuinely valid JSON array string, e.g.
// ["us.anthropic.claude-opus-5-5",...]), substituted into the
// HelmRelease's quoted `invokeModelIds: "${BEDROCK_INVOKE_MODEL_IDS}"`
// value via Flux's postBuild substituteFrom. Flux substitution is a raw
// TEXT replacement performed BEFORE YAML parsing — substituting a
// "[...]"-shaped string inside an already-quoted YAML scalar produced a
// YAML flow SEQUENCE, not a string: Helm's `.Values.bedrock.invokeModelIds`
// held an actual []interface{}, and its `| quote` template function
// rendered that slice with Go's default %v formatting
// ("[us.anthropic... us.anthropic...]", space-separated, unquoted) —
// confirmed live via `kubectl logs` showing exactly that string failing
// this function's json.Unmarshal with "invalid character 'u'". A
// comma-separated plain string has no YAML-significant characters
// ("[", "]", '"') to be reinterpreted by the substitution, so it
// survives the HelmRelease's quoted scalar unchanged — same format
// class as the already-working BEDROCK_INVOKE_ROLE_ARN (a single ARN
// string, never hit this because it was never array-shaped).
func resolveBedrockInvokeModelIDs(logger pkginterfaces.LoggerInterface) []string {
	raw := os.Getenv("BEDROCK_INVOKE_MODEL_IDS")
	if raw == "" {
		return secrets.BedrockInvokeModelIDs
	}
	// Explicit rejection of a JSON-array-shaped value (not just "comma-
	// split it and hope"): the 2026-12-22 format genuinely looked like
	// this, and comma-splitting it verbatim would silently produce
	// quote-and-bracket-mangled IDs ([\"us.anthropic...\" instead of
	// us.anthropic...) that pass this function but are wrong in every
	// consumer — a worse failure than falling back, because it looks
	// superficially like 5 real entries instead of 0.
	trimmedRaw := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmedRaw, "[") && strings.HasSuffix(trimmedRaw, "]") {
		if logger != nil {
			logger.Warn("resolveBedrockInvokeModelIDs: BEDROCK_INVOKE_MODEL_IDS looks JSON-array-shaped (stale format or a YAML-substitution artifact); falling back to the hardcoded allowlist",
				"raw", raw)
		}
		return secrets.BedrockInvokeModelIDs
	}
	var ids []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	if len(ids) == 0 {
		if logger != nil {
			logger.Warn("resolveBedrockInvokeModelIDs: BEDROCK_INVOKE_MODEL_IDS parsed to an empty list; falling back to the hardcoded allowlist",
				"raw", raw)
		}
		return secrets.BedrockInvokeModelIDs
	}
	return ids
}

func ensureBedrockCredential(ctx context.Context, seeder bedrockCredentialSeeder, settingsSvc bedrockSettingsReader, provider secrets.RootKeyProvider, logger pkginterfaces.LoggerInterface) error {
	enabled, err := settingsSvc.GetBool(ctx, bedrockEnabledSettingKey)
	if err != nil {
		return fmt.Errorf("read %s: %w", bedrockEnabledSettingKey, err)
	}
	if !enabled {
		if err := seeder.RemoveBedrockCredential(ctx); err != nil {
			return fmt.Errorf("remove bedrock credential (flag disabled): %w", err)
		}
		return nil
	}
	if provider == nil {
		return fmt.Errorf("admin RootKeyProvider not configured; skipping bedrock credential seed")
	}

	modelIDs := resolveBedrockInvokeModelIDs(logger)
	pd := secrets.LLMProviderData{
		Kind:           "bedrock",
		Slug:           bedrockProviderSlug,
		Region:         bedrockDefaultRegion,
		IsIRSABacked:   true,
		ModelAllowlist: append([]string(nil), modelIDs...),
	}
	for _, id := range modelIDs {
		// The IAM allowlist carries IDs only; the declared name and
		// limits come from the platform's per-model table (a bare ID
		// reaches pi as a 128k default — tsk-gilded-harvest-notices).
		pd.Models = append(pd.Models, secrets.EnrichBedrockModel(secrets.LLMModelConfig{ID: id}))
	}
	if err := pd.Validate(); err != nil {
		// Defensive: a construction bug here must not silently seed an
		// invalid credential that materialize would skip with no visible
		// error until a user notices Bedrock missing from their config.
		return fmt.Errorf("bedrock credential plaintext failed Validate(): %w", err)
	}
	plaintext, err := json.Marshal(pd)
	if err != nil {
		return fmt.Errorf("marshal bedrock credential plaintext: %w", err)
	}
	ciphertext, err := provider.Encrypt(ctx, plaintext)
	if err != nil {
		return fmt.Errorf("encrypt bedrock credential: %w", err)
	}
	if err := seeder.UpsertBedrockCredential(ctx, ciphertext); err != nil {
		return fmt.Errorf("upsert bedrock credential: %w", err)
	}
	// Log the REAL seeded list (modelIDs, from resolveBedrockInvokeModelIDs
	// above), not the hardcoded secrets.BedrockInvokeModelIDs fallback --
	// confirmed live (2026-12-23) that this line was misleadingly
	// stale: the dynamic env var path was genuinely active and seeding
	// the correct (larger, global.*-inclusive) list, while this log
	// line kept reporting the hardcoded 5-entry list regardless,
	// because it referenced the package var directly instead of the
	// resolved value already in scope.
	logger.Info("bedrock_irsa_credential_seeded", "models", modelIDs, "region", bedrockDefaultRegion)
	return nil
}

// bedrockProviderSlug is the literal provider identity both harnesses'
// built-in Bedrock integrations are keyed to — see ensureBedrockCredential's
// doc comment for the verified-from-source evidence. MUST equal
// "amazon-bedrock" exactly; this is not a cosmetic choice.
const bedrockProviderSlug = "amazon-bedrock"

// bedrockDefaultRegion is the AWS region the seeded Bedrock-via-IRSA
// credential declares. Matches the region the IAM policy's inference-
// profile ARNs are scoped to (llmsafespaces-aws-cdk's
// BEDROCK_INVOKE_MODEL_ARNS, deployed to us-west-2 per
// cdk.context.json's llmsafespaces:region). Not read from config today
// because this platform deploys to exactly one region per CDK stage;
// revisit if/when that changes.
const bedrockDefaultRegion = "us-west-2"
