// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { TriggersPage } from "./TriggersPage";
import type { Trigger } from "../api/workflows";

// ─── API mocks ────────────────────────────────────────────────────────────────

const mockList = vi.fn();
const mockCreate = vi.fn();
const mockDelete = vi.fn();
const mockUpdate = vi.fn();
const mockRotateSecret = vi.fn();
const mockWorkspacesList = vi.fn();

vi.mock("../api/workflows", () => ({
  workflowApi: { list: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn(), run: vi.fn() },
  triggerApi: {
    list: () => mockList(),
    create: (data: unknown) => mockCreate(data),
    delete: (id: string) => mockDelete(id),
    update: (id: string, data: unknown) => mockUpdate(id, data),
    rotateSecret: (id: string) => mockRotateSecret(id),
  },
  runApi: { get: vi.fn(), cancel: vi.fn(), nodes: vi.fn() },
}));

vi.mock("../api/workspaces", () => ({
  workspacesApi: { list: () => mockWorkspacesList() },
}));

// ─── Fixtures ─────────────────────────────────────────────────────────────────

const CRON_TRIGGER: Trigger = {
  id: "trig-1", name: "nightly-cron", enabled: true,
  sourceType: "cron", sourceConfig: { expr: "0 2 * * *" },
  workspaceId: "ws-1", prompt: "Run nightly backup",
  memoryMode: "none", captureMode: "errors_only", preserveSession: "never",
  consecutiveFailures: 0, autoDisableAfter: 10,
  nextFireAt: "2026-08-08T02:00:00Z",
  createdAt: "2026-08-01T00:00:00Z", updatedAt: "2026-08-01T00:00:00Z",
};

const WEBHOOK_TRIGGER: Trigger = {
  id: "trig-2", name: "github-hook", enabled: false,
  sourceType: "webhook", sourceConfig: {},
  workspaceId: "ws-2", prompt: "Analyze GitHub issue",
  memoryMode: "none", captureMode: "errors_only", preserveSession: "never",
  consecutiveFailures: 3, autoDisableAfter: 10,
  createdAt: "2026-08-01T00:00:00Z", updatedAt: "2026-08-01T00:00:00Z",
};

const WORKFLOW_TRIGGER: Trigger = {
  id: "trig-3", name: "wf-trigger", enabled: true,
  sourceType: "cron", sourceConfig: { expr: "0 * * * *" },
  workflowId: "wf-1",
  consecutiveFailures: 0, autoDisableAfter: 10,
  createdAt: "2026-08-01T00:00:00Z", updatedAt: "2026-08-01T00:00:00Z",
};

const ROUTINE_WITH_SCRIPT: Trigger = {
  id: "trig-4", name: "script-routine", enabled: true,
  sourceType: "cron", sourceConfig: { expr: "0 * * * *" },
  workspaceId: "ws-1", prompt: "Process data",
  agent: "custom-agent",
  scriptPath: "/scripts/fetch.sh",
  scriptArgs: ["--flag", "value"],
  scriptEnv: { FOO: "bar", BAZ: "qux" },
  memoryMode: "last_result", captureMode: "full", preserveSession: "always",
  consecutiveFailures: 0, autoDisableAfter: 10,
  createdAt: "2026-08-01T00:00:00Z", updatedAt: "2026-08-01T00:00:00Z",
};

const GATED_TRIGGER: Trigger = {
  id: "trig-5", name: "gated-nightly", enabled: true,
  sourceType: "cron", sourceConfig: { expr: "0 2 * * *" },
  workspaceId: "ws-1", prompt: "Report the {{count}} new items",
  script: { language: "python", handler: "def handler(input):\n    return {'proceed': True, 'vars': {'count': '3'}}\n" },
  memoryMode: "none", captureMode: "errors_only", preserveSession: "never",
  consecutiveFailures: 0, autoDisableAfter: 10,
  createdAt: "2026-08-01T00:00:00Z", updatedAt: "2026-08-01T00:00:00Z",
};

const WORKSPACES = {
  items: [
    { id: "ws-1", name: "alpha-workspace", phase: "Active" },
    { id: "ws-2", name: "beta-workspace", phase: "Suspended" },
    { id: "ws-3", name: "gamma-workspace", phase: "Active" },
  ],
};

// ─── Helpers ──────────────────────────────────────────────────────────────────

function renderPage(path = "/triggers") {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0 } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/triggers" element={<TriggersPage />} />
          <Route path="/triggers/:triggerId" element={<TriggersPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// ─── Tests ────────────────────────────────────────────────────────────────────

describe("TriggersPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockWorkspacesList.mockResolvedValue(WORKSPACES);
  });

  it("renders trigger list with cron and webhook", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER, WEBHOOK_TRIGGER]);
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("nightly-cron")).toBeInTheDocument();
      expect(screen.getByText("github-hook")).toBeInTheDocument();
    });
  });

  it("shows disabled badge for disabled triggers", async () => {
    mockList.mockResolvedValue([WEBHOOK_TRIGGER]);
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("disabled")).toBeInTheDocument();
    });
  });

  it("shows the platform disabledReason in the badge and the detail banner", async () => {
    const gone: Trigger = { ...WEBHOOK_TRIGGER, id: "trig-gone", consecutiveFailures: 1, disabledReason: "destination_not_found" };
    mockList.mockResolvedValue([gone]);
    renderPage("/triggers/trig-gone");
    await waitFor(() => {
      expect(screen.getByText("disabled: destination not found")).toBeInTheDocument();
      expect(screen.getByText("Disabled: destination not found")).toBeInTheDocument();
      expect(screen.getByText(/was deleted or never existed/)).toBeInTheDocument();
    });
  });

  it("shows consecutive failures count", async () => {
    mockList.mockResolvedValue([WEBHOOK_TRIGGER]);
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/3 failures/)).toBeInTheDocument();
    });
  });

  it("renders empty state", async () => {
    mockList.mockResolvedValue([]);
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/No triggers yet/)).toBeInTheDocument();
    });
  });

  it("shows create form when + clicked", async () => {
    mockList.mockResolvedValue([]);
    renderPage();
    await waitFor(() => expect(screen.getByLabelText("New trigger")).toBeInTheDocument());
    fireEvent.click(screen.getByLabelText("New trigger"));
    expect(screen.getByPlaceholderText("Trigger name")).toBeInTheDocument();
    expect(screen.getByText("Schedule")).toBeInTheDocument();
  });

  // ─── #1812: the inline gate-script editor ────────────────────────────────────

  it("shows the gate-script editor with explainer in the routine create form", async () => {
    mockList.mockResolvedValue([]);
    renderPage();
    await waitFor(() => expect(screen.getByLabelText("New trigger")).toBeInTheDocument());
    fireEvent.click(screen.getByLabelText("New trigger"));
    // Routine mode is the default — the editor + explainer are visible.
    expect(screen.getByLabelText("Gate script language")).toBeInTheDocument();
    expect(screen.getByText(/How the gate works:/)).toBeInTheDocument();
    expect(screen.getAllByText(/no LLM call/).length).toBeGreaterThan(0);
    // Selecting a language reveals the inline source editor.
    fireEvent.change(screen.getByLabelText("Gate script language"), { target: { value: "python" } });
    expect(screen.getByLabelText("Gate script handler source")).toBeInTheDocument();
  });

  it("blocks create on a partial gate script with the field named", async () => {
    mockList.mockResolvedValue([]);
    renderPage();
    await waitFor(() => expect(screen.getByLabelText("New trigger")).toBeInTheDocument());
    fireEvent.click(screen.getByLabelText("New trigger"));
    fireEvent.change(screen.getByLabelText("Gate script language"), { target: { value: "python" } });
    // Language chosen, source empty → live validation names the missing half.
    expect(screen.getByRole("alert")).toHaveTextContent(/handler source/);
    expect(screen.getByText("Create")).toBeDisabled();
  });

  it("sends script {language, handler} in the create payload", async () => {
    mockList.mockResolvedValue([]);
    mockCreate.mockResolvedValue({ trigger: CRON_TRIGGER });
    renderPage();
    await waitFor(() => expect(screen.getByLabelText("New trigger")).toBeInTheDocument());
    fireEvent.click(screen.getByLabelText("New trigger"));
    fireEvent.change(screen.getByPlaceholderText("Trigger name"), { target: { value: "gated" } });
    // Wait for the workspace options to load, then pick ws-1.
    await waitFor(() => {
      expect(screen.getByRole("option", { name: /alpha-workspace/ })).toBeInTheDocument();
    });
    fireEvent.change(screen.getByLabelText("Workspace"), { target: { value: "ws-1" } });
    fireEvent.change(screen.getByLabelText("Gate script language"), { target: { value: "python" } });
    fireEvent.change(screen.getByLabelText("Gate script handler source"), {
      target: { value: 'def handler(input):\n    return {"proceed": True, "vars": {}}\n' },
    });
    const createButton = screen.getByText("Create");
    // Script-only create is legal (gate + side effects, no LLM leg) —
    // name + workspace + valid gate script is submittable.
    expect(createButton).toBeEnabled();
    fireEvent.change(screen.getByPlaceholderText(/Previous result:/), { target: { value: "Report {{count}}" } });
    fireEvent.click(createButton);
    await waitFor(() => {
      expect(mockCreate).toHaveBeenCalledWith(expect.objectContaining({
        name: "gated",
        workspaceId: "ws-1",
        prompt: "Report {{count}}",
        script: { language: "python", handler: 'def handler(input):\n    return {"proceed": True, "vars": {}}\n' },
      }));
    });
  });

  it("shows trigger detail when selected", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER, WEBHOOK_TRIGGER]);
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Circuit Breaker")).toBeInTheDocument();
      expect(screen.getAllByText("nightly-cron").length).toBeGreaterThan(0);
    });
  });

  it("toggles trigger enabled state", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Enabled")).toBeInTheDocument();
    });
    fireEvent.click(screen.getByText("Enabled"));
    await waitFor(() => {
      expect(mockUpdate).toHaveBeenCalledWith("trig-1", { enabled: false });
    });
  });

  it("shows Target Workspace (not Target Workflow) for routine triggers", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
      expect(screen.queryByText("Target Workflow")).not.toBeInTheDocument();
    });
  });

  it("shows Target Workflow for workflow triggers", async () => {
    mockList.mockResolvedValue([WORKFLOW_TRIGGER]);
    renderPage("/triggers/trig-3");
    await waitFor(() => {
      expect(screen.getByText("Target Workflow")).toBeInTheDocument();
      expect(screen.queryByText("Target Workspace")).not.toBeInTheDocument();
    });
  });

  it("shows prompt pre-filled from trigger data for routine triggers", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Run nightly backup")).toBeInTheDocument();
    });
  });

  it("shows workspace name in target section for routine triggers", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("alpha-workspace")).toBeInTheDocument();
    });
  });

  it("sends routine fields when saving target for routine trigger", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons = screen.getAllByText("Edit");
    fireEvent.click(editButtons[editButtons.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => {
      expect(mockUpdate).toHaveBeenCalledWith("trig-1", expect.objectContaining({
        workspaceId: "ws-1",
        prompt: "Run nightly backup",
        memoryMode: "none",
        captureMode: "errors_only",
        preserveSession: "never",
      }));
    });
  });

  it("shows memory/capture/session settings for routine triggers", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText(/Memory:/)).toBeInTheDocument();
      expect(screen.getByText(/Capture:/)).toBeInTheDocument();
      expect(screen.getByText(/Session:/)).toBeInTheDocument();
    });
  });

  it("sends agent + script fields including parsed env when saving", async () => {
    mockList.mockResolvedValue([ROUTINE_WITH_SCRIPT]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-4");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons2 = screen.getAllByText("Edit");
    fireEvent.click(editButtons2[editButtons2.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => {
      expect(mockUpdate).toHaveBeenCalledWith("trig-4", expect.objectContaining({
        workspaceId: "ws-1",
        prompt: "Process data",
        agent: "custom-agent",
        scriptPath: "/scripts/fetch.sh",
        scriptArgs: ["--flag", "value"],
        scriptEnv: { FOO: "bar", BAZ: "qux" },
        memoryMode: "last_result",
        captureMode: "full",
        preserveSession: "always",
      }));
    });
  });

  // #1812: a gated trigger's detail shows the script; saving the target
  // sends the script through unchanged; clearing it PATCHES script:null.
  it("shows and edits a gate script on an existing trigger", async () => {
    mockList.mockResolvedValue([GATED_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-5");
    await waitFor(() => {
      expect(screen.getByText("Gate script (python)")).toBeInTheDocument();
      expect(screen.getByText(/proceed=false skips the model/)).toBeInTheDocument();
    });
    const editButtons3 = screen.getAllByText("Edit");
    fireEvent.click(editButtons3[editButtons3.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    // The editor prefills language + source from the stored script.
    const langSelect = screen.getByLabelText("Gate script language") as HTMLSelectElement;
    expect(langSelect.value).toBe("python");
    expect(screen.getByLabelText("Gate script handler source")).toHaveValue(GATED_TRIGGER.script!.handler);
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => {
      expect(mockUpdate).toHaveBeenCalledWith("trig-5", expect.objectContaining({
        script: { language: "python", handler: GATED_TRIGGER.script!.handler },
      }));
    });
  });

  it("clearing the gate script patches script null", async () => {
    mockList.mockResolvedValue([GATED_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-5");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons4 = screen.getAllByText("Edit");
    fireEvent.click(editButtons4[editButtons4.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    fireEvent.change(screen.getByLabelText("Gate script language"), { target: { value: "none" } });
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => {
      expect(mockUpdate).toHaveBeenCalledWith("trig-5", expect.objectContaining({ script: null }));
    });
  });

  // r2 review Finding 3: a partial gate edit must block the target save
  // — emptying the handler while keeping the language can never submit
  // (and in particular must not degrade into script:null erasure).
  it("a partial gate edit blocks Save and never submits script null", async () => {
    mockList.mockResolvedValue([GATED_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-5");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons5 = screen.getAllByText("Edit");
    fireEvent.click(editButtons5[editButtons5.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    // Empty the handler source; language stays python → partial.
    fireEvent.change(screen.getByLabelText("Gate script handler source"), { target: { value: "" } });
    expect(screen.getByRole("alert")).toHaveTextContent(/handler source/);
    const saveButtons = screen.getAllByText("Save");
    const targetSave = saveButtons[saveButtons.length - 1]!;
    expect(targetSave).toBeDisabled();
    // Even a programmatic click must not clear the stored script.
    fireEvent.click(targetSave);
    await new Promise((r) => setTimeout(r, 50));
    expect(mockUpdate).not.toHaveBeenCalled();
  });

  // r2 review minor trap: deselecting the language drops the stale
  // source, so the form is cleanly script-less (not hidden-partial).
  it("deselecting the gate language clears the stale source", async () => {
    mockList.mockResolvedValue([GATED_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-5");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons6 = screen.getAllByText("Edit");
    fireEvent.click(editButtons6[editButtons6.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Save")).toBeInTheDocument();
    });
    fireEvent.change(screen.getByLabelText("Gate script language"), { target: { value: "none" } });
    // Language none + source auto-cleared → no alert, Save enabled.
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    const saveButtons2 = screen.getAllByText("Save");
    expect(saveButtons2[saveButtons2.length - 1]!).toBeEnabled();
  });

  it("discards edits when cancel clicked without calling onUpdate", async () => {
    mockList.mockResolvedValue([CRON_TRIGGER]);
    mockUpdate.mockResolvedValue({});
    renderPage("/triggers/trig-1");
    await waitFor(() => {
      expect(screen.getByText("Target Workspace")).toBeInTheDocument();
    });
    const editButtons3 = screen.getAllByText("Edit");
    fireEvent.click(editButtons3[editButtons3.length - 1]!);
    await waitFor(() => {
      expect(screen.getByText("Cancel")).toBeInTheDocument();
    });
    const updateCountBefore = mockUpdate.mock.calls.length;
    fireEvent.click(screen.getByText("Cancel"));
    await waitFor(() => {
      expect(screen.getAllByText("Edit").length).toBeGreaterThan(0);
    });
    expect(mockUpdate.mock.calls.length).toBe(updateCountBefore);
  });
});

// ─── ConfirmDialog (#814) ────────────────────────────────────────────────────

describe("TriggersPage — ConfirmDialog delete (#814)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockWorkspacesList.mockResolvedValue(WORKSPACES);
    mockList.mockResolvedValue([CRON_TRIGGER]);
    mockDelete.mockResolvedValue(undefined);
  });

  it("opens the confirm dialog and deletes the trigger on confirm", async () => {
    renderPage("/triggers/trig-1");
    await waitFor(() => expect(screen.getByText("Circuit Breaker")).toBeInTheDocument());

    // Trigger editor's Delete button opens the confirm dialog.
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    // ConfirmDialog opens — title visible, and a second "Delete" button (the
    // dialog's confirm) is now present. The last matching button is the dialog's.
    await waitFor(() => expect(screen.getByText("Delete trigger?")).toBeInTheDocument());
    const dialogConfirm = screen.getAllByRole("button", { name: "Delete" }).pop()!;
    fireEvent.click(dialogConfirm);

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("trig-1"));
  });

  it("does not delete when the dialog is cancelled", async () => {
    renderPage("/triggers/trig-1");
    await waitFor(() => expect(screen.getByText("Circuit Breaker")).toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    const cancelBtn = await screen.findByRole("button", { name: "Cancel" });
    fireEvent.click(cancelBtn);

    expect(mockDelete).not.toHaveBeenCalled();
  });
});

// ─── ConfirmDialog — webhook secret rotate (#814) ─────────────────────────────

describe("TriggersPage — ConfirmDialog webhook rotate (#814)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockWorkspacesList.mockResolvedValue(WORKSPACES);
    mockList.mockResolvedValue([WEBHOOK_TRIGGER]);
    mockRotateSecret.mockResolvedValue({ webhookSecret: "new-secret-abc" });
  });

  it("rotates the webhook secret on confirm (#814)", async () => {
    renderPage("/triggers/trig-2");
    await waitFor(() => expect(screen.getByRole("button", { name: "Rotate secret" })).toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Rotate secret" }));

    // ConfirmDialog opens — click "Rotate"
    await waitFor(() => expect(screen.getByText("Rotate webhook secret?")).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "Rotate" }));

    await waitFor(() => expect(mockRotateSecret).toHaveBeenCalledWith("trig-2"));
  });

  it("does not rotate when the dialog is cancelled (#814)", async () => {
    renderPage("/triggers/trig-2");
    await waitFor(() => expect(screen.getByRole("button", { name: "Rotate secret" })).toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Rotate secret" }));
    const cancelBtn = await screen.findByRole("button", { name: "Cancel" });
    fireEvent.click(cancelBtn);

    expect(mockRotateSecret).not.toHaveBeenCalled();
  });
});
