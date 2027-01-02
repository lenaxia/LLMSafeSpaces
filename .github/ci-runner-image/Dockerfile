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

# ghcr.io/actions/actions-runner:2.339.1 (linux/amd64)
FROM ghcr.io/actions/actions-runner:2.339.1@sha256:c42d2486c3e48af611257202bf1616cceaa916d5b56d5a1c84a5a138d206e84f

USER root
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

# Ubuntu archive snapshot (noble, -updates, -security) all packages resolve
# against. Signed by the same Ubuntu archive key as the live archive.
ARG UBUNTU_SNAPSHOT=20261231T000000Z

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
      --exclude='*.ps1' --exclude='*.cmd' --exclude='*.bat' --exclude='*.exe' --exclude='*.dll' --exclude='*.vbs' --exclude='*.msi' \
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
