"""Async LLMSafeSpaces Python SDK client (US-14.4).

Mirrors the synchronous LLMSafeSpaces client using httpx.AsyncClient so
async-native agent frameworks (FastAPI, LangChain async, asyncio pipelines)
can call the API without blocking the event loop.
"""

from __future__ import annotations

from typing import Any

import httpx
from urllib.parse import urlencode

from .errors import (
    AuthError,
    ConflictError,
    LLMSafeSpacesError,
    NotFoundError,
    RateLimitError,
    ServiceUnavailableError,
    TimeoutError,
)
from .client import _late_answer_only
from .types import (
    APIKey,
    AuthResponse,
    BedrockStatus,
    BedrockCandidateModels,
    CreateAgentRoleRequest,
    EnsureSessionResponse,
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


class AsyncLLMSafeSpaces:
    """Asynchronous client for the LLMSafeSpaces API."""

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
        self._client = httpx.AsyncClient(timeout=timeout)

        self.workspaces = _AsyncWorkspacesAPI(self)
        self.sessions = _AsyncSessionsAPI(self)
        self.auth = _AsyncAuthAPI(self)
        self.account = _AsyncAccountAPI(self)
        self.secrets = _AsyncSecretsAPI(self)
        self.terminal = _AsyncTerminalAPI(self)
        self.user_settings = _AsyncUserSettingsAPI(self)
        self.provider_credentials = _AsyncProviderCredentialsAPI(self)
        self.admin_provider_credentials = _AsyncAdminProviderCredentialsAPI(self)
        self.usage = _AsyncUsageAPI(self)
        self.input_requests = _AsyncInputRequestsAPI(self)
        self.probe = _AsyncProbeAPI(self)
        self.prompts = _AsyncPromptsAPI(self)
        self.agent_roles = _AsyncAgentRolesAPI(self)
        self.mcp_servers = _AsyncMcpServersAPI(self)
        self.user_prompts = _AsyncUserPromptsAPI(self)
        self.admin_mcp_servers = _AsyncAdminMcpServersAPI(self)
        self.org_mcp_servers = _AsyncOrgMcpServersAPI(self)

    async def close(self) -> None:
        await self._client.aclose()

    async def __aenter__(self):
        return self

    async def __aexit__(self, *_):
        await self.close()

    async def _request(
        self, method: str, path: str, *, json: Any = None, timeout: float | None = None
    ) -> Any:
        return await self._request_with_retry(method, path, json=json, timeout=timeout, _retried_401=False)

    async def _request_with_retry(
        self, method: str, path: str, *, json: Any = None, timeout: float | None = None, _retried_401: bool = False
    ) -> Any:
        url = f"{self._base_url}/api/v1{path}"
        headers = await self._auth_headers()

        try:
            resp = await self._client.request(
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
            return await self._request_with_retry(method, path, json=json, timeout=timeout, _retried_401=True)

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

    async def _request_with_headers(
        self, method: str, path: str, *, timeout: float | None = None
    ) -> tuple[Any, httpx.Headers]:
        url = f"{self._base_url}/api/v1{path}"
        resp = await self._client.request(
            method, url, headers=await self._auth_headers(), timeout=timeout or self._timeout
        )
        if resp.status_code >= 400:
            self._raise_for_status(resp)
        if resp.status_code == 204 or not resp.content:
            return None, resp.headers
        return resp.json(), resp.headers

    async def _upload_file(
        self, path: str, filename: str, content: bytes | str, *, timeout: float | None = None
    ) -> Any:
        """POST multipart/form-data with a single part named ``file``."""
        url = f"{self._base_url}/api/v1{path}"
        body = content.encode() if isinstance(content, str) else content
        resp = await self._client.request(
            "POST",
            url,
            headers=await self._auth_headers(),
            files={"file": (filename, body, "application/octet-stream")},
            timeout=timeout or self._timeout,
        )
        if resp.status_code >= 400:
            self._raise_for_status(resp)
        if resp.content:
            return resp.json()
        return None

    async def _auth_headers(self) -> dict[str, str]:
        if self._api_key:
            return {"Authorization": f"Bearer {self._api_key}"}
        if self._token:
            return {"Authorization": f"Bearer {self._token}"}
        if self._email and self._password:
            await self._login()
            return {"Authorization": f"Bearer {self._token}"}
        return {}

    async def _login(self) -> None:
        resp = await self._client.post(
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


class _AsyncWorkspacesAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def list(self, limit: int = 20, offset: int = 0) -> WorkspaceListResult:
        data = await self._c._request("GET", f"/workspaces?limit={limit}&offset={offset}")
        items = [WorkspaceListItem(**i) for i in data.get("items", [])]
        return WorkspaceListResult(items=items, pagination=data.get("pagination"))

    async def create(
        self, *, name: str = "", runtime: str = "", storage_size: str = ""
    ) -> Workspace:
        body = {"name": name, "runtime": runtime, "storageSize": storage_size}
        return Workspace(**await self._c._request("POST", "/workspaces", json=body))

    async def get(self, workspace_id: str) -> Workspace:
        return Workspace(**await self._c._request("GET", f"/workspaces/{workspace_id}"))

    async def rename(self, workspace_id: str, name: str) -> Workspace:
        await self._c._request("PUT", f"/workspaces/{workspace_id}", json={"name": name})
        return await self.get(workspace_id)

    async def delete(self, workspace_id: str) -> None:
        await self._c._request("DELETE", f"/workspaces/{workspace_id}")

    async def suspend(self, workspace_id: str) -> None:
        await self._c._request("POST", f"/workspaces/{workspace_id}/suspend")

    async def activate(self, workspace_id: str) -> dict[str, str]:
        return await self._c._request("POST", f"/workspaces/{workspace_id}/activate")

    async def get_status(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/status")

    async def upload_file(
        self, workspace_id: str, filename: str, content: bytes | str
    ) -> FileUpload:
        """Upload a file into the workspace (Epic 68). See the sync
        ``LLMSafeSpaces.workspaces.upload_file``."""
        data = await self._c._upload_file(
            f"/workspaces/{workspace_id}/uploads", filename, content
        )
        return FileUpload(**data)

    async def restart(self, workspace_id: str) -> None:
        await self._c._request("POST", f"/workspaces/{workspace_id}/restart")

    async def refresh_compute(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("POST", f"/workspaces/{workspace_id}/refresh-compute")

    async def set_bindings(self, workspace_id: str, secret_ids: list[str]) -> None:
        await self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/bindings",
            json={"secretIds": secret_ids},
        )

    async def get_bindings(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/bindings")

    async def reload_secrets(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("POST", f"/workspaces/{workspace_id}/reload-secrets")

    async def set_model(self, workspace_id: str, model: str) -> None:
        await self._c._request(
            "PUT", f"/workspaces/{workspace_id}/model", json={"model": model}
        )

    async def get_models(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/models")

    async def set_env(self, workspace_id: str, vars: dict[str, str]) -> None:
        await self._c._request("PUT", f"/workspaces/{workspace_id}/env", json={"vars": vars})

    async def get_env(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/env")

    async def delete_env(self, workspace_id: str, var_name: str) -> None:
        await self._c._request("DELETE", f"/workspaces/{workspace_id}/env/{var_name}")


class _AsyncSessionsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def ensure(self, workspace_id: str) -> EnsureSessionResponse:
        return EnsureSessionResponse(
            **await self._c._request("POST", f"/workspaces/{workspace_id}/sessions/new")
        )

    async def list(self, workspace_id: str, *, include_archived: bool = False) -> list[dict[str, Any]]:
        """#1735: archived sessions are opt-in — excluded by default;
        pass include_archived=True to include them."""
        query = "?include_archived=true" if include_archived else ""
        return await self._c._request("GET", f"/workspaces/{workspace_id}/sessions{query}")

    async def send_message(
        self, workspace_id: str, session_id: str, content: str
    ) -> Message:
        """Send synchronously; returns the contract Message (pkg/session)."""
        return await self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/message",
            json={"content": content, "parts": [{"type": "text", "text": content}]},
        )

    async def get_history(self, workspace_id: str, session_id: str) -> list[Message]:
        return await self._c._request(
            "GET", f"/workspaces/{workspace_id}/sessions/{session_id}/message"
        )

    async def get_history_page(
        self,
        workspace_id: str,
        session_id: str,
        limit: int | None = None,
        before: str | None = None,
    ) -> HistoryPage:
        """One page of session history with cursor pagination (#1047)."""
        params: dict[str, str] = {}
        if limit is not None and limit > 0:
            params["limit"] = str(limit)
        if before:
            params["before"] = before
        path = f"/workspaces/{workspace_id}/sessions/{session_id}/message"
        if params:
            path = f"{path}?{urlencode(params)}"
        messages, headers = await self._c._request_with_headers("GET", path)
        return HistoryPage(
            messages=messages or [],
            nextCursor=headers.get("X-Next-Cursor", ""),
        )

    async def abort(self, workspace_id: str, session_id: str) -> None:
        await self._c._request(
            "POST", f"/workspaces/{workspace_id}/sessions/{session_id}/abort"
        )

    async def rename(self, workspace_id: str, session_id: str, title: str) -> None:
        await self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/title",
            json={"title": title},
        )

    async def get(self, workspace_id: str, session_id: str) -> Session:
        """One session in contract shape (pkg/session Session)."""
        return await self._c._request(
            "GET", f"/workspaces/{workspace_id}/sessions/{session_id}"
        )

    async def get_active(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/sessions/active")

    async def send_prompt_async(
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
        the v1 attachment manifest."""
        body: dict[str, Any] = {"parts": [{"type": "text", "text": message}]}
        if files:
            body["files"] = files
        return await self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/prompt",
            json=body,
        )

    async def delete(self, workspace_id: str, session_id: str) -> None:
        await self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}",
        )

    async def enqueue(
        self, workspace_id: str, session_id: str, text: str, files: list[str] | None = None
    ) -> str:
        body: dict[str, Any] = {"text": text}
        if files:
            body["files"] = files
        resp = await self._c._request(
            "POST",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue",
            json=body,
        )
        return resp["messageID"]

    async def list_queue(self, workspace_id: str, session_id: str) -> list[dict[str, Any]]:
        resp = await self._c._request(
            "GET",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue",
        )
        return resp.get("messages", [])

    async def dismiss_queued(self, workspace_id: str, session_id: str, message_id: str) -> None:
        await self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}/queue/{message_id}",
        )

    async def mark_seen(self, workspace_id: str, session_id: str) -> None:
        await self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/seen",
        )

    async def set_archived(self, workspace_id: str, session_id: str, archived: bool) -> None:
        """Archive (True) or unarchive (False) a session.

        Archived sessions are read-only: chat sends are rejected with
        409 ``session_archived``, history stays viewable, and
        unarchiving restores chat instantly. The agent-side session is
        untouched.
        """
        await self._c._request(
            "PUT",
            f"/workspaces/{workspace_id}/sessions/{session_id}/archived",
            json={"archived": archived},
        )


class _AsyncAuthAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def me(self) -> dict[str, Any]:
        return await self._c._request("GET", "/auth/me")

    async def list_api_keys(self) -> list[APIKey]:
        data = await self._c._request("GET", "/auth/api-keys")
        return [APIKey(**k) for k in data]

    async def create_api_key(self, name: str) -> APIKey:
        return APIKey(**await self._c._request("POST", "/auth/api-keys", json={"name": name}))

    async def delete_api_key(self, key_id: str) -> None:
        await self._c._request("DELETE", f"/auth/api-keys/{key_id}")

    async def register(self, username: str, email: str, password: str) -> dict[str, Any]:
        return await self._c._request(
            "POST", "/auth/register",
            json={"username": username, "email": email, "password": password},
        )

    async def logout(self) -> None:
        await self._c._request("POST", "/auth/logout")

    async def request_password_reset(self, email: str) -> None:
        await self._c._request("POST", "/auth/password-reset/request", json={"email": email})

    async def confirm_password_reset(self, token: str, new_password: str) -> None:
        await self._c._request("POST", "/auth/password-reset/confirm",
                               json={"token": token, "newPassword": new_password})

    async def verify_email(self, token: str) -> None:
        await self._c._request("POST", "/auth/verify-email", json={"token": token})

    async def resend_verification(self, email: str) -> None:
        await self._c._request("POST", "/auth/verify-email/resend", json={"email": email})

    async def lookup(self, email: str) -> str:
        resp = await self._c._request("POST", "/auth/lookup", json={"email": email})
        return resp.get("redirectUrl", "")

    async def unlock_dek(self, password: str) -> None:
        await self._c._request("POST", "/auth/unlock-dek", json={"password": password})


class _AsyncAccountAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client


class _AsyncSecretsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def create(
        self, *, name: str, type: str, value: str, metadata: Any = None
    ) -> SecretResponse:
        body: dict[str, Any] = {"name": name, "type": type, "value": value}
        if metadata is not None:
            body["metadata"] = metadata
        return SecretResponse(**await self._c._request("POST", "/secrets", json=body))

    async def list(self) -> list[SecretResponse]:
        data = await self._c._request("GET", "/secrets")
        if isinstance(data, dict):
            items = data.get("secrets", [])
        else:
            items = data
        return [SecretResponse(**s) for s in items]

    async def get(self, secret_id: str) -> SecretResponse:
        return SecretResponse(**await self._c._request("GET", f"/secrets/{secret_id}"))

    async def update(self, secret_id: str, value: str) -> None:
        await self._c._request("PUT", f"/secrets/{secret_id}", json={"value": value})

    async def delete(self, secret_id: str) -> None:
        await self._c._request("DELETE", f"/secrets/{secret_id}")

    async def reveal(self, secret_id: str, password: str = "") -> str:
        data = await self._c._request(
            "POST", f"/secrets/{secret_id}/reveal", json={"password": password}
        )
        return data["value"]

    async def get_audit_log(self) -> list[dict]:
        data = await self._c._request("GET", "/secrets/audit")
        if isinstance(data, dict):
            return data.get("entries", [])
        return data

    async def get_bindings_for_secret(self, secret_id: str) -> list[str]:
        data = await self._c._request("GET", f"/secrets/{secret_id}/bindings")
        if isinstance(data, dict):
            return data.get("workspaces", [])
        return data


class _AsyncTerminalAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def get_ticket(self, workspace_id: str) -> TerminalTicket:
        return TerminalTicket(
            **await self._c._request("POST", f"/workspaces/{workspace_id}/terminal/ticket")
        )


class _AsyncUserSettingsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def get(self) -> dict[str, Any]:
        return await self._c._request("GET", "/users/me/settings")

    async def get_schema(self) -> dict[str, Any]:
        return await self._c._request("GET", "/users/me/settings/schema")

    async def set(self, key: str, value: Any) -> dict[str, Any]:
        return await self._c._request(
            "PUT", f"/users/me/settings/{key}", json={"value": value}
        )


class _AsyncProviderCredentialsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def create(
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
        data = await self._c._request("POST", "/provider-credentials", json=body)
        if isinstance(data, dict) and "credential" in data:
            return ProviderCredential(**data["credential"])
        return ProviderCredential(**data)

    async def list(self) -> list[ProviderCredential]:
        data = await self._c._request("GET", "/provider-credentials")
        return [ProviderCredential(**c) for c in data]

    async def get(self, cred_id: str) -> ProviderCredential:
        return ProviderCredential(
            **await self._c._request("GET", f"/provider-credentials/{cred_id}")
        )

    async def delete(self, cred_id: str) -> None:
        await self._c._request("DELETE", f"/provider-credentials/{cred_id}")

    async def probe_models(self, cred_id: str) -> dict[str, Any]:
        return await self._c._request(
            "GET", f"/provider-credentials/{cred_id}/models"
        )

    async def list_bindings(self, cred_id: str) -> list[str]:
        data = await self._c._request(
            "GET", f"/provider-credentials/{cred_id}/bindings"
        )
        return data.get("workspaceIds", [])

    async def bind(self, cred_id: str, workspace_id: str) -> dict[str, Any]:
        return await self._c._request(
            "POST", f"/provider-credentials/{cred_id}/bind/{workspace_id}"
        )

    async def unbind(self, cred_id: str, workspace_id: str) -> None:
        await self._c._request(
            "DELETE", f"/provider-credentials/{cred_id}/bind/{workspace_id}"
        )


class _AsyncAdminProviderCredentialsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def create(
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
            **await self._c._request("POST", "/admin/provider-credentials", json=body)
        )

    async def list(self) -> list[ProviderCredential]:
        data = await self._c._request("GET", "/admin/provider-credentials")
        return [ProviderCredential(**c) for c in data]

    async def get(self, cred_id: str) -> ProviderCredential:
        return ProviderCredential(
            **await self._c._request("GET", f"/admin/provider-credentials/{cred_id}")
        )

    async def bedrock_status(self) -> BedrockStatus:
        """Report the platform's Bedrock-via-IRSA configuration
        (follow-up to #2444). Admin-only: GET /admin/bedrock/status.
        Read-only -- enable/disable Bedrock via the generic admin
        settings endpoint (PUT /admin/settings/credentials.bedrockEnabled),
        not through this method.
        """
        return BedrockStatus(
            **await self._c._request("GET", "/admin/bedrock/status")
        )

    async def bedrock_candidate_models(self, org_id: str) -> BedrockCandidateModels:
        """List the Bedrock models an org could allow, and the org's
        current allowed_models subset if one is configured. Org-admin:
        GET /orgs/{org_id}/policies/bedrock-models.
        """
        return BedrockCandidateModels(
            **await self._c._request("GET", f"/orgs/{org_id}/policies/bedrock-models")
        )

    async def set_org_bedrock_models(self, org_id: str, model_ids: list[str]) -> None:
        """Set the org's Bedrock model subset through the existing,
        generic org-policy PUT (allowed_models). See the sync client's
        set_org_bedrock_models for the full rationale.
        """
        await self._c._request(
            "PUT", f"/orgs/{org_id}/policies/allowed_models", json=model_ids
        )

    async def update(
        self, cred_id: str, req: UpdateProviderCredentialRequest
    ) -> ProviderCredential:
        body = {k: v for k, v in {
            "name": req.name, "apiKey": req.apiKey, "baseURL": req.baseURL,
            "modelAllowlist": req.modelAllowlist, "modelContextLimits": req.modelContextLimits,
            "modelOutputLimits": req.modelOutputLimits,
        }.items() if v is not None}
        return ProviderCredential(
            **await self._c._request("PUT", f"/admin/provider-credentials/{cred_id}", json=body)
        )

    async def delete(self, cred_id: str) -> None:
        await self._c._request("DELETE", f"/admin/provider-credentials/{cred_id}")

    async def probe_models(self, cred_id: str) -> dict[str, Any]:
        return await self._c._request(
            "GET", f"/admin/provider-credentials/{cred_id}/models"
        )

    async def create_auto_apply(
        self, cred_id: str, *, target_type: str, target_id: str = "", within_priority: int = 0
    ) -> dict[str, Any]:
        body: dict[str, Any] = {"targetType": target_type, "withinPriority": within_priority}
        if target_id:
            body["targetId"] = target_id
        return await self._c._request(
            "POST", f"/admin/provider-credentials/{cred_id}/auto-apply", json=body
        )

    async def list_auto_apply(self, cred_id: str) -> list[dict[str, Any]]:
        return await self._c._request(
            "GET", f"/admin/provider-credentials/{cred_id}/auto-apply"
        )

    async def delete_auto_apply(
        self, cred_id: str, target_type: str, target_id: str
    ) -> None:
        await self._c._request(
            "DELETE",
            f"/admin/provider-credentials/{cred_id}/auto-apply/{target_type}/{target_id}",
        )


class _AsyncPromptsAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def get_platform(self) -> dict[str, Any]:
        return await self._c._request("GET", "/admin/prompt")

    async def set_platform(self, prompt: str) -> None:
        await self._c._request("PUT", "/admin/prompt", json={"prompt": prompt})

    async def get_org(self, org_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/orgs/{org_id}/prompt")

    async def set_org(self, org_id: str, prompt: str | None = None, allow_user_prompt: bool | None = None) -> None:
        body: dict[str, Any] = {}
        if prompt is not None:
            body["prompt"] = prompt
        if allow_user_prompt is not None:
            body["allowUserPrompt"] = allow_user_prompt
        await self._c._request("PUT", f"/orgs/{org_id}/prompt", json=body)

    async def get_workspace(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/prompt")

    async def set_workspace(self, workspace_id: str, prompt: str) -> None:
        await self._c._request("PUT", f"/workspaces/{workspace_id}/prompt", json={"prompt": prompt})


class _AsyncAgentRolesAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def list_platform(self) -> list[dict[str, Any]]:
        data = await self._c._request("GET", "/admin/agent-roles")
        return data if isinstance(data, list) else data.get("items", [])

    async def create_platform(self, req: CreateAgentRoleRequest) -> dict[str, Any]:
        return await self._c._request("POST", "/admin/agent-roles", json=req.__dict__)

    async def get_platform(self, role_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/admin/agent-roles/{role_id}")

    async def update_platform(self, role_id: str, req: UpdateAgentRoleRequest) -> dict[str, Any]:
        body = {k: v for k, v in req.__dict__.items() if v is not None}
        return await self._c._request("PUT", f"/admin/agent-roles/{role_id}", json=body)

    async def delete_platform(self, role_id: str) -> None:
        await self._c._request("DELETE", f"/admin/agent-roles/{role_id}")

    # Org roles

    async def list_org(self, org_id: str) -> list[dict[str, Any]]:
        data = await self._c._request("GET", f"/orgs/{org_id}/agent-roles")
        return data if isinstance(data, list) else data.get("items", [])

    async def create_org(self, org_id: str, req: CreateAgentRoleRequest) -> dict[str, Any]:
        return await self._c._request("POST", f"/orgs/{org_id}/agent-roles", json=req.__dict__)

    async def get_org(self, org_id: str, role_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/orgs/{org_id}/agent-roles/{role_id}")

    async def update_org(self, org_id: str, role_id: str, req: UpdateAgentRoleRequest) -> dict[str, Any]:
        body = {k: v for k, v in req.__dict__.items() if v is not None}
        return await self._c._request("PUT", f"/orgs/{org_id}/agent-roles/{role_id}", json=body)

    async def delete_org(self, org_id: str, role_id: str) -> None:
        await self._c._request("DELETE", f"/orgs/{org_id}/agent-roles/{role_id}")

    async def get_workspace_role(self, workspace_id: str) -> dict[str, Any] | None:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/agent-role")

    async def set_workspace_role(self, workspace_id: str, role_id: str) -> None:
        await self._c._request("PUT", f"/workspaces/{workspace_id}/agent-role", json={"roleId": role_id})

    async def clear_workspace_role(self, workspace_id: str) -> None:
        await self._c._request("DELETE", f"/workspaces/{workspace_id}/agent-role")

    async def get_effective_workspace_role(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/workspaces/{workspace_id}/effective-agent-role")


class _AsyncUsageAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def get(self) -> dict[str, Any]:
        return await self._c._request("GET", "/usage")

    async def get_workspace(self, workspace_id: str) -> dict[str, Any]:
        return await self._c._request("GET", f"/usage/workspaces/{workspace_id}")

    async def get_quota(self) -> dict[str, Any]:
        return await self._c._request("GET", "/usage/quota")


class _AsyncInputRequestsAPI:
    """Agent question/permission requests — the whole surface speaks the
    platform contract shape (InputRequest, #1302): typed list returns,
    the late-answer 202 body on replies, and the inbox dismiss exit
    (#1313)."""

    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def list_questions(self, workspace_id: str) -> list[InputRequest]:
        """Pending questions as contract InputRequest values
        (kind=question)."""
        return await self._c._request("GET", f"/workspaces/{workspace_id}/question")

    async def reply_question(
        self, workspace_id: str, request_id: str, answers: list[list[str]]
    ) -> InboxLateAnswerAccepted | None:
        """Answer a live question. When the ask is no longer live but its
        unanswered-question inbox record is pending (#1313), the answer is
        accepted as a late answer through the delivery outbox (202) and
        the outbox entry is returned; a live answer (200) returns None."""
        return _late_answer_only(
            await self._c._request(
                "POST",
                f"/workspaces/{workspace_id}/question/{request_id}/reply",
                json={"answers": answers},
            )
        )

    async def reject_question(self, workspace_id: str, request_id: str) -> None:
        """Reject (dismiss) a pending question."""
        await self._c._request("POST", f"/workspaces/{workspace_id}/question/{request_id}/reject")

    async def list_permissions(self, workspace_id: str) -> list[InputRequest]:
        """Pending permissions as contract InputRequest values
        (kind=permission)."""
        return await self._c._request("GET", f"/workspaces/{workspace_id}/permission")

    async def reply_permission(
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
            await self._c._request(
                "POST",
                f"/workspaces/{workspace_id}/permission/{request_id}/reply",
                json=body,
            )
        )

    async def dismiss_inbox_record(
        self, workspace_id: str, session_id: str, request_id: str
    ) -> None:
        """Terminalize an unanswered-question inbox record (#1313): the
        record becomes dismissed; a still-live ask is rejected first
        server-side."""
        await self._c._request(
            "DELETE",
            f"/workspaces/{workspace_id}/sessions/{session_id}/inbox/{request_id}",
        )

    async def request_input_snapshot(self, workspace_id: str) -> None:
        """Trigger an input-snapshot flight (202): the pending-input
        events arrive on the workspace/user event streams."""
        await self._c._request("POST", f"/workspaces/{workspace_id}/input-snapshot")


class _AsyncProbeAPI:
    def __init__(self, client: AsyncLLMSafeSpaces):
        self._c = client

    async def probe_models(self, api_key: str, base_url: str) -> dict[str, Any]:
        return await self._c._request("POST", "/probe-models",
                                      json={"apiKey": api_key, "baseURL": base_url})


class _AsyncUserPromptsAPI:
    """The caller's saved prompts (/me/prompts, #1499)."""

    def __init__(self, client: "AsyncLLMSafeSpaces"):
        self._c = client

    async def list(self) -> list[UserPrompt]:
        resp = await self._c._request("GET", "/me/prompts")
        if isinstance(resp, list):
            return resp
        return resp.get("prompts", [])

    async def create(self, req: CreateUserPromptRequest) -> UserPrompt:
        return (await self._c._request("POST", "/me/prompts", json=dict(req)))["prompt"]

    async def update(self, prompt_id: str, req: UpdateUserPromptRequest) -> UserPrompt:
        return (await self._c._request("PUT", f"/me/prompts/{prompt_id}", json=dict(req)))["prompt"]

    async def delete(self, prompt_id: str) -> None:
        await self._c._request("DELETE", f"/me/prompts/{prompt_id}")


class _AsyncMcpServersAPI:
    """MCP servers owned by the caller (/me/mcp-servers, Epic 53)."""

    def __init__(self, client: "AsyncLLMSafeSpaces"):
        self._c = client

    async def list(self) -> list[McpServer]:
        resp = await self._c._request("GET", "/me/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    async def get(self, server_id: str) -> McpServer:
        return await self._c._request("GET", f"/me/mcp-servers/{server_id}")

    async def create(self, req: CreateMcpServerRequest) -> McpServer:
        return await self._c._request("POST", "/me/mcp-servers", json=dict(req))

    async def update(self, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return await self._c._request("PUT", f"/me/mcp-servers/{server_id}", json=dict(req))

    async def delete(self, server_id: str) -> None:
        await self._c._request("DELETE", f"/me/mcp-servers/{server_id}")

    async def bind(self, server_id: str, workspace_id: str) -> None:
        await self._c._request("POST", f"/me/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    async def unbind(self, server_id: str, workspace_id: str) -> None:
        await self._c._request("DELETE", f"/me/mcp-servers/{server_id}/bindings/{workspace_id}")

    async def create_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        await self._c._request("POST", f"/me/mcp-servers/{server_id}/auto-apply", json=body)

    async def list_auto_apply(self, server_id: str) -> list[McpAutoApplyRule]:
        resp = await self._c._request("GET", f"/me/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])


class _AsyncAdminMcpServersAPI:
    """Platform MCP servers (/admin/mcp-servers; admin scope)."""

    def __init__(self, client: "AsyncLLMSafeSpaces"):
        self._c = client

    async def list(self) -> list[McpServer]:
        resp = await self._c._request("GET", "/admin/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    async def get(self, server_id: str) -> McpServer:
        return await self._c._request("GET", f"/admin/mcp-servers/{server_id}")

    async def create(self, req: CreateMcpServerRequest) -> McpServer:
        return await self._c._request("POST", "/admin/mcp-servers", json=dict(req))

    async def update(self, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return await self._c._request("PUT", f"/admin/mcp-servers/{server_id}", json=dict(req))

    async def delete(self, server_id: str) -> None:
        await self._c._request("DELETE", f"/admin/mcp-servers/{server_id}")

    async def bind(self, server_id: str, workspace_id: str) -> None:
        await self._c._request("POST", f"/admin/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    async def unbind(self, server_id: str, workspace_id: str) -> None:
        await self._c._request("DELETE", f"/admin/mcp-servers/{server_id}/bindings/{workspace_id}")

    async def create_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        await self._c._request("POST", f"/admin/mcp-servers/{server_id}/auto-apply", json=body)

    async def list_auto_apply(self, server_id: str) -> list[McpAutoApplyRule]:
        resp = await self._c._request("GET", f"/admin/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])

    async def delete_auto_apply(self, server_id: str, target_type: str, target_id: str | None = None) -> None:
        path = f"/admin/mcp-servers/{server_id}/auto-apply/{target_type}"
        if target_id is not None:
            path += f"/{target_id}"
        await self._c._request("DELETE", path)


class _AsyncOrgMcpServersAPI:
    """Organization MCP servers (/orgs/{org_id}/mcp-servers; org-admin)."""

    def __init__(self, client: "AsyncLLMSafeSpaces"):
        self._c = client

    async def list(self, org_id: str) -> list[McpServer]:
        resp = await self._c._request("GET", f"/orgs/{org_id}/mcp-servers")
        if isinstance(resp, list):
            return resp
        return resp.get("servers", [])

    async def get(self, org_id: str, server_id: str) -> McpServer:
        return await self._c._request("GET", f"/orgs/{org_id}/mcp-servers/{server_id}")

    async def create(self, org_id: str, req: CreateMcpServerRequest) -> McpServer:
        return await self._c._request("POST", f"/orgs/{org_id}/mcp-servers", json=dict(req))

    async def update(self, org_id: str, server_id: str, req: UpdateMcpServerRequest) -> McpServer:
        return await self._c._request("PUT", f"/orgs/{org_id}/mcp-servers/{server_id}", json=dict(req))

    async def delete(self, org_id: str, server_id: str) -> None:
        await self._c._request("DELETE", f"/orgs/{org_id}/mcp-servers/{server_id}")

    async def bind(self, org_id: str, server_id: str, workspace_id: str) -> None:
        await self._c._request("POST", f"/orgs/{org_id}/mcp-servers/{server_id}/bindings", json={"workspaceId": workspace_id})

    async def unbind(self, org_id: str, server_id: str, workspace_id: str) -> None:
        await self._c._request("DELETE", f"/orgs/{org_id}/mcp-servers/{server_id}/bindings/{workspace_id}")

    async def create_auto_apply(self, org_id: str, server_id: str, target_type: str, target_id: str | None = None) -> None:
        body: dict[str, Any] = {"targetType": target_type}
        if target_id is not None:
            body["targetId"] = target_id
        await self._c._request("POST", f"/orgs/{org_id}/mcp-servers/{server_id}/auto-apply", json=body)

    async def list_auto_apply(self, org_id: str, server_id: str) -> list[McpAutoApplyRule]:
        resp = await self._c._request("GET", f"/orgs/{org_id}/mcp-servers/{server_id}/auto-apply")
        if isinstance(resp, list):
            return resp
        return resp.get("rules", [])
