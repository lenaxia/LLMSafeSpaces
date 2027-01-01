import { describe, it, expect } from "vitest";
import { cpuMillis, memoryMi, packingRatio, formatRatio, validateResources, storageMi, validateStorageGrow, canGrowStorage } from "./resourceQuantity";

const caps = { maxCPUMillicores: 16000, maxMemoryMi: 65536 };

describe("resourceQuantity (twin of pkg/settings/resources.go)", () => {
  it("parses the accept-set", () => {
    expect(cpuMillis("500m")).toBe(500);
    expect(cpuMillis("4.0")).toBe(4000);
    expect(cpuMillis("0.5")).toBe(500);
    expect(cpuMillis("1.25")).toBe(1250);
    expect(memoryMi("2Gi")).toBe(2048);
    expect(memoryMi("512Mi")).toBe(512);
    expect(memoryMi("1Ki")).toBe(1);
  });
  it("rejects what the server rejects", () => {
    for (const bad of ["", "4", "0m", "abc", "-1m"]) expect(cpuMillis(bad)).toBeNull();
    for (const bad of ["", "2G", "0Gi", "1.5Gi"]) expect(memoryMi(bad)).toBeNull();
  });
  it("computes the packing ratio", () => {
    expect(packingRatio("memory", "2Gi", "16Gi")).toBe(8);
    expect(packingRatio("cpu", "500m", "4.0")).toBe(8);
    expect(packingRatio("memory", "3Gi", "4Gi")).toBeCloseTo(1.333, 2);
    expect(packingRatio("cpu", "x", "4.0")).toBeNull();
    expect(formatRatio(8)).toBe("8×");
    expect(formatRatio(1)).toBe("1× (no overcommit)");
    expect(formatRatio(4 / 3)).toBe("1.33×");
  });
  it("validates limit >= request and caps", () => {
    expect(validateResources({ cpu: "500m", cpuLimit: "4.0", memory: "2Gi", memoryLimit: "16Gi" }, caps)).toBeNull();
    expect(validateResources({ cpu: "500m", cpuLimit: "4.0", memory: "8Gi", memoryLimit: "4Gi" }, caps)?.field).toBe("memoryLimit");
    expect(validateResources({ cpu: "2.0", cpuLimit: "1.0", memory: "2Gi", memoryLimit: "16Gi" }, caps)?.field).toBe("cpuLimit");
    expect(validateResources({ cpu: "500m", cpuLimit: "4.0", memory: "2Gi", memoryLimit: "128Gi" }, caps)?.message).toMatch(/cluster maximum 65536Mi/);
    expect(validateResources({ cpu: "500m", cpuLimit: "32.0", memory: "2Gi", memoryLimit: "16Gi" }, caps)?.message).toMatch(/cluster maximum 16000m/);
    expect(validateResources({ cpu: "500m", cpuLimit: "4", memory: "2Gi", memoryLimit: "16Gi" }, caps)?.field).toBe("cpuLimit");
    expect(validateResources({ cpu: "100.0", cpuLimit: "200.0", memory: "1Gi", memoryLimit: "1024Gi" }, { maxCPUMillicores: 0, maxMemoryMi: 0 })).toBeNull();
  });
});

describe("storage grow helpers", () => {
  it("storageMi parses the Gi/Mi accept-set", () => {
    expect(storageMi("30Gi")).toBe(30720);
    expect(storageMi("512Mi")).toBe(512);
    expect(storageMi("30G")).toBeNull();
    expect(storageMi("0Gi")).toBeNull();
  });

  it("validateStorageGrow: grow ok, shrink and over-cap refused", () => {
    expect(validateStorageGrow("60Gi", "30Gi", 100)).toBeNull();
    expect(validateStorageGrow("102400Mi", "30Gi", 100)).toBeNull();
    expect(validateStorageGrow("20Gi", "30Gi", 100)).toMatch(/cannot shrink/);
    expect(validateStorageGrow("101Gi", "30Gi", 100)).toMatch(/exceeds the maximum 100Gi/);
    expect(validateStorageGrow("5000Gi", "30Gi", 0)).toBeNull();
    expect(validateStorageGrow("abc", "30Gi", 100)).toMatch(/integer with Gi or Mi/);
  });

  it("canGrowStorage: below the cap or uncapped", () => {
    expect(canGrowStorage("30Gi", 100)).toBe(true);
    expect(canGrowStorage("100Gi", 100)).toBe(false);
    expect(canGrowStorage("30Gi", 0)).toBe(true);
    expect(canGrowStorage("", 100)).toBe(false);
  });
});
