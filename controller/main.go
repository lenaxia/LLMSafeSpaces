// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/lenaxia/llmsafespaces/controller/internal/controller"
	"github.com/lenaxia/llmsafespaces/controller/internal/freemodels"
	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	"github.com/lenaxia/llmsafespaces/controller/internal/webhooks"
	"github.com/lenaxia/llmsafespaces/controller/internal/workspace"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/version"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1.AddToScheme(scheme)
}

// workspaceTerminationGraceUsage (#1507) is the flag help, hoisted to
// package scope purely for main()'s funlen bound.
const workspaceTerminationGraceUsage = "Workspace pods' terminationGracePeriodSeconds override (#1507): the bounded " +
	"graceful-termination window kubelet gives agentd on pod deletion (HTTP drain " +
	"25s + bg wait 5s + opencode child SIGTERM→SIGKILL 5s = 35s serial budget). " +
	"0 keeps the default 40s (budget + margin). Values <36 are rejected at startup — " +
	"a grace below the serial budget short-circuits agentd's drain mid-flight (the " +
	"pre-#761 5s bug class)."

// validateWorkspaceTerminationGrace (#1507): a grace below agentd's 35s
// serial shutdown budget would short-circuit the drain mid-flight — the
// pre-#761 5s bug class. Extracted from main for the funlen bound.
func validateWorkspaceTerminationGrace(grace int64) error {
	if grace < 0 || (grace > 0 && grace < 36) {
		return fmt.Errorf("--workspace-termination-grace-seconds=%d is below agentd's 35s serial shutdown budget — a short grace cuts in-flight turns that the budget exists to drain", grace)
	}
	return nil
}

// idleSuspendMaxDeferralUsage (settings audit S3 / F5) is the flag help.
const idleSuspendMaxDeferralUsage = "Ceiling on how long the automatic idle-suspend may stay deferred once the idle " +
	"timeout has passed (busy agent session, pending board work, or an unavailable board answer). A deferral older " +
	"than this suspends anyway; the board resumes the workspace when it next dispatches. Must be positive."

// validateIdleSuspendMaxDeferral refuses a non-positive ceiling: it would
// remove the bound on idle-suspend deferrals.
func validateIdleSuspendMaxDeferral(d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("--idle-suspend-max-deferral=%s must be positive", d)
	}
	return nil
}

// freeModelsFlags carries the free-tier catalog refresher flags
// (registered together so the block stays extractable from main).
type freeModelsFlags struct {
	enabled  bool
	interval time.Duration
}

// freeModelsFlags registers the free-tier catalog refresher flags
// (hoisted from main purely for the funlen bound; defaults unchanged).
// The pointer return is load-bearing for the SAME reason as
// registerRelayFlags (#1548's orphaning class, the r2 finding on
// #1566): the original returned the values BY VALUE while
// flag.BoolVar/DurationVar bound into the locals — argv parsed into a
// dead struct, the refresher ignored --enable-free-models-refresher=false,
// and with the chart's flag-coupled RBAC grant withheld, every refresh
// was a forbidden write (#1546 Defect 3's exact failure mode). The
// Into seam exists for the regression pin (the registerRelayFlagsInto
// precedent).
func registerFreeModelsFlags() *freeModelsFlags {
	return registerFreeModelsFlagsInto(flag.CommandLine)
}

func registerFreeModelsFlagsInto(fs *flag.FlagSet) *freeModelsFlags {
	var f freeModelsFlags
	fs.BoolVar(&f.enabled, "enable-free-models-refresher", true,
		"Periodically fetch the opencode free-tier model catalog from models.dev "+
			"and publish it as a ConfigMap in POD_NAMESPACE. Workspace pods consume "+
			"this CM to pre-render their relay agent-config.json before opencode "+
			"boots, eliminating the in-pod opencode-restart cycle that the legacy "+
			"relay-injector goroutine imposed (~6-8s saved per cold start). Default "+
			"true; set false to disable and fall back to per-pod fetching.")
	fs.DurationVar(&f.interval, "free-models-refresh-interval", 6*time.Hour,
		"How often the free-models refresher fetches the catalog. The catalog "+
			"changes ~weekly so 6h is generous; lower values are fine but "+
			"increase load on models.dev.")
	return &f
}

var errInvalidEventbusSecretRef = fmt.Errorf("malformed workspace eventbus secret reference")

// eventbusFlags carries the design-0072 workspace-bus flags (the
// relayFlags wrapper pattern: keeps main() under funlen and gives the
// flag surface one name).
type eventbusFlags struct {
	addr           string
	passwordSecret string
	// boardPresenceV2 (S8, settings audit F23 / 05 §4 X9): the agentd
	// half of the board.presenceV2 kill-switch. Default true; false makes
	// the controller inject LLMSAFESPACES_BOARD_PRESENCEV2=false into
	// every workspace pod's agentd process (the API reads the same env
	// for the engine half — the chart sets both from one value).
	boardPresenceV2 bool
}

func registerEventbusFlags() *eventbusFlags {
	return registerEventbusFlagsInto(flag.CommandLine)
}

// registerEventbusFlagsInto is the Into seam (the relayFlags pattern):
// registration bound into a FRESH FlagSet is what the #1548 orphaning
// regression pin parses against — a value return or field copy here
// would strand the parsed flags in a dead struct exactly like the
// relay incident.
func registerEventbusFlagsInto(fs *flag.FlagSet) *eventbusFlags {
	var f eventbusFlags
	fs.StringVar(&f.addr, "workspace-eventbus-addr", "",
		"Design 0072 (the workspace event bus): when set (host:port or a credentialess redis:// URL), "+
			"every agentd sidecar receives AGENTD_EVENTBUS_ADDR with this value and the bus goes live "+
			"(the notifier's delivery rides the per-workspace Redis Stream with the v1 point-to-point "+
			"fallback). Credentials ride --workspace-eventbus-password-secret, never this flag. "+
			"Empty (the default) keeps the bus dormant in every pod.")
	fs.StringVar(&f.passwordSecret, "workspace-eventbus-password-secret", "",
		"The bus Redis credentials as NAME:KEY of an existing secret (e.g. "+
			"llmsafespaces-credentials:redis-password); delivered to sidecars as a secretKeyRef "+
			"(AGENTD_EVENTBUS_PASSWORD) so the password never appears in a pod spec. "+
			"Required when --workspace-eventbus-addr is set and the Redis requires auth; the controller "+
			"refuses to boot on a set address with a malformed secret reference (missing name/key).")
	fs.BoolVar(&f.boardPresenceV2, "board-presence-v2", true,
		"#2100 store-native board evidence transport, the AGENTD half (ungated turn-end emission). "+
			"false injects LLMSAFESPACES_BOARD_PRESENCEV2=false into every workspace pod's agentd process "+
			"(the kill-switch; pair it with the API's same-named env — Helm board.presenceV2 sets both). "+
			"true (the default) injects nothing: agentd defaults ON.")
	return &f
}

// mustEventbusWiring validates the design-0072 bus wiring at boot,
// exiting on a malformed configuration and logging the authless-Redis
// arm; the NAME:KEY split is the return. The authless log line prints
// the address safely — parseEventbusWiring has already refused any
// userinfo-bearing form, so the logged value is credentialess by
// construction.
func mustEventbusWiring(setupLog logr.Logger, f *eventbusFlags) (string, string) {
	name, key, err := parseEventbusWiring(f.addr, f.passwordSecret)
	if err != nil {
		setupLog.Error(errInvalidEventbusSecretRef, err.Error())
		os.Exit(1)
	}
	if f.addr != "" && name == "" {
		setupLog.Info("workspace event bus armed WITHOUT a password secret (authless Redis?)", "addr", f.addr)
	}
	return name, key
}

// parseEventbusWiring validates the design-0072 bus flags at boot.
// Three refusals: a secret reference with no address, a malformed
// NAME:KEY, and — the credentialess invariant, ENFORCED rather than
// documented — an address carrying userinfo (an operator reflexively
// passing redis://:password@host would otherwise put that string
// verbatim into every pod spec and the controller's own log lines).
// A set address with no secret is legal (an authless Redis) and logged
// by the caller.
func parseEventbusWiring(addr, secretRef string) (name, key string, err error) {
	if secretRef != "" && addr == "" {
		return "", "", errors.New("--workspace-eventbus-password-secret set without --workspace-eventbus-addr")
	}
	if addr == "" {
		return "", "", nil // the dormant default
	}
	// Userinfo requires "@" in every spelling (redis://user:pass@host
	// and the bare user:pass@host form alike) and no legitimate Redis
	// coordinate — host, host:port, redis:// URL, IPv6 literal —
	// contains one, so one substring check refuses every
	// password-bearing address.
	if strings.Contains(addr, "@") {
		return "", "", errors.New("--workspace-eventbus-addr must be credentialess (host:port or redis:// URL) — pass the password via --workspace-eventbus-password-secret instead")
	}
	if secretRef == "" {
		return "", "", nil // armed, authless: legal
	}
	parts := strings.SplitN(secretRef, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", errors.New("--workspace-eventbus-password-secret must be NAME:KEY")
	}
	return parts[0], parts[1], nil
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var watchNamespaces string
	var workspaceNamespace string
	var allowedImageRegistries string
	var allowedStorageClassNames string
	var maxStorageGi int64
	var maxCPUMillicores int64
	var maxMemoryMi int64
	flag.StringVar(&metricsAddr, "metrics-addr", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "enable-leader-election", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.StringVar(&watchNamespaces, "watch-namespaces", "",
		"Comma-separated list of namespaces the controller should watch. "+
			"Empty or '*' means watch all namespaces (default).")
	flag.StringVar(&workspaceNamespace, "workspace-namespace", "",
		"The workspace namespace (where the API reads). The controller publishes its "+
			"harness buildability verdicts (ConfigMap llmsafespaces-controller-harnesses) "+
			"there and in every watched namespace.")
	flag.StringVar(&allowedImageRegistries, "allowed-image-registries", "",
		"Comma-separated list of registry prefixes accepted as Workspace.spec.runtime "+
			"image references (e.g. 'ghcr.io/lenaxia/,registry.k8s.io/'). Empty list "+
			"means only RuntimeEnvironment-name references are allowed (G2 / F1.2.1).")
	flag.StringVar(&allowedStorageClassNames, "allowed-storage-class-names", "",
		"Comma-separated list of StorageClass names accepted as "+
			"Workspace.spec.storage.storageClassName. Empty means accept any (G2 / F1.2.9).")
	flag.Int64Var(&maxStorageGi, "max-workspace-storage-gi", 1024,
		"Maximum spec.storage.size in GiB. Set 0 to disable. (G2 / RT-6.1).")
	flag.Int64Var(&maxCPUMillicores, "max-workspace-cpu-millicores", 16000,
		"Maximum spec.resources.cpu in millicores (16000 = 16 cores). Set 0 to disable. (G4 / F1.2.3).")
	flag.Int64Var(&maxMemoryMi, "max-workspace-memory-mi", 65536,
		"Maximum spec.resources.memory in MiB (65536 = 64GiB). Set 0 to disable. (G4 / F1.2.3).")
	var maxConcurrentReconciles int
	flag.IntVar(&maxConcurrentReconciles, "max-concurrent-reconciles", 4,
		"Max workspaces reconciled in parallel. 1 = old fully-serial behavior "+
			"(fleet resume is linear: ~8s per workspace). Clamped to 1..64 — "+
			"each worker hits the API server, so the ceiling exists to keep a "+
			"fat finger from DoS-ing the apiserver.")
	var inferenceRelayURL string
	flag.StringVar(&inferenceRelayURL, "inference-relay-url", "",
		"Self-hosted relay URL (InferenceRelay fleet, Epic 42). "+
			"When set, workspace pods route opencode free-tier requests through this URL for IP distribution. "+
			"Empty (the default) means workspace pods call https://opencode.ai/zen/v1 directly.")
	var enableRelayController bool
	flag.BoolVar(&enableRelayController, "enable-inference-relay", false,
		"Enable the InferenceRelay controller (Epic 42). When true, the controller reconciles InferenceRelay CRs and manages relay VMs.")
	var relayRouterURL string
	flag.StringVar(&relayRouterURL, "relay-router-url", "http://relay-router:8080",
		"URL of the in-cluster relay-router for /metrics scraping (Epic 42).")
	var relayArtifactURL string
	flag.StringVar(&relayArtifactURL, "relay-artifact-url", "",
		"Comma-separated base mirror URLs for the relay-proxy binary download (Epic 42). "+
			"The controller embeds these into each relay VM's cloud-init; the VM appends "+
			"\"/relay-proxy-<arch>\" and tries each mirror in order. Required when "+
			"--enable-inference-relay=true: without it the provisioned VM cannot obtain the binary.")
	var relayArtifactSHA256Arm64 string
	flag.StringVar(&relayArtifactSHA256Arm64, "relay-artifact-sha256-arm64", "",
		"Hex SHA-256 of the arm64 relay-proxy binary (Epic 42). Verified by cloud-init before exec. "+
			"Required when --enable-inference-relay=true and provisioning arm64 shapes (AWS t4g, OCI A1).")
	var relayArtifactSHA256Amd64 string
	flag.StringVar(&relayArtifactSHA256Amd64, "relay-artifact-sha256-amd64", "",
		"Hex SHA-256 of the amd64 relay-proxy binary (Epic 42). Verified by cloud-init before exec. "+
			"Required when --enable-inference-relay=true and provisioning amd64 shapes (GCP e2, AWS t3).")
	var apiServiceURL string
	flag.StringVar(&apiServiceURL, "api-service-url", "",
		"Root URL of the in-cluster API service (e.g. http://llmsafespaces-api.llmsafespaces.svc:8080) "+
			"used to poll org status for D20 org-level workspace suspension. "+
			"Empty disables org-suspension (the controller never org-suspends).")
	var previewOriginBaseDomain string
	flag.StringVar(&previewOriginBaseDomain, "preview-origin-base-domain", "",
		"Registrable domain for per-workspace dev-preview origins (Epic 66 Phase 1), e.g. safespaces.dev. "+
			"When set, workspace pods receive PREVIEW_ORIGIN_BASE_DOMAIN and agentd's dev_preview_url "+
			"tool emits the per-workspace-origin bootstrap URL. Empty keeps the path-based dev preview.")
	sandboxNetworkFlags := registerSandboxNetworkFlags()
	var bedrockRegion string
	flag.StringVar(&bedrockRegion, "bedrock-region", "",
		"AWS region for Bedrock-via-IRSA inference (bedrock-irsa-design-sketch.md). "+
			"When set, workspace pods receive AWS_REGION with this value, which opencode's and pi's "+
			"native Bedrock providers read from the process environment (neither the EKS Pod Identity "+
			"webhook nor either harness's config files set a region). Must match the region the "+
			"BedrockInvokeRole's IAM policy ARNs are scoped to in llmsafespaces-aws-cdk. Empty = no "+
			"AWS_REGION set.")
	var bedrockInvokeRoleArn string
	flag.StringVar(&bedrockInvokeRoleArn, "bedrock-invoke-role-arn", "",
		"IAM role ARN every per-workspace ServiceAccount is annotated with "+
			"(eks.amazonaws.com/role-arn) for Bedrock-via-IRSA inference. Sourced from "+
			"llmsafespaces-aws-cdk's BedrockInvokeRole output. Empty = no annotation added (workspace "+
			"pods cannot assume any Bedrock role).")
	eventbusFlags := registerEventbusFlags()
	var apiPublicURL string
	flag.StringVar(&apiPublicURL, "api-public-url", "",
		"Externally reachable API origin (e.g. https://api.safespaces.dev) wired into workspace pods as "+
			"LLMSAFESPACE_API_PUBLIC_URL — the origin agentd's dev_preview_url tool bakes into user-facing "+
			"URLs (#1332). Distinct from --api-service-url (in-cluster). When empty and the preview-origin "+
			"base domain is set, derives https://api.<baseDomain>; the agentd tool refuses cluster-internal origins.")
	var defaultRuntimeClass string
	flag.StringVar(&defaultRuntimeClass, "default-runtime-class", "",
		"Default RuntimeClass for workspace pods (Epic 51 S51.1). "+
			"Set to 'gvisor' for production multi-tenant isolation. "+
			"Empty means runc (default K8s runtime). "+
			"Individual workspaces can override via spec.runtimeClass.")
	var workspaceTerminationGrace int64
	flag.Int64Var(&workspaceTerminationGrace, "workspace-termination-grace-seconds", 0,
		workspaceTerminationGraceUsage)
	var idleSuspendMaxDeferral time.Duration
	flag.DurationVar(&idleSuspendMaxDeferral, "idle-suspend-max-deferral", 24*time.Hour, idleSuspendMaxDeferralUsage)
	var maxWorkspacesPerTenant int
	flag.IntVar(&maxWorkspacesPerTenant, "max-workspaces-per-tenant", 0,
		"Maximum concurrent workspace pods per tenant (Epic 51 S51.2). "+
			"0 means unlimited. Recommended: 10-20 for multi-tenant deployments.")
	var maxCPUMillisPerTenant int64
	flag.Int64Var(&maxCPUMillisPerTenant, "max-cpu-millis-per-tenant", 0,
		"Maximum aggregate CPU requests (millicores) per tenant (Epic 51 S51.2). "+
			"0 means unlimited. Recommended: 8000 (8 cores) for multi-tenant.")
	var maxMemoryMiPerTenant int64
	flag.Int64Var(&maxMemoryMiPerTenant, "max-memory-mi-per-tenant", 0,
		"Maximum aggregate memory requests (MiB) per tenant (Epic 51 S51.2). "+
			"0 means unlimited. Recommended: 16384 (16GiB) for multi-tenant.")
	freeModels := registerFreeModelsFlags()
	var freeModelsAPIURL string
	flag.StringVar(&freeModelsAPIURL, "free-models-api-url", "",
		"Override URL for the free-models catalog. Empty defaults to "+
			"https://models.dev/api.json. Useful for air-gapped clusters that "+
			"mirror the catalog internally.")
	var agentdImage string
	flag.StringVar(&agentdImage, "agentd-image", "",
		"#863: digest-pinned agentd image (ghcr.io/.../agentd@sha256:...) delivered to "+
			"workspace pods via a read-only image volume. Empty = legacy mode "+
			"(binary baked into runtimes/base). Must be digest-pinned; the entrypoint "+
			"verifies the binary's sha256 against the pins before exec.")
	var agentdSidecarEnabled bool
	flag.BoolVar(&agentdSidecarEnabled, "agentd-sidecar", false,
		"Design 0051 US-2: split agentd into a native sidecar (uid 2000) + a same-uid "+
			"supervise-opencode PID 1 in the workspace container. Requires --agentd-image. "+
			"Default false (single-container mode, unchanged).")
	agentdUpdatePolicy := registerAgentdUpdatePolicyFlag()
	providerDeadlines := registerProviderDeadlineFlagsInto(flag.CommandLine)
	uploadStagingFlag := registerUploadStagingFlag()
	agentdHashAMD64, agentdHashARM64 := registerAgentdBinaryHashFlags()
	// Design 0053 §4.2: the opencode overlay pin (register-helper pattern).
	opencodeDeliveryFlag := registerOpencodeDeliveryFlags()
	// Design 0053 §5.4 (second harness): the pi overlay pin.
	piDeliveryFlag := registerPiDeliveryFlags()
	// Epic 72 / US-72.3 (design 0058): relay-only key delivery — the
	// controller staging pass. Default OFF until the US-72.5 flip; off
	// means zero behavior change (raw-key path, byte-identical batches).
	relayFlags := registerRelayFlags()
	secretNamespaces := registerSecretNamespacesFlag(flag.CommandLine)
	flag.Parse()

	// US-43.19 / D20: the shared secret authenticating controller→API internal
	// calls. Read from the same env var the API service uses
	// (LLMSAFESPACES_INTERNAL_TOKEN) so a single mounted Secret configures both
	// sides. Empty means no X-Internal-Token header is sent; the API endpoint
	// fails closed (403) in that case, so org-suspension is non-functional
	// until both sides are configured (the chart wires both by default).
	apiInternalToken := os.Getenv("LLMSAFESPACES_INTERNAL_TOKEN")

	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))
	// #863: validate the agentd delivery contract and resolve pins.
	// Runs AFTER SetLogger (live-cluster finding: logging this block
	// earlier sent both the resolved-pins Info and the fatal
	// validation/resolution Error lines into controller-runtime's
	// pre-SetLogger delegating sink, which discards them — a silent
	// os.Exit(1)) and BEFORE SetupControllers (which needs the resolved
	// pins). Image-only is the NORMAL (Renovate-friendly) form — hashes
	// resolve from the image index annotations, covered by the digest.
	// Hash flags are optional per-image overrides (both or neither).
	// #1507: below-budget grace refuses startup.
	if err := firstStartupFlagError(validateWorkspaceTerminationGrace(workspaceTerminationGrace),
		validateIdleSuspendMaxDeferral(idleSuspendMaxDeferral), providerDeadlines.validate()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := workspace.ValidateAgentdDelivery(agentdImage, *agentdHashAMD64, *agentdHashARM64); err != nil {
		setupLog.Error(err, "invalid agentd delivery configuration")
		os.Exit(1)
	}
	// #1746: validate the update-policy default at startup — a typo'd
	// policy must fail boot, not silently fall back to OnRefresh.
	if err := workspace.ValidateAgentdUpdatePolicy(*agentdUpdatePolicy); err != nil {
		setupLog.Error(err, "invalid agentd update policy")
		os.Exit(1)
	}
	// Design 0072: validate the workspace-bus wiring at boot.
	evbusPwName, evbusPwKey := mustEventbusWiring(setupLog, eventbusFlags)
	if agentdImage != "" && (*agentdHashAMD64 == "" || *agentdHashARM64 == "") {
		// Resolve the missing pins from the digest's index annotations
		// (with the ConfigMap cache for registry outages). This happens
		// BEFORE the manager starts so a broken pin fails fast at boot
		// instead of at first pod build.
		pinCtx, pinCancel := context.WithTimeout(context.Background(), 30*time.Second)
		pins, err := workspace.ResolvePinsWithCache(pinCtx, agentdImage, *agentdHashAMD64, *agentdHashARM64)
		pinCancel()
		if err != nil {
			if errors.Is(err, workspace.ErrAgentdPinsUnavailable) {
				setupLog.Error(err, "agentd delivery: registry unreachable and no usable pin cache — either restore registry access or pin hashes manually via --agentd-binary-sha256-amd64/-arm64 (both)")
			} else {
				setupLog.Error(err, "agentd delivery: unable to resolve binary pins from image index (annotations missing or malformed) — the image is not agentd-delivery compatible, or pin hashes manually to override")
			}
			os.Exit(1)
		}
		*agentdHashAMD64 = pins.SHA256AMD64
		*agentdHashARM64 = pins.SHA256ARM64
		setupLog.Info("agentd delivery: binary pins resolved from image index annotations",
			"image", agentdImage, "sha256Amd64", *agentdHashAMD64, "sha256Arm64", *agentdHashARM64)
	}
	// Design 0051 US-2: sidecar mode runs the delivery artifact as a
	// second container — enabling it without delivery is a startup error.
	if err := workspace.ValidateAgentdSidecar(agentdSidecarEnabled, agentdImage); err != nil {
		setupLog.Error(err, "invalid agentd sidecar configuration")
		os.Exit(1)
	}

	// Design 0053 §4.2: opencode overlay delivery — same contract as
	// agentd above (independent pin and cadence; exit 83/84 vs 81/82).
	opencodeImage, opencodeBinarySHA256AMD64, opencodeBinarySHA256ARM64 := validateAndResolveOpencodeDelivery(setupLog, opencodeDeliveryFlag)

	// Design 0053 §5.4: pi overlay delivery — same contract as agentd/
	// opencode above; no baked fallback (empty --pi-image is fatal).
	piImage, piBinarySHA256AMD64, piBinarySHA256ARM64 := validateAndResolvePiDelivery(setupLog, piDeliveryFlag)

	setupLog.Info("starting controller", "version", version.Version, "commit", version.CommitSHA, "built", version.BuildTime)

	// Register custom metrics with the controller-runtime metrics registry
	// (not prometheus.DefaultRegisterer). controller-runtime v0.15+ serves
	// /metrics from its own private registry; registering on the global
	// default makes the metrics invisible to the scrape endpoint.
	if err := metrics.RegisterWith(ctrlmetrics.Registry); err != nil {
		setupLog.Error(err, "unable to register custom metrics")
		os.Exit(1)
	}

	// Create manager options
	options := ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 9443}),
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "llmsafespaces-controller-leader-election",
	}

	// Restrict the cache (and thus the controllers) to a specific set of
	// namespaces if --watch-namespaces is set. Empty or "*" means cluster-wide.
	// --secret-namespaces confines the Secret informer on its own (design
	// 0058 §4.3 under rbac.scope=cluster).
	options.Cache = mustCacheOptions(watchNamespaces, *secretNamespaces, relayFlags.enabled, relayFlags.namespace)

	if enableLeaderElection {
		leaseDuration := 15 * time.Second
		renewDeadline := 10 * time.Second
		retryPeriod := 2 * time.Second
		options.LeaseDuration = &leaseDuration
		options.RenewDeadline = &renewDeadline
		options.RetryPeriod = &retryPeriod
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), options)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// Epic 72 / US-72.3: construct the relay staging config + run the
	// FAIL-LOUD startup guard (the rbac.scope=cluster gate precedent):
	// enabled without a reachable, bootstrapped router must refuse
	// startup. Nil config (flag off) = zero behavior change.
	relayStaging, err := controller.SetupRelayStaging(mgr, relayFlags.enabled, relayFlags.routerURL, relayFlags.namespace, relayFlags.tokenTTL, apiServiceURL, apiInternalToken)
	if err != nil {
		// Design 0061 §3 (M1, crash-loud arming): the DISTINCT code, not
		// bare 1 — the CrashLoop's reason becomes one describe-pod away
		// (the 81/82-agentd, 83/84-opencode ladder's fifth rung). The
		// mapping lives in the testable seam (RelayStagingExitCodeFor —
		// the opencodeOverlayDecision precedent).
		setupLog.Error(err, "relay-only key delivery: refusing to start (not armed)")
		os.Exit(controller.RelayStagingExitCodeFor(err))
	}

	// US-65.6-followup: register the agent runtime explicitly.
	opencode.Register()

	// Register webhooks. We construct the decoder explicitly because
	// controller-runtime v0.15+ removed the InjectDecoder dependency-injection
	// pattern; webhooks now require their decoder to be set at construction.
	// Without this, all admission requests panic with nil-pointer-deref on
	// the nil decoder.
	webhookDecoder := admission.NewDecoder(mgr.GetScheme())

	mgr.GetWebhookServer().Register("/validate-llmsafespaces-dev-v1-runtimeenvironment", &webhook.Admission{
		Handler: &webhooks.RuntimeEnvironmentValidator{
			Decoder:                webhookDecoder,
			AllowedImageRegistries: splitNonEmpty(allowedImageRegistries, ","),
		},
	})

	// G2 — Workspace admission webhook closes F1.2.1 (registry allow-list),
	// F1.2.2 (status forge), F1.2.9 (storage class allow-list), and RT-6.1
	// (storage size upper bound). Configuration is operator-supplied via
	// flags so the same chart works in every deployment topology.
	mgr.GetWebhookServer().Register("/validate-llmsafespaces-dev-v1-workspace", &webhook.Admission{
		Handler: &webhooks.WorkspaceValidator{
			Decoder:                  webhookDecoder,
			AllowedImageRegistries:   splitNonEmpty(allowedImageRegistries, ","),
			AllowedStorageClassNames: splitNonEmpty(allowedStorageClassNames, ","),
			MaxStorageGi:             maxStorageGi,
			MaxCPUMillicores:         maxCPUMillicores,
			MaxMemoryMi:              maxMemoryMi,
		},
	})

	// Epic 51 S51.2 — per-tenant resource quota webhook. Enforces
	// max-workspaces / max-CPU / max-memory per tenant by counting existing
	// workspace pods at admission time. Only active when limits > 0;
	// disabled (no-op) by default for single-tenant deployments.
	if maxWorkspacesPerTenant > 0 || maxCPUMillisPerTenant > 0 || maxMemoryMiPerTenant > 0 {
		mgr.GetWebhookServer().Register("/validate-pod-tenant-quota", &webhook.Admission{
			Handler: &webhooks.PodTenantQuotaValidator{
				Decoder:                webhookDecoder,
				Client:                 mgr.GetClient(),
				MaxWorkspacesPerTenant: maxWorkspacesPerTenant,
				MaxCPUMillisPerTenant:  maxCPUMillisPerTenant,
				MaxMemoryMiPerTenant:   maxMemoryMiPerTenant,
			},
		})
		setupLog.Info("tenant quota webhook enabled",
			"maxWorkspaces", maxWorkspacesPerTenant,
			"maxCPUMillis", maxCPUMillisPerTenant,
			"maxMemoryMi", maxMemoryMiPerTenant)
	}

	// Set up controllers
	uploadStaging := mustParseUploadStagingFlag(*uploadStagingFlag)
	sandboxNetwork := sandboxNetworkFlags.mustParse()
	if err := controller.SetupControllers(mgr, inferenceRelayURL, apiServiceURL, apiPublicURL, apiInternalToken, defaultRuntimeClass, previewOriginBaseDomain, bedrockRegion, bedrockInvokeRoleArn, eventbusFlags.addr, evbusPwName, evbusPwKey, uploadStaging, controller.AgentdDelivery{
		Image:               agentdImage,
		BinarySHA256AMD64:   *agentdHashAMD64,
		BinarySHA256ARM64:   *agentdHashARM64,
		UpdatePolicyDefault: v1.AgentdUpdatePolicy(*agentdUpdatePolicy),
	}, controller.OpencodeDelivery{
		Image:             opencodeImage,
		BinarySHA256AMD64: opencodeBinarySHA256AMD64,
		BinarySHA256ARM64: opencodeBinarySHA256ARM64,
	}, controller.PiDelivery{
		Image:             piImage,
		BinarySHA256AMD64: piBinarySHA256AMD64,
		BinarySHA256ARM64: piBinarySHA256ARM64,
	}, agentdSidecarEnabled, clampConcurrenctReconciles(maxConcurrentReconciles), relayStaging, workspaceTerminationGrace, !eventbusFlags.boardPresenceV2, workspace.LegacyLimitsBackfillConfig{
		Enabled:   true,
		Namespace: controllerNamespace(),
		Caps:      workspace.ResourceCaps{MaxCPUMillicores: maxCPUMillicores, MaxMemoryMi: maxMemoryMi},
	}, idleSuspendMaxDeferral, sandboxNetwork, providerDeadlines.config()); err != nil {
		setupLog.Error(err, "unable to set up controllers")
		os.Exit(1)
	}

	// 2026-12-27 57d76dfa: publish which harnesses this controller can build.
	addHarnessCapabilityPublisher(mgr, watchNamespaces, workspaceNamespace, opencodeImage, piImage, agentdSidecarEnabled)

	// Set up InferenceRelay controller (feature-gated)
	relayNamespace := os.Getenv("POD_NAMESPACE")
	if relayNamespace == "" {
		relayNamespace = "llmsafespaces"
	}
	if err := controller.SetupRelayController(mgr, relayNamespace, relayRouterURL, enableRelayController, controller.RelayArtifactConfig{
		URLs:        splitNonEmpty(relayArtifactURL, ","),
		SHA256Arm64: relayArtifactSHA256Arm64,
		SHA256Amd64: relayArtifactSHA256Amd64,
	}); err != nil {
		setupLog.Error(err, "unable to set up InferenceRelay controller")
		os.Exit(1)
	}

	// Seed the WorkspacesRunning gauge from current cluster state.
	// Without this, the gauge drifts negative on controller restart
	// because existing Active workspaces don't re-trigger the
	// Creating→Active transition that calls .Inc(), but Suspend
	// unconditionally calls .Dec().
	if err := mgr.Add(&workspaceGaugeSeeder{Client: mgr.GetClient()}); err != nil {
		setupLog.Error(err, "unable to add workspace gauge seeder")
		os.Exit(1)
	}

	// Free-models refresher (2026-06-23 cold-start optimization, item
	// #1a). Periodically fetches the opencode free-tier model catalog
	// from models.dev and publishes it as a ConfigMap that workspace
	// pods consume to pre-render their relay config before opencode
	// boots. NeedLeaderElection() returns true so only one replica
	// fetches at a time.
	if freeModels.enabled {
		fmNamespace := os.Getenv("POD_NAMESPACE")
		if fmNamespace == "" {
			fmNamespace = "llmsafespaces"
		}
		if err := mgr.Add(&freemodels.Refresher{
			Client:    mgr.GetClient(),
			Namespace: fmNamespace,
			Interval:  freeModels.interval,
			Fetcher:   &freemodels.Fetcher{URL: freeModelsAPIURL},
		}); err != nil {
			setupLog.Error(err, "unable to add free-models refresher")
			os.Exit(1)
		}
		setupLog.Info("free-models refresher enabled",
			"namespace", fmNamespace,
			"interval", freeModels.interval,
			"url", freeModelsAPIURL)
	}

	// Add health check endpoints
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

type workspaceGaugeSeeder struct {
	client.Client
}

func (s *workspaceGaugeSeeder) Start(ctx context.Context) error {
	logger := ctrl.Log.WithName("workspace-gauge-seeder")
	wsList := &v1.WorkspaceList{}
	if err := s.List(ctx, wsList); err != nil {
		return fmt.Errorf("seed workspaces running gauge: %w", err)
	}
	counts := map[[2]string]int{}
	inRecovery := 0
	for _, ws := range wsList.Items {
		if ws.Status.Phase == v1.WorkspacePhaseActive {
			runtime := ws.Spec.Runtime
			secLevel := string(ws.Spec.SecurityLevel)
			counts[[2]string{runtime, secLevel}]++
		}
		// US-24.11: seed the recovery gauge so it survives controller restart.
		if ws.Status.ConsecutiveFailures > 0 && ws.Status.Phase != v1.WorkspacePhaseActive {
			inRecovery++
		}
	}
	for k, n := range counts {
		metrics.SeedWorkspacesRunning(k[0], k[1], n)
		logger.Info("seeded WorkspacesRunning gauge", "runtime", k[0], "security_level", k[1], "count", n)
	}
	metrics.WorkspacesInRecovery.Set(float64(inRecovery))
	if inRecovery > 0 {
		logger.Info("seeded recovery gauges", "in_recovery", inRecovery)
	}
	return nil
}

// controllerNamespace is the controller's own namespace (POD_NAMESPACE,
// the downward-API env the chart sets), defaulting like the relay and
// free-models wiring.
// addHarnessCapabilityPublisher publishes which harnesses this controller
// can build, so the API never offers (or binds) one it cannot
// (2026-12-27 57d76dfa). The verdicts come from the same check the pod
// builder runs.
func addHarnessCapabilityPublisher(mgr ctrl.Manager, watchNamespaces, workspaceNamespace, opencodeImage, piImage string, agentdSidecarEnabled bool) {
	if err := mgr.Add(&workspace.HarnessCapabilityPublisher{
		Client: mgr.GetClient(),
		Reader: mgr.GetAPIReader(),
		Namespaces: workspace.HarnessCapabilityNamespaces(
			watchNamespaceList(watchNamespaces), workspaceNamespace, controllerNamespace()),
		Verdicts: (&workspace.WorkspaceReconciler{
			OpencodeImage:        opencodeImage,
			PiImage:              piImage,
			AgentdSidecarEnabled: agentdSidecarEnabled,
		}).HarnessBuildability(),
	}); err != nil {
		setupLog.Error(err, "unable to add harness capability publisher")
		os.Exit(1)
	}
}

func controllerNamespace() string {
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	return "llmsafespaces"
}

// clampConcurrenctReconciles bounds -max-concurrent-reconciles to 1..64:
// each concurrent reconciler is apiserver load, and a mistyped flag
// (0, negative, or 10000) must degrade to a safe value, not a DoS.
func clampConcurrenctReconciles(n int) int {
	if n < 1 {
		return 1
	}
	if n > 64 {
		return 64
	}
	return n
}

// relayFlags carries the Epic 72 / US-72.3 relay-only key delivery flags
// (registered together so the block stays extractable from main).
type relayFlags struct {
	enabled   bool
	routerURL string
	namespace string
	tokenTTL  time.Duration
}

// registerRelayFlags registers the Epic 72 / US-72.3 relay-only key
// delivery flags and returns the struct the flag package will PARSE
// INTO. The pointer is load-bearing: returning the struct by value
// orphans the parse targets (flag.Parse writes the local; the caller's
// copy keeps zero values) — the #1548 root cause, live since e81a500f:
// every deployment's --relay-only-key-delivery=true parsed into a dead
// struct, the controller ran healthy and never armed, and the
// split-brain incident was this bug's signature. The Into seam exists
// so the regression pin can parse a fresh FlagSet against the returned
// struct (the opencodeOverlayDecision precedent).
func registerRelayFlags() *relayFlags {
	return registerRelayFlagsInto(flag.CommandLine)
}

func registerRelayFlagsInto(fs *flag.FlagSet) *relayFlags {
	var f relayFlags
	fs.BoolVar(&f.enabled, "relay-only-key-delivery", false,
		"Epic 72 (design 0058): seal bound BYO llm-provider credentials into llm-relay envelope "+
			"Secrets and stage scoped router tokens instead of delivering raw keys. Requires the "+
			"llm-relay router (--llm-relay-router-url) and --api-service-url; startup REFUSES, loud, "+
			"when the router is unreachable or unbootstrapped. Default false (raw-key path).")
	fs.StringVar(&f.routerURL, "llm-relay-router-url", "",
		"Base URL of the llm-relay BYO resolve router (e.g. http://llm-relay-router.llm-relay.svc.cluster.local) "+
			"— the internal mint/rotate API and the router URL staged into workspace tokens. "+
			"Required when --relay-only-key-delivery is enabled.")
	fs.StringVar(&f.namespace, "llm-relay-namespace", "llm-relay",
		"Namespace holding the llm-relay router and the staged envelope Secrets. "+
			"Required when --relay-only-key-delivery is enabled.")
	fs.DurationVar(&f.tokenTTL, "relay-token-ttl", 24*time.Hour,
		"TTL of staged router tokens (design 0058 §4.4). Renewal re-mints at ~TTL/2 via the "+
			"staging pass. Clamp: 1s..7d (router-enforced).")
	return &f
}

// mustParseUploadStagingFlag parses the design-0060 upload-staging
// knob flag or exits loudly (a typo'd knob must never silently default).
func mustParseUploadStagingFlag(raw string) workspace.UploadStagingConfig {
	cfg, err := workspace.ParseUploadStagingFlag(raw)
	if err != nil {
		setupLog.Error(err, "invalid --upload-staging")
		os.Exit(1)
	}
	return cfg
}

// registerUploadStagingFlag registers the design-0060 upload-staging
// knob flag and returns its destination (parsed by
// mustParseUploadStagingFlag after flag.Parse).
func registerUploadStagingFlag() *string {
	v := new(string)
	flag.StringVar(v, "upload-staging", "",
		"Design 0060 PR 2.5: the upload-staging knobs as k=v pairs (budget=<bytes>, "+
			"floor=<bytes>, concurrent=<n>, ttlMs=<ms>, applyTimeoutMs=<ms>) — landed as agentd env "+
			"on BOTH the sidecar and workspace containers. Empty = agentd defaults "+
			"(48MiB/24MiB/4/15m/60s). Unknown keys are rejected at boot, not defaulted.")
	return v
}

// registerAgentdBinaryHashFlags registers the optional per-image
// agentd binary hash overrides (#863 — set BOTH or NEITHER).
func registerAgentdBinaryHashFlags() (amd64, arm64 *string) {
	amd64, arm64 = new(string), new(string)
	flag.StringVar(amd64, "agentd-binary-sha256-amd64", "",
		"#863: OPTIONAL per-image override — sha256 (64 hex) of the amd64 workspace-agentd "+
			"binary inside --agentd-image. Normally unset: hashes resolve from the image index "+
			"annotations at startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	flag.StringVar(arm64, "agentd-binary-sha256-arm64", "",
		"#863: OPTIONAL per-image override — sha256 (64 hex) of the arm64 workspace-agentd "+
			"binary inside --agentd-image. Normally unset: hashes resolve from the image index "+
			"annotations at startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	return amd64, arm64
}

// opencodeDeliveryFlags holds the opencode overlay's flag pointers
// (design 0053 §4.2) — the register-helper pattern keeps main()'s funlen
// budget intact.
type opencodeDeliveryFlags struct {
	image    *string
	shaAMD64 *string
	shaARM64 *string
}

// registerOpencodeDeliveryFlags registers --opencode-image and the
// optional per-image binary hash overrides (set BOTH or NEITHER).
func registerOpencodeDeliveryFlags() *opencodeDeliveryFlags {
	f := &opencodeDeliveryFlags{image: new(string), shaAMD64: new(string), shaARM64: new(string)}
	flag.StringVar(f.image, "opencode-image", "",
		"Design 0053 §4.2: digest-pinned opencode image (ghcr.io/.../opencode@sha256:...) delivered to "+
			"workspace pods via a read-only image volume mounted at /opencode (workspace container only). "+
			"Empty (default) = baked-in mode (opencode stays in runtimes/base; S1 is opt-in). "+
			"Must be digest-pinned; the supervisor verifies the binary's sha256 against the pins before spawn.")
	flag.StringVar(f.shaAMD64, "opencode-binary-sha256-amd64", "",
		"Design 0053 §4.2: OPTIONAL per-image override — sha256 (64 hex) of the amd64 opencode "+
			"binary inside --opencode-image. Normally unset: hashes resolve from the image index "+
			"annotations at startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	flag.StringVar(f.shaARM64, "opencode-binary-sha256-arm64", "",
		"Design 0053 §4.2: OPTIONAL per-image override — sha256 (64 hex) of the arm64 opencode "+
			"binary inside --opencode-image. Normally unset: hashes resolve from the image index "+
			"annotations at startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	return f
}

// validateAndResolveOpencodeDelivery runs the opencode overlay's startup
// guard and pin resolution (mirroring the agentd block inline in main,
// extracted for main()'s funlen budget).
func validateAndResolveOpencodeDelivery(setupLog logr.Logger, f *opencodeDeliveryFlags) (image, amd64, arm64 string) {
	image, amd64, arm64 = *f.image, *f.shaAMD64, *f.shaARM64
	if err := workspace.ValidateOpencodeDelivery(image, amd64, arm64); err != nil {
		setupLog.Error(err, "invalid opencode delivery configuration")
		os.Exit(1)
	}
	if image != "" && (amd64 == "" || arm64 == "") {
		pinCtx, pinCancel := context.WithTimeout(context.Background(), 30*time.Second)
		pins, err := workspace.ResolveOpencodePinsWithCache(pinCtx, image, amd64, arm64)
		pinCancel()
		if err != nil {
			if errors.Is(err, workspace.ErrOpencodePinsUnavailable) {
				setupLog.Error(err, "opencode delivery: registry unreachable and no usable pin cache — either restore registry access or pin hashes manually via --opencode-binary-sha256-amd64/-arm64 (both)")
			} else {
				setupLog.Error(err, "opencode delivery: unable to resolve binary pins from image index (annotations missing or malformed) — the image is not opencode-delivery compatible, or pin hashes manually to override")
			}
			os.Exit(1)
		}
		amd64, arm64 = pins.SHA256AMD64, pins.SHA256ARM64
		setupLog.Info("opencode delivery: binary pins resolved from image index annotations",
			"image", image, "sha256Amd64", amd64, "sha256Arm64", arm64)
	}
	return image, amd64, arm64
}

// piDeliveryFlags holds the second-harness overlay's flag pointers
// (design 0053 §5.4) — the register-helper pattern keeps main()'s funlen
// budget intact.
type piDeliveryFlags struct {
	image    *string
	shaAMD64 *string
	shaARM64 *string
}

// registerPiDeliveryFlags registers --pi-image (MANDATORY — pi was never
// baked into the base image) and the optional per-image binary hash
// overrides (set BOTH or NEITHER).
func registerPiDeliveryFlags() *piDeliveryFlags {
	f := &piDeliveryFlags{image: new(string), shaAMD64: new(string), shaARM64: new(string)}
	flag.StringVar(f.image, "pi-image", "",
		"Design 0053 §5.4 (second harness): digest-pinned pi image (ghcr.io/.../pi@sha256:...) delivered to "+
			"workspace pods via a read-only image volume mounted at /pi (workspace container only). MANDATORY — "+
			"pi was never baked into the base image; the supervisor verifies the binary's sha256 against the "+
			"per-arch pins before any harness spawn (exit 85/86).")
	flag.StringVar(f.shaAMD64, "pi-binary-sha256-amd64", "",
		"Design 0053 §5.4: OPTIONAL per-image override — sha256 (64 hex) of the amd64 pi binary "+
			"inside --pi-image. Normally unset: hashes resolve from the image index annotations at "+
			"startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	flag.StringVar(f.shaARM64, "pi-binary-sha256-arm64", "",
		"Design 0053 §5.4: OPTIONAL per-image override — sha256 (64 hex) of the arm64 pi binary "+
			"inside --pi-image. Normally unset: hashes resolve from the image index annotations at "+
			"startup (single Renovate-updatable coordinate). Set BOTH hashes or NEITHER.")
	return f
}

// validateAndResolvePiDelivery runs the pi overlay's startup guard and
// pin resolution (mirroring the agentd/opencode blocks inline in main,
// extracted for main()'s funlen budget): validation is fatal on an
// empty/unpinned image, then image-only pins resolve from the index
// annotations with the ConfigMap cache for registry outages.
func validateAndResolvePiDelivery(setupLog logr.Logger, f *piDeliveryFlags) (image, amd64, arm64 string) {
	image, amd64, arm64 = *f.image, *f.shaAMD64, *f.shaARM64
	if err := workspace.ValidatePiDelivery(image, amd64, arm64); err != nil {
		setupLog.Error(err, "invalid pi delivery configuration")
		os.Exit(1)
	}
	if image != "" && (amd64 == "" || arm64 == "") {
		pinCtx, pinCancel := context.WithTimeout(context.Background(), 30*time.Second)
		pins, err := workspace.ResolvePiPinsWithCache(pinCtx, image, amd64, arm64)
		pinCancel()
		if err != nil {
			if errors.Is(err, workspace.ErrPiPinsUnavailable) {
				setupLog.Error(err, "pi delivery: registry unreachable and no usable pin cache — either restore registry access or pin hashes manually via --pi-binary-sha256-amd64/-arm64 (both)")
			} else {
				setupLog.Error(err, "pi delivery: unable to resolve binary pins from image index (annotations missing or malformed) — the image is not pi-delivery compatible, or pin hashes manually to override")
			}
			os.Exit(1)
		}
		amd64, arm64 = pins.SHA256AMD64, pins.SHA256ARM64
		setupLog.Info("pi delivery: binary pins resolved from image index annotations",
			"image", image, "sha256Amd64", amd64, "sha256Arm64", arm64)
	}
	return image, amd64, arm64
}

// registerAgentdUpdatePolicyFlag registers --agentd-update-policy (#1746):
// the instance-level default for agentdDelivery.updatePolicy. The
// register-helper pattern (like the hash flags above) keeps main()'s
// funlen budget intact.
func registerAgentdUpdatePolicyFlag() *string {
	v := new(string)
	flag.StringVar(v, "agentd-update-policy", "",
		"#1746: instance-level default for agentdDelivery.updatePolicy — when a desired "+
			"agentd digest change applies to RUNNING workspace pods. OnRefresh (default): "+
			"never roll running pods; the digest is recorded on status (agentdPendingDigest) "+
			"and applies at the next natural pod recreation (compute refresh, suspend/resume, "+
			"other) — the user owns when their sessions are interrupted. Rolling: roll pods on "+
			"digest drift, drain-aware (#761). Per-workspace spec.agentdDelivery.updatePolicy "+
			"overrides this default.")
	return v
}

// sandboxNetworkFlagValues holds the workspace network sandbox flags
// (tsk-mild-uniform-reviews); the chart renders them from networkPolicy.*
// and workspaceDNS.*.
type sandboxNetworkFlagValues struct {
	requiredPolicies *string
	dnsService       *string
	dnsPodSelector   *string
	clusterDomain    *string
	clusterDNSOpen   *bool
}

func registerSandboxNetworkFlags() sandboxNetworkFlagValues {
	return sandboxNetworkFlagValues{
		requiredPolicies: flag.String("required-sandbox-policies", "",
			"Comma list of Kind/name (NetworkPolicy or CiliumNetworkPolicy) that must exist in the workspace "+
				"namespace before a workspace pod is created. A missing one holds the workspace in Creating "+
				"with a PodBuildFailed condition naming it (retried every 30s). Empty = no gate."),
		dnsService: flag.String("workspace-dns-service", "",
			"namespace/name of the workspace DNS resolver Service. When set, workspace pods get dnsPolicy None "+
				"with the Service's ClusterIP as nameserver (the resolver refuses DNS-rebind names), and pod "+
				"creation waits for the Service. Empty = cluster DNS."),
		dnsPodSelector: flag.String("workspace-dns-pod-selector", "",
			"k=v,k=v labels of the workspace DNS resolver pods: the DNS peer of per-workspace egress NetworkPolicies."),
		clusterDomain: flag.String("workspace-dns-cluster-domain", "cluster.local",
			"Cluster DNS domain for the workspace pods' search path when --workspace-dns-service is set."),
		clusterDNSOpen: flag.Bool("workspace-dns-cluster-dns-open", false,
			"Also allow DNS to kube-dns in per-workspace egress NetworkPolicies (the chart's "+
				"workspaceDNS.legacyClusterDNSEgress rollout lever)."),
	}
}

func (f sandboxNetworkFlagValues) mustParse() workspace.SandboxNetworkConfig {
	cfg, err := parseSandboxNetworkFlags(*f.requiredPolicies, *f.dnsService,
		*f.dnsPodSelector, *f.clusterDomain, *f.clusterDNSOpen)
	if err != nil {
		setupLog.Error(err, "invalid workspace network sandbox flags")
		os.Exit(1)
	}
	return cfg
}

// parseSandboxNetworkFlags builds the workspace network sandbox config from
// its flags (tsk-mild-uniform-reviews).
func parseSandboxNetworkFlags(policies, dnsService, dnsPodSelector, clusterDomain string, clusterDNSOpen bool) (workspace.SandboxNetworkConfig, error) {
	refs, err := workspace.ParseSandboxPolicyRefs(policies)
	if err != nil {
		return workspace.SandboxNetworkConfig{}, fmt.Errorf("--required-sandbox-policies: %w", err)
	}
	ns, name, err := workspace.ParseNamespacedName(dnsService)
	if err != nil {
		return workspace.SandboxNetworkConfig{}, fmt.Errorf("--workspace-dns-service: %w", err)
	}
	sel, err := workspace.ParseLabelsFlag(dnsPodSelector)
	if err != nil {
		return workspace.SandboxNetworkConfig{}, fmt.Errorf("--workspace-dns-pod-selector: %w", err)
	}
	if name != "" && len(sel) == 0 {
		return workspace.SandboxNetworkConfig{}, fmt.Errorf("--workspace-dns-service requires --workspace-dns-pod-selector")
	}
	return workspace.SandboxNetworkConfig{
		RequiredPolicies:    refs,
		DNSServiceNamespace: ns,
		DNSServiceName:      name,
		ClusterDomain:       clusterDomain,
		DNSPodSelector:      sel,
		ClusterDNSOpen:      clusterDNSOpen,
	}, nil
}
