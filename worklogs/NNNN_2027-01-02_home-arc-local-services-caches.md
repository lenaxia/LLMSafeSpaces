# Home ARC: local-services composite, envtest cache, opencode via gh

Date: 2027-01-02. Stacked on the routing/image PR. Design §1B (building block
1), §2.1 (envtest), §5 (downloads from the one home IP).

- `.github/actions/local-services` (`action.yml` + `start.sh`): PostgreSQL 16
  via initdb/pg_ctl under `$RUNNER_TEMP` and optional redis-server, as the
  runner user, no Docker, no sudo on home (hosted apt-installs redis-server on
  first use and stops its system unit).
- board-generation-suite (PG :5433, postgres/testpass/llmsafespaces_test) and
  pkg-secrets-integration (PG :5432 llmsafespaces/integration-test/llmsafespaces
  + redis :6379) drop `services:` for it. Both stay `ubuntu-24.04` until the flip.
- envtest.yml: cache `~/envtest-binaries` = `setup-envtest --bin-dir`; exact
  1.31.0; the `-home` image's `/opt/envtest` is used offline (`-i`) when present.
- flake-nightly legs: opencode via `gh release download` (GH_TOKEN = job token)
  + `actions/cache` keyed `opencode-<ver>-linux-x64`.
- `-home` image: + gh (apt, noble snapshot).
- Pins: `TestSelfHosted_LocalServicesReplaceServiceContainers`,
  `TestSelfHosted_RoutableDownloadsAuthenticatedOrCached`.

Local check (sandbox, PG 16.4): start.sh brought up both role/db contracts;
all api/migrations applied; `go test -tags=integration ./pkg/secrets/...`
green against it. Redis was not available locally (the hosted run is the
first redis check).
