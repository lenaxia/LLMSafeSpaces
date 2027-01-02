// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// US-50.8: the static root-key-provider deprecation warning must fire on the
// Helm-empty default (""), not only on an explicit "static". Operators who
// accept the risk can suppress it via Security.SkipMasterKeyWarning.
//
// Tests for deriveServerKey/validateMasterSecret live in app_master_key_test.go.

const us508StaticWarnSnippet = "using static root key provider"

// setValidMasterSecretUS508 sets a 32-byte master secret so newRootKeyProvider's
// static path reaches provider construction and the warning (it returns nil
// before warning when the master secret is absent — app.New rejects that
// upstream via validateMasterSecret anyway).
func setValidMasterSecretUS508(t *testing.T) {
	t.Helper()
	t.Setenv("LLMSAFESPACES_MASTER_SECRET", "abcdefghijklmnopqrstuvwxyz012345")
	t.Setenv("LLMSAFESPACES_DEK_MASTER_KEY", "")
}

func TestNewRootKeyProvider_EmptyDefault_LogsWarning(t *testing.T) {
	setValidMasterSecretUS508(t)
	cfg := &config.Config{} // RootKeyProvider == "" is the Helm default
	log, logs := logger.NewObserved()

	p := newRootKeyProvider(cfg, log)
	require.NotNil(t, p, "static provider should be constructed with a valid master secret")
	assert.Equal(t, 1, logs.FilterMessageSnippet(us508StaticWarnSnippet).Len(),
		"US-50.8 M1: empty Helm default must emit the static deprecation warning")
}

func TestNewRootKeyProvider_ExplicitStatic_LogsWarning(t *testing.T) {
	setValidMasterSecretUS508(t)
	cfg := &config.Config{}
	cfg.Security.RootKeyProvider = "static"
	log, logs := logger.NewObserved()

	p := newRootKeyProvider(cfg, log)
	require.NotNil(t, p)
	assert.Equal(t, 1, logs.FilterMessageSnippet(us508StaticWarnSnippet).Len())
}

func TestNewRootKeyProvider_SkipWarning_Suppresses(t *testing.T) {
	setValidMasterSecretUS508(t)
	cfg := &config.Config{} // empty default would normally warn
	cfg.Security.SkipMasterKeyWarning = true
	log, logs := logger.NewObserved()

	p := newRootKeyProvider(cfg, log)
	require.NotNil(t, p)
	assert.Equal(t, 0, logs.FilterMessageSnippet(us508StaticWarnSnippet).Len(),
		"SkipMasterKeyWarning must suppress the static deprecation warning")
}

func TestNewRootKeyProvider_Sealed_NoWarning(t *testing.T) {
	tmpDir := t.TempDir()
	sealedPath := filepath.Join(tmpDir, "sealed")
	passPath := filepath.Join(tmpDir, "passphrase")
	passphrase := []byte("correct-horse-battery-staple")
	require.NoError(t, os.WriteFile(passPath, passphrase, 0600))

	rootKey := make([]byte, 32)
	for i := range rootKey {
		rootKey[i] = byte(i)
	}
	require.NoError(t, secrets.SealRootKey(sealedPath, passphrase, rootKey))

	cfg := &config.Config{}
	cfg.Security.RootKeyProvider = "sealed"
	cfg.Security.SealedKeyPath = sealedPath
	cfg.Security.PassphrasePath = passPath
	log, logs := logger.NewObserved()

	p := newRootKeyProvider(cfg, log)
	require.NotNil(t, p, "sealed provider should construct from valid sealed + passphrase files")
	assert.Equal(t, 0, logs.FilterMessageSnippet(us508StaticWarnSnippet).Len(),
		"sealed provider must not emit the static deprecation warning")
}

// TestEnsureFreeTierCredential_PlaintextHasKindAndSlug pins the free-tier
// credential seed plaintext to the post-Epic-55 shape: it must include
// kind="opencode" and slug="opencode-free-tier" so that, after decrypt at
// materialize time, LLMProviderData.Validate() succeeds and the credential
// reaches opencode as a real provider in agent-config.json.
//
// Regression: PR #430 (Epic 55 backend) updated UpsertFreeTierCredential's
// DAL to insert kind+slug columns, but the bootstrap caller's plaintext
// (this function) was missed — it still constructed the legacy
// {"provider":"opencode","apiKey":"public"} JSON. On live cluster, the
// materialize loop logged
//
//	`llm-provider/: skipped — invalid LLM provider data: kind is required`
//
// because the decrypted blob's Kind field was empty. This test ensures the
// plaintext shape stays in sync with LLMProviderData.Validate().
func TestEnsureFreeTierCredential_PlaintextHasKindAndSlug(t *testing.T) {
	// Capture the ciphertext that ensureFreeTierCredential generates by
	// supplying a recording fake seeder.
	var captured []byte
	seeder := &recordingFreeTierSeeder{
		onUpsert: func(_ context.Context, ct []byte) error { captured = ct; return nil },
	}

	// Use a deterministic static KEK so we can decrypt the captured ciphertext.
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i + 1)
	}
	prov, err := secrets.NewStaticKeyProvider(kek)
	require.NoError(t, err)

	logger, _ := logger.NewObserved()

	err = ensureFreeTierCredential(context.Background(), seeder, prov, logger)
	require.NoError(t, err)
	require.NotEmpty(t, captured, "ensureFreeTierCredential must have captured ciphertext")

	// Decrypt and inspect the plaintext. US-57.1: route through the
	// provider (not raw DecryptSecret) because provider output now
	// carries the lkms:v1: prefix for CompositeProvider dispatch.
	plain, err := prov.Decrypt(context.Background(), captured)
	require.NoError(t, err)

	var pd secrets.LLMProviderData
	require.NoError(t, json.Unmarshal(plain, &pd))

	// Validate the post-Epic-55 shape.
	require.NoError(t, pd.Validate(),
		"free-tier credential plaintext must satisfy LLMProviderData.Validate(); "+
			"materialize will skip it otherwise")
	assert.Equal(t, "opencode", pd.Kind,
		"free-tier credential must declare kind=opencode")
	assert.Equal(t, "opencode-free-tier", pd.Slug,
		"free-tier credential must declare slug=opencode-free-tier so it "+
			"appears in agent-config.json as the 'opencode-free-tier' provider key")
	assert.Equal(t, "public", pd.APIKey)
}

// recordingFreeTierSeeder is a credentialSeeder that records the ciphertext
// passed to UpsertFreeTierCredential without touching any DB.
type recordingFreeTierSeeder struct {
	onUpsert func(context.Context, []byte) error
}

func (r *recordingFreeTierSeeder) UpsertFreeTierCredential(ctx context.Context, ct []byte) error {
	if r.onUpsert != nil {
		return r.onUpsert(ctx, ct)
	}
	return nil
}
func (r *recordingFreeTierSeeder) BackfillFreeTierBindings(ctx context.Context) (int64, error) {
	return 0, nil
}

// recordingBedrockSeeder is a bedrockCredentialSeeder that records calls
// without touching any DB, for ensureBedrockCredential tests.
type recordingBedrockSeeder struct {
	upserted []byte
	upserts  int
	removes  int
}

func (r *recordingBedrockSeeder) UpsertBedrockCredential(_ context.Context, ct []byte) error {
	r.upserted = ct
	r.upserts++
	return nil
}
func (r *recordingBedrockSeeder) RemoveBedrockCredential(_ context.Context) error {
	r.removes++
	return nil
}

// fakeBoolSettingsReader is a bedrockSettingsReader test double that
// returns a fixed bool for the one key ensureBedrockCredential reads.
type fakeBoolSettingsReader struct {
	value bool
	err   error
}

func (f *fakeBoolSettingsReader) GetBool(_ context.Context, key string) (bool, error) {
	if key != bedrockEnabledSettingKey {
		return false, fmt.Errorf("unexpected settings key %q", key)
	}
	return f.value, f.err
}

// TestEnsureBedrockCredential_Disabled_RemovesRatherThanUpserts pins the
// off-by-default half of the enable-flag lifecycle
// (bedrock-irsa-design-sketch.md §2 "Enable flag"): when
// credentials.bedrockEnabled is false, ensureBedrockCredential must call
// RemoveBedrockCredential (so flipping the flag back off actually
// revokes the binding) and must NOT call UpsertBedrockCredential.
func TestEnsureBedrockCredential_Disabled_RemovesRatherThanUpserts(t *testing.T) {
	seeder := &recordingBedrockSeeder{}
	settingsSvc := &fakeBoolSettingsReader{value: false}
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i + 1)
	}
	prov, err := secrets.NewStaticKeyProvider(kek)
	require.NoError(t, err)
	logger, _ := logger.NewObserved()

	err = ensureBedrockCredential(context.Background(), seeder, settingsSvc, prov, logger)
	require.NoError(t, err)
	assert.Equal(t, 1, seeder.removes, "disabled flag must call RemoveBedrockCredential")
	assert.Equal(t, 0, seeder.upserts, "disabled flag must NOT call UpsertBedrockCredential")
}

// TestEnsureBedrockCredential_Enabled_PlaintextShape pins the seeded
// plaintext's shape when credentials.bedrockEnabled is true: IsIRSABacked
// true, no APIKey, a Region, and ModelAllowlist/Models auto-derived from
// secrets.BedrockInvokeModelIDs (the §2 "two allowlists" auto-derive
// decision) — it must also satisfy LLMProviderData.Validate() so
// materialize never skips it with "kind is required"-style errors the
// way TestEnsureFreeTierCredential_PlaintextHasKindAndSlug guards against
// for the free-tier credential.
func TestEnsureBedrockCredential_Enabled_PlaintextShape(t *testing.T) {
	seeder := &recordingBedrockSeeder{}
	settingsSvc := &fakeBoolSettingsReader{value: true}
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i + 1)
	}
	prov, err := secrets.NewStaticKeyProvider(kek)
	require.NoError(t, err)
	logger, _ := logger.NewObserved()

	err = ensureBedrockCredential(context.Background(), seeder, settingsSvc, prov, logger)
	require.NoError(t, err)
	require.Equal(t, 1, seeder.upserts, "enabled flag must call UpsertBedrockCredential exactly once")
	assert.Equal(t, 0, seeder.removes, "enabled flag must NOT call RemoveBedrockCredential")
	require.NotEmpty(t, seeder.upserted)

	plain, err := prov.Decrypt(context.Background(), seeder.upserted)
	require.NoError(t, err)

	var pd secrets.LLMProviderData
	require.NoError(t, json.Unmarshal(plain, &pd))

	require.NoError(t, pd.Validate(),
		"bedrock credential plaintext must satisfy LLMProviderData.Validate(); "+
			"materialize will skip it otherwise")
	assert.Equal(t, "bedrock", pd.Kind)
	assert.Equal(t, "amazon-bedrock", pd.Slug,
		"Slug MUST be the literal \"amazon-bedrock\" — both harnesses dispatch their "+
			"native Bedrock provider only when the provider-map key matches this exact "+
			"string (verified against pinned opencode and pi upstream source)")
	assert.True(t, pd.IsIRSABacked, "must declare isIRSABacked=true")
	assert.Empty(t, pd.APIKey, "must carry no stored apiKey — the pod's own IRSA identity is the credential")
	assert.Equal(t, bedrockDefaultRegion, pd.Region)
	assert.ElementsMatch(t, secrets.BedrockInvokeModelIDs, pd.ModelAllowlist,
		"ModelAllowlist must be auto-derived from secrets.BedrockInvokeModelIDs (the two-allowlists decision)")
	gotModelIDs := make([]string, len(pd.Models))
	for i, m := range pd.Models {
		gotModelIDs[i] = m.ID
	}
	assert.ElementsMatch(t, secrets.BedrockInvokeModelIDs, gotModelIDs,
		"Models must carry the same auto-derived allowlist")
}

// TestResolveBedrockInvokeModelIDs_DynamicEnv pins the dynamic-derivation
// fix for the 2026-12-22 live incident (CDK's IAM allowlist and the
// app's hardcoded secrets.BedrockInvokeModelIDs drifted across separate
// deploy cadences): BEDROCK_INVOKE_MODEL_IDS, when set to a comma-
// separated list, is honored VERBATIM — including a value that
// deliberately differs from secrets.BedrockInvokeModelIDs, proving the
// env var is the real source read, not just an alias for the hardcoded
// list. Comma-separated, not JSON — see resolveBedrockInvokeModelIDs's
// doc comment for the 2026-12-23 incident (a JSON-array-shaped string
// does not survive Flux's postBuild substitution into a quoted
// HelmRelease scalar) this format change fixes.
func TestResolveBedrockInvokeModelIDs_DynamicEnv(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", "us.anthropic.claude-sonnet-5-5,us.anthropic.claude-opus-5-5")
	logger, _ := logger.NewObserved()

	got := resolveBedrockInvokeModelIDs(logger)

	assert.Equal(t, []string{"us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"}, got)
	assert.NotEqual(t, secrets.BedrockInvokeModelIDs, got,
		"this test's env value must differ from the hardcoded list, or it cannot distinguish "+
			"'the dynamic path is wired' from 'the fallback happened to match'")
}

// TestResolveBedrockInvokeModelIDs_DynamicEnv_ToleratesWhitespace pins
// that a comma-separated value with incidental whitespace around
// entries (e.g. a hand-edited ConfigMap, or a template that joins with
// ", ") still parses to the exact trimmed IDs.
func TestResolveBedrockInvokeModelIDs_DynamicEnv_ToleratesWhitespace(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", " us.anthropic.claude-sonnet-5-5 , us.anthropic.claude-opus-5-5 ")
	logger, _ := logger.NewObserved()

	got := resolveBedrockInvokeModelIDs(logger)

	assert.Equal(t, []string{"us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"}, got)
}

// TestResolveBedrockInvokeModelIDs_FallsBackWhenUnset pins the backward-
// compatibility guarantee: a cluster whose ops-prod values predate this
// change (no BEDROCK_INVOKE_MODEL_IDS in the ConfigMap at all) must not
// silently lose Bedrock access.
func TestResolveBedrockInvokeModelIDs_FallsBackWhenUnset(t *testing.T) {
	logger, _ := logger.NewObserved()
	got := resolveBedrockInvokeModelIDs(logger)
	assert.Equal(t, secrets.BedrockInvokeModelIDs, got)
}

// TestResolveBedrockInvokeModelIDs_FallsBackOnJSONArray is the direct
// regression test for the real 2026-12-23 live incident: a value that
// LOOKS like the old JSON-array format (e.g. surviving from a stale
// ConfigMap, or a template that still JSON.stringify's) must degrade to
// the hardcoded allowlist rather than be split on commas into
// bracket-and-quote-mangled garbage IDs. json.Unmarshal of this string
// would have succeeded before this fix; comma-splitting it instead
// yields literal entries like `["us.anthropic.claude-sonnet-5-5"` —
// every one of which fails secrets.IsBedrockModelID-shape expectations and
// would silently seed a broken credential, so this must fall back, not
// just avoid crashing.
func TestResolveBedrockInvokeModelIDs_FallsBackOnJSONArray(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", `["us.anthropic.claude-sonnet-5-5","us.anthropic.claude-opus-5-5"]`)
	logger, _ := logger.NewObserved()
	got := resolveBedrockInvokeModelIDs(logger)
	assert.Equal(t, secrets.BedrockInvokeModelIDs, got,
		"a JSON-array-shaped value must not be comma-split into mangled IDs; it must fall back cleanly")
	for _, id := range got {
		assert.NotContains(t, id, `"`, "no entry in the fallback list may carry a stray quote character")
		assert.NotContains(t, id, "[", "no entry in the fallback list may carry a stray bracket character")
	}
}

// TestResolveBedrockInvokeModelIDs_FallsBackOnWhitespaceOnly pins
// fail-safe behavior on a value that is present but carries no real
// entries (e.g. a ConfigMap key set to a single space, or the
// Go-%v-formatted garbage string from the 2026-12-23 incident reduced
// to its blank-entries edge case) — Bedrock must degrade to the
// known-good hardcoded list rather than seed a credential with no
// models at all.
func TestResolveBedrockInvokeModelIDs_FallsBackOnWhitespaceOnly(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", "  ,  ,")
	logger, _ := logger.NewObserved()
	got := resolveBedrockInvokeModelIDs(logger)
	assert.Equal(t, secrets.BedrockInvokeModelIDs, got)
}

// TestEnsureBedrockCredential_UsesDynamicModelIDs proves the dynamic
// value actually reaches the seeded credential's plaintext end to end
// (not just resolveBedrockInvokeModelIDs in isolation) — the real
// regression this change closes.
func TestEnsureBedrockCredential_UsesDynamicModelIDs(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", "us.anthropic.claude-haiku-5-5")
	seeder := &recordingBedrockSeeder{}
	settingsSvc := &fakeBoolSettingsReader{value: true}
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i + 1)
	}
	prov, err := secrets.NewStaticKeyProvider(kek)
	require.NoError(t, err)
	logger, _ := logger.NewObserved()

	err = ensureBedrockCredential(context.Background(), seeder, settingsSvc, prov, logger)
	require.NoError(t, err)
	require.NotEmpty(t, seeder.upserted)

	plain, err := prov.Decrypt(context.Background(), seeder.upserted)
	require.NoError(t, err)
	var pd secrets.LLMProviderData
	require.NoError(t, json.Unmarshal(plain, &pd))

	assert.Equal(t, []string{"us.anthropic.claude-haiku-5-5"}, pd.ModelAllowlist,
		"the seeded credential's ModelAllowlist must come from BEDROCK_INVOKE_MODEL_IDS, "+
			"not the hardcoded secrets.BedrockInvokeModelIDs, when the env var is set")
	require.Len(t, pd.Models, 1)
	assert.Equal(t, "us.anthropic.claude-haiku-5-5", pd.Models[0].ID)
}

// cdkBedrockInvokeModelIDsValue is the exact BEDROCK_INVOKE_MODEL_IDS
// ConfigMap value llmsafespaces-aws-cdk PR #25 emits (pinned there in
// test/stacks.test.ts). Cross-repo, no automated pin: if the CDK value
// changes, update this literal AND secrets.BedrockInvokeModelIDs.
const cdkBedrockInvokeModelIDsValue = "us.anthropic.claude-sonnet-5-5,us.anthropic.claude-sonnet-5-6,us.anthropic.claude-opus-5-5,us.anthropic.claude-haiku-5-5,us.openai.gpt-6.2-sol,us.openai.gpt-6.3-astra,global.anthropic.claude-sonnet-5-5,global.anthropic.claude-sonnet-5-6,global.anthropic.claude-opus-5-5,global.anthropic.claude-haiku-5-5,global.anthropic.claude-fable-5-2,global.openai.gpt-6.2-sol,global.openai.gpt-6.3-astra"

// TestResolveBedrockInvokeModelIDs_CDKValue_MatchesFallback pins the
// two halves of the "two allowlists" lockstep together: the CDK-emitted
// env value (mixed-vendor, dotted OpenAI model segments) parses to
// EXACTLY the hardcoded fallback, so a cluster with and without the
// ConfigMap key seeds the same Bedrock model set.
func TestResolveBedrockInvokeModelIDs_CDKValue_MatchesFallback(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", cdkBedrockInvokeModelIDsValue)
	logger, _ := logger.NewObserved()
	assert.Equal(t, secrets.BedrockInvokeModelIDs, resolveBedrockInvokeModelIDs(logger),
		"the CDK ConfigMap value and the hardcoded fallback must stay in lockstep")
}

// TestEnsureBedrockCredential_OpenAIProfiles_SeedValidCredential is the
// end-to-end seed path for the OpenAI-on-Bedrock profiles: the
// mixed-vendor env value reaches the encrypted plaintext verbatim and
// the result passes LLMProviderData.Validate (materialize would
// otherwise skip the whole credential).
func TestEnsureBedrockCredential_OpenAIProfiles_SeedValidCredential(t *testing.T) {
	t.Setenv("BEDROCK_INVOKE_MODEL_IDS", "global.openai.gpt-6.2-sol,us.openai.gpt-6.3-astra,global.anthropic.claude-fable-5-2")
	seeder := &recordingBedrockSeeder{}
	settingsSvc := &fakeBoolSettingsReader{value: true}
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i + 1)
	}
	prov, err := secrets.NewStaticKeyProvider(kek)
	require.NoError(t, err)
	logger, _ := logger.NewObserved()

	require.NoError(t, ensureBedrockCredential(context.Background(), seeder, settingsSvc, prov, logger))
	plain, err := prov.Decrypt(context.Background(), seeder.upserted)
	require.NoError(t, err)
	var pd secrets.LLMProviderData
	require.NoError(t, json.Unmarshal(plain, &pd))
	require.NoError(t, pd.Validate())
	want := []string{"global.openai.gpt-6.2-sol", "us.openai.gpt-6.3-astra", "global.anthropic.claude-fable-5-2"}
	assert.Equal(t, want, pd.ModelAllowlist)
	got := make([]string, len(pd.Models))
	for i, m := range pd.Models {
		got[i] = m.ID
		spec, declared := secrets.LookupBedrockModelSpec(m.ID)
		if !declared {
			assert.Empty(t, m.Label, "%s: an ID the platform table does not declare gets no guessed label", m.ID)
			assert.Zero(t, m.ContextLimit, "%s: no guessed limit", m.ID)
			continue
		}
		// tsk-gilded-harvest-notices: the declared name/limits ride the
		// seed (a bare ID reaches pi as a 128k default window).
		assert.Equal(t, spec.Name, m.Label, m.ID)
		assert.Equal(t, spec.ContextLimit, m.ContextLimit, m.ID)
		assert.Equal(t, spec.OutputLimit, m.OutputLimit, m.ID)
	}
	assert.Equal(t, want, got)
	for _, id := range pd.ModelAllowlist {
		assert.True(t, secrets.IsBedrockModelID(id), "%q must classify as a Bedrock ID", id)
	}
}

// TestEnsureBedrockCredential_SettingsReadError_Propagates ensures a
// failure to read the gating setting is surfaced, not silently treated
// as disabled or enabled.
func TestEnsureBedrockCredential_SettingsReadError_Propagates(t *testing.T) {
	seeder := &recordingBedrockSeeder{}
	settingsSvc := &fakeBoolSettingsReader{err: fmt.Errorf("db unavailable")}
	logger, _ := logger.NewObserved()

	err := ensureBedrockCredential(context.Background(), seeder, settingsSvc, nil, logger)
	require.Error(t, err)
	assert.Equal(t, 0, seeder.upserts)
	assert.Equal(t, 0, seeder.removes)
}
