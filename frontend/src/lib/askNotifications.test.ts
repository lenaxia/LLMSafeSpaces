// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// #2152 (the ask-notification outbox): the browser Notification API
// surface pins. The AC: a connected tab shows a native notification
// even when the tab is backgrounded (the Notification API is exactly
// the backgrounded-tab leg); duplicate emissions produce ONE
// notification (dedup by ask id); the ack POSTs once per ask (the
// delivery ledger's browser-channel confirm); unsupported/denied
// permission degrades to ack-only (the pill still rendered).

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mockPost = vi.fn((..._args: unknown[]) => Promise.resolve({}));

vi.mock("../api/client", () => ({
  api: {
    post: (...args: unknown[]) => mockPost(...args),
  },
}));

import {
  ackAskNotification,
  askNotificationBody,
  askNotificationPermission,
  askNotificationSupported,
  notifyAskOnce,
  requestAskNotificationPermission,
  resetAskNotificationTracking,
} from "./askNotifications";
import type { InputRequest } from "../api/types";

// notificationCtor is the captured Notification constructor calls.
let notificationCalls: Array<{ title: string; options?: NotificationOptions }>;

class FakeNotification {
  static permission: "default" | "granted" | "denied" = "default";
  static requestPermission?: () => Promise<"default" | "granted" | "denied">;
  constructor(title: string, options?: NotificationOptions) {
    notificationCalls.push({ title, options });
  }
}

function installNotification(permission: "default" | "granted" | "denied") {
  notificationCalls = [];
  FakeNotification.permission = permission;
  FakeNotification.requestPermission = undefined;
  (window as unknown as Record<string, unknown>).Notification = FakeNotification;
}

function uninstallNotification() {
  delete (window as unknown as Record<string, unknown>).Notification;
}

const questionData: InputRequest = {
  id: "que_1",
  kind: "question",
  question: "Deploy the widget?",
  header: "Deploy",
  options: [{ label: "Yes", description: "" }, { label: "No", description: "" }],
};

const permissionData: InputRequest = {
  id: "per_1",
  kind: "permission",
  permission: "bash",
  patterns: ["rm -rf *"],
};

beforeEach(() => {
  mockPost.mockClear();
  resetAskNotificationTracking();
});

afterEach(() => {
  uninstallNotification();
});

describe("askNotifications (the #2152 browser Notification surface)", () => {
  it("shows a native notification for an ask when permission is granted", () => {
    installNotification("granted");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(notificationCalls).toHaveLength(1);
    expect(notificationCalls[0]?.title).toBe("Deploy");
    expect(notificationCalls[0]?.options?.body).toContain("Deploy the widget?");
    expect(notificationCalls[0]?.options?.body).toContain("Yes / No");
    expect(notificationCalls[0]?.options?.tag).toBe("ask-que_1");
  });

  it("renders the permission vocabulary for permission asks", () => {
    installNotification("granted");
    notifyAskOnce("ws-1", "per_1", "agent.permission", permissionData);
    expect(notificationCalls).toHaveLength(1);
    expect(notificationCalls[0]?.title).toBe("bash: rm -rf *");
  });

  it("duplicate emissions produce exactly one notification (dedup by ask id)", () => {
    installNotification("granted");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    // The whileAway re-present / snapshot re-present class: the same
    // ask id arriving again.
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(notificationCalls).toHaveLength(1);
  });

  it("acks the browser channel once per ask (the delivery ledger's confirm)", () => {
    installNotification("granted");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(mockPost).toHaveBeenCalledTimes(1);
    expect(mockPost).toHaveBeenCalledWith("/workspaces/ws-1/notifications/que_1/ack");
  });

  it("acks even when permission is denied (the pill rendered — the tab got it)", () => {
    installNotification("denied");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(notificationCalls).toHaveLength(0);
    expect(mockPost).toHaveBeenCalledTimes(1);
  });

  it("acks even when the Notification API is unsupported", () => {
    expect(askNotificationSupported()).toBe(false);
    expect(askNotificationPermission()).toBe("denied");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(mockPost).toHaveBeenCalledTimes(1);
  });

  it("does not show notifications without granted permission", () => {
    installNotification("default");
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(notificationCalls).toHaveLength(0);
    expect(mockPost).toHaveBeenCalledTimes(1);
  });

  it("degrades silently when the Notification constructor throws", () => {
    installNotification("granted");
    class ThrowingNotification {
      static permission = "granted" as const;
      constructor() {
        throw new Error("OS-level block");
      }
    }
    (window as unknown as Record<string, unknown>).Notification = ThrowingNotification;
    expect(() => notifyAskOnce("ws-1", "que_1", "agent.question", questionData)).not.toThrow();
    expect(mockPost).toHaveBeenCalledTimes(1);
  });

  it("a failed ack un-dedups so a later re-present retries it", async () => {
    installNotification("granted");
    mockPost.mockRejectedValueOnce(new Error("network"));
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    await vi.waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    // The rejection handler runs async; give it a tick.
    await new Promise((r) => setTimeout(r, 0));
    notifyAskOnce("ws-1", "que_1", "agent.question", questionData);
    expect(mockPost).toHaveBeenCalledTimes(2);
  });

  it("requestAskNotificationPermission resolves unsupported without the API", async () => {
    uninstallNotification();
    await expect(requestAskNotificationPermission()).resolves.toBe("unsupported");
  });

  it("requestAskNotificationPermission delegates to the browser prompt", async () => {
    installNotification("default");
    FakeNotification.requestPermission = vi.fn(
      () => Promise.resolve("granted" as const),
    );
    await expect(requestAskNotificationPermission()).resolves.toBe("granted");
  });

  it("standalone ack calls are deduped per ask id", () => {
    installNotification("granted");
    ackAskNotification("ws-1", "que_9");
    ackAskNotification("ws-1", "que_9");
    expect(mockPost).toHaveBeenCalledTimes(1);
  });

  it("body falls back honestly when the question is empty", () => {
    expect(askNotificationBody("agent.question", { id: "q", kind: "question" })).toContain(
      "Open the workspace to answer",
    );
    expect(askNotificationBody("agent.permission", { id: "p", kind: "permission" })).toContain(
      "permission decision",
    );
  });
});
