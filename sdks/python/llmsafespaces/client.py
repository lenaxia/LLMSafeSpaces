"""LLMSafeSpaces Python SDK client."""

from __future__ import annotations

from typing import Any

import httpx
from urllib.parse import quote, urlencode

from .errors import (
    AuthError,
    ConflictError,
    LLMSafeSpacesError,
    NotFoundError,
    RateLimitError,
    ServiceUnavailableError,
    TimeoutError,
)
from .types import (
    APIKey,
    AuthResponse,
    BedrockStatus,
    BedrockCandidateModels,
    BindHarnessResult,
    Cost,
    CreateAgentRoleRequest,
    EnsureSessionResponse,
    FileDiff,
    FileUpload,
    HistoryPage,
    InboxLateAnswerAccepted,
    InputRequest,
    McpAutoApplyRule,
    McpServer,
    UserPrompt,
    CreateUserPromptRequest,
    UpdateUserPromptRequest,
    CreateMcpServerRequest,
    Message,
    ModelRef,
    Part,
    PromptAccepted,
    ProviderCredential,
    Session,
    SecretResponse,
    TerminalTicket,
    UpdateAgentRoleRequest,
    UpdateMcpServerRequest,
    UpdateProviderCredentialRequest,
    Workspace,
    WorkspaceListItem,
    WorkspaceListResult,
)


class _WorkflowsAPI:
    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self) -> list[dict[str, Any]]:
        return self._c._request("GET", "/me/workflows").get("workflows", [])

    def get(self, workflow_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/me/workflows/{workflow_id}")

    def create(self, *, name: str, spec_yaml: str, status: str = "draft") -> dict[str, Any]:
        return self._c._request("POST", "/me/workflows", json={"name": name, "specYaml": spec_yaml, "status": status})

    def update(self, workflow_id: str, **kwargs: Any) -> dict[str, Any]:
        return self._c._request("PUT", f"/me/workflows/{workflow_id}", json=kwargs)

    def delete(self, workflow_id: str) -> None:
        self._c._request("DELETE", f"/me/workflows/{workflow_id}")

    def run(self, workflow_id: str, input: dict[str, Any] | None = None, workspace_id: str = "") -> dict[str, Any]:
        return self._c._request("POST", f"/me/workflows/{workflow_id}/runs", json={"input": input, "workspaceId": workspace_id})

    def get_run(self, run_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/me/runs/{run_id}")

    def cancel_run(self, run_id: str) -> None:
        self._c._request("POST", f"/me/runs/{run_id}/cancel")



class _BoardAPI:
    """Sprint Board, formerly Task Board (design 0067, #1699): the owner's manager surface.

    Prose says "story" (owner ruling 2026-10-30); the wire/API term
    stays "task" — every route/field keeps its task spelling.
    Row encoding is the engine's canonical JSON (snake_case short_id)."""

    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list_projects(self) -> list[dict[str, Any]]:
        return self._c._request("GET", "/me/projects").get("projects", [])

    def create_project(
        self,
        *,
        name: str,
        target_workspace_id: str,
        worker_slots: int = 0,
        tags: list[str] | None = None,
        request_id: str = "",
    ) -> dict[str, Any]:
        body: dict[str, Any] = {"name": name, "targetWorkspaceId": target_workspace_id}
        if worker_slots:
            body["workerSlots"] = worker_slots
        if tags is not None:
            body["tags"] = tags
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", "/me/projects", json=body)

    def get_project(self, project_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/me/projects/{project_id}")

    def update_project(self, project_id: str, **kwargs: Any) -> dict[str, Any]:
        return self._c._request("PATCH", f"/me/projects/{project_id}", json=kwargs)

    def archive_project(self, project_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/projects/{project_id}/archive", json=body)

    def unarchive_project(self, project_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/projects/{project_id}/unarchive", json=body)

    def list_project_tasks(self, project_id: str, stage: str = "", *, failed: bool | None = None) -> list[dict[str, Any]]:
        path = f"/me/projects/{project_id}/tasks"
        query: list[str] = []
        if stage:
            query.append(f"stage={quote(stage, safe='')}")
        if failed is not None:
            query.append(f"failed={'true' if failed else 'false'}")
        if query:
            path += "?" + "&".join(query)
        return self._c._request("GET", path).get("tasks", [])

    def create_epic(
        self,
        project_id: str,
        *,
        title: str,
        outcome: str = "",
        tags: list[str] | None = None,
        request_id: str = "",
    ) -> dict[str, Any]:
        body: dict[str, Any] = {"title": title}
        if outcome:
            body["outcome"] = outcome
        if tags is not None:
            body["tags"] = tags
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/projects/{project_id}/epics", json=body)

    def get_epic(self, epic_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/me/epics/{epic_id}")

    def update_epic(self, epic_id: str, **kwargs: Any) -> dict[str, Any]:
        return self._c._request("PATCH", f"/me/epics/{epic_id}", json=kwargs)

    def epic_pause(self, epic_id: str) -> dict[str, Any]:
        return self._c._request("POST", f"/me/epics/{epic_id}/pause", json={})

    def epic_archive(self, epic_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/epics/{epic_id}/archive", json=body)

    def epic_unarchive(self, epic_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/epics/{epic_id}/unarchive", json=body)

    def delete_epic(self, epic_id: str, *, force: bool = False) -> dict[str, Any]:
        return self._c._request("DELETE", f"/me/epics/{epic_id}" + ("?force=true" if force else ""))

    def epic_activate(self, epic_id: str, *, acknowledge_inactive_deps: bool = False, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"acknowledgeInactiveDeps": acknowledge_inactive_deps}
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/epics/{epic_id}/activate", json=body)

    def pause_project(self, project_id: str) -> dict[str, Any]:
        return self._c._request("POST", f"/me/projects/{project_id}/pause", json={})

    def resume_project(self, project_id: str) -> dict[str, Any]:
        return self._c._request("POST", f"/me/projects/{project_id}/resume", json={})

    def import_plan(self, project_id: str, *, epic_title: str, tasks: list[dict[str, Any]], outcome: str = "", dry_run: bool = False, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"epicTitle": epic_title, "tasks": tasks, "dryRun": dry_run}
        if outcome:
            body["outcome"] = outcome
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/projects/{project_id}/import-plan", json=body)

    def create_task(
        self,
        epic_id: str,
        *,
        title: str,
        description: str,
        tags: list[str] | None = None,
        acceptance_criteria: list[dict[str, Any]],
        depends_on: list[str] | None = None,
        request_id: str = "",
    ) -> dict[str, Any]:
        # #1849: description (the worker charter) and >=1 acceptance
        # criterion are REQUIRED at create — the engine refuses a
        # seedless create; the signature advertises the real contract.
        body: dict[str, Any] = {"title": title, "description": description, "acceptanceCriteria": acceptance_criteria}
        if depends_on is not None:
            body["dependsOn"] = depends_on
        if tags is not None:
            body["tags"] = tags
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/epics/{epic_id}/tasks", json=body)

    def get_task(self, task_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/me/tasks/{task_id}")

    def update_task(self, task_id: str, **kwargs: Any) -> dict[str, Any]:
        return self._c._request("PATCH", f"/me/tasks/{task_id}", json=kwargs)

    def move_stage(self, task_id: str, *, to_stage: str, evidence_url: str = "", request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"toStage": to_stage}
        if evidence_url:
            body["evidenceUrl"] = evidence_url
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/tasks/{task_id}/move-stage", json=body)

    def start_task(self, task_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/tasks/{task_id}/start", json=body)

    def delete_task(self, task_id: str, *, reconnect: bool = False) -> dict[str, Any]:
        return self._c._request("DELETE", f"/me/tasks/{task_id}" + ("?reconnect=true" if reconnect else ""))

    def pause_task(self, task_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/tasks/{task_id}/pause", json=body)

    def resume_task(self, task_id: str, *, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"requestId": request_id} if request_id else {}
        return self._c._request("POST", f"/me/tasks/{task_id}/resume", json=body)

    def add_dependency(self, task_id: str, *, depends_on: str, request_id: str = "") -> dict[str, Any]:
        body: dict[str, Any] = {"dependsOn": depends_on}
        if request_id:
            body["requestId"] = request_id
        return self._c._request("POST", f"/me/tasks/{task_id}/dependencies", json=body)

    def remove_dependency(self, task_id: str, depends_on: str, *, request_id: str = "") -> dict[str, Any]:
        path = f"/me/tasks/{task_id}/dependencies/{depends_on}"
        if request_id:
            path += f"?requestId={quote(request_id, safe='')}"
        return self._c._request("DELETE", path)

    def list_board_epics(self, project_id: str) -> list[dict[str, Any]]:
        return self._c._request("GET", f"/me/projects/{project_id}/epics").get("epics", [])

    def search_board(
        self,
        q: str,
        *,
        project: str = "",
        epic: str = "",
        stage: str = "",
        tags: list[str] | None = None,
    ) -> dict[str, Any]:
        params: list[tuple[str, str]] = [("q", q)]
        if project:
            params.append(("project", project))
        if epic:
            params.append(("epic", epic))
        if stage:
            params.append(("stage", stage))
        for tag in tags or []:
            params.append(("tag", tag))
        query = "&".join(f"{k}={quote(v, safe='')}" for k, v in params)
        return self._c._request("GET", f"/me/board/search?{query}")

    def get_board_health(self) -> dict[str, Any]:
        return self._c._request("GET", "/me/board/health")


class _TriggersAPI:
    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self) -> list[dict[str, Any]]:
        return self._c._request("GET", "/me/triggers").get("triggers", [])

    def create(
        self,
        *,
        name: str,
        source_type: str,
        source_config: dict[str, Any],
        workspace_id: str = "",
        workflow_id: str = "",
        prompt: str = "",
        agent: str = "",
        script: dict[str, str] | None = None,
        script_path: str = "",
        script_args: list[str] | None = None,
        script_env: dict[str, Any] | None = None,
        memory_mode: str = "",
        capture_mode: str = "",
        preserve_session: str = "",
    ) -> dict[str, Any]:
        """Create a trigger.

        ``script`` is the #1812 INLINE gate script — a dict
        ``{"language": "python" | "node", "handler": <inline source>}``
        whose handler defines ``handler(input) -> {"proceed": <bool>,
        "vars": {<str>: <str>}}``. It is INLINE SOURCE, never a path
        (the path form is the separate, legacy ``script_path``). Before
        every fire's LLM call the handler runs in the routine's target
        workspace with the fire envelope as input:

        * ``proceed=False`` exits the fire with NO LLM call (cheap
          deterministic gating — poll checks, thresholds, state diffs);
        * ``proceed=True`` fires the prompt with vars substituted
          jinja-style (``{{key}}``; unmatched tokens stay literal) and
          ALL vars appended as trailing ``[trigger script vars]``
          metadata;
        * any script failure — runtime error, unparseable output, or a
          return violating the schema — fails CLOSED: failed fire, the
          named error in the fire audit, no LLM call;
        * a ``script`` trigger with NO prompt never calls the LLM at
          all (gate + side effects only).

        Routine targets only — rejected (400) alongside ``workflow_id``
        (a workflow's DAG carries its own script nodes).

        Worked example — nightly digest, LLM called only when work
        accumulated::

            triggers.create(
                name="nightly-digest",
                source_type="cron",
                source_config={"expr": "0 2 * * *", "tz": "UTC"},
                workspace_id=ws_id,
                prompt="Summarize the {{count}} new items.",
                script={
                    "language": "python",
                    "handler": 'def handler(input):\\n'
                               '    n = count_open_items()\\n'
                               '    return {"proceed": n > 0, "vars": {"count": str(n)}}\\n',
                },
            )
            # proceed=False  -> fire skipped, no model call
            # proceed=True   -> prompt fires with {{count}} substituted
            #                  + all vars as trailing metadata
        """
        body: dict[str, Any] = {
            "name": name,
            "sourceType": source_type,
            "sourceConfig": source_config,
        }
        if workspace_id:
            body["workspaceId"] = workspace_id
        if workflow_id:
            body["workflowId"] = workflow_id
        if prompt:
            body["prompt"] = prompt
        if agent:
            body["agent"] = agent
        if script is not None:
            body["script"] = script
        if script_path:
            body["scriptPath"] = script_path
        if script_args is not None:
            body["scriptArgs"] = script_args
        if script_env is not None:
            body["scriptEnv"] = script_env
        if memory_mode:
            body["memoryMode"] = memory_mode
        if capture_mode:
            body["captureMode"] = capture_mode
        if preserve_session:
            body["preserveSession"] = preserve_session
        return self._c._request("POST", "/me/triggers", json=body)

    def update(self, trigger_id: str, **kwargs: Any) -> dict[str, Any]:
        """Partially update a trigger (omitted keys keep their values).

        The #1812 gate script patches with key-presence semantics:
        ``script=None`` (JSON null) clears it back to no-script, an
        omitted ``script`` key keeps the stored one, and
        ``script={"language": ..., "handler": ...}`` replaces it. See
        :meth:`create` for the {proceed, vars} gate semantics.
        """
        return self._c._request("PUT", f"/me/triggers/{trigger_id}", json=kwargs)

    def delete(self, trigger_id: str) -> None:
        self._c._request("DELETE", f"/me/triggers/{trigger_id}")


class LLMSafeSpaces:
    """Synchronous client for the LLMSafeSpaces API."""

    def __init__(
        self,
        base_url: str,
        *,
        api_key: str | None = None,
        email: str | None = None,
        password: str | None = None,
        timeout: float = 120.0,
    ):
        self._base_url = base_url.rstrip("/")
        self._api_key = api_key
        self._email = email
        self._password = password
        self._timeout = timeout
        self._token: str | None = None
        self._client = httpx.Client(timeout=timeout)

        self.workspaces = _WorkspacesAPI(self)
        self.sessions = _SessionsAPI(self)
        self.auth = _AuthAPI(self)
        self.account = _AccountAPI(self)
        self.secrets = _SecretsAPI(self)
        self.terminal = _TerminalAPI(self)
        self.user_settings = _UserSettingsAPI(self)
        self.provider_credentials = _ProviderCredentialsAPI(self)
        self.admin_provider_credentials = _AdminProviderCredentialsAPI(self)
        self.usage = _UsageAPI(self)
        self.input_requests = _InputRequestsAPI(self)
        self.probe = _ProbeAPI(self)
        self.prompts = _PromptsAPI(self)
        self.agent_roles = _AgentRolesAPI(self)
        self.mcp_servers = _McpServersAPI(self)
        self.user_prompts = _UserPromptsAPI(self)
        self.admin_mcp_servers = _AdminMcpServersAPI(self)
        self.org_mcp_servers = _OrgMcpServersAPI(self)
        self.workflows = _WorkflowsAPI(self)
        self.triggers = _TriggersAPI(self)
        self.board = _BoardAPI(self)

    def close(self) -> None:
        self._client.close()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def _request(
        self, method: str, path: str, *, json: Any = None, timeout: float | None = None
    ) -> Any:
        return self._request_with_retry(method, path, json=json, timeout=timeout, _retried_401=False)

    def _request_with_retry(
        self, method: str, path: str, *, json: Any = None, timeout: float | None = None, _retried_401: bool = False
    ) -> Any:
        url = f"{self._base_url}/api/v1{path}"
        headers = self._auth_headers()

        try:
            resp = self._client.request(
                method,
                url,
                headers=headers,
                json=json,
                timeout=timeout or self._timeout,
            )
        except httpx.TimeoutException as e:
            raise TimeoutError(str(e)) from e

        if resp.status_code == 401 and self._email and self._token and not _retried_401:
            self._token = None
            return self._request_with_retry(method, path, json=json, timeout=timeout, _retried_401=True)

        if resp.status_code >= 400:
            self._raise_for_status(resp)

        # 204 No Content has no body by definition. 202 Accepted MAY carry a
        # payload describing the accepted operation (RFC 7231 §6.3.3), so
        # parse the body and return None only when it is actually empty
        # (preserving the void contract for Suspend/Restart).
        if resp.status_code == 204:
            return None
        if resp.content:
            return resp.json()
        return None

    def _request_with_headers(
        self, method: str, path: str, *, timeout: float | None = None
    ) -> tuple[Any, httpx.Headers]:
        """Like _request, but also returns the response headers (for
        pagination cursors). No auth-retry: used for authenticated GETs."""
        url = f"{self._base_url}/api/v1{path}"
        resp = self._client.request(
            method, url, headers=self._auth_headers(), timeout=timeout or self._timeout
        )
        if resp.status_code >= 400:
            self._raise_for_status(resp)
        if resp.status_code == 204 or not resp.content:
            return None, resp.headers
        return resp.json(), resp.headers

    def _upload_file(
        self, path: str, filename: str, content: bytes | str, *, timeout: float | None = None
    ) -> Any:
        """POST multipart/form-data with a single part named ``file``."""
        url = f"{self._base_url}/api/v1{path}"
        body = content.encode() if isinstance(content, str) else content
        resp = self._client.request(
            "POST",
            url,
            headers=self._auth_headers(),
            files={"file": (filename, body, "application/octet-stream")},
            timeout=timeout or self._timeout,
        )
        if resp.status_code >= 400:
            self._raise_for_status(resp)
        if resp.content:
            return resp.json()
        return None

    def _auth_headers(self) -> dict[str, str]:
        if self._api_key:
            return {"Authorization": f"Bearer {self._api_key}"}
        if self._token:
            return {"Authorization": f"Bearer {self._token}"}
        if self._email and self._password:
            self._login()
            return {"Authorization": f"Bearer {self._token}"}
        return {}

    def _login(self) -> None:
        resp = self._client.post(
            f"{self._base_url}/api/v1/auth/login",
            json={"email": self._email, "password": self._password},
            timeout=10.0,
        )
        if resp.status_code != 200:
            raise AuthError("Login failed", resp.status_code)
        self._token = resp.json()["token"]

    @staticmethod
    def _raise_for_status(resp: httpx.Response) -> None:
        msg = "Unknown error"
        try:
            msg = resp.json().get("error", msg)
        except Exception:
            pass
        match resp.status_code:
            case 401 | 403:
                raise AuthError(msg, resp.status_code)
            case 404:
                raise NotFoundError(msg)
            case 409:
                phase = None
                try:
                    phase = resp.json().get("phase")
                except Exception:
                    pass
                raise ConflictError(msg, phase=phase)
            case 429:
                raise RateLimitError(msg)
            case 503:
                body = {}
                try:
                    body = resp.json()
                except Exception:
                    pass
                raise ServiceUnavailableError(
                    message=body.get("message", msg),
                    reason=body.get("reason"),
                    retry_after=body.get("retryAfter", 10),
                )
            case _:
                # Attach the decoded body when available (e.g. 400 from
                # PUT /orgs/{id}/policies/allowed_models carries
                # `rejected`/`invokableModels`/`detail` alongside
                # `error` — see LLMSafeSpacesError.body's doc comment).
                body = None
                try:
                    body = resp.json()
                except Exception:
                    pass
                raise LLMSafeSpacesError(msg, resp.status_code, body=body)


class _WorkspacesAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def list(self, limit: int = 20, offset: int = 0) -> WorkspaceListResult:
        data = self._c._request("GET", f"/workspaces?limit={limit}&offset={offset}")
        items = [WorkspaceListItem(**i) for i in data.get("items", [])]
        return WorkspaceListResult(items=items, pagination=data.get("pagination"))

    def create(
        self, *, name: str = "", runtime: str = "", storage_size: str = "", harness: str = ""
    ) -> Workspace:
        """Create a workspace. Owner ruling 2026-11-16 (bind-once): an
        explicit ``harness`` binds at create (must be in the instance's
        enabled set); omitted creates the workspace UNBOUND — bind it
        (first session with ``harness=`` or ``bind_harness``) before
        first use. DEFAULT CHANGE (2026-11-16): omitted no longer means
        opencode implicitly; existing workspaces were backfilled to
        explicit opencode."""
        body: dict[str, Any] = {"name": name, "runtime": runtime, "storageSize": storage_size}
        if harness:
            body["harness"] = harness
        return Workspace(**self._c._request("POST", "/workspaces", json=body))

    def get(self, workspace_id: str) -> Workspace:
        return Workspace(**self._c._request("GET", f"/workspaces/{workspace_id}"))

    def rename(self, workspace_id: str, name: str) -> Workspace:
        self._c._request("PUT", f"/workspaces/{workspace_id}", json={"name": name})
        return self.get(workspace_id)

    def delete(self, workspace_id: str) -> None:
        self._c._request("DELETE", f"/workspaces/{workspace_id}")

    def suspend(self, workspace_id: str) -> None:
        self._c._request("POST", f"/workspaces/{workspace_id}/suspend")

    def activate(self, workspace_id: str) -> dict[str, str]:
        return self._c._request("POST", f"/workspaces/{workspace_id}/activate")

    def get_status(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/status")

    def upload_file(self, workspace_id: str, filename: str, content: bytes | str) -> FileUpload:
        """Upload a file into the workspace (Epic 68): multipart POST with a
        single part named ``file``; the file lands on the workspace PVC under
        /workspace/uploads/. The returned path feeds the ``files`` parameter
        of ``sessions.send_prompt_async`` / ``sessions.enqueue``."""
        data = self._c._upload_file(
            f"/workspaces/{workspace_id}/uploads", filename, content
        )
        return FileUpload(**data)

    def restart(self, workspace_id: str) -> None:
        self._c._request("POST", f"/workspaces/{workspace_id}/restart")

    def refresh_compute(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("POST", f"/workspaces/{workspace_id}/refresh-compute")

    def set_bindings(self, workspace_id: str, secret_ids: list[str]) -> None:
        self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/bindings",
            json={"secretIds": secret_ids},
        )

    def get_bindings(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/bindings")

    def reload_secrets(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("POST", f"/workspaces/{workspace_id}/reload-secrets")

    def set_model(self, workspace_id: str, model: str) -> None:
        self._c._request(
            "PUT", f"/workspaces/{workspace_id}/model", json={"model": model}
        )

    def reload_agent(self, workspace_id: str) -> None:
        self._c._request("POST", f"/workspaces/{workspace_id}/agent/reload")

    def get_models(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/models")

    def set_env(self, workspace_id: str, vars: dict[str, str]) -> None:
        self._c._request("PUT", f"/workspaces/{workspace_id}/env", json={"vars": vars})

    def get_env(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/env")

    def delete_env(self, workspace_id: str, var_name: str) -> None:
        self._c._request("DELETE", f"/workspaces/{workspace_id}/env/{var_name}")

    def set_dev_preview(self, workspace_id: str, enabled: bool) -> None:
        """Toggle the dev-preview tunnel (Epic 66)."""
        self._c._request("PUT", f"/workspaces/{workspace_id}/dev-preview", json={"enabled": enabled})

    def dev_preview_url(self, workspace_id: str, port: int, path: str = "/") -> str:
        """Return the URL to open the dev-preview proxy in a browser.

        The URL is authenticated via session cookie; no token in the URL.
        The dev server must be running on ``port`` inside the workspace.
        """
        p = path if path.startswith("/") else f"/{path}"
        return f"{self._c._base_url}/api/v1/workspaces/{workspace_id}/dev-preview/{port}{p}"

    def bind_harness(self, workspace_id: str, harness: str) -> BindHarnessResult:
        """Bind an UNBOUND workspace's harness exactly once (owner
        ruling 2026-11-16: workspaces do NOT switch harnesses). Same
        value on a bound workspace: the idempotent already-bound path.
        Any other value: 409 ``harness_immutable``. There is no switch
        or recreate path."""
        return BindHarnessResult(
            **self._c._request(
                "PUT", f"/workspaces/{workspace_id}/harness", json={"harness": harness}
            )
        )


class _SessionsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def ensure(self, workspace_id: str, harness: str = "") -> EnsureSessionResponse:
        """Create a session. Owner ruling 2026-11-16 (bind-once): on an
        UNBOUND workspace, ``harness`` binds atomically with the session
        (the picker's submit; omitted binds opencode, the
        non-interactive default). On a bound workspace it must match or
        be empty (mismatch: 409 ``harness_immutable``)."""
        json_body = {"harness": harness} if harness else None
        return EnsureSessionResponse(
            **self._c._request(
                "POST", f"/workspaces/{workspace_id}/sessions/new", json=json_body
            )
        )

    def list(self, workspace_id: str, *, include_archived: bool = False) -> list[dict[str, Any]]:
        """#1735: archived sessions are opt-in — excluded by default;
        pass include_archived=True to include them."""
        query = "?include_archived=true" if include_archived else ""
        return self._c._request("GET", f"/workspaces/{workspace_id}/sessions{query}")

    def send_message(
        self, workspace_id: str, session_id: str, content: str
    ) -> Message:
        """Send synchronously; returns the completed assistant Message
        (contract shape, pkg/session)."""
        return self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/message",
            json={"content": content, "parts": [{"type": "text", "text": content}]},
        )

    def get_history(self, workspace_id: str, session_id: str) -> list[Message]:
        """Session transcript in contract shape."""
        return self._c._request(
            "GET", f"/workspaces/{workspace_id}/sessions/{session_id}/message"
        )

    def get_history_page(
        self,
        workspace_id: str,
        session_id: str,
        limit: int | None = None,
        before: str | None = None,
    ) -> HistoryPage:
        """One page of session history with cursor pagination (#1047).

        limit<=0 / before="" are omitted (server defaults: limit 50,
        newest page). nextCursor is "" when there are no older messages.
        """
        params: dict[str, str] = {}
        if limit is not None and limit > 0:
            params["limit"] = str(limit)
        if before:
            params["before"] = before
        path = f"/workspaces/{workspace_id}/sessions/{session_id}/message"
        if params:
            path = f"{path}?{urlencode(params)}"
        messages, headers = self._c._request_with_headers("GET", path)
        return HistoryPage(
            messages=messages or [],
            nextCursor=headers.get("X-Next-Cursor", ""),
        )

    def abort(self, workspace_id: str, session_id: str) -> None:
        self._c._request(
            "POST", f"/workspaces/{workspace_id}/sessions/{session_id}/abort"
        )

    def rename(self, workspace_id: str, session_id: str, title: str) -> None:
        self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/title",
            json={"title": title},
        )

    def get(self, workspace_id: str, session_id: str) -> Session:
        """One session in contract shape (pkg/session Session)."""
        return self._c._request(
            "GET", f"/workspaces/{workspace_id}/sessions/{session_id}"
        )

    def get_active(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/sessions/active")

    def send_prompt_async(
        self,
        workspace_id: str,
        session_id: str,
        message: str,
        files: list[str] | None = None,
    ) -> PromptAccepted:
        """Send a prompt asynchronously into the delivery outbox (202)
        and return the accepted-entry receipt; the reply arrives on the
        workspace SSE stream. A retried ``clientMessageID`` answers 200
        with the ORIGINAL accepted entry (status ``"duplicate"``).
        ``files`` are upload-namespace paths (Epic 68) — the API composes
        the v1 attachment manifest into the dispatched text."""
        body: dict[str, Any] = {"parts": [{"type": "text", "text": message}]}
        if files:
            body["files"] = files
        return self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/prompt",
            json=body,
        )

    def delete(self, workspace_id: str, session_id: str) -> None:
        self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}",
        )

    def enqueue(
        self, workspace_id: str, session_id: str, text: str, files: list[str] | None = None
    ) -> str:
        """Enqueue a message for a busy session; ``files`` as in
        send_prompt_async (Epic 68)."""
        body: dict[str, Any] = {"text": text}
        if files:
            body["files"] = files
        resp = self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue",
            json=body,
        )
        return resp["messageID"]

    def list_queue(self, workspace_id: str, session_id: str) -> list[dict[str, Any]]:
        """List queued messages for a session.

        .. deprecated:: V2 session-queue model (Epic 63)
            The queue is inboard in opencode. This endpoint returns a
            best-effort shadow derived from SSE events. Subscribe to the
            workspace SSE stream and track ``queue.update`` events instead.
            Removed in next major version.
        """
        resp = self._c._request(
            "GET",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue",
        )
        return resp.get("messages", [])

    def dismiss_queued(self, workspace_id: str, session_id: str, message_id: str) -> None:
        """Remove a queued message.

        .. deprecated:: V2 session-queue model (Epic 63)
            Abort is non-destructive and queued messages survive. This
            removes from the best-effort shadow only; it does not revoke
            the durable input in opencode. Removed in next major version.
        """
        self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue/{message_id}",
        )

    def mark_seen(self, workspace_id: str, session_id: str) -> None:
        self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/seen",
        )

    def set_archived(self, workspace_id: str, session_id: str, archived: bool) -> None:
        """Archive (True) or unarchive (False) a session.

        Archived sessions are read-only: chat sends are rejected with
        409 ``session_archived``, history stays viewable, and
        unarchiving restores chat instantly. The agent-side session is
        untouched.
        """
        self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/archived",
            json={"archived": archived},
        )


class _AuthAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def me(self) -> dict[str, Any]:
        return self._c._request("GET", "/auth/me")

    def list_api_keys(self) -> list[APIKey]:
        data = self._c._request("GET", "/auth/api-keys")
        return [APIKey(**k) for k in data]

    def create_api_key(self, name: str) -> APIKey:
        return APIKey(**self._c._request("POST", "/auth/api-keys", json={"name": name}))

    def delete_api_key(self, key_id: str) -> None:
        self._c._request("DELETE", f"/auth/api-keys/{key_id}")

    def register(self, username: str, email: str, password: str) -> dict[str, Any]:
        return self._c._request(
            "POST",
            "/auth/register",
            json={"username": username, "email": email, "password": password},
        )

    def logout(self) -> None:
        self._c._request("POST", "/auth/logout")

    def request_password_reset(self, email: str) -> None:
        self._c._request(
            "POST", "/auth/password-reset/request", json={"email": email}
        )

    def confirm_password_reset(self, token: str, new_password: str) -> None:
        self._c._request(
            "POST",
            "/auth/password-reset/confirm",
            json={"token": token, "newPassword": new_password},
        )

    def verify_email(self, token: str) -> None:
        self._c._request("POST", "/auth/verify-email", json={"token": token})

    def resend_verification(self, email: str) -> None:
        self._c._request(
            "POST", "/auth/verify-email/resend", json={"email": email}
        )

    def lookup(self, email: str) -> str:
        resp = self._c._request("POST", "/auth/lookup", json={"email": email})
        return resp.get("redirectUrl", "")

    def unlock_dek(self, password: str) -> None:
        self._c._request("POST", "/auth/unlock-dek", json={"password": password})


class _AccountAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client


class _SecretsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def create(
        self, *, name: str, type: str, value: str, metadata: Any = None
    ) -> SecretResponse:
        body: dict[str, Any] = {"name": name, "type": type, "value": value}
        if metadata is not None:
            body["metadata"] = metadata
        return SecretResponse(**self._c._request("POST", "/secrets", json=body))

    def list(self) -> list[SecretResponse]:
        # API returns {"secrets": [...]} wrapper
        data = self._c._request("GET", "/secrets")
        if isinstance(data, dict):
            items = data.get("secrets", [])
        else:
            items = data
        return [SecretResponse(**s) for s in items]

    def get(self, secret_id: str) -> SecretResponse:
        return SecretResponse(**self._c._request("GET", f"/secrets/{secret_id}"))

    def update(self, secret_id: str, value: str) -> None:
        self._c._request("PUT", f"/secrets/{secret_id}", json={"value": value})

    def delete(self, secret_id: str) -> None:
        self._c._request("DELETE", f"/secrets/{secret_id}")

    def reveal(self, secret_id: str, password: str = "") -> str:
        data = self._c._request(
            "POST", f"/secrets/{secret_id}/reveal", json={"password": password}
        )
        return data["value"]

    def get_audit_log(self) -> list[dict]:
        data = self._c._request("GET", "/secrets/audit")
        if isinstance(data, dict):
            return data.get("entries", [])
        return data

    def get_bindings_for_secret(self, secret_id: str) -> list[str]:
        data = self._c._request("GET", f"/secrets/{secret_id}/bindings")
        if isinstance(data, dict):
            return data.get("workspaces", [])
        return data


class _TerminalAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def get_ticket(self, workspace_id: str) -> TerminalTicket:
        return TerminalTicket(
            **self._c._request("POST", f"/workspaces/{workspace_id}/terminal/ticket")
        )


def message_text(msg: Message) -> str:
    """Concatenated text of a contract Message — the convenience view for
    callers that don't render parts."""
    if not isinstance(msg, dict):
        return ""
    if msg.get("text"):
        return str(msg["text"])
    return "".join(
        str(p.get("text", ""))
        for p in msg.get("parts", [])
        if isinstance(p, dict) and p.get("type") == "text"
    )


class _UserSettingsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def get(self) -> dict[str, Any]:
        return self._c._request("GET", "/users/me/settings")

    def get_schema(self) -> dict[str, Any]:
        return self._c._request("GET", "/users/me/settings/schema")

    def set(self, key: str, value: Any) -> dict[str, Any]:
        return self._c._request(
            "PUT", f"/users/me/settings/{key}", json={"value": value}
        )


class _ProviderCredentialsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def create(
        self,
        *,
        name: str,
        kind: str,
        slug: str,
        api_key: str,
        base_url: str = "",
    ) -> ProviderCredential:
        body: dict[str, Any] = {
            "name": name,
            "kind": kind,
            "slug": slug,
            "apiKey": api_key,
        }
        if base_url:
            body["baseURL"] = base_url
        data = self._c._request("POST", "/provider-credentials", json=body)
        if isinstance(data, dict) and "credential" in data:
            return ProviderCredential(**data["credential"])
        return ProviderCredential(**data)

    def list(self) -> list[ProviderCredential]:
        data = self._c._request("GET", "/provider-credentials")
        return [ProviderCredential(**c) for c in data]

    def get(self, cred_id: str) -> ProviderCredential:
        return ProviderCredential(
            **self._c._request("GET", f"/provider-credentials/{cred_id}")
        )

    def delete(self, cred_id: str) -> None:
        self._c._request("DELETE", f"/provider-credentials/{cred_id}")

    def probe_models(self, cred_id: str) -> dict[str, Any]:
        return self._c._request(
            "GET", f"/provider-credentials/{cred_id}/models"
        )

    def list_bindings(self, cred_id: str) -> list[str]:
        data = self._c._request(
            "GET", f"/provider-credentials/{cred_id}/bindings"
        )
        return data.get("workspaceIds", [])

    def bind(self, cred_id: str, workspace_id: str) -> dict[str, Any]:
        return self._c._request(
            "POST", f"/provider-credentials/{cred_id}/bind/{workspace_id}"
        )

    def unbind(self, cred_id: str, workspace_id: str) -> None:
        self._c._request(
            "DELETE", f"/provider-credentials/{cred_id}/bind/{workspace_id}"
        )


class _AdminProviderCredentialsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def create(
        self,
        *,
        name: str,
        kind: str,
        slug: str,
        api_key: str,
        base_url: str = "",
    ) -> ProviderCredential:
        body: dict[str, Any] = {
            "name": name,
            "kind": kind,
            "slug": slug,
            "apiKey": api_key,
        }
        if base_url:
            body["baseURL"] = base_url
        return ProviderCredential(
            **self._c._request("POST", "/admin/provider-credentials", json=body)
        )

    def list(self) -> list[ProviderCredential]:
        data = self._c._request("GET", "/admin/provider-credentials")
        return [ProviderCredential(**c) for c in data]

    def bedrock_status(self) -> BedrockStatus:
        """Report the platform's Bedrock-via-IRSA configuration
        (follow-up to #2444). Admin-only: GET /admin/bedrock/status.
        Read-only -- enable/disable Bedrock via the generic admin
        settings endpoint (PUT /admin/settings/credentials.bedrockEnabled),
        not through this method.
        """
        return BedrockStatus(
            **self._c._request("GET", "/admin/bedrock/status")
        )

    def bedrock_candidate_models(self, org_id: str) -> BedrockCandidateModels:
        """List the Bedrock models an org could allow (the platform's
        real, CDK/IAM-derived invokable set), and the org's current
        allowed_models subset if one is configured. Org-admin:
        GET /orgs/{org_id}/policies/bedrock-models. Read-only companion
        to set_org_bedrock_models below.
        """
        return BedrockCandidateModels(
            **self._c._request("GET", f"/orgs/{org_id}/policies/bedrock-models")
        )

    def set_org_bedrock_models(self, org_id: str, model_ids: list[str]) -> None:
        """Set the org's Bedrock model subset through the existing,
        generic org-policy PUT (allowed_models) -- NOT a new write
        mechanism; this is a thin, Bedrock-flavored convenience over
        that endpoint so the two can never drift from each other by
        construction. `model_ids` is the FULL desired allowed_models
        value (Bedrock IDs and any other provider's model IDs the org
        allows) -- it replaces the existing value, it does not merge
        with it. A Bedrock-shaped ID outside the platform's real,
        CDK/IAM-derived invokable set is rejected server-side (raises
        an error). Org-admin, Business+ plan:
        PUT /orgs/{org_id}/policies/allowed_models.
        """
        self._c._request(
            "PUT", f"/orgs/{org_id}/policies/allowed_models", json=model_ids
        )

    def get(self, cred_id: str) -> ProviderCredential:
        return ProviderCredential(
            **self._c._request("GET", f"/admin/provider-credentials/{cred_id}")
        )

    def update(
        self, cred_id: str, req: UpdateProviderCredentialRequest
    ) -> ProviderCredential:
        return ProviderCredential(
            **self._c._request(
                "PUT",
                f"/admin/provider-credentials/{cred_id}",
                json={
                    k: v for k, v in {
                        "name": req.name,
                        "apiKey": req.apiKey,
                        "baseURL": req.baseURL,
                        "modelAllowlist": req.modelAllowlist,
                        "modelContextLimits": req.modelContextLimits,
                        "modelOutputLimits": req.modelOutputLimits,
                    }.items() if v is not None
                },
            )
        )

    def delete(self, cred_id: str) -> None:
        self._c._request("DELETE", f"/admin/provider-credentials/{cred_id}")

    def probe_models(self, cred_id: str) -> dict[str, Any]:
        return self._c._request(
            "GET", f"/admin/provider-credentials/{cred_id}/models"
        )

    def create_auto_apply(
        self, cred_id: str, *, target_type: str, target_id: str = "", within_priority: int = 0
    ) -> dict[str, Any]:
        body: dict[str, Any] = {"targetType": target_type, "withinPriority": within_priority}
        if target_id:
            body["targetId"] = target_id
        return self._c._request(
            "POST", f"/admin/provider-credentials/{cred_id}/auto-apply", json=body
        )

    def list_auto_apply(self, cred_id: str) -> list[dict[str, Any]]:
        return self._c._request(
            "GET", f"/admin/provider-credentials/{cred_id}/auto-apply"
        )

    def delete_auto_apply(
        self, cred_id: str, target_type: str, target_id: str
    ) -> None:
        self._c._request(
            "DELETE",
            f"/admin/provider-credentials/{cred_id}/auto-apply/{target_type}/{target_id}",
        )


class _PromptsAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def get_platform(self) -> dict[str, Any]:
        return self._c._request("GET", "/admin/prompt")

    def set_platform(self, prompt: str) -> None:
        self._c._request("PUT", "/admin/prompt", json={"prompt": prompt})

    def get_org(self, org_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/orgs/{org_id}/prompt")

    def set_org(self, org_id: str, prompt: str | None = None, allow_user_prompt: bool | None = None) -> None:
        body: dict[str, Any] = {}
        if prompt is not None:
            body["prompt"] = prompt
        if allow_user_prompt is not None:
            body["allowUserPrompt"] = allow_user_prompt
        self._c._request("PUT", f"/orgs/{org_id}/prompt", json=body)

    def get_workspace(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/prompt")

    def set_workspace(self, workspace_id: str, prompt: str) -> None:
        self._c._request("PUT", f"/workspaces/{workspace_id}/prompt", json={"prompt": prompt})


class _AgentRolesAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    # Platform roles
    def list_platform(self) -> list[dict[str, Any]]:
        data = self._c._request("GET", "/admin/agent-roles")
        return data if isinstance(data, list) else data.get("items", [])

    def create_platform(self, req: CreateAgentRoleRequest) -> dict[str, Any]:
        return self._c._request("POST", "/admin/agent-roles", json=req.__dict__)

    def get_platform(self, role_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/admin/agent-roles/{role_id}")

    def update_platform(self, role_id: str, req: UpdateAgentRoleRequest) -> dict[str, Any]:
        body = {k: v for k, v in req.__dict__.items() if v is not None}
        return self._c._request("PUT", f"/admin/agent-roles/{role_id}", json=body)

    def delete_platform(self, role_id: str) -> None:
        self._c._request("DELETE", f"/admin/agent-roles/{role_id}")

    # Org roles

    def list_org(self, org_id: str) -> list[dict[str, Any]]:
        data = self._c._request("GET", f"/orgs/{org_id}/agent-roles")
        return data if isinstance(data, list) else data.get("items", [])

    def create_org(self, org_id: str, req: CreateAgentRoleRequest) -> dict[str, Any]:
        return self._c._request("POST", f"/orgs/{org_id}/agent-roles", json=req.__dict__)

    def get_org(self, org_id: str, role_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/orgs/{org_id}/agent-roles/{role_id}")

    def update_org(self, org_id: str, role_id: str, req: UpdateAgentRoleRequest) -> dict[str, Any]:
        body = {k: v for k, v in req.__dict__.items() if v is not None}
        return self._c._request("PUT", f"/orgs/{org_id}/agent-roles/{role_id}", json=body)

    def delete_org(self, org_id: str, role_id: str) -> None:
        self._c._request("DELETE", f"/orgs/{org_id}/agent-roles/{role_id}")

    # Workspace role selection
    def get_workspace_role(self, workspace_id: str) -> dict[str, Any] | None:
        return self._c._request("GET", f"/workspaces/{workspace_id}/agent-role")

    def set_workspace_role(self, workspace_id: str, role_id: str) -> None:
        self._c._request("PUT", f"/workspaces/{workspace_id}/agent-role", json={"roleId": role_id})

    def clear_workspace_role(self, workspace_id: str) -> None:
        self._c._request("DELETE", f"/workspaces/{workspace_id}/agent-role")

    def get_effective_workspace_role(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/workspaces/{workspace_id}/effective-agent-role")


class _UsageAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def get(self) -> dict[str, Any]:
        return self._c._request("GET", "/usage")

    def get_workspace(self, workspace_id: str) -> dict[str, Any]:
        return self._c._request("GET", f"/usage/workspaces/{workspace_id}")

    def get_quota(self) -> dict[str, Any]:
        return self._c._request("GET", "/usage/quota")


def _late_answer_only(late: Any) -> InboxLateAnswerAccepted | None:
    """Live-vs-late classification for input replies: only the outbox's
    accepted-entry body (status "queued") is a late answer, and status
    "already_answered" is a duplicate reply that queued nothing. A live
    answer is bodyless per the published contract — and if a server ever
    answers 200 with any other body, it must still classify as live (r1
    review)."""
    if isinstance(late, dict) and late.get("status") in ("queued", "already_answered"):
        return late
    return None


class _InputRequestsAPI:
    """Agent question/permission requests — the whole surface speaks the
    platform contract shape (InputRequest, #1302): typed list returns,
    the late-answer 202 body on replies, and the inbox dismiss exit
    (#1313)."""

    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def list_questions(self, workspace_id: str) -> list[InputRequest]:
        """Pending questions as contract InputRequest values
        (kind=question)."""
        return self._c._request("GET", f"/workspaces/{workspace_id}/question")

    def reply_question(
        self, workspace_id: str, request_id: str, answers: list[list[str]]
    ) -> InboxLateAnswerAccepted | None:
        """Answer a live question. When the ask is no longer live but its
        unanswered-question inbox record is pending (#1313), the answer is
        accepted as a late answer through the delivery outbox (202) and
        the outbox entry is returned; a live answer (200) returns None. A
        duplicate reply to an already-answered ask returns the body with
        status "already_answered" (200, nothing queued)."""
        return _late_answer_only(
            self._c._request(
                "POST",
                f"/workspaces/{workspace_id}/question/{request_id}/reply",
                json={"answers": answers},
            )
        )

    def reject_question(self, workspace_id: str, request_id: str) -> None:
        """Reject (dismiss) a pending question."""
        self._c._request(
            "POST", f"/workspaces/{workspace_id}/question/{request_id}/reject"
        )

    def list_permissions(self, workspace_id: str) -> list[InputRequest]:
        """Pending permissions as contract InputRequest values
        (kind=permission)."""
        return self._c._request("GET", f"/workspaces/{workspace_id}/permission")

    def reply_permission(
        self, workspace_id: str, request_id: str, reply: str, message: str = ""
    ) -> InboxLateAnswerAccepted | None:
        """Answer a live permission with the reply vocabulary
        ("once" | "always" | "reject") and an optional message. A late
        decision (ask no longer live, inbox record pending) returns the
        202 outbox entry; a live answer (200) returns None."""
        body: dict[str, Any] = {"reply": reply}
        if message:
            body["message"] = message
        return _late_answer_only(
            self._c._request(
                "POST",
                f"/workspaces/{workspace_id}/permission/{request_id}/reply",
                json=body,
            )
        )

    def dismiss_inbox_record(
        self, workspace_id: str, session_id: str, request_id: str
    ) -> None:
        """Terminalize an unanswered-question inbox record (#1313): the
        record becomes dismissed; a still-live ask is rejected first
        server-side."""
        self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}/inbox/{request_id}",
        )

    def request_input_snapshot(self, workspace_id: str) -> None:
        """Trigger an input-snapshot flight (202): the pending-input
        events arrive on the workspace/user event streams."""
        self._c._request("POST", f"/workspaces/{workspace_id}/input-snapshot")


class _ProbeAPI:
    def __init__(self, client: LLMSafeSpaces):
        self._c = client

    def probe_models(self, api_key: str, base_url: str) -> dict[str, Any]:
        return self._c._request(
            "POST",
            "/probe-models",
            json={"apiKey": api_key, "baseURL": base_url},
        )


class _UserPromptsAPI:
    """The caller's saved prompts (/me/prompts, #1499)."""

    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self) -> list[UserPrompt]:
        resp = self._c._request("GET", "/me/prompts")
        if isinstance(resp, list):
            return resp
        return resp.get("prompts", [])

    def create(self, req: CreateUserPromptRequest) -> UserPrompt:
        return self._c._request("POST", "/me/prompts", json=dict(req))["prompt"]

    def update(self, prompt_id: str, req: UpdateUserPromptRequest) -> UserPrompt:
        return self._c._request("PUT", f"/me/prompts/{prompt_id}", json=dict(req))["prompt"]

    def delete(self, prompt_id: str) -> None:
        self._c._request("DELETE", f"/me/prompts/{prompt_id}")


class _McpServersAPI:
    """MCP servers owned by the caller (/me/mcp-servers, Epic 53)."""

    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self) -> list[McpServer]:
        resp = self._c._request("GET", "/me/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    def get(self, server_id: str) -> McpServer:
        return self._c._request("GET", f"/me/mcp-servers/{server_id}")

    def create(self, req: CreateMcpServerRequest) -> McpServer:
        return self._c._request("POST", "/me/mcp-servers", json=dict(req))

    def update(self, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return self._c._request("PUT", f"/me/mcp-servers/{server_id}", json=dict(req))

    def delete(self, server_id: str) -> None:
        self._c._request("DELETE", f"/me/mcp-servers/{server_id}")

    def bind(self, server_id: str, workspace_id: str) -> None:
        self._c._request("POST", f"/me/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    def unbind(self, server_id: str, workspace_id: str) -> None:
        self._c._request("DELETE", f"/me/mcp-servers/{server_id}/bindings/{workspace_id}")

    def create_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        self._c._request("POST", f"/me/mcp-servers/{server_id}/auto-apply", json=body)

    def list_auto_apply(self, server_id: str) -> list[McpAutoApplyRule]:
        resp = self._c._request("GET", f"/me/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])


class _AdminMcpServersAPI:
    """Platform MCP servers (/admin/mcp-servers; admin scope)."""

    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self) -> list[McpServer]:
        resp = self._c._request("GET", "/admin/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    def get(self, server_id: str) -> McpServer:
        return self._c._request("GET", f"/admin/mcp-servers/{server_id}")

    def create(self, req: CreateMcpServerRequest) -> McpServer:
        return self._c._request("POST", "/admin/mcp-servers", json=dict(req))

    def update(self, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return self._c._request("PUT", f"/admin/mcp-servers/{server_id}", json=dict(req))

    def delete(self, server_id: str) -> None:
        self._c._request("DELETE", f"/admin/mcp-servers/{server_id}")

    def bind(self, server_id: str, workspace_id: str) -> None:
        self._c._request("POST", f"/admin/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    def unbind(self, server_id: str, workspace_id: str) -> None:
        self._c._request("DELETE", f"/admin/mcp-servers/{server_id}/bindings/{workspace_id}")

    def create_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        self._c._request("POST", f"/admin/mcp-servers/{server_id}/auto-apply", json=body)

    def list_auto_apply(self, server_id: str) -> list[McpAutoApplyRule]:
        resp = self._c._request("GET", f"/admin/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])

    def delete_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        """target_id omitted → removes every rule of the target_type."""
        path = f"/admin/mcp-servers/{server_id}/auto-apply/{target_type}"
        if target_id is not None:
            path += f"/{target_id}"
        self._c._request("DELETE", path)


class _OrgMcpServersAPI:
    """Organization MCP servers (/orgs/{org_id}/mcp-servers; org-admin)."""

    def __init__(self, client: "LLMSafeSpaces"):
        self._c = client

    def list(self, org_id: str) -> list[McpServer]:
        resp = self._c._request("GET", f"/orgs/{org_id}/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    def get(self, org_id: str, server_id: str) -> McpServer:
        return self._c._request("GET", f"/orgs/{org_id}/mcp-servers/{server_id}")

    def create(self, org_id: str, req: CreateMcpServerRequest) -> McpServer:
        return self._c._request("POST", f"/orgs/{org_id}/mcp-servers", json=dict(req))

    def update(self, org_id: str, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return self._c._request("PUT", f"/orgs/{org_id}/mcp-servers/{server_id}", json=dict(req))

    def delete(self, org_id: str, server_id: str) -> None:
        self._c._request("DELETE", f"/orgs/{org_id}/mcp-servers/{server_id}")

    def bind(self, org_id: str, server_id: str, workspace_id: str) -> None:
        self._c._request("POST", f"/orgs/{org_id}/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    def unbind(self, org_id: str, server_id: str, workspace_id: str) -> None:
        self._c._request("DELETE", f"/orgs/{org_id}/mcp-servers/{server_id}/bindings/{workspace_id}")

    def create_auto_apply(self, org_id: str, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        self._c._request("POST", f"/orgs/{org_id}/mcp-servers/{server_id}/auto-apply", json=body)

    def list_auto_apply(self, org_id: str, server_id: str) -> list[McpAutoApplyRule]:
        resp = self._c._request("GET", f"/orgs/{org_id}/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])
