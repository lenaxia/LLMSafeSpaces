# Runner image for the self-hosted llmsafespaces-ci ARC scale set
# (docs/ci/self-hosted-runners.md).
#
# The bare actions-runner image lacks most of the ubuntu-24.04 hosted
# toolset, so jobs that call kubectl, make, gcc (cgo / -race), psql, node,
# ... without an install step failed only on self-hosted runners
# (2027-01-01, `missing required binary: kubectl`). This image adds every
# tool the self-hosted-eligible jobs use without installing it themselves,
# at the hosted image's versions where it has one. Go, Java and Python
# toolchains still come from setup-go / setup-java / setup-python, as on
# hosted.
#
# Built amd64-only by .github/workflows/ci-runner-image.yml (the ci-runners
# NodePool is amd64) and pinned by digest in llmsafespaces-ops-prod
# ci-cluster/apps/arc-runners/helm-release.yaml.
#
# Reproducibility: the base is digest-pinned, apt resolves against a fixed
# snapshot.ubuntu.com date, and every downloaded binary is checked against
# a pinned sha256. To refresh, bump the versions/SNAPSHOT here, rebuild,
# and update the digest in ops-prod.

# Ubuntu archive snapshot (noble, -updates, -security) all packages resolve
# against, in both stages. Signed by the same Ubuntu archive key as the
# live archive.
ARG UBUNTU_SNAPSHOT=20261231T000000Z

# Two stages: `base` is the llmsafespaces-ci image (ci-runner-image.yml
# builds it with target: base); `home` is the -home variant for the
# home-cluster llmsafespaces-home scale sets, built on top of it (below).

# ghcr.io/actions/actions-runner:2.339.1 (linux/amd64)
FROM ghcr.io/actions/actions-runner:2.339.1@sha256:c42d2486c3e48af611257202bf1616cceaa916d5b56d5a1c84a5a138d206e84f AS base

USER root
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG UBUNTU_SNAPSHOT

# Hosted ubuntu-24.04 image 20261129 versions, except kubectl (matched to
# the clusters' 1.35 minor and the kindest/node:v1.35 images) and protoc
# (not on the hosted image).
ARG KUBECTL_VERSION=v1.35.12
ARG KUBECTL_SHA256=8f92535a14b567adbda5b48f8192105ad42f53027d9b5f9edb869451809917e6
ARG YQ_VERSION=v4.54.3
ARG YQ_SHA256=129534601871538efe0ba4c5e62a34fb1d5f469bcb975c4fddeb467d82974973
ARG COMPOSE_VERSION=v2.38.2
ARG COMPOSE_SHA256=486b3ffc0f806ca2efbc430cef89955386011662f0c76bad17c103d059cfa9cf
ARG NODE_VERSION=v22.23.5
ARG NODE_SHA256=cdeb8670a0c81f51b4dc4ac61919f9b1ad917b304bf8221eb939570663d240f8
# buf matches BUF_VERSION in the Makefile.
ARG BUF_VERSION=v1.72.0
ARG BUF_SHA256=8720830e26a733da55bb89bcd3cb44849c0965fc0c44fb5d691cccdc64dca5af
ARG HELM_VERSION=v3.22.1
ARG HELM_SHA256=896cf63684a42a723d61c980369d6e588330927deb13676ca0d85006dd6da0ea
ARG KIND_VERSION=v0.33.0
ARG KIND_SHA256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
ARG PROTOC_VERSION=37.1
ARG PROTOC_SHA256=46f17ec11a31c78aee697c1e588924b8a3c85d72ffbd10690f6b617a331e4bd8

# Only the snapshot sources are used; the base image's own lists (live
# archive + git-core PPA) are bypassed for this layer and left untouched.
RUN printf 'deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] https://snapshot.ubuntu.com/ubuntu/%s %s main universe\n' \
      "$UBUNTU_SNAPSHOT" noble "$UBUNTU_SNAPSHOT" noble-updates "$UBUNTU_SNAPSHOT" noble-security \
      > /tmp/snapshot.list \
 && APT=(-o Dir::Etc::SourceList=/tmp/snapshot.list -o Dir::Etc::SourceParts=/nonexistent) \
 && apt-get "${APT[@]}" update \
 && DEBIAN_FRONTEND=noninteractive apt-get "${APT[@]}" install -y --no-install-recommends \
      bc bsdextrautils build-essential bzip2 dnsutils file gettext-base gnupg \
      iproute2 iputils-ping lsof lz4 netcat-openbsd openssh-client patch pkg-config \
      postgresql-client python3-pip python3-venv redis-tools rsync shellcheck \
      socat sqlite3 time tree wget xxd xz-utils zip zstd \
 && rm -rf /var/lib/apt/lists/* /tmp/snapshot.list

WORKDIR /tmp/tools
RUN fetch() { curl -fsSL --retry 3 -o "$1" "$2" && echo "$3  $1" | sha256sum -c -; } \
 && fetch kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl" "$KUBECTL_SHA256" \
 && install -m 0755 kubectl /usr/local/bin/kubectl \
 && fetch yq "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_amd64" "$YQ_SHA256" \
 && install -m 0755 yq /usr/local/bin/yq \
 && fetch docker-compose "https://github.com/docker/compose/releases/download/${COMPOSE_VERSION}/docker-compose-linux-x86_64" "$COMPOSE_SHA256" \
 && install -D -m 0755 docker-compose /usr/local/lib/docker/cli-plugins/docker-compose \
 && ln -s /usr/local/lib/docker/cli-plugins/docker-compose /usr/local/bin/docker-compose \
 && fetch node.tar.xz "https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-x64.tar.xz" "$NODE_SHA256" \
 && tar -xJf node.tar.xz -C /usr/local --strip-components=1 --exclude='*/CHANGELOG.md' --exclude='*/README.md' --exclude='*/LICENSE' \
 && fetch helm.tar.gz "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz" "$HELM_SHA256" \
 && tar -xzf helm.tar.gz --strip-components=1 linux-amd64/helm && install -m 0755 helm /usr/local/bin/helm \
 && fetch kind "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION}/kind-linux-amd64" "$KIND_SHA256" \
 && install -m 0755 kind /usr/local/bin/kind \
 && fetch buf "https://github.com/bufbuild/buf/releases/download/${BUF_VERSION}/buf-Linux-x86_64" "$BUF_SHA256" \
 && install -m 0755 buf /usr/local/bin/buf \
 && fetch protoc.zip "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOC_VERSION}/protoc-${PROTOC_VERSION}-linux-x86_64.zip" "$PROTOC_SHA256" \
 && unzip -q protoc.zip -d /usr/local bin/protoc 'include/*' \
 && chmod 0755 /usr/local/bin/protoc \
 && cd / && rm -rf /tmp/tools

# Fail the build if any required tool is missing. Keep this list in step
# with the toolset check in .github/workflows/ci-runner-canary.yml.
RUN for t in kubectl make gcc g++ cc xz zip unzip wget rsync file nc lsof \
             shellcheck yq jq psql pg_isready redis-cli node npm npx pip3 \
             python3 buf protoc docker docker-compose helm kind git curl \
             openssl sha256sum base64 timeout bc awk sed tar gzip zstd ss tc \
             dig patch tree column diff ps envsubst socat sqlite3 xxd; do \
       command -v "$t" >/dev/null || { echo "missing: $t"; exit 1; }; \
     done \
 && docker compose version && kubectl version --client && node --version && npm --version \
 && helm version --short && kind version && yq --version && buf --version && protoc --version

# Hosted runners set ImageOS; setup-go (and other setup-* caches) put it in
# the cache key. Without it every self-hosted job missed the hosted Go
# module/build cache and re-uploaded its own (Board suite 485-647 s vs 185 s
# hosted on the first runs).
ENV ImageOS=ubuntu24

WORKDIR /home/runner
USER runner

# ---------------------------------------------------------------------------
# The -home variant (target: home), for the home-cluster ARC scale
# sets llmsafespaces-home / llmsafespaces-home-small
# (docs/ci/self-hosted-runners.md). Those runner pods are unprivileged
# (restricted PSA, uid 1001, allowPrivilegeEscalation: false, no Docker
# daemon), and every job on them shares the home network's one public IP.
# So this variant:
#   - bakes the toolchains the routed jobs would otherwise download from
#     github.com unauthenticated on every run (Go and Temurin into the
#     toolcache setup-go / setup-java look in first; promtool,
#     golangci-lint, gitleaks, hurl, maven, the envtest assets);
#   - adds postgresql-16 and redis-server, which the local-services
#     composite action runs as plain uid-1001 processes in place of
#     `services:` containers;
#   - drops docker, docker-compose and kind: there is no daemon, and a
#     misrouted Docker job fails fast with "command not found".
#
# Built on the base stage above, so the apt layer and the base tool pins
# have one source. Reproducibility as in the base: apt resolves against a fixed
# snapshot.ubuntu.com date, and every download is checked against a
# pinned sha256 (for maven and the envtest assets, upstream publishes
# sha512; the sha256 here was recorded after verifying that sha512).

FROM base AS home

USER root
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG UBUNTU_SNAPSHOT

# go.mod's toolchain (setup-go go-version "1.26.12" / go-version-file).
ARG GO_VERSION=1.26.12
ARG GO_SHA256=625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f
# setup-java java-version '21' (tla-model-checking tlc). TEMURIN_SEMVER is
# the Adoptium API's version_data.semver, the name setup-java caches under
# ('+' -> '-').
ARG TEMURIN_VERSION=21.0.13.1+2
ARG TEMURIN_SEMVER=21.0.13+100000002.0.LTS
ARG TEMURIN_SHA256=bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e
# ci.yml test/test-full Install promtool.
ARG PROMTOOL_VERSION=3.4.1
ARG PROMTOOL_SHA256=09203151c132f36b004615de1a3dea22117ad17e6d7a59962e34f3abf328f312
# ci.yml lint golangci-lint-action version.
ARG GOLANGCI_LINT_VERSION=2.13.1
ARG GOLANGCI_LINT_SHA256=b17bfbc9d4aaa48be7f4f1ce3240bc3d8200c870c072bacf15c26219e2cfb9cc
# security-scan.yml gitleaks.
ARG GITLEAKS_VERSION=8.21.2
ARG GITLEAKS_SHA256=5bc41815076e6ed6ef8fbecc9d9b75bcae31f39029ceb55da08086315316e3ba
# ci.yml sdk-contract hurl.
ARG HURL_VERSION=5.0.1
ARG HURL_SHA256=b1f1bb24f889842f74e6b1a79df15aebd179b9e585639b8a2a2d55b22c295cc3
ARG MAVEN_VERSION=3.9.16
ARG MAVEN_SHA256=80ffca22aed9e8b9713a232f3394fd81d7f20322df75efdb2b047dbd3e3a23bb
# envtest.yml `setup-envtest use 1.31.x` (1.31.0 is the only 1.31 release
# in controller-tools' envtest-releases.yaml). Laid out as setup-envtest's
# --bin-dir store, so `setup-envtest use 1.31.0 -i --bin-dir /opt/envtest`
# resolves offline.
ARG ENVTEST_K8S_VERSION=1.31.0
ARG ENVTEST_K8S_SHA256=b72c0c764c797e6b2cfd6d417abdad7b25d4fbc9f8475edeb44c8dd598999b76

ENV RUNNER_TOOL_CACHE=/opt/hostedtoolcache \
    AGENT_TOOLSDIRECTORY=/opt/hostedtoolcache \
    ENVTEST_BIN_DIR=/opt/envtest

# postgresql-16 ships a post-install "main" cluster; the local-services
# action initdb's its own under $RUNNER_TEMP, so none is created.
RUN printf 'deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] https://snapshot.ubuntu.com/ubuntu/%s %s main universe\n' \
      "$UBUNTU_SNAPSHOT" noble "$UBUNTU_SNAPSHOT" noble-updates "$UBUNTU_SNAPSHOT" noble-security \
      > /tmp/snapshot.list \
 && mkdir -p /etc/postgresql-common/createcluster.d \
 && echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.d/00-no-main-cluster.conf \
 && APT=(-o Dir::Etc::SourceList=/tmp/snapshot.list -o Dir::Etc::SourceParts=/nonexistent) \
 && apt-get "${APT[@]}" update \
 && DEBIAN_FRONTEND=noninteractive apt-get "${APT[@]}" install -y --no-install-recommends \
      gh libxml2 postgresql-16 redis-server \
 && rm -rf /var/lib/apt/lists/* /tmp/snapshot.list

WORKDIR /tmp/tools
RUN fetch() { curl -fsSL --retry 3 -o "$1" "$2" && echo "$3  $1" | sha256sum -c -; } \
 && fetch go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" "$GO_SHA256" \
 && mkdir -p "$RUNNER_TOOL_CACHE/go/${GO_VERSION}/x64" \
 && tar -xzf go.tgz -C "$RUNNER_TOOL_CACHE/go/${GO_VERSION}/x64" --strip-components=1 \
 && touch "$RUNNER_TOOL_CACHE/go/${GO_VERSION}/x64.complete" \
 && fetch jdk.tgz "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-${TEMURIN_VERSION/+/%2B}/OpenJDK21U-jdk_x64_linux_hotspot_${TEMURIN_VERSION/+/_}.tar.gz" "$TEMURIN_SHA256" \
 && jdk="$RUNNER_TOOL_CACHE/Java_Temurin-Hotspot_jdk/${TEMURIN_SEMVER/+/-}" \
 && mkdir -p "$jdk/x64" && tar -xzf jdk.tgz -C "$jdk/x64" --strip-components=1 && touch "$jdk/x64.complete" \
 && fetch prom.tgz "https://github.com/prometheus/prometheus/releases/download/v${PROMTOOL_VERSION}/prometheus-${PROMTOOL_VERSION}.linux-amd64.tar.gz" "$PROMTOOL_SHA256" \
 && tar -xzf prom.tgz --strip-components=1 "prometheus-${PROMTOOL_VERSION}.linux-amd64/promtool" \
 && install -m 0755 promtool /usr/local/bin/promtool \
 && fetch gcl.tgz "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-amd64.tar.gz" "$GOLANGCI_LINT_SHA256" \
 && tar -xzf gcl.tgz --strip-components=1 "golangci-lint-${GOLANGCI_LINT_VERSION}-linux-amd64/golangci-lint" \
 && install -m 0755 golangci-lint /usr/local/bin/golangci-lint \
 && fetch gitleaks.tgz "https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz" "$GITLEAKS_SHA256" \
 && tar -xzf gitleaks.tgz gitleaks && install -m 0755 gitleaks /usr/local/bin/gitleaks \
 && fetch hurl.tgz "https://github.com/Orange-OpenSource/hurl/releases/download/${HURL_VERSION}/hurl-${HURL_VERSION}-x86_64-unknown-linux-gnu.tar.gz" "$HURL_SHA256" \
 && tar -xzf hurl.tgz --strip-components=2 "hurl-${HURL_VERSION}-x86_64-unknown-linux-gnu/bin/hurl" "hurl-${HURL_VERSION}-x86_64-unknown-linux-gnu/bin/hurlfmt" \
 && install -m 0755 hurl hurlfmt /usr/local/bin/ \
 && fetch maven.tgz "https://archive.apache.org/dist/maven/maven-3/${MAVEN_VERSION}/binaries/apache-maven-${MAVEN_VERSION}-bin.tar.gz" "$MAVEN_SHA256" \
 && mkdir -p /opt/maven && tar -xzf maven.tgz -C /opt/maven --strip-components=1 \
 && ln -s /opt/maven/bin/mvn /usr/local/bin/mvn \
 && fetch envtest.tgz "https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v${ENVTEST_K8S_VERSION}/envtest-v${ENVTEST_K8S_VERSION}-linux-amd64.tar.gz" "$ENVTEST_K8S_SHA256" \
 && mkdir -p "$ENVTEST_BIN_DIR/k8s/${ENVTEST_K8S_VERSION}-linux-amd64" \
 && tar -xzf envtest.tgz -C "$ENVTEST_BIN_DIR/k8s/${ENVTEST_K8S_VERSION}-linux-amd64" --strip-components=2 \
 && cd / && rm -rf /tmp/tools \
 && rm -f /usr/bin/docker /usr/local/bin/docker /usr/local/bin/docker-compose /usr/local/bin/kind \
 && rm -rf /usr/local/lib/docker /usr/libexec/docker \
 && chown -R runner:runner "$RUNNER_TOOL_CACHE" "$ENVTEST_BIN_DIR"

# Fail the build if a baked tool is missing, a dropped one is still
# there, or the runner user is not the uid the scale sets run as.
RUN PG=/usr/lib/postgresql/16/bin \
 && for h in promtool golangci-lint gitleaks hurl mvn redis-server redis-cli psql gh \
             kubectl helm make gcc jq yq node git curl; do \
       command -v "$h" >/dev/null || { echo "missing: $h"; exit 1; }; \
     done \
 && for d in docker docker-compose kind; do \
       ! command -v "$d" >/dev/null || { echo "still present: $d"; exit 1; }; \
     done \
 && test "$(id -u runner)" = 1001 && test "$(id -g runner)" = 1001 \
 && "$RUNNER_TOOL_CACHE/go/${GO_VERSION}/x64/bin/go" version \
 && "$RUNNER_TOOL_CACHE/Java_Temurin-Hotspot_jdk/${TEMURIN_SEMVER/+/-}/x64/bin/java" -version \
 && "$PG/postgres" --version && "$PG/initdb" --version && "$PG/pg_ctl" --version \
 && redis-server --version && promtool --version && golangci-lint version && gitleaks version \
 && hurl --version && JAVA_HOME="$RUNNER_TOOL_CACHE/Java_Temurin-Hotspot_jdk/${TEMURIN_SEMVER/+/-}/x64" mvn --version \
 && test -x "$ENVTEST_BIN_DIR/k8s/${ENVTEST_K8S_VERSION}-linux-amd64/kube-apiserver" \
 && test -x "$ENVTEST_BIN_DIR/k8s/${ENVTEST_K8S_VERSION}-linux-amd64/etcd"

WORKDIR /home/runner
USER runner
