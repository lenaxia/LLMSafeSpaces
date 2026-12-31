# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOCLEAN=$(GOCMD) clean
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod
BINARY_NAME=llmsafespaces
BINARY_UNIX=$(BINARY_NAME)_unix

# Build targets
.PHONY: txacquire-lint promptorigin-lint promptorigin-inventory all build clean test cover lint fmt fmt-check imports imports-check vet generate deepcopy \
        helm-lint helm-template helm-template-debug helm-install-dry-run helm-package helm-render \
        helm-chart-test helm-deploy \
        openapi-validate \
        repolint repolint-build chart-sync-migrations install-hooks \
        tla \
        relay-bin \
        abi-generate abi-lint abi-breaking abi-check abi-codegen-tools \
        check tools-install \
        gitleaks gitleaks-tree gitleaks-history govulncheck trivy-fs trivy-config security-scan \
        migration-roundtrip migration-fk-cascade migration-idempotent migration-data-cleanup migration-safety migration-safety-docker \
        test-full cover-floor mutation \
        demo demo-teardown \
        release-tag release-verify-changelog

# Codegen tool pins — codegen must be reproducible, unlike lint tools.
BUF_VERSION=v1.72.0
PROTOC_GEN_GO_VERSION=v1.36.11
PROTOC_GEN_CONNECT_GO_VERSION=v1.20.0

all: test build

build:
	$(GOBUILD) -o $(BINARY_NAME) -v ./api/cmd/api

clean:
	$(GOCLEAN)
	rm -f $(BINARY_NAME)
	rm -f $(BINARY_UNIX)

test:
	$(GOTEST) -v ./...

cover:
	$(GOTEST) -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out

lint:
	golangci-lint run

fmt:
	$(GOCMD) fmt ./...

# fmt-check: verify gofmt has been run. Used by pre-commit and CI to
# block PRs that contain unformatted Go. Lists offending files and
# exits non-zero. To fix locally: `make fmt`.
fmt-check:
	@unformatted=$$(gofmt -l . | grep -v '/node_modules/' || true); \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt: the following files are not formatted:"; \
		echo "$$unformatted"; \
		echo ""; \
		echo "Run 'make fmt' to fix."; \
		exit 1; \
	fi

imports:
	@which goimports >/dev/null 2>&1 || $(GOCMD) install golang.org/x/tools/cmd/goimports@latest
	goimports -w $$(find . -name '*.go' -not -path './frontend/node_modules/*' -not -path './sdks/*/node_modules/*')

# imports-check: verify goimports has been run (import grouping +
# unused-import removal). Same enforcement model as fmt-check.
imports-check:
	@which goimports >/dev/null 2>&1 || $(GOCMD) install golang.org/x/tools/cmd/goimports@latest
	@bad=$$(goimports -l . | grep -v '/node_modules/' || true); \
	if [ -n "$$bad" ]; then \
		echo "goimports: the following files have wrong imports:"; \
		echo "$$bad"; \
		echo ""; \
		echo "Run 'make imports' to fix."; \
		exit 1; \
	fi

vet:
	$(GOCMD) vet ./...

generate:
	$(GOCMD) generate ./...

# deepcopy: regenerate pkg/apis zz_generated.deepcopy.go via
# controller-gen (kubebuilder object:generate — see
# hack/update-deepcopy.sh for why code-generator's deepcopy-gen was a
# silent no-op here).
deepcopy:
	chmod +x ./hack/update-deepcopy.sh
	./hack/update-deepcopy.sh

# Cross compilation
build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GOBUILD) -o $(BINARY_UNIX) -v ./api/cmd/api

build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GOBUILD) -o $(BINARY_UNIX)-arm64 -v ./api/cmd/api

# relay-proxy: standalone relay binary for OCI/GCP VMs (Epic 42)
relay-bin:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GOBUILD) -o deploy/relay-proxy-arm64 ./cmd/relay-proxy/
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GOBUILD) -o deploy/relay-proxy-amd64 ./cmd/relay-proxy/

docker-build:
	docker build -t $(BINARY_NAME):latest .

docker-run:
	docker run --rm -p 8080:8080 $(BINARY_NAME):latest

# ---------------------------------------------------------------------------
# Helm chart targets
# ---------------------------------------------------------------------------
HELM=helm
CHART_DIR=helm
RELEASE_NAME?=llmsafespaces
RELEASE_NS?=llmsafespaces

helm-lint:
	$(HELM) lint $(CHART_DIR)

helm-template:
	$(HELM) template $(RELEASE_NAME) $(CHART_DIR) -n $(RELEASE_NS)

helm-template-debug:
	$(HELM) template $(RELEASE_NAME) $(CHART_DIR) -n $(RELEASE_NS) --debug

# Renders against the live cluster's API server. Requires kubeconfig.
helm-install-dry-run:
	$(HELM) install $(RELEASE_NAME) $(CHART_DIR) -n $(RELEASE_NS) --create-namespace --dry-run

helm-package:
	$(HELM) package $(CHART_DIR) -d dist/

# helm-render: lint + template the chart. Catches:
#   - syntax errors / missing template files
#   - undefined values referenced by templates
#   - invalid Helm chart structure (missing Chart.yaml, etc.)
# Design 0053 §4.5 + §5.4: ALL THREE delivery pins are mandatory at
# render — synthetic digests are injected so bundled-defaults rendering
# stays a syntax check, NOT a pin check (chart tests own the
# mandatory-pin gate).
# S8: the frontend is enabled by default and refuses an empty
# api.config.security.allowedOrigins, so a synthetic origin is injected
# the same way (the chart tests own that gate too).
# Output is discarded; we only care about the exit code. Pre-commit
# and CI use this; for debugging use helm-template or
# helm-template-debug to see the rendered manifests.
SYNTHETIC_AGENTD_DIGEST ?= sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
SYNTHETIC_OPENCODE_DIGEST ?= sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210
SYNTHETIC_PI_DIGEST ?= sha256:9999999999999999999999999999999999999999999999999999999999999999
helm-render:
	$(HELM) lint $(CHART_DIR)
	$(HELM) template $(RELEASE_NAME) $(CHART_DIR) -n $(RELEASE_NS) \
		--set controller.agentdDelivery.image=ghcr.io/lenaxia/llmsafespaces/agentd@$(SYNTHETIC_AGENTD_DIGEST) \
		--set controller.opencodeDelivery.image=ghcr.io/lenaxia/llmsafespaces/opencode@$(SYNTHETIC_OPENCODE_DIGEST) \
		--set controller.piDelivery.image=ghcr.io/lenaxia/llmsafespaces/pi@$(SYNTHETIC_PI_DIGEST) \
		--set 'api.config.security.allowedOrigins[0]=https://render.invalid' \
		>/dev/null

# helm-chart-test: run the Go-based chart rendering tests (chart_test.go).
# These tests render manifests via `helm template` and assert structural
# invariants that `helm-render` (lint + template) cannot catch — e.g. that
# the MCP namespace uses .Release.Namespace, that probes use tcpSocket, that
# additionalHosts includes the /api path, etc.
#
# Requires helm on PATH. Silently skips if helm is absent (see chart_test.go).
# Run by CI in both the `test` and `test-full` jobs (helm installed there).
# Also run by `make check` so local contributors catch regressions before push.
helm-chart-test:
	$(GOTEST) ./helm/...

# helm-deploy: upgrade the release on the live cluster. Enforces:
#   1. Local branch is synced with origin/main (prevents deploying stale
#      chart files — the incident cause from worklog 0140 where migration
#      000014 was missing from the ConfigMap because the local repo was
#      behind the CI-built image).
#   2. CRDs are applied before helm upgrade (Helm 3 does not upgrade CRDs
#      in crds/ on upgrade).
#   3. Chart lint passes.
#
# Usage:
#   make helm-deploy                                          # defaults
#   make helm-deploy RELEASE_NS=default IMAGE_TAG=sha-abc1234 # override
#   make helm-deploy HELM_FLAGS="--set frontend.enabled=true"  # extra flags
#
# Local overrides (gitignored): create helm/values.local.yaml
# to persist cluster-specific values (e.g. redis.host, mcp.enabled=false).
# The file is automatically included on every helm-deploy when present.
IMAGE_TAG?=
HELM_FLAGS?=
LOCAL_VALUES_FILE := $(CHART_DIR)/values.local.yaml
LOCAL_VALUES_FLAG := $(if $(wildcard $(LOCAL_VALUES_FILE)),-f $(LOCAL_VALUES_FILE))
helm-deploy:
	@echo "== helm-deploy: checking git sync =="
	@git fetch origin main --quiet
	@LOCAL=$$(git rev-parse HEAD) && REMOTE=$$(git rev-parse origin/main) && \
	  if [ "$$LOCAL" != "$$REMOTE" ]; then \
	    echo "ERROR: local HEAD ($$LOCAL) != origin/main ($$REMOTE)"; \
	    echo "Run 'git pull --ff-only' first. Deploying stale chart files"; \
	    echo "causes missing migrations and broken deployments."; \
	    exit 1; \
	  fi
	$(if $(LOCAL_VALUES_FLAG),@echo "== helm-deploy: using local overrides $(LOCAL_VALUES_FILE) ==",@echo "WARNING: $(LOCAL_VALUES_FILE) not found — deploying with chart defaults only. Create this file to persist cluster-specific overrides (redis host, ingress, rbac scope, etc.)")
	@echo "== helm-deploy: applying CRDs =="
	kubectl apply -f $(CHART_DIR)/crds/
	@echo "== helm-deploy: linting chart =="
	$(HELM) lint $(CHART_DIR) $(LOCAL_VALUES_FLAG)
	@echo "== helm-deploy: upgrading release $(RELEASE_NAME) in $(RELEASE_NS) =="
	$(HELM) upgrade $(RELEASE_NAME) $(CHART_DIR) -n $(RELEASE_NS) \
	  $(LOCAL_VALUES_FLAG) \
	  $(if $(IMAGE_TAG),--set api.image.tag=$(IMAGE_TAG) \
	                      --set controller.image.tag=$(IMAGE_TAG) \
	                      --set frontend.image.tag=$(IMAGE_TAG) \
	                      --set runtimeEnvironments.base.image.tag=$(IMAGE_TAG)) \
	  $(HELM_FLAGS)
	@echo "== helm-deploy: waiting for rollout =="
	@kubectl -n $(RELEASE_NS) rollout status deploy/$(RELEASE_NAME)-api --timeout=120s || true
	@kubectl -n $(RELEASE_NS) rollout status deploy/$(RELEASE_NAME)-controller --timeout=120s || true
	@echo "== helm-deploy: verifying cluster CRDs match chart (worklog 0465) =="
	@$(MAKE) repolint-build >/dev/null
	@./bin/repolint -cluster-drift || { \
	  echo "ERROR: deployed CRDs drift from chart YAMLs after kubectl apply."; \
	  echo "       The kubectl apply step at the start of helm-deploy should have"; \
	  echo "       resolved this. If you see this message, the apply was rejected"; \
	  echo "       (often because Helm's hook order or RBAC interfered)."; \
	  echo "       Investigate before proceeding — workspace activate paths will"; \
	  echo "       silently lose pruned fields like spec.suspend."; \
	  exit 1; \
	}
	@echo "== helm-deploy: done =="

# ---------------------------------------------------------------------------
# Local demo (issue #2305)
# ---------------------------------------------------------------------------
# demo: the one-command story — bootstrap a kind cluster with the web
# frontend enabled (a values override on the bootstrap install; chart
# defaults untouched), run the e2e smoke (demo workspace + one real chat
# exchange), surface the suspend → resume → session-history-persists
# moment, then print the working browser URL (port-forward of the
# frontend Service). Idempotent: re-runs converge. See local/demo.sh.
#
# The chat + persistence legs need an LLM gateway:
#   LLM_BASE_URL=https://... LLM_API_KEY=... LLM_MODEL=... make demo
# Without them those legs are skipped loudly (bootstrap + URL still run).
demo:
	bash local/demo.sh

# demo-teardown: stop the demo's port-forwards, then remove the kind
# cluster (local/teardown.sh does the cluster half).
demo-teardown:
	bash local/demo.sh --stop-forwards
	bash local/teardown.sh

# ---------------------------------------------------------------------------
# OpenAPI validation
# ---------------------------------------------------------------------------
openapi-validate:
	$(MAKE) -C sdks validate

# ---------------------------------------------------------------------------
# Repository layout lint (migration numbering, worklog numbering, chart drift)
# ---------------------------------------------------------------------------
# repolint: lint checks invoked by .githooks/pre-commit and CI. Catches the
# failure modes that have caused production incidents:
#   - duplicate database migration version numbers (silent skip on cluster)
#   - non-sequential migration version numbers (gap = deleted migration)
#   - duplicate worklog numbers (history confusion)
#   - drift between api/migrations/ and helm/migrations/
#   - drift between Go CRD struct fields and chart CRD openAPIV3Schema
#     (apiserver silently drops unknown fields; see worklog 0118-0119)
# See pkg/repolint/sequence_test.go and pkg/repolint/crd_drift_test.go for
# the regression cases and worklog 0098 for the originating incident.
repolint: repolint-build
	./bin/repolint

# tla: the TLC model-checking lane (spec/tla/README.md) — the same script CI
# runs (.github/workflows/tla-model-checking.yml): pinned tla2tools, every
# MC_*.cfg model, state-space bounds enforced (spec/tla/models.tsv).
tla:
	spec/tla/run-tlc-lane.sh

# repolint-build: build the repolint binary WITHOUT running checks. Used by
# .githooks/post-rewrite, which needs the binary available even when the
# worklog sequence is currently broken (the exact state the hook fixes).
# The plain `repolint` target builds THEN runs checks, so it returns
# non-zero on a worklog collision — making it useless as a build step
# inside the very hook that resolves the collision.
# txacquire-lint: the #2535 double-acquire analyzer (pkg/lint/txacquire)
# — flags a pgxpool acquire (pool.Query/QueryRow/Exec/Begin/…) reachable
# while a pgx.Tx begun from a pool is live. Production code only
# (-test=false): tests open concurrent transactions on purpose. Run by
# the Lint job in .github/workflows/ci.yml.
txacquire-lint:
	$(GOCMD) run ./cmd/txacquirelint -test=false ./...

# promptorigin-lint: the prompt-writer analyzer (pkg/lint/promptorigin,
# tsk-outland-yoke-covers) — enumerates every call that posts user-role
# text into an agent session and fails one whose text carries no
# structured origin envelope (agentmessage.Stamp). Production code only
# (-test=false). `make promptorigin-inventory` prints every site with
# its classification. Run by the Lint job in .github/workflows/ci.yml.
promptorigin-lint:
	$(GOCMD) run ./cmd/promptoriginlint -test=false ./...

promptorigin-inventory:
	$(GOCMD) run ./cmd/promptoriginlint -test=false -inventory ./... | sort -u

repolint-build:
	$(GOBUILD) -o bin/repolint ./cmd/repolint

# runwatchdog-build: build the #1844 run-watchdog binary (detection
# predicate for dropped synchronize events — zero workflow runs on a
# pushed PR head). Used by .github/workflows/run-watchdog.yml; the
# logic lives in pkg/runwatchdog with red-first unit tests.
runwatchdog-build:
	$(GOBUILD) -o bin/runwatchdog ./cmd/runwatchdog

# chart-sync-migrations: copy api/migrations/*.sql into helm/migrations/.
# Run this every time you add a migration so the Helm-bundled copy stays in
# sync with the canonical one. The pre-commit hook will fail if you forget.
chart-sync-migrations:
	$(GOBUILD) -o bin/repolint ./cmd/repolint
	./bin/repolint -fix-drift

# flux-sync-crds: sync helm/crds/*.yaml into deploy/flux/crds/ (the
# tracked Flux path mirror + its kustomization) — the release-train CRD
# guard's fix side (issue #2092). Run this in the SAME PR as any CRD
# schema change under helm/crds/; the pre-commit hook and CI fail on
# drift. The release checklist then carries the mirror into the ops
# repo's cluster-llmsafespaces-crds kustomization: schema change =
# train gate on CRD apply (helm upgrade never touches crds/).
flux-sync-crds:
	$(GOBUILD) -o bin/repolint ./cmd/repolint
	./bin/repolint -fix-flux-crds

# sync-harness-enum: regenerate the kubebuilder harness enum marker and
# BOTH CRD yaml enum lists (helm/crds/ + the deploy/flux/crds/ mirror)
# from pkg/agent's harness registry — the ONE vocabulary (#2222 gap 3;
# "the CRD schema generates from the registry"). Run this in the SAME
# PR that adds a registry entry; the pre-commit hook and CI fail on
# drift, and the CRD schema change also trips the flux-sync-crds train
# gate (the mirror must ride the same PR).
sync-harness-enum:
	$(GOBUILD) -o bin/repolint ./cmd/repolint
	./bin/repolint -fix-harness-enum
	./bin/repolint -fix-flux-crds

# install-hooks: wire .githooks/ into git's hook path. Run once per fresh
# clone. After this, every `git commit` runs `make repolint` and rejects the
# commit on failure, and every `git rebase` / `git commit --amend` runs
# the post-rewrite hook which auto-renumbers any worklog that collides
# with origin/main (the failure mode behind the long string of
# "chore: fix worklog number collision" commits in this repo's history).
install-hooks:
	git config core.hooksPath .githooks
	chmod +x .githooks/pre-commit
	chmod +x .githooks/post-rewrite
	@echo "Installed: git core.hooksPath = .githooks"
	@echo "Pre-commit hook runs repolint on every commit (worklog collisions auto-fix)."
	@echo "Post-rewrite hook auto-renumbers worklogs after every rebase / --amend."

# ---------------------------------------------------------------------------
# Quality gates (Epic 19: pre-merge automation)
# ---------------------------------------------------------------------------
# tools-install: install the developer tools the gates rely on. Run once
# per fresh clone, or after a Go-toolchain upgrade. Idempotent.
tools-install: abi-codegen-tools
	$(GOCMD) install golang.org/x/tools/cmd/goimports@latest
	$(GOCMD) install github.com/client9/misspell/cmd/misspell@latest
	@which golangci-lint >/dev/null 2>&1 || \
		$(GOCMD) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
	@echo "Tools installed: goimports, misspell, golangci-lint, buf, protoc-gen-go, protoc-gen-connect-go"
	@echo "protoc-gen-es comes from frontend/node_modules (npm install in frontend/)."
	@echo "Other tools (helm, gitleaks, govulncheck, trivy) are checked"
	@echo "by the relevant gates and installed on demand."

# abi-codegen-tools: the pinned schema codegen toolchain (plus goimports —
# generated Go is piped through it so the imports gate and the regen
# freshness gate agree byte-for-byte). Used by the CI abi-schema job (which
# needs no lint tools) and by tools-install.
abi-codegen-tools:
	$(GOCMD) install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
	$(GOCMD) install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	$(GOCMD) install connectrpc.com/connect/cmd/protoc-gen-connect-go@$(PROTOC_GEN_CONNECT_GO_VERSION)
	$(GOCMD) install golang.org/x/tools/cmd/goimports@latest

# --- Harness ABI schema (Epic 69 / US-69.1) --------------------------------
# The .proto sources are the ABI (pkg/abi/llmsafespaces/abi/v1/); generated
# code lands in pkg/abi/v1 (Go) and frontend/src/abi (TS, consumed in S3).
# Hand edits to generated files cannot survive `make abi-check`.

# abi-generate: regenerate all stubs. Requires buf + protoc plugins on PATH
# (make tools-install) and frontend/node_modules for protoc-gen-es. The Go
# output is piped through goimports so the generated tree satisfies the same
# imports gate as hand-written code (and regen stays idempotent). The same
# invocation regenerates pkg/session/contract_gen.go (sessiongen — ADR 0056
# T3: the schema is the single source of truth for the session contract).
abi-generate:
	@export PATH="$$(go env GOPATH)/bin:$$PATH:frontend/node_modules/.bin"; \
	buf generate pkg/abi && \
	goimports -w pkg/abi/v1 && \
	go run ./cmd/sessiongen

# abi-lint: buf STANDARD lint over the schema (exceptions documented in buf.yaml).
abi-lint:
	@export PATH="$$(go env GOPATH)/bin:$$PATH"; \
	buf lint

# abi-breaking: run buf breaking IF the S2 freeze is armed. abi/FROZEN
# contains ONLY the baseline git ref (armed 2026-08-31 at US-69.8's
# entrance, design 0055 D5): from there the schema is additive-only —
# breaking changes require a design amendment.
abi-breaking:
	@export PATH="$$(go env GOPATH)/bin:$$PATH"; \
	if [ -f abi/FROZEN ]; then \
		echo "abi/FROZEN present — breaking gate ARMED against $$(cat abi/FROZEN)"; \
		git fetch -q origin $$(cat abi/FROZEN) --depth=1 2>/dev/null || true; \
		git worktree add -q "$${TMPDIR:-/tmp}/abi-frozen-baseline" $$(cat abi/FROZEN) 2>/dev/null || true; \
		buf breaking --against "$${TMPDIR:-/tmp}/abi-frozen-baseline"; \
		rc=$$?; \
		git worktree remove --force "$${TMPDIR:-/tmp}/abi-frozen-baseline" 2>/dev/null || true; \
		exit $$rc; \
	else \
		echo "abi/FROZEN absent — S1 evolution window, breaking gate advisory only (D5)"; \
	fi

# abi-check: the CI gate. Lint + breaking + Go regeneration freshness. (TS
# freshness is verified in the CI abi job, which has npm; locally run
# make abi-generate with frontend/node_modules present.) The freshness diff
# covers pkg/session/contract_gen.go too: a schema change that is not
# regenerated into the session view fails CI (T3 — no drift by construction).
abi-check: abi-lint abi-breaking
	@export PATH="$$(go env GOPATH)/bin:$$PATH:frontend/node_modules/.bin"; \
	buf generate pkg/abi && goimports -w pkg/abi/v1 && \
	go run ./cmd/sessiongen && \
	git diff --exit-code -- pkg/abi/v1 pkg/session/contract_gen.go || \
		{ echo "generated code is stale (or a codegen tool is missing — run make abi-codegen-tools) — run make abi-generate and commit"; exit 1; }
	@echo "ABI schema gates passed."

# check: run all the pre-merge quality gates locally. Mirrors what CI
# will block on. Use this before pushing to avoid CI round-trips.
#   - fmt-check     : gofmt is clean
#   - imports-check : goimports is clean
#   - vet           : go vet finds nothing
#   - lint          : golangci-lint finds nothing
#   - helm-render   : chart lints and renders
#   - repolint      : migration/worklog/chart-drift sequence checks
check: fmt-check imports-check vet lint helm-render helm-chart-test repolint
	@echo ""
	@echo "All quality gates passed."

# pre-commit-fix: auto-fix the mechanical issues that pre-commit blocks on,
# and re-stage the modified files so the next `git commit` succeeds.
#
# Use this when pre-commit fails on:
#   - gofmt           (alignment, indentation)
#   - goimports       (import grouping / unused imports)
#   - misspell        (US-locale spelling: "behaviour" → "behavior", etc)
#   - chart drift     (api/migrations/ ↔ helm/migrations/)
#   - staticcheck S1016 (struct → struct conversion idiom)
#
# Does NOT auto-fix:
#   - errcheck / bodyclose / sqlclosecheck (semantic; need code changes)
#   - duplicate migration numbers (load-bearing; need human rename decision)
#   - CRD drift (need Go ↔ chart schema reconciliation)
#   - gitleaks findings (rotate the secret + remove from diff)
#
# After running, only the staged files that pre-commit had complained about
# are added back; we DO NOT touch unstaged user changes.
pre-commit-fix:
	@echo "== pre-commit-fix: snapshot staged files =="
	@staged=$$(git diff --cached --name-only --diff-filter=ACM | grep -E '\.(go|sql)$$' || true); \
	if [ -z "$$staged" ]; then \
		echo "No Go/SQL files staged; only chart-drift and worklog-fix will run."; \
	fi; \
	echo "== gofmt =="; \
	$(GOCMD) fmt ./... >/dev/null; \
	echo "== goimports =="; \
	$(MAKE) -s imports >/dev/null; \
	echo "== misspell =="; \
	which misspell >/dev/null 2>&1 || $(GOCMD) install github.com/client9/misspell/cmd/misspell@latest; \
	misspell -w -locale US $$(find . -name '*.go' -not -path './frontend/node_modules/*' -not -path './sdks/*/node_modules/*') >/dev/null 2>&1 || true; \
	echo "== chart-sync-migrations =="; \
	$(MAKE) -s chart-sync-migrations >/dev/null; \
	echo "== fix-worklogs =="; \
	$(GOBUILD) -o bin/repolint ./cmd/repolint >/dev/null 2>&1; \
	./bin/repolint -fix-worklogs; \
	echo "== restage modified files =="; \
	if [ -n "$$staged" ]; then \
		echo "$$staged" | xargs -r git add; \
	fi; \
	git add helm/migrations/ 2>/dev/null || true; \
	git add worklogs/ 2>/dev/null || true; \
	echo ""; \
	echo "Auto-fixes applied and re-staged. Re-run 'git commit' to retry."

# pre-commit-fix-strict: like pre-commit-fix but ALSO runs the gates after
# fixing, so you can confirm the commit will now go through. Slower (~30s
# golangci-lint run) but no surprises.
pre-commit-fix-strict: pre-commit-fix
	@echo ""
	@echo "== verifying gates =="
	@$(MAKE) -s repolint
	@$(MAKE) -s fmt-check
	@$(MAKE) -s imports-check
	@$(MAKE) -s lint
	@echo ""
	@echo "All gates pass. 'git commit' should succeed now."

# recover-stash: dig dangling commits out of git's lost-and-found and
# print which ones contain Go/SQL/worklog/markdown files. Used when a
# rebase + stash dance lost untracked files (the failure mode in
# worklog 0123). Read-only — never modifies anything.
#
# Once you find the SHA, recover individual files with:
#   git show <sha>:path/to/file > path/to/file
recover-stash:
	@echo "Scanning git fsck --lost-found for dangling commits..."
	@for sha in $$(git fsck --lost-found 2>/dev/null | grep "dangling commit" | awk '{print $$3}'); do \
		files=$$(git show --stat $$sha 2>/dev/null | grep -E '\.(go|sql|md|tsx?|yaml)$$' | head -8 || true); \
		if [ -n "$$files" ]; then \
			echo ""; \
			echo "=== $$sha ==="; \
			git log --oneline -1 $$sha 2>/dev/null; \
			echo "$$files"; \
		fi; \
	done
	@echo ""
	@echo "To recover a file from a SHA above:"
	@echo "  git show <sha>:path/to/file > path/to/file"

# ---------------------------------------------------------------------------
# Security scanners (Epic 19, PR B)
# ---------------------------------------------------------------------------
# Three complementary scanners:
#   gitleaks    -- secrets in STAGED changes only (the pre-commit gate;
#                  seconds). Test fixtures allow-listed via .gitleaks.toml.
#   gitleaks-tree    -- secrets in the working tree (--no-git; the PR gate)
#   gitleaks-history -- full commit-graph scan (~5-8 min; the scheduled
#                  + push-to-main CI job). Never run per-commit: history
#                  is immutable, so a commit can't fix what it reports.
#   govulncheck -- Go vulnerability database; only fails on CALLED vulns
#   trivy fs    -- multi-language CVEs (npm, pip, mvn, go.mod, ...)
#   trivy config-- K8s manifest + Dockerfile misconfig
#
# Run individually for fast feedback or all of them via `security-scan`.

gitleaks:
	@which gitleaks >/dev/null 2>&1 || { \
		echo "gitleaks not installed; install from https://github.com/gitleaks/gitleaks"; \
		exit 1; }
	gitleaks protect --staged --redact -c .gitleaks.toml --no-banner

gitleaks-tree:
	@which gitleaks >/dev/null 2>&1 || { \
		echo "gitleaks not installed; install from https://github.com/gitleaks/gitleaks"; \
		exit 1; }
	gitleaks detect --redact --no-git -c .gitleaks.toml --no-banner

gitleaks-history:
	@which gitleaks >/dev/null 2>&1 || { \
		echo "gitleaks not installed; install from https://github.com/gitleaks/gitleaks"; \
		exit 1; }
	gitleaks detect --redact -c .gitleaks.toml --no-banner

govulncheck:
	@which govulncheck >/dev/null 2>&1 || $(GOCMD) install golang.org/x/vuln/cmd/govulncheck@latest
	govulncheck ./...

trivy-fs:
	@which trivy >/dev/null 2>&1 || { \
		echo "trivy not installed; install from https://github.com/aquasecurity/trivy"; \
		exit 1; }
	trivy fs --severity HIGH,CRITICAL --exit-code 1 \
		--skip-dirs frontend/node_modules \
		--skip-dirs sdks/typescript/node_modules \
		--ignorefile .trivyignore \
		.

trivy-config:
	@which trivy >/dev/null 2>&1 || { \
		echo "trivy not installed; install from https://github.com/aquasecurity/trivy"; \
		exit 1; }
	trivy config --severity HIGH,CRITICAL --exit-code 1 \
		--skip-dirs frontend/node_modules \
		--skip-dirs sdks/typescript/node_modules \
		--skip-dirs design/stories/epic-17-security-review \
		--skip-dirs local \
		--ignorefile .trivyignore \
		.

# security-scan: run all four scanners. Mirrors the CI security-scan
# workflow exactly. Slow (~30s); use the individual targets for tighter
# loops.
security-scan: gitleaks-tree govulncheck trivy-fs trivy-config
	@echo ""
	@echo "All security scanners passed."

# ---------------------------------------------------------------------------
# Migration safety (Epic 19, PR C)
# ---------------------------------------------------------------------------
# Runs the migration round-trip + FK cascade + idempotency suite from
# .github/workflows/migration-safety.yml, but locally against a Postgres
# you supply via PG* env vars (PGHOST, PGUSER, PGPASSWORD, PGDATABASE).
#
# Setup:
#   docker run -d --rm --name pg-test -p 5432:5432 \
#     -e POSTGRES_USER=llmsafespaces -e POSTGRES_PASSWORD=test \
#     -e POSTGRES_DB=llmsafespaces postgres:16
#   export PGHOST=localhost PGUSER=llmsafespaces PGPASSWORD=test PGDATABASE=llmsafespaces
#   make migration-safety
#
# All three sub-targets re-create the schema from scratch in a single
# database, so they're not parallelizable. Run them in order or use
# the meta target.

migration-roundtrip:
	@command -v psql >/dev/null 2>&1 || { echo "psql not installed"; exit 1; }
	@: $${PGHOST:?must set PG* env vars}
	bash hack/migration-roundtrip.sh

migration-fk-cascade:
	@command -v psql >/dev/null 2>&1 || { echo "psql not installed"; exit 1; }
	@: $${PGHOST:?must set PG* env vars}
	bash api/migrations/test/fk_cascade.sh

migration-idempotent:
	@command -v psql >/dev/null 2>&1 || { echo "psql not installed"; exit 1; }
	@: $${PGHOST:?must set PG* env vars}
	bash hack/migration-idempotent.sh

migration-data-cleanup:
	@command -v psql >/dev/null 2>&1 || { echo "psql not installed"; exit 1; }
	@: $${PGHOST:?must set PG* env vars}
	bash hack/migration-data-cleanup.sh

migration-safety: migration-roundtrip migration-idempotent migration-fk-cascade migration-data-cleanup
	@echo ""
	@echo "All migration safety checks passed."

# migration-safety-docker: run the full migration-safety suite against a
# throwaway postgres:16 container that this target starts and tears down.
# Requires Docker + host-side PostgreSQL client tools (psql, pg_isready).
# Mirrors .github/workflows/migration-safety.yml exactly (all four
# checks), so what runs in CI runs identically here.
#
# Used by .githooks/pre-commit (only when .sql files are staged AND docker
# is available) to give local feedback before push. Skips cleanly when
# docker is absent, so it never blocks a commit on a docker-less machine.
#
# Override the image with LSS_PGIMAGE (defaults to postgres:16). Skip the
# pre-commit invocation with LSS_SKIP_MIGRATION_GATE=1.
migration-safety-docker:
	bash hack/migration-safety-docker.sh

# ---------------------------------------------------------------------------
# Test rigor (Epic 19, PR D)
# ---------------------------------------------------------------------------

# test-full: full test suite (no -short) with race detector. Mirrors
# the `test-full` job in ci.yml. Use this before pushing if you've
# touched anything performance-sensitive.
test-full:
	$(GOTEST) -timeout 600s -race -count=1 ./...

# cover-floor: run the coverage-instrumented test suite and assert the
# total coverage is at or above the floor (50%). Mirrors the gate in
# the CI `test` job — run locally to verify before pushing.
cover-floor:
	$(GOTEST) -timeout 300s -race -short \
		-coverprofile=coverage.out \
		-covermode=atomic \
		-coverpkg=./... \
		./...
	@total=$$($(GOCMD) tool cover -func=coverage.out | awk '/^total:/ {print $$3}' | tr -d '%'); \
	if awk -v t="$$total" 'BEGIN { exit !(t < 50) }'; then \
		echo "FAIL: total coverage $${total}% is below the 50.0% floor."; \
		exit 1; \
	fi; \
	echo "OK: total coverage $${total}% (floor 50.0%)"

# mutation: run gremlins mutation testing against the security-critical
# packages. Slow (~5-15 min per package on a laptop). Mirrors the
# nightly mutation.yml workflow. Set TARGET=path/to/pkg to scope.
mutation:
	@which gremlins >/dev/null 2>&1 || { \
		echo "gremlins not installed; install with"; \
		echo "  GOSUMDB=off GOTOOLCHAIN=local go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.6.0"; \
		exit 1; }
	@target=$${TARGET:-pkg/secrets}; \
	echo "Running gremlins on ./$${target} ..."; \
	gremlins unleash ./$${target} --workers 2

# release-verify-changelog: confirm CHANGELOG.md has a section for VERSION.
# Used by release-tag and by CI on tag push.
# Accepts semver with optional pre-release suffix (e.g. 0.3.0, 0.15.4-rc.1).
release-verify-changelog:
	@test -n "$(VERSION)" || { echo "VERSION is required (make release-verify-changelog VERSION=0.3.0)"; exit 1; }
	@grep -E "^## \[$(VERSION)\] - [0-9]{4}-[0-9]{2}-[0-9]{2}" CHANGELOG.md >/dev/null \
		|| { echo "FAIL: CHANGELOG.md is missing a section for v$(VERSION)."; \
		     echo "Add a heading like '## [$(VERSION)] - $$(date -u +%Y-%m-%d)' with the release notes."; \
		     exit 1; }
	@echo "OK: CHANGELOG section for v$(VERSION) found."

# release-tag: cut an annotated release tag and push it. The Release
# workflow on GitHub Actions builds/publishes everything from there.
#
# Usage:
#   make release-tag VERSION=0.3.0
#   make release-tag VERSION=0.15.4-rc.1
#
# Checks:
#   - VERSION matches semver (X.Y.Z with optional -prerelease)
#   - main is up to date with origin
#   - CHANGELOG.md has a section for the version
#   - tag doesn't already exist
release-tag:
	@test -n "$(VERSION)" || { echo "VERSION is required (make release-tag VERSION=0.3.0)"; exit 1; }
	@echo "$(VERSION)" | grep -E '^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$$' >/dev/null \
		|| { echo "FAIL: VERSION must be semver X.Y.Z with optional -prerelease (e.g. 0.3.0 or 0.3.0-rc.1)."; exit 1; }
	@git rev-parse -q --verify "refs/tags/v$(VERSION)" >/dev/null \
		&& { echo "FAIL: tag v$(VERSION) already exists."; exit 1; } || true
	@$(MAKE) -s release-verify-changelog VERSION=$(VERSION)
	@echo "Fetching origin..."
	@git fetch origin main >/dev/null
	@behind=$$(git rev-list --count HEAD..origin/main); \
	if [ "$$behind" -ne 0 ]; then \
		echo "FAIL: HEAD is $$behind commits behind origin/main. Rebase first."; \
		exit 1; \
	fi
	@echo "Cutting tag v$(VERSION)..."
	@git tag -a "v$(VERSION)" -m "Release v$(VERSION)"
	@echo "Pushing tag v$(VERSION) to origin..."
	@git push origin "v$(VERSION)"
	@echo ""
	@echo "Tag v$(VERSION) pushed. The Release workflow is now running:"
	@echo "  https://github.com/lenaxia/LLMSafeSpaces/actions/workflows/release.yml"
	@echo "Watch for the GitHub Release to appear at:"
	@echo "  https://github.com/lenaxia/LLMSafeSpaces/releases/tag/v$(VERSION)"

# harness-behavior-tier1: the REV-2 contract's tier-1 battery (§6's
# mocked per-PR column) — the per-behavior pin families in their owning
# packages, run as ONE named gate. Every -run alternative was verified
# against a real test func on the landed head (the r0 review caught a
# half-dead pattern — TestMessageIntegrity matched nothing while the
# leg stayed green on its other alternative; the r1 rule: every named
# family's own tests must appear in the leg's -v output). The tier-2/3
# lanes (harness-behavior-tier2/3: the real-LLM suites under
# tests/harness/) wire as those suites land (tsk-ivory-musket-generates).
# The #2480 contract-vs-pins coverage audit (2026-12-24) completed the
# battery's per-behavior enumeration: the contract's B9 leg (the
# emission-register + real-wire translate/fold pins — the real-binary
# pin stays ci.yml's origin-pin job, it needs the pinned binary), B2's
# adapters' translation matrix, and B8's API cursor-walk pins — every
# new selector verified against real funcs (and green) on the landed
# head, per the r1 rule.
harness-behavior-tier1:
	@echo "== harness-behavior tier 1: the per-behavior mocked pin families =="
	@echo "-- B1 send/settle totality: the 2257 admission-redelivery family + the 2118 usagestream lane pins + the provider-429 exhaustion + the sendsettle taxonomy suite"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPiRedeliveryAfterAnsweredTurnNoOps|TestAdmission'
	$(GOTEST) -count=1 -timeout 600s ./api/internal/app/ -run 'TestPin_2118|TestBoardWakeWorker_AttemptLeaseSerializesReplicas'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/ -run 'TestProvider429'
	$(GOTEST) -tags integration -count=1 -timeout 600s ./tests/harness/sendsettle/
	@echo "-- the pending_input lifecycle (the 2026-12-16 owner directive 'what about questions/callbacks?'): the question/answer/resume legs + the wait-freeze + the slot/lease interaction, the REAL board.Service over the PG board lane (skips typed when TEST_DATABASE_URL is absent — the suite runs on the CI PG lane)"
	$(GOTEST) -tags integration -count=1 -timeout 600s ./tests/harness/questioncallback/
	@echo "-- B2 typed-failure fidelity: the turn-failure canonical reasons + the pi/opencode translation matrices over the ONE classifier"
	$(GOTEST) -count=1 -timeout 600s ./pkg/session/ -run 'TestTurnFailure'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/pi/ -run 'TestTranslateAssistant|TestTranslateEntries'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/opencode/ -run 'TestTranslateMessage|TestTranslateV2Message|TestTranslateV2History|TestApplyV2IdleOutcome'
	@echo "-- B3 status truth: the D9 vocab matrix + the busy-settle 1722 family + the phantom-busy heal matrix"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPin_D9|TestCachedState'
	$(GOTEST) -count=1 -timeout 600s ./api/internal/handlers/ -run 'TestReconcileSessionState'
	@echo "-- B5 compaction completion: the seam compact-arm pins (the declared dispositions + the benign-verdict vocabulary)"
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/pi/ -run 'TestSeamClient_CompactionCapable|TestSeamClient_SessionSummarize|TestBridgeSessionClient_CompactRidesTheSlowDoer'
	@echo "-- B6 stream integrity: the eventbroker SSE-replay-ordering + user-broker ring family + the authority/ABI replay-resume pins"
	$(GOTEST) -count=1 -timeout 600s ./api/internal/services/eventbroker/ -run 'TestSSEReplayOrdering|TestUserBroker'
	$(GOTEST) -count=1 -timeout 600s ./pkg/abi/abiclient/ -run 'TestStreamResume|TestStreamReseed'
	@echo "-- B7 lifecycle-edge recovery: the pi turntail taxonomy + the sessionstate reseed family + the parity gates + the third-harness embedding proof"
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/pi/ -run 'TestClassifyTurnTail'
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/sessionstate/ -run 'TestReseed|TestReplay'
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestControlSocketHarnessParityGate|TestThirdHarness|TestV2TurnResume'
	@echo "-- B7 boot-readiness leg (2026-12-24): the credential-resolution gate + the SSE-connect gate that close the boot-replay race the bounded re-arm's own decision couldn't prevent (confirmed live: a correctly-decided re-drive still failed on opencode's unresolved credential chain and a not-yet-subscribed event stream)"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPin_CredReady_|TestPin_SSEConnected_'
	@echo "-- B7 runtime credential gate (2026-12-25): the SAME credential race recurring post-boot, for the entire pod lifetime, via the live event-driven auto-resume path (Observe) the #2499 boot gate never covered -- confirmed live on a real v0.44.74 pod ~6 minutes after a clean boot"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPin_RuntimeCredReady_|TestPin_AwaitRuntimeCredentialReadiness_|TestPin_RuntimeGate_|TestPin_ResumeWithID_|TestPin_PiResume_|TestPin_OpencodeResume_UsesTheSameReusableGateHarness'
	@echo "-- B7 work-continuation: the restart-mid-work recovery suite's mocked legs (the continuation + the born-red failure-mode matrix)"
	$(GOTEST) -count=1 -timeout 600s ./tests/harness/restartmidwork/ -run 'TestHarnessRestartMidWorkRecovery$$|TestHarnessRestartMidWorkFailureModesBornRed'
	@echo "-- B8 history completeness: the CountMessages cursor-walk convergence pins + the API/opencode cursor-walk-to-empty-page pins"
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/opencode/ -run 'TestAdapter_CountMessages|TestVerifyDelivery'
	$(GOTEST) -count=1 -timeout 600s ./api/internal/handlers/ -run 'TestGetHistory|TestPaginateContractHistory'
	@echo "-- B9 live streaming render (#2469): the emission id-join seam + the translator's part lifecycle + the reference fold's mid-stream render"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPin_ER_'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/opencode/ -run 'TestPin_2469_'
	$(GOTEST) -count=1 -timeout 600s ./pkg/abi/abiclient/ -run 'TestPin_2469_'
	@echo "-- MA meta-action classes (#2503, §2.11): MA-1 the edit-execution class (the suite's apply/failure/history-parity legs over both harnesses + the adapters' edit-translation pins) + MA-2 the undo class (the registry-agreement leg — the undo arm skips loudly naming undo.revert)"
	$(GOTEST) -tags integration -count=1 -timeout 300s ./tests/harness/metaaction/
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/pi/ -run 'TestTranslate_ToolFusion|TestToolExecutionEndPreservesInput|TestToolcallEndThenArglessStart'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/opencode/ -run 'TestGetHistory_245EditToolStillDiffs|TestGetHistory_245WriteToolCarriesInput'
	@echo "-- MA-3 the archive/delete class: the #1882 delete-propagation convergence family + the #1879 archive-visibility verdict family + the SSE archived/unarchived stream + the harness-side typed-miss delete"
	$(GOTEST) -count=1 -timeout 600s ./api/internal/handlers/ -run 'TestPropagateSessionDeleted|TestApplySessionDeleteEffects|TestHardDeleteSession_UserRouteMarksDeletedAt|TestPublishSessionArchived'
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestMCPSessionArchive|TestSessionList_StaleArchivedSet_StampedUnfiltered|TestSessionList_FreshArchivedSet_NoMarker'
	$(GOTEST) -count=1 -timeout 600s ./pkg/agent/opencode/ -run 'TestAdapterV2Arms_DeleteSession'
	@echo "-- MA-4 the clear class: the #1310 pending-input lease lifecycle (resolve-by-absence + the lease-diff clear)"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/sessionstate/ -run 'TestAct_ResolveByAbsence|TestLeasePass_DiffMatrix|TestLeasePass_EmptyLiveEmpties'
	@echo "-- B3/B4/B5/B6 suites: the credential-free fake-harness legs (the real-LLM arms skip loudly naming the missing credential)"
	$(GOTEST) -count=1 -timeout 900s ./tests/harness/longchain/ ./tests/harness/compaction/ ./tests/harness/statusprop/ ./tests/harness/ssereconnect/
	@echo "-- the REV-2 real-failure lane: the stub-relay wire pins (the scripted provider's own shapes — the arms' gate)"
	$(GOTEST) -count=1 -timeout 300s ./tests/harness/stubrelay/
	@echo "-- B9-B13 fleet bounds: the 2026-12-18 incident-fix pin families"
	$(GOTEST) -count=1 -timeout 600s ./cmd/workspace-agentd/ -run 'TestPiPolicyFleetCap|TestAttachErrorStatus|TestSupervisorDirect|TestArchivedSetHandler|TestCharterDispatch'
	$(GOTEST) -count=1 -timeout 300s ./pkg/board/ -run 'TestAdmissionProbe'
	$(GOTEST) -count=1 -timeout 300s ./controller/internal/workspace/ -run 'TestPodBuilder_FleetCap'
	@echo "== tier 1 battery complete =="

# harness-behavior-tier2: the REV-2 contract's real-LLM nightly suites (§6's
# tier-2 column — tests/harness/, ONE package per suite, the harness handle
# parameterized inside per the ONE-implementation rule). Credentials ride the
# local/test.sh pattern (LLM_BASE_URL/LLM_API_KEY/LLM_MODEL — the suite SKIPs
# loudly naming the credential when absent: governance rule 5, a skip is never
# a pass). Budget caps (turns/tokens/wall-time — the #2387 posted decision)
# fail LOUDLY inside the suites naming the cap, the run, and the partial
# ledger — never a silent truncate. The nightly workflow
# (.github/workflows/harness-behavior-nightly.yml) is this target's caller.
harness-behavior-tier2:
	@echo "== harness-behavior tier 2: the real-LLM suites =="
	@fail=0; \
	{ \
	echo "-- the REV-2 real-failure lane: the stub-relay arms (the REAL harness + the scripted stub provider — the recorded failure classes reproduced for REAL; gated on the stub's own availability, never on LLM_* credentials)"; \
	$(GOTEST) -count=1 -timeout 600s ./tests/harness/stubrelay/ || fail=1; \
	$(GOTEST) -tags integration -count=1 -timeout 1800s ./tests/harness/sendsettle/ -run 'TestHarnessSendSettleTotality_RealEmptyCompletionStubRelay' || fail=1; \
	echo "-- the agentd IC-1 admission arm: the REAL harness + the REAL admission stack against the recorded provider-429 shapes (the lane's fifth stub-relay arm — the tier-1 battery's selector family is mocked-only)"; \
	$(GOTEST) -count=1 -timeout 900s ./cmd/workspace-agentd/ -run 'TestAdmissionReal429StubRelay' || fail=1; \
	echo "-- B3 status truth: the spawn/restore/restart/re-claim/upgrade × busy/settled/failed edge matrix"; \
	$(GOTEST) -count=1 -timeout 2400s -v ./tests/harness/statusprop/ || fail=1; \
	echo "-- B4 long-chain endurance: the ≥200-turn ledger + no-progress dump"; \
	$(GOTEST) -count=1 -timeout 2400s -v ./tests/harness/longchain/ || fail=1; \
	echo "-- B5 compaction completion: the real threshold crossing + coherent continuation"; \
	$(GOTEST) -count=1 -timeout 2400s -v ./tests/harness/compaction/ || fail=1; \
	echo "-- B6 stream integrity: the forced-disconnect × 5-cycle matrix + fold accounting"; \
	$(GOTEST) -count=1 -timeout 2400s -v ./tests/harness/ssereconnect/ || fail=1; \
	} ; \
	if [ $$fail -ne 0 ]; then \
	echo "== tier 2 battery RED: at least one suite failed — every suite's verdict is above (a red battery is still red, never at the cost of blinding the rest) =="; \
	exit 1; \
	fi; \
	echo "== tier 2 battery complete =="

# harness-behavior-tier3: the fail-closed pre-release gate battery (the #2387
# posted decision: a red tier-3 BLOCKS the train — release.yml's build jobs
# need this job). Same suites as tier-2; the gate lives in the release
# workflow's needs chain, not here.
harness-behavior-tier3: harness-behavior-tier2
	@echo "== tier 3 gate battery complete (fail-closed: a red above blocks the train) =="
