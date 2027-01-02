import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    getResources: vi.fn(),
    updateResources: vi.fn(),
    growStorage: vi.fn(),
  },
}));

import { workspacesApi } from "../../api/workspaces";
import { WorkspaceResourcesSection } from "./WorkspaceResourcesSection";

const base = {
  resources: { cpu: "500m", cpuLimit: "4.0", memory: "2Gi", memoryLimit: "16Gi" },
  defaults: { cpu: "500m", cpuLimit: "4.0", memory: "2Gi", memoryLimit: "16Gi" },
  custom: false,
  maxCPUMillicores: 16000,
  maxMemoryMi: 65536,
  appliesOnRestart: true,
  storageSize: "",
  maxStorageGi: 0,
};

const getRes = vi.mocked(workspacesApi.getResources);
const update = vi.mocked(workspacesApi.updateResources);
const grow = vi.mocked(workspacesApi.growStorage);

describe("WorkspaceResourcesSection — online disk grow", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    getRes.mockResolvedValue({ ...structuredClone(base), storageSize: "30Gi", maxStorageGi: 100 });
  });

  it("shows the disk size and its cap; Grow is disabled until the size changes", async () => {
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    expect(await screen.findByLabelText("Disk size")).toHaveValue("30Gi");
    expect(screen.getByText(/Grows online — no restart. Grow-only, up to 100Gi/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Grow disk" })).toBeDisabled();
  });

  it("grows (normalized) via PATCH /workspaces/:id and confirms", async () => {
    grow.mockResolvedValue({ storageSize: "60Gi", previousStorageSize: "30Gi", maxStorageGi: 100, online: true });
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Disk size"), { target: { value: "60gi" } });
    fireEvent.click(screen.getByRole("button", { name: "Grow disk" }));
    await waitFor(() => expect(grow).toHaveBeenCalledWith("ws-1", "60Gi"));
    expect(await screen.findByTestId("workspace-storage-grown")).toBeInTheDocument();
    expect(screen.getByLabelText("Disk size")).toHaveValue("60Gi");
    expect(update).not.toHaveBeenCalled();
  });

  it("blocks a shrink and an over-cap size client-side", async () => {
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    const input = await screen.findByLabelText("Disk size");
    fireEvent.change(input, { target: { value: "20Gi" } });
    expect(screen.getByRole("alert")).toHaveTextContent("cannot shrink below the current 30Gi");
    expect(screen.getByRole("button", { name: "Grow disk" })).toBeDisabled();
    fireEvent.change(input, { target: { value: "150Gi" } });
    expect(screen.getByRole("alert")).toHaveTextContent("exceeds the maximum 100Gi");
    expect(screen.getByRole("button", { name: "Grow disk" })).toBeDisabled();
    expect(grow).not.toHaveBeenCalled();
  });

  it("surfaces a server refusal", async () => {
    grow.mockRejectedValue(new Error("storage_exceeds_cap: storage size 90Gi exceeds the namespace LimitRange"));
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Disk size"), { target: { value: "90Gi" } });
    fireEvent.click(screen.getByRole("button", { name: "Grow disk" }));
    expect(await screen.findByTestId("workspace-storage-error")).toHaveTextContent("exceeds the namespace LimitRange");
  });
});

describe("WorkspaceResourcesSection (per-workspace resize)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    getRes.mockResolvedValue(structuredClone(base));
  });

  it("shows the current values, the ratio, the caps, and that it applies on next restart", async () => {
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    expect(await screen.findByLabelText("Maximum memory")).toHaveValue("16Gi");
    expect(screen.getByLabelText("Guaranteed memory")).toHaveValue("2Gi");
    expect(screen.getByLabelText("Guaranteed CPU")).toHaveValue("500m");
    expect(screen.getByLabelText("Maximum CPU")).toHaveValue("4.0");
    expect(screen.getByText(/Changes apply on the next restart/)).toBeInTheDocument();
    expect(screen.getByTestId("workspace-resources-ratio")).toHaveTextContent("memory 8×, CPU 8×");
    expect(screen.getByTestId("workspace-resources-ratio")).toHaveTextContent("Cluster maximum: 64Gi memory, 16 CPU");
    expect(screen.getByRole("button", { name: "Apply on next restart" })).toBeDisabled();
    expect(getRes).toHaveBeenCalledWith("ws-1");
  });

  it("sends only the changed fields (normalized) and confirms it applies on next restart", async () => {
    update.mockResolvedValue({ ...structuredClone(base), custom: true, resources: { ...base.resources, memoryLimit: "32Gi" } });
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Maximum memory"), { target: { value: "32gi" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply on next restart" }));
    await waitFor(() => expect(update).toHaveBeenCalledWith("ws-1", { memoryLimit: "32Gi" }));
    expect(await screen.findByTestId("workspace-resources-saved")).toHaveTextContent("applies on the next restart");
    expect(screen.getByText(/Custom for this workspace/)).toBeInTheDocument();
  });

  it("blocks a maximum above the cluster cap client-side", async () => {
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Maximum memory"), { target: { value: "128Gi" } });
    expect(screen.getByRole("alert")).toHaveTextContent("cluster maximum 65536Mi");
    expect(screen.getByRole("button", { name: "Apply on next restart" })).toBeDisabled();
    expect(update).not.toHaveBeenCalled();
  });

  it("blocks a maximum below the guarantee client-side", async () => {
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Guaranteed memory"), { target: { value: "32Gi" } });
    expect(screen.getByRole("alert")).toHaveTextContent("Maximum memory must be at least the guaranteed memory");
    expect(screen.getByLabelText("Maximum memory")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("button", { name: "Apply on next restart" })).toBeDisabled();
  });

  it("surfaces a server 4xx without losing the edit", async () => {
    update.mockRejectedValue(new Error("validation_error: invalid workspace resources: maximum CPU 8.0 (8000m) exceeds the cluster maximum 4000m"));
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.change(await screen.findByLabelText("Maximum CPU"), { target: { value: "8.0" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply on next restart" }));
    expect(await screen.findByTestId("workspace-resources-error")).toHaveTextContent("exceeds the cluster maximum 4000m");
    expect(screen.getByLabelText("Maximum CPU")).toHaveValue("8.0");
  });

  it("offers reset to defaults only for custom workspaces", async () => {
    getRes.mockResolvedValue({ ...structuredClone(base), custom: true, resources: { ...base.resources, memory: "8Gi", memoryLimit: "32Gi" } });
    update.mockResolvedValue(structuredClone(base));
    render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    fireEvent.click(await screen.findByRole("button", { name: "Reset to defaults" }));
    await waitFor(() => expect(update).toHaveBeenCalledWith("ws-1", { resetToDefaults: true }));
    await waitFor(() => expect(screen.getByLabelText("Maximum memory")).toHaveValue("16Gi"));
    expect(screen.queryByRole("button", { name: "Reset to defaults" })).not.toBeInTheDocument();
  });

  it("renders nothing when the resources endpoint fails or is closed", async () => {
    getRes.mockRejectedValue(new Error("403"));
    const { container } = render(<WorkspaceResourcesSection workspaceId="ws-1" open />);
    await waitFor(() => expect(getRes).toHaveBeenCalled());
    expect(container).toBeEmptyDOMElement();
    getRes.mockClear();
    render(<WorkspaceResourcesSection workspaceId="ws-1" open={false} />);
    expect(getRes).not.toHaveBeenCalled();
  });
});
