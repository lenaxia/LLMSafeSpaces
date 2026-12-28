// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	// Create a temporary config file
	content := `
server:
  host: "127.0.0.1"
  port: 8080
  shutdownTimeout: 30s

kubernetes:
  configPath: "/path/to/kubeconfig"
  inCluster: false
  namespace: "test-namespace"
  podName: "test-pod"
  leaderElection:
    enabled: true
    leaseDuration: 15s
    renewDeadline: 10s
    retryPeriod: 2s

database:
  host: "localhost"
  port: 5432
  user: "testuser"
  password: "testpass"
  database: "testdb"
  sslMode: "disable"
  maxOpenConns: 10
  maxIdleConns: 5
  connMaxLifetime: 5m

redis:
  host: "localhost"
  port: 6379
  password: "testpass"
  db: 0
  poolSize: 10

auth:
  jwtSecret: "test-secret"
  tokenDuration: 24h
  apiKeyPrefix: "lsp_"

logging:
  level: "debug"
  development: true
  encoding: "console"

rateLimiting:
  enabled: true
  limits:
    default:
      requests: 100
      window: 1h
`
	tmpfile, err := os.CreateTemp("", "config-*.yaml")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer os.Remove(tmpfile.Name())

	if _, err := tmpfile.Write([]byte(content)); err != nil {
		t.Fatalf("Failed to write to temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("Failed to close temp file: %v", err)
	}

	// Test loading from file
	cfg, err := Load(tmpfile.Name())
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	// Verify loaded values
	if cfg.Server.Host != "127.0.0.1" {
		t.Errorf("Expected Server.Host to be '127.0.0.1', got '%s'", cfg.Server.Host)
	}
	if cfg.Server.Port != 8080 {
		t.Errorf("Expected Server.Port to be 8080, got %d", cfg.Server.Port)
	}
	if cfg.Server.ShutdownTimeout != 30*time.Second {
		t.Errorf("Expected Server.ShutdownTimeout to be 30s, got %v", cfg.Server.ShutdownTimeout)
	}

	if cfg.Kubernetes.Namespace != "test-namespace" {
		t.Errorf("Expected Kubernetes.Namespace to be 'test-namespace', got '%s'", cfg.Kubernetes.Namespace)
	}

	if cfg.Database.Host != "localhost" {
		t.Errorf("Expected Database.Host to be 'localhost', got '%s'", cfg.Database.Host)
	}
	if cfg.Database.Password != "testpass" {
		t.Errorf("Expected Database.Password to be 'testpass', got '%s'", cfg.Database.Password)
	}

	// Test environment variable override
	os.Setenv("LLMSAFESPACES_DATABASE_PASSWORD", "envpass")
	defer os.Unsetenv("LLMSAFESPACES_DATABASE_PASSWORD")

	cfg, err = Load(tmpfile.Name())
	if err != nil {
		t.Fatalf("Failed to load config with env vars: %v", err)
	}

	if cfg.Database.Password != "envpass" {
		t.Errorf("Expected Database.Password to be overridden to 'envpass', got '%s'", cfg.Database.Password)
	}
}

func TestLoadConfigError(t *testing.T) {
	// Test with non-existent file
	_, err := Load("non-existent-file.yaml")
	if err == nil {
		t.Error("Expected error when loading non-existent file, got nil")
	}
}

// ---- Epic 34 US-34.1: RememberMeDuration and CookieName config tests ----

func writeMinimalConfig(t *testing.T, authExtra string) string {
	t.Helper()
	content := `
server:
  host: "127.0.0.1"
  port: 8080
  shutdownTimeout: 30s
kubernetes:
  configPath: "/path/to/kubeconfig"
  inCluster: false
  namespace: "test-namespace"
  podName: "test-pod"
  leaderElection:
    enabled: true
    leaseDuration: 15s
    renewDeadline: 10s
    retryPeriod: 2s
database:
  host: "localhost"
  port: 5432
  user: "testuser"
  password: "testpass"
  database: "testdb"
  sslMode: "disable"
  maxOpenConns: 10
  maxIdleConns: 5
  connMaxLifetime: 5m
redis:
  host: "localhost"
  port: 6379
  password: ""
  db: 0
  poolSize: 10
auth:
  jwtSecret: "test-secret"
  tokenDuration: 24h
  apiKeyPrefix: "lsp_"
` + authExtra + `
logging:
  level: "debug"
  development: true
  encoding: "console"
rateLimiting:
  enabled: true
  limits:
    default:
      requests: 100
      window: 1h
`
	f, err := os.CreateTemp("", "config-epic34-*.yaml")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })
	return f.Name()
}

func TestConfig_RememberMeDuration_DefaultFromYAML(t *testing.T) {
	path := writeMinimalConfig(t, "  rememberMeDuration: 720h\n  cookieName: lsp_session\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.RememberMeDuration != 720*time.Hour {
		t.Errorf("expected RememberMeDuration=720h, got %v", cfg.Auth.RememberMeDuration)
	}
}

func TestConfig_CookieName_DefaultFromYAML(t *testing.T) {
	path := writeMinimalConfig(t, "  cookieName: lsp_session\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.CookieName != "lsp_session" {
		t.Errorf("expected CookieName=lsp_session, got %q", cfg.Auth.CookieName)
	}
}

func TestConfig_RememberMeDuration_EnvOverride(t *testing.T) {
	t.Setenv("LLMSAFESPACES_AUTH_REMEMBEREDURATION", "168h")
	path := writeMinimalConfig(t, "  rememberMeDuration: 720h\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.RememberMeDuration != 168*time.Hour {
		t.Errorf("expected RememberMeDuration=168h from env, got %v", cfg.Auth.RememberMeDuration)
	}
}

func TestConfig_RememberMeDuration_InvalidEnvIgnored(t *testing.T) {
	t.Setenv("LLMSAFESPACES_AUTH_REMEMBEREDURATION", "not-a-duration")
	path := writeMinimalConfig(t, "  rememberMeDuration: 720h\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.RememberMeDuration != 720*time.Hour {
		t.Errorf("invalid env value should be ignored; expected 720h from YAML, got %v", cfg.Auth.RememberMeDuration)
	}
}

func TestConfig_RememberMeDuration_ZeroEnvIgnored(t *testing.T) {
	t.Setenv("LLMSAFESPACES_AUTH_REMEMBEREDURATION", "0")
	path := writeMinimalConfig(t, "  rememberMeDuration: 720h\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.RememberMeDuration != 720*time.Hour {
		t.Errorf("zero env value should be ignored (d > 0 guard); expected 720h from YAML, got %v", cfg.Auth.RememberMeDuration)
	}
}

// TestConfig_ProxyRequestBuffer_EnvOverrides was deleted with the request-buffer subsystem
// (#828 final batch — its only consumer, the raw-proxy transport, is gone).

// TestConfig_ProxyRequestBuffer_InvalidEnvIgnored was deleted with the request-buffer subsystem
// (#828 final batch — its only consumer, the raw-proxy transport, is gone).

// TestConfig_Turnstile_DisabledIsDefault: with no Turnstile env vars
// set, Load() succeeds and Enabled=false — the SDK entry point is a
// no-op unless the operator opts in.
func TestConfig_Turnstile_DisabledIsDefault(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Turnstile.Enabled {
		t.Fatal("expected Turnstile.Enabled=false by default")
	}
}

// TestConfig_Turnstile_EnabledWithSecretIsValid: standard prod
// configuration — enabled + secret + default verify URL.
func TestConfig_Turnstile_EnabledWithSecretIsValid(t *testing.T) {
	t.Setenv("LLMSAFESPACES_TURNSTILE_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_TURNSTILE_SECRETKEY", "0xtest_secret")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if !cfg.Turnstile.Enabled {
		t.Error("expected Turnstile.Enabled=true from env")
	}
	if cfg.Turnstile.SecretKey != "0xtest_secret" {
		t.Errorf("expected SecretKey='0xtest_secret', got %q", cfg.Turnstile.SecretKey)
	}
	if cfg.Turnstile.VerifyURL != "https://challenges.cloudflare.com/turnstile/v0/siteverify" {
		t.Errorf("expected default VerifyURL, got %q", cfg.Turnstile.VerifyURL)
	}
}

// TestConfig_Turnstile_EnabledWithoutSecretFailsClosed: the whole
// point of the fail-closed guard is to refuse to start with an
// unusable Turnstile config. Load() must return an error, not silently
// leave Enabled=true with an empty secret.
func TestConfig_Turnstile_EnabledWithoutSecretFailsClosed(t *testing.T) {
	t.Setenv("LLMSAFESPACES_TURNSTILE_ENABLED", "true")
	// Deliberately do NOT set LLMSAFESPACES_TURNSTILE_SECRETKEY.
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err == nil {
		t.Fatalf("expected Load to fail-closed with enabled+empty-secret; got cfg=%+v", cfg)
	}
	if !strings.Contains(err.Error(), "turnstile.enabled") || !strings.Contains(err.Error(), "secretKey") {
		t.Errorf("error message should mention turnstile+secret; got: %v", err)
	}
}

// TestConfig_Turnstile_VerifyURLOverride: operators can point at a
// non-default endpoint (e.g. a test server) via env.
func TestConfig_Turnstile_VerifyURLOverride(t *testing.T) {
	t.Setenv("LLMSAFESPACES_TURNSTILE_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_TURNSTILE_SECRETKEY", "0xtest_secret")
	t.Setenv("LLMSAFESPACES_TURNSTILE_VERIFYURL", "http://127.0.0.1:9999/verify")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Turnstile.VerifyURL != "http://127.0.0.1:9999/verify" {
		t.Errorf("expected env-override VerifyURL, got %q", cfg.Turnstile.VerifyURL)
	}
}

// TestConfig_Workspace_DefaultStorageClass_Empty asserts the field parses
// to "" when the `workspace:` block is absent from config.yaml. This is
// the "let admin configure via UI" path — app.go must not call
// SetHelmOverrides in this case.
func TestConfig_Workspace_DefaultStorageClass_Empty(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Workspace.DefaultStorageClass != "" {
		t.Errorf("expected empty DefaultStorageClass by default, got %q", cfg.Workspace.DefaultStorageClass)
	}
}

// TestConfig_Workspace_ResourceCaps_DefaultToControllerFlags: with no
// `workspace:` block (an old ConfigMap, or a non-Helm deployment) the API's
// resource caps equal the controller webhook's flag defaults (16000m /
// 65536Mi) — the API never runs uncapped while the webhook is capped.
func TestConfig_Workspace_ResourceCaps_DefaultToControllerFlags(t *testing.T) {
	cfg, err := Load(writeMinimalConfig(t, ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Workspace.MaxCPUMillicores != 16000 || cfg.Workspace.MaxMemoryMi != 65536 {
		t.Errorf("caps = %d/%d, want 16000/65536", cfg.Workspace.MaxCPUMillicores, cfg.Workspace.MaxMemoryMi)
	}
}

// TestConfig_Workspace_ResourceCaps_FromYAML: the Helm-rendered values
// (webhooks.maxWorkspace* → workspace.max*) win, including 0 (disabled).
func TestConfig_Workspace_ResourceCaps_FromYAML(t *testing.T) {
	path := writeMinimalConfig(t, "")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	raw = append(raw, []byte("\nworkspace:\n  maxCPUMillicores: 8000\n  maxMemoryMi: 0\n")...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Workspace.MaxCPUMillicores != 8000 || cfg.Workspace.MaxMemoryMi != 0 {
		t.Errorf("caps = %d/%d, want 8000/0", cfg.Workspace.MaxCPUMillicores, cfg.Workspace.MaxMemoryMi)
	}
}

// TestConfig_Workspace_DefaultStorageClass_FromYAML asserts the field is
// parsed from a `workspace:` block in config.yaml — the Helm-managed path.
// When set, app.go calls SetHelmOverrides to pin the instance setting.
func TestConfig_Workspace_DefaultStorageClass_FromYAML(t *testing.T) {
	content := `
server:
  host: "127.0.0.1"
  port: 8080
  shutdownTimeout: 30s
kubernetes:
  configPath: "/kc"
  inCluster: false
  namespace: "ns"
  podName: "p"
  leaderElection:
    enabled: true
    leaseDuration: 15s
    renewDeadline: 10s
    retryPeriod: 2s
database:
  host: "localhost"
  port: 5432
  user: "u"
  password: "p"
  database: "d"
  sslMode: "disable"
  maxOpenConns: 10
  maxIdleConns: 5
  connMaxLifetime: 5m
redis:
  host: "localhost"
  port: 6379
  password: ""
  db: 0
  poolSize: 10
auth:
  jwtSecret: "s"
  tokenDuration: 24h
  apiKeyPrefix: "lsp_"
logging:
  level: "debug"
  development: true
  encoding: "console"
rateLimiting:
  enabled: false
  limits: {}
workspace:
  defaultStorageClass: longhorn-2r
`
	f, err := os.CreateTemp("", "config-ws-*.yaml")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	f.Close()

	cfg, err := Load(f.Name())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Workspace.DefaultStorageClass != "longhorn-2r" {
		t.Errorf("expected DefaultStorageClass=longhorn-2r, got %q", cfg.Workspace.DefaultStorageClass)
	}
}

// TestIsTruthy covers the env-var boolean parser used for
// LLMSAFESPACES_REDIS_TLS and LLMSAFESPACES_REDIS_INSECURE_SKIP_VERIFY.
// Accepts "1", "true", "yes", "on" (case-insensitive). Everything else is false.
func TestIsTruthy(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"1", true}, {"true", true}, {"TRUE", true}, {"True", true},
		{"yes", true}, {"on", true}, {"YES", true},
		{"0", false}, {"false", false}, {"FALSE", false},
		{"", false}, {"no", false}, {"off", false},
		{"maybe", false}, {"2", false}, {"y", false}, {"t", false},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			if got := isTruthy(c.in); got != c.want {
				t.Errorf("isTruthy(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// TestConfig_PreviewOrigin_EnvOverrides: the three env vars populate the
// struct (Epic 66 Phase 1).
func TestConfig_PreviewOrigin_EnvOverrides(t *testing.T) {
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN", "safespaces.dev")
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_TOKENSECRET", "0xtest_preview_secret")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if !cfg.PreviewOrigin.Enabled || cfg.PreviewOrigin.BaseDomain != "safespaces.dev" || cfg.PreviewOrigin.TokenSecret != "0xtest_preview_secret" {
		t.Errorf("previewOrigin mis-populated: %+v", cfg.PreviewOrigin)
	}
}

// TestConfig_PreviewOrigin_EnabledWithoutDomainOrSecretFailsClosed:
// enabled with a missing baseDomain or token secret must refuse to boot —
// an empty HMAC key would make every bootstrap token forgeable.
func TestConfig_PreviewOrigin_EnabledWithoutDomainOrSecretFailsClosed(t *testing.T) {
	cases := []struct {
		name       string
		domain     string
		secret     string
		wantSubstr string
	}{
		{"no domain", "", "s", "baseDomain"},
		{"no secret", "safespaces.dev", "", "tokenSecret"},
		{"neither", "", "", "baseDomain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_ENABLED", "true")
			t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN", tc.domain)
			t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_TOKENSECRET", tc.secret)
			path := writeMinimalConfig(t, "")
			_, err := Load(path)
			if err == nil {
				t.Fatalf("expected fail-closed error for %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error should mention %q; got: %v", tc.wantSubstr, err)
			}
		})
	}
}

// TestConfig_PreviewOrigin_DisabledIgnoresPartialConfig: with enabled
// unset, partial values don't error (no handler wires anyway).
func TestConfig_PreviewOrigin_DisabledIgnoresPartialConfig(t *testing.T) {
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN", "safespaces.dev")
	// No ENABLED, no TOKENSECRET.
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load should not fail when disabled: %v", err)
	}
	if cfg.PreviewOrigin.Enabled {
		t.Error("Enabled must default false")
	}
}

// TestConfig_PreviewOrigin_FrameAncestorsEnv: comma-separated env → slice.
func TestConfig_PreviewOrigin_FrameAncestorsEnv(t *testing.T) {
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN", "safespaces.dev")
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_TOKENSECRET", "s")
	t.Setenv("LLMSAFESPACES_PREVIEW_ORIGIN_FRAMEANCESTORS", "https://chat.safespaces.dev,https://app.other.org")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"https://chat.safespaces.dev", "https://app.other.org"}
	if len(cfg.PreviewOrigin.FrameAncestors) != 2 || cfg.PreviewOrigin.FrameAncestors[0] != want[0] || cfg.PreviewOrigin.FrameAncestors[1] != want[1] {
		t.Errorf("FrameAncestors = %v, want %v", cfg.PreviewOrigin.FrameAncestors, want)
	}
}

// --- Canary (epic-71 / 0c) -------------------------------------------------

// --- Board (0073 §11 lane 4) -----------------------------------------------

// TestConfig_Board_LadderV3_DefaultOnAndKillSwitch: design 0073 §11
// lane 4's flag flip — the engine consult's default is ON (the staged
// default-on rollout; the per-workspace F8 coverage gate rides the
// engine side), and the env is the kill-switch restoring the v2 graph.
func TestConfig_Board_LadderV3_DefaultOnAndKillSwitch(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Board.LadderV3 {
		t.Fatal("expected Board.LadderV3=true by default (design 0073 §11 lane 4 — the staged default-on rollout)")
	}
	if !cfg.Board.PresenceV2 {
		t.Fatal("expected Board.PresenceV2=true by default (the #2100 class-kill posture, unchanged)")
	}

	t.Setenv("LLMSAFESPACES_BOARD_LADDERV3", "false")
	cfgOff, err := Load(path)
	if err != nil {
		t.Fatalf("Load with kill-switch: %v", err)
	}
	if cfgOff.Board.LadderV3 {
		t.Fatal("expected LLMSAFESPACES_BOARD_LADDERV3=false to restore the v2 graph (the kill-switch)")
	}
}

// TestConfig_Board_ResumeReconcileGrace_ProductionLiteral (#2402
// review r1): the resume-time lease reconcile's evidence grace ships
// ARMED — the loader's production literal is 300 (the 5m phantom-reap
// bound) so the lease→session→claim-token chain reconcile runs in
// the deployment that starved, not only in the integration pins that
// arm the grace by hand; <=0 stays the disable lever (the born-red
// control). The struct→engine leg is pinned in app's
// TestBoardEngineConfig_ResumeReconcileGraceWired.
func TestConfig_Board_ResumeReconcileGrace_ProductionLiteral(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Board.ResumeReconcileGraceSeconds != 300 {
		t.Fatalf("expected Board.ResumeReconcileGraceSeconds=300 by default (the review r1 wiring fix — the arm must run in production), got %d", cfg.Board.ResumeReconcileGraceSeconds)
	}

	// The env override reaches the knob...
	t.Setenv("LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS", "400")
	cfgEnv, err := Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if cfgEnv.Board.ResumeReconcileGraceSeconds != 400 {
		t.Fatalf("expected LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS=400 to reach the knob, got %d", cfgEnv.Board.ResumeReconcileGraceSeconds)
	}

	// ...and a non-positive env rides the disable lever: through the
	// real Load path viper's AutomaticEnv applies the raw value, so
	// <=0 reaches the disabled posture verbatim (the born-red control
	// — matches the helm/values.yaml comment).
	t.Setenv("LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS", "0")
	cfgDis, err := Load(path)
	if err != nil {
		t.Fatalf("Load with disable env: %v", err)
	}
	if cfgDis.Board.ResumeReconcileGraceSeconds != 0 {
		t.Fatalf("expected LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS=0 to reach the disabled posture verbatim (the born-red control), got %d", cfgDis.Board.ResumeReconcileGraceSeconds)
	}

	// The disabled posture (<=0) stays reachable from the config file
	// — the born-red control (the pre-fix starved world, pinned in
	// pkg/board).
	content := `
server:
  host: "127.0.0.1"
  port: 8080
  shutdownTimeout: 30s
kubernetes:
  configPath: "/kc"
  inCluster: false
  namespace: "ns"
  podName: "p"
  leaderElection:
    enabled: true
    leaseDuration: 15s
    renewDeadline: 10s
    retryPeriod: 2s
database:
  host: "localhost"
  port: 5432
  user: "u"
  password: "p"
  database: "d"
  sslMode: "disable"
  maxOpenConns: 10
  maxIdleConns: 5
  connMaxLifetime: 5m
redis:
  host: "localhost"
  port: 6379
  password: ""
  db: 0
  poolSize: 10
auth:
  jwtSecret: "s"
  tokenDuration: 24h
  apiKeyPrefix: "lsp_"
logging:
  level: "debug"
  development: true
  encoding: "console"
board:
  resumeReconcileGraceSeconds: 0
`
	f, err := os.CreateTemp("", "config-resumeoff-*.yaml")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	f.Close()
	cfgOff, err := Load(f.Name())
	if err != nil {
		t.Fatalf("Load with disable: %v", err)
	}
	if cfgOff.Board.ResumeReconcileGraceSeconds != 0 {
		t.Fatalf("expected resumeReconcileGraceSeconds: 0 in config to reach the disabled posture verbatim (the born-red control), got %d", cfgOff.Board.ResumeReconcileGraceSeconds)
	}
}

// --- Canary (epic-71 / 0c) -------------------------------------------------

// TestConfig_Canary_DisabledIsDefault: the knob ships off — no env, no
// config, no canary.
func TestConfig_Canary_DisabledIsDefault(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Canary.Enabled {
		t.Fatal("expected Canary.Enabled=false by default")
	}
	if len(cfg.Canary.Classes) != 0 {
		t.Fatalf("expected no default classes, got %v", cfg.Canary.Classes)
	}
}

// TestConfig_Canary_FullEnvPlumbing: the ops path (chart → env) wires
// every field.
func TestConfig_Canary_FullEnvPlumbing(t *testing.T) {
	t.Setenv("LLMSAFESPACES_CANARY_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_CANARY_INTERVAL", "90s")
	t.Setenv("LLMSAFESPACES_CANARY_TIMEOUT", "1500ms")
	t.Setenv("LLMSAFESPACES_CANARY_CLASSES", "python:3.11, node:22 , ,base ")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Canary.Enabled {
		t.Error("expected Canary.Enabled=true from env")
	}
	if cfg.Canary.Interval != 90*time.Second {
		t.Errorf("expected Interval=90s, got %v", cfg.Canary.Interval)
	}
	if cfg.Canary.Timeout != 1500*time.Millisecond {
		t.Errorf("expected Timeout=1500ms, got %v", cfg.Canary.Timeout)
	}
	want := []string{"python:3.11", "node:22", "base"}
	if !reflect.DeepEqual(cfg.Canary.Classes, want) {
		t.Errorf("expected trimmed classes %v, got %v", want, cfg.Canary.Classes)
	}
}

// TestConfig_Canary_MalformedDurationsFallBack: bad durations degrade
// to the service defaults (IntervalFromEnv convention) — never a boot
// failure over a tunable.
func TestConfig_Canary_MalformedDurationsFallBack(t *testing.T) {
	t.Setenv("LLMSAFESPACES_CANARY_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_CANARY_CLASSES", "base")
	t.Setenv("LLMSAFESPACES_CANARY_INTERVAL", "not-a-duration")
	t.Setenv("LLMSAFESPACES_CANARY_TIMEOUT", "-5s")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Canary.Interval != 0 || cfg.Canary.Timeout != 0 {
		t.Errorf("malformed durations must leave the zero value (service defaults apply); got interval=%v timeout=%v", cfg.Canary.Interval, cfg.Canary.Timeout)
	}
}

// TestConfig_Canary_EnabledWithoutClassesFailsClosed: a canary probing
// nothing while looking enabled is false coverage — refuse to boot.
func TestConfig_Canary_EnabledWithoutClassesFailsClosed(t *testing.T) {
	t.Setenv("LLMSAFESPACES_CANARY_ENABLED", "1")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err == nil {
		t.Fatalf("expected Load to fail-closed with enabled+empty-classes; got cfg=%+v", cfg)
	}
	if !strings.Contains(err.Error(), "canary.classes") {
		t.Errorf("error message should mention canary.classes; got: %v", err)
	}
}

// TestBoardEnvOverrides_R6 (design 0067, ruling R6): the board
// platform-deploy knobs ride the helm → env → config chain; each knob
// overrides independently and invalid values are ignored (defaults live
// in Load's viper layer).
func TestBoardEnvOverrides_R6(t *testing.T) {
	t.Setenv("LLMSAFESPACES_BOARD_ATTEMPTSCAP", "5")
	t.Setenv("LLMSAFESPACES_BOARD_LEASESECONDS", "42")
	t.Setenv("LLMSAFESPACES_BOARD_HEARTBEATLAPSESECONDS", "43")
	t.Setenv("LLMSAFESPACES_BOARD_NOADVANCEHEARTBEATCAP", "7")
	t.Setenv("LLMSAFESPACES_BOARD_NUDGEMEASUREWINDOW", "450")
	t.Setenv("LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS", "450")
	t.Setenv("LLMSAFESPACES_BOARD_QUIETWAKESECONDS", "600")
	t.Setenv("LLMSAFESPACES_BOARD_DUEMARKOBSERVATIONLAGMS", "250")
	t.Setenv("LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS", "400")
	t.Setenv("LLMSAFESPACES_BOARD_PRESENCEV2", "false")
	t.Setenv("LLMSAFESPACES_BOARD_THROTTLEBACKOFFSECONDS", "77")
	t.Setenv("LLMSAFESPACES_BOARD_FAILUREBACKOFFSECONDS", "120")
	t.Setenv("LLMSAFESPACES_BOARD_DRRQUANTUM", "2")
	t.Setenv("LLMSAFESPACES_BOARD_SWEEPSECONDS", "15")
	t.Setenv("LLMSAFESPACES_BOARD_ENABLED", "false")
	t.Setenv("LLMSAFESPACES_BOARD_ATTEMPTSCAP_BOGUS", "ignored")
	t.Setenv("LLMSAFESPACES_BOARD_USERCLAIMCAP", "12")
	t.Setenv("LLMSAFESPACES_BOARD_GLOBALCLAIMCAP", "96")
	t.Setenv("LLMSAFESPACES_BOARD_MAXEDGESPERNODE", "20")
	t.Setenv("LLMSAFESPACES_BOARD_MAXNODESPEREPIC", "80")
	t.Setenv("LLMSAFESPACES_BOARD_WORKERSESSIONCAP", "25")
	t.Setenv("LLMSAFESPACES_BOARD_WORKERSESSIONGRACESECONDS", "1800")

	cfg := &Config{Board: struct {
		Enabled                     bool `mapstructure:"enabled"`
		AttemptsCap                 int  `mapstructure:"attemptsCap"`
		LeaseSeconds                int  `mapstructure:"leaseSeconds"`
		HeartbeatLapseSeconds       int  `mapstructure:"heartbeatLapseSeconds"`
		NoAdvanceHeartbeatCap       int  `mapstructure:"noAdvanceHeartbeatCap"`
		NudgeMeasureWindowSeconds   int  `mapstructure:"nudgeMeasureWindowSeconds"`
		QuietWakeSeconds            int  `mapstructure:"quietWakeSeconds"`
		DeadClaimGraceSeconds       int  `mapstructure:"deadClaimGraceSeconds"`
		DueMarkObservationLagMs     int  `mapstructure:"dueMarkObservationLagMs"`
		ResumeReconcileGraceSeconds int  `mapstructure:"resumeReconcileGraceSeconds"`
		PresenceV2                  bool `mapstructure:"presenceV2"`
		LadderV3                    bool `mapstructure:"ladderV3"`
		ThrottleBackoffSeconds      int  `mapstructure:"throttleBackoffSeconds"`
		FailureBackoffSeconds       int  `mapstructure:"failureBackoffSeconds"`
		DRRQuantum                  int  `mapstructure:"drrQuantum"`
		SweepSeconds                int  `mapstructure:"sweepSeconds"`
		UserClaimCap                int  `mapstructure:"userClaimCap"`
		GlobalClaimCap              int  `mapstructure:"globalClaimCap"`
		MaxEdgesPerNode             int  `mapstructure:"maxEdgesPerNode"`
		MaxNodesPerEpic             int  `mapstructure:"maxNodesPerEpic"`
		WorkerCap                   int  `mapstructure:"workerCap"`
		QuotaMaxTopLevelSessions    int  `mapstructure:"quotaMaxTopLevelSessions"`
		QuotaMaxWorkerSessions      int  `mapstructure:"quotaMaxWorkerSessions"`
		WorkerSessionCap            int  `mapstructure:"workerSessionCap"`
		WorkerSessionGraceSecs      int  `mapstructure:"workerSessionGraceSeconds"`
		LeaseEventbus               struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"leaseEventbus"`
		Eventbus struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"eventbus"`
	}{Enabled: true, AttemptsCap: 3, LeaseSeconds: 900, HeartbeatLapseSeconds: 5400, ThrottleBackoffSeconds: 300, FailureBackoffSeconds: 60, DRRQuantum: 1, SweepSeconds: 30,
		UserClaimCap: 8, GlobalClaimCap: 64, MaxEdgesPerNode: 16, MaxNodesPerEpic: 64,
		WorkerSessionCap: 50, WorkerSessionGraceSecs: 3600, NoAdvanceHeartbeatCap: 3}}
	applyBoardEnvOverrides(cfg)

	if cfg.Board.Enabled != false || cfg.Board.AttemptsCap != 5 || cfg.Board.LeaseSeconds != 42 ||
		cfg.Board.HeartbeatLapseSeconds != 43 ||
		cfg.Board.NoAdvanceHeartbeatCap != 7 ||
		cfg.Board.NudgeMeasureWindowSeconds != 450 || cfg.Board.QuietWakeSeconds != 600 || cfg.Board.DeadClaimGraceSeconds != 450 ||
		cfg.Board.DueMarkObservationLagMs != 250 || cfg.Board.ResumeReconcileGraceSeconds != 400 ||
		cfg.Board.PresenceV2 != false ||
		cfg.Board.ThrottleBackoffSeconds != 77 || cfg.Board.FailureBackoffSeconds != 120 || cfg.Board.DRRQuantum != 2 || cfg.Board.SweepSeconds != 15 ||
		cfg.Board.UserClaimCap != 12 || cfg.Board.GlobalClaimCap != 96 ||
		cfg.Board.MaxEdgesPerNode != 20 || cfg.Board.MaxNodesPerEpic != 80 ||
		cfg.Board.WorkerSessionCap != 25 || cfg.Board.WorkerSessionGraceSecs != 1800 {
		t.Fatalf("board env overrides not applied: %+v", cfg.Board)
	}
}

// TestBoardEnvOverrides_LeaseEventbus: design 0072 S4's publisher knob
// — the addr/password spellings land, and the EMPTY default (unset)
// leaves the v1-only posture intact.
func TestBoardEnvOverrides_LeaseEventbus(t *testing.T) {
	cfg := &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Addr != "" || cfg.Board.LeaseEventbus.Password != "" {
		t.Fatalf("unset lease-eventbus env must keep the OFF posture: %+v", cfg.Board.LeaseEventbus)
	}

	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR", "llmsafespaces-valkey.llmsafespaces.svc.cluster.local:6379")
	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD", "  ") // blank trims to unset
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Addr != "llmsafespaces-valkey.llmsafespaces.svc.cluster.local:6379" {
		t.Fatalf("lease-eventbus addr not applied: %+v", cfg.Board.LeaseEventbus)
	}
	if cfg.Board.LeaseEventbus.Password != "" {
		t.Fatalf("a blank password env must not overwrite: %+v", cfg.Board.LeaseEventbus)
	}

	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD", "sekrit")
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Password != "sekrit" {
		t.Fatalf("lease-eventbus password not applied: %+v", cfg.Board.LeaseEventbus)
	}
}

// TestBoardEnvOverrides_R6_InvalidIgnored: non-positive / non-numeric
// values never clobber the configured base (fail toward code defaults).
func TestBoardEnvOverrides_R6_InvalidIgnored(t *testing.T) {
	t.Setenv("LLMSAFESPACES_BOARD_ATTEMPTSCAP", "-1")
	t.Setenv("LLMSAFESPACES_BOARD_LEASESECONDS", "not-a-number")
	t.Setenv("LLMSAFESPACES_BOARD_HEARTBEATLAPSESECONDS", "also-not-a-number")
	t.Setenv("LLMSAFESPACES_BOARD_NOADVANCEHEARTBEATCAP", "still-not-a-number")
	t.Setenv("LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS", "-1")
	t.Setenv("LLMSAFESPACES_BOARD_QUIETWAKESECONDS", "-7")
	cfg := &Config{Board: struct {
		Enabled                     bool `mapstructure:"enabled"`
		AttemptsCap                 int  `mapstructure:"attemptsCap"`
		LeaseSeconds                int  `mapstructure:"leaseSeconds"`
		HeartbeatLapseSeconds       int  `mapstructure:"heartbeatLapseSeconds"`
		NoAdvanceHeartbeatCap       int  `mapstructure:"noAdvanceHeartbeatCap"`
		NudgeMeasureWindowSeconds   int  `mapstructure:"nudgeMeasureWindowSeconds"`
		QuietWakeSeconds            int  `mapstructure:"quietWakeSeconds"`
		DeadClaimGraceSeconds       int  `mapstructure:"deadClaimGraceSeconds"`
		DueMarkObservationLagMs     int  `mapstructure:"dueMarkObservationLagMs"`
		ResumeReconcileGraceSeconds int  `mapstructure:"resumeReconcileGraceSeconds"`
		PresenceV2                  bool `mapstructure:"presenceV2"`
		LadderV3                    bool `mapstructure:"ladderV3"`
		ThrottleBackoffSeconds      int  `mapstructure:"throttleBackoffSeconds"`
		FailureBackoffSeconds       int  `mapstructure:"failureBackoffSeconds"`
		DRRQuantum                  int  `mapstructure:"drrQuantum"`
		SweepSeconds                int  `mapstructure:"sweepSeconds"`
		UserClaimCap                int  `mapstructure:"userClaimCap"`
		GlobalClaimCap              int  `mapstructure:"globalClaimCap"`
		MaxEdgesPerNode             int  `mapstructure:"maxEdgesPerNode"`
		MaxNodesPerEpic             int  `mapstructure:"maxNodesPerEpic"`
		WorkerCap                   int  `mapstructure:"workerCap"`
		QuotaMaxTopLevelSessions    int  `mapstructure:"quotaMaxTopLevelSessions"`
		QuotaMaxWorkerSessions      int  `mapstructure:"quotaMaxWorkerSessions"`
		WorkerSessionCap            int  `mapstructure:"workerSessionCap"`
		WorkerSessionGraceSecs      int  `mapstructure:"workerSessionGraceSeconds"`
		LeaseEventbus               struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"leaseEventbus"`
		Eventbus struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"eventbus"`
	}{Enabled: true, AttemptsCap: 3, LeaseSeconds: 900, HeartbeatLapseSeconds: 5400, ThrottleBackoffSeconds: 300, FailureBackoffSeconds: 60, DRRQuantum: 1, SweepSeconds: 30,
		UserClaimCap: 8, GlobalClaimCap: 64, MaxEdgesPerNode: 16, MaxNodesPerEpic: 64,
		WorkerSessionCap: 50, WorkerSessionGraceSecs: 3600, NoAdvanceHeartbeatCap: 3, DeadClaimGraceSeconds: 300, QuietWakeSeconds: 900}}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.AttemptsCap != 3 || cfg.Board.LeaseSeconds != 900 || cfg.Board.HeartbeatLapseSeconds != 5400 || cfg.Board.NoAdvanceHeartbeatCap != 3 ||
		cfg.Board.DeadClaimGraceSeconds != 300 || cfg.Board.QuietWakeSeconds != 900 {
		t.Fatalf("invalid env must not clobber the base: %+v", cfg.Board)
	}
}

// TestBoardEnvOverrides_Eventbus: design 0072 S6's knob — the
// addr/password spellings land, and the FALLBACK to the S4
// leaseEventbus values keeps one Redis/one posture when only the S4
// knob is set.
func TestBoardEnvOverrides_Eventbus(t *testing.T) {
	cfg := &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.Eventbus.Addr != "" || cfg.Board.Eventbus.Password != "" {
		t.Fatalf("unset eventbus env must keep the OFF posture: %+v", cfg.Board.Eventbus)
	}

	// The S4 knob alone arms S6's legs too (one Redis, one posture).
	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR", "lease-redis:6379")
	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD", "s4-pass")
	cfg = &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.Eventbus.Addr != "lease-redis:6379" || cfg.Board.Eventbus.Password != "s4-pass" {
		t.Fatalf("the S6 knob must fall back to the S4 values: %+v", cfg.Board.Eventbus)
	}

	// The canonical knob wins over the fallback.
	t.Setenv("LLMSAFESPACES_BOARD_EVENTBUS_ADDR", "board-redis:6379")
	t.Setenv("LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD", "  ") // blank trims to unset
	cfg = &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.Eventbus.Addr != "board-redis:6379" {
		t.Fatalf("the canonical knob wins: %+v", cfg.Board.Eventbus)
	}
	if cfg.Board.Eventbus.Password != "s4-pass" {
		t.Fatalf("a blank canonical password must not clobber the fallback: %+v", cfg.Board.Eventbus)
	}
}

// TestBoardEnvOverrides_EventbusArmsLease: the REVERSE direction of the
// per-field fallback — arming ONLY the canonical S6 knob must arm the
// S4 lease publisher too. The arming posture is "one Redis, one
// posture" regardless of WHICH knob the operator arms; the
// lease-only direction left the canonical-knob operator's nudges
// silently on v1 with lease events unpublished (PR #2007 r3 review).
func TestBoardEnvOverrides_EventbusArmsLease(t *testing.T) {
	t.Setenv("LLMSAFESPACES_BOARD_EVENTBUS_ADDR", "board-redis:6379")
	t.Setenv("LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD", "s6-pass")
	cfg := &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Addr != "board-redis:6379" || cfg.Board.LeaseEventbus.Password != "s6-pass" {
		t.Fatalf("the canonical knob alone must arm the lease publisher: lease=%+v eventbus=%+v",
			cfg.Board.LeaseEventbus, cfg.Board.Eventbus)
	}

	// An explicit S4 value still wins over the reverse fallback, and
	// its remaining gap still fills from the canonical knob.
	t.Setenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR", "lease-redis:6379")
	cfg = &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Addr != "lease-redis:6379" {
		t.Fatalf("an explicit lease addr wins over the reverse fallback: %+v", cfg.Board.LeaseEventbus)
	}
	if cfg.Board.LeaseEventbus.Password != "s6-pass" {
		t.Fatalf("the lease password gap fills from the canonical knob: %+v", cfg.Board.LeaseEventbus)
	}

	// Both knobs entirely unset stay OFF — the fallback never invents
	// an address.
	os.Unsetenv("LLMSAFESPACES_BOARD_EVENTBUS_ADDR")
	os.Unsetenv("LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD")
	os.Unsetenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR")
	os.Unsetenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD")
	cfg = &Config{}
	applyBoardEnvOverrides(cfg)
	if cfg.Board.LeaseEventbus.Addr != "" || cfg.Board.Eventbus.Addr != "" {
		t.Fatalf("the fallback must keep the OFF posture when nothing is armed: lease=%+v eventbus=%+v",
			cfg.Board.LeaseEventbus, cfg.Board.Eventbus)
	}
}

// The workspace model health probe's config chain (2026-12-13
// provider-exhaustion incident): yaml default OFF, the env knobs
// override independently — the same chart→env→config chain every
// platform-deploy knob rides.
func TestConfig_ModelProbe_EnvOverride(t *testing.T) {
	t.Setenv("LLMSAFESPACES_MODELPROBE_ENABLED", "true")
	t.Setenv("LLMSAFESPACES_MODELPROBE_BASEURL", "https://relay.example/v1")
	t.Setenv("LLMSAFESPACES_MODELPROBE_MODEL", "glm-5.3-flash")
	t.Setenv("LLMSAFESPACES_MODELPROBE_INTERVALSECS", "30")
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.ModelProbe.Enabled {
		t.Errorf("expected ModelProbe.Enabled=true from env")
	}
	if cfg.ModelProbe.BaseURL != "https://relay.example/v1" {
		t.Errorf("expected BaseURL from env, got %q", cfg.ModelProbe.BaseURL)
	}
	if cfg.ModelProbe.Model != "glm-5.3-flash" {
		t.Errorf("expected Model from env, got %q", cfg.ModelProbe.Model)
	}
	if cfg.ModelProbe.IntervalSecs != 30 {
		t.Errorf("expected IntervalSecs=30 from env, got %d", cfg.ModelProbe.IntervalSecs)
	}
}

// The default is OFF — a new outbound-calling loop never fires without
// explicit config.
func TestConfig_ModelProbe_DefaultOff(t *testing.T) {
	path := writeMinimalConfig(t, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ModelProbe.Enabled {
		t.Errorf("expected ModelProbe default OFF")
	}
}

// tsk-crimson-tanker-endures: with no harnessDelivery block (a
// non-Helm deployment, an old ConfigMap) the API mirrors the
// controller's defaults — overlay images present, sidecar OFF — so pi
// is WITHHELD (never offered unbuildable).
func TestConfig_HarnessDelivery_DefaultsWithholdPi(t *testing.T) {
	cfg, err := Load(writeMinimalConfig(t, ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	hd := cfg.HarnessDelivery
	if !hd.OpencodeImage || !hd.PiImage || hd.AgentdSidecar {
		t.Fatalf("defaults = %+v, want images true, sidecar false", hd)
	}
	if _, ok := hd.Undeliverable()["pi"]; !ok {
		t.Fatalf("default topology must withhold pi: %v", hd.Undeliverable())
	}
}

func TestConfig_HarnessDelivery_FromYAML(t *testing.T) {
	path := writeMinimalConfig(t, "")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	raw = append(raw, []byte("\nharnessDelivery:\n  opencodeImage: true\n  piImage: true\n  agentdSidecar: true\n")...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.HarnessDelivery.AgentdSidecar || len(cfg.HarnessDelivery.Undeliverable()) != 0 {
		t.Fatalf("sidecar topology must deliver everything: %+v → %v", cfg.HarnessDelivery, cfg.HarnessDelivery.Undeliverable())
	}
}

func TestConfig_HarnessDelivery_FromEnv(t *testing.T) {
	t.Setenv("LLMSAFESPACES_HARNESSDELIVERY_AGENTDSIDECAR", "true")
	cfg, err := Load(writeMinimalConfig(t, ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.HarnessDelivery.AgentdSidecar {
		t.Fatalf("env LLMSAFESPACES_HARNESSDELIVERY_AGENTDSIDECAR=true not applied: %+v", cfg.HarnessDelivery)
	}
}
