# Quickstart

Get LLMSafeSpaces running on a local [`kind`](https://kind.sigs.k8s.io/) cluster in ~10 minutes. You'll register a user, create a workspace, bind an LLM credential, and drive an agent session end-to-end.

## The one-command demo

The fastest path is the demo — it bootstraps a kind cluster with the web UI enabled, runs a workspace end-to-end (one real chat exchange, then a suspend/resume), and ends at a browser URL:

```bash
make demo
```

What you'll see, in order:

1. prerequisite checks (`docker`, `kind`, `kubectl`, `helm`)
2. the idempotent bootstrap ([`local/bootstrap.sh`](https://github.com/lenaxia/LLMSafeSpaces/blob/main/local/bootstrap.sh)) — cluster, images, Postgres/Redis, the chart — **with the frontend enabled** via a values override
3. the e2e smoke ([`local/test.sh`](https://github.com/lenaxia/LLMSafeSpaces/blob/main/local/test.sh)): a demo workspace and one real chat exchange
4. **the persistence moment** — the workspace is suspended (pod deleted, storage kept) and resumed, and the session history from before the suspend is still there
5. the browser URL (a `kubectl port-forward` of the frontend the install exposes) and the teardown command

The chat exchange and the persistence moment need an LLM gateway — export the credentials first, or those two legs are skipped loudly (everything else still runs):

```bash
LLM_BASE_URL=https://your-llm-gateway/v1 LLM_API_KEY=sk-... LLM_MODEL=... make demo
```

Every phase is idempotent — re-running `make demo` converges instead of rebuilding from scratch. When you're done:

```bash
make demo-teardown   # stops the demo's port-forwards, removes the kind cluster
```

The rest of this page walks the same journey by hand, with the API surface exposed at each step. If `make demo` is all you wanted, the [Concepts](concepts.md) page picks up from here.

## Prerequisites

| Tool | Version | Why |
|---|---|---|
| `go` | 1.26+ | Build the API and controller |
| `docker` | any recent | kind runs on it |
| `kind` | 0.32+ | Local Kubernetes cluster (must support the pinned 1.35 node image; see `local/kind-cluster.yaml`) |
| `kubectl` | 1.34+ | Talk to the cluster (±1 skew vs the 1.35 nodes) |
| `helm` | 3.21+ | Deploy the chart (older binaries' built-in kubeVersion defaults predate 1.35 and refuse the chart offline) |
| `curl` + `jq` | any | API requests |

Verify:

```bash
go version          # go1.26+
docker version     # any
kind version       # kind v0.32+
kubectl version --client --short
helm version --short
```

## 1. Clone and bootstrap

```bash
git clone https://github.com/lenaxia/LLMSafeSpaces.git
cd LLMSafeSpaces

# Creates a kind cluster, builds all images, deploys the chart
./local/bootstrap.sh
```

This takes ~5 minutes the first time (image builds dominate). When it finishes you should see:

```bash
$ kubectl get pods -n llmsafespaces
NAME                                READY   STATUS    RESTARTS   AGE
llmsafespaces-api-xxx               1/1     Running   0          2m
llmsafespaces-controller-xxx        1/1     Running   0          2m
postgres-xxx                        1/1     Running   0          2m
redis-xxx                           1/1     Running   0          2m
```

Plain `bootstrap.sh` deploys the control plane only — the frontend pod appears when the frontend is enabled (the `make demo` path does this via a values override; see [the chart's frontend values](https://github.com/lenaxia/LLMSafeSpaces/blob/main/helm/values.yaml)).

## 2. Port-forward the API

```bash
kubectl port-forward -n llmsafespaces svc/llmsafespaces-api 8080:8080 &
```

The API is now at `http://localhost:8080`.

## 3. Register and authenticate

```bash
API=http://localhost:8080

# Register a user (returns a JWT)
curl -sX POST "$API/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d '{"email":"alice@example.com","password":"hunter2hunter2","username":"alice"}'

# Login to get a token you'll reuse
TOKEN=$(curl -sX POST "$API/api/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"email":"alice@example.com","password":"hunter2hunter2"}' \
  | jq -r '.token')

echo "Token: ${TOKEN:0:20}..."
```

## 4. Create a workspace

```bash
WS=$(curl -sX POST "$API/api/v1/workspaces" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name":"my-workspace","runtime":"base","storageSize":"1Gi"}' \
  | jq -r '.id')
echo "workspace: $WS"

# Activate it (creates the pod)
curl -sX POST "$API/api/v1/workspaces/$WS/activate" \
  -H "Authorization: Bearer $TOKEN"

# Wait for it to come up
while [ "$(curl -s -H "Authorization: Bearer $TOKEN" \
    "$API/api/v1/workspaces/$WS/status" | jq -r .phase)" != "Active" ]; do
  sleep 2
done
echo "workspace active"
```

## 5. Store an LLM provider credential

The platform doesn't ship API keys — you bring your own. Create a secret holding your LLM gateway credentials and bind it to the workspace:

```bash
SECRET_ID=$(curl -sX POST "$API/api/v1/secrets" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "my-llm-key",
    "type": "llm-provider",
    "value": "{\"providerID\":\"litellm\",\"apiKey\":\"sk-...\",\"baseURL\":\"https://your-llm-gateway/v1\"}"
  }' | jq -r '.id')

curl -sX PUT "$API/api/v1/workspaces/$WS/bindings" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"secretIds\":[\"$SECRET_ID\"]}"
```

The credential is encrypted client-side with your password-derived DEK, stored in PostgreSQL, and only decrypted into tmpfs at `/sandbox-runtime` when the workspace pod boots. See [Secret Management](../architecture/secrets.md) for the crypto details.

## 6. Drive a session

```bash
# Create a session
SID=$(curl -sX POST "$API/api/v1/workspaces/$WS/sessions/new" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  | jq -r '.sessionId')

# Send a prompt
curl -X POST "$API/api/v1/workspaces/$WS/sessions/$SID/message" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "model":   {"providerID":"litellm","modelID":"default"},
    "parts":   [{"type":"text","text":"Reply with exactly the word: PONG"}]
  }' \
  | jq '.parts[] | select(.type=="text") | .text'

# → "PONG"
```

You now have a working agent workspace. The agent has a shell, can write to `/workspace`, and persists its session history in the PVC across suspend/resume cycles.

## 7. Suspend and resume

```bash
# Suspend (deletes pod, keeps PVC)
curl -X POST "$API/api/v1/workspaces/$WS/suspend" \
  -H "Authorization: Bearer $TOKEN"

# Resume (re-creates pod, re-attaches PVC)
curl -X POST "$API/api/v1/workspaces/$WS/activate" \
  -H "Authorization: Bearer $TOKEN"
```

Session history in the PVC survives. The whole cycle takes ~22 seconds.

## Tear down

```bash
./local/teardown.sh
```

Removes the kind cluster and all resources.

## Next

- [Concepts](concepts.md) — the data model in depth
- [Installation](../operator/installation.md) — production deployment
- [REST API](../api/rest.md) — full endpoint reference
