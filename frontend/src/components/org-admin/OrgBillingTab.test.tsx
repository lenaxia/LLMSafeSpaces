// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// OrgBillingTab had no tests (coverage audit S11 / gap 10). It renders the
// org's plan and subscription from the org-admin outlet context and opens
// the Stripe customer portal. The failure state that matters is the portal
// session failing to load (no billing account, Stripe down): the user must
// see why, and be able to try again.

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { MemoryRouter, Outlet, Route, Routes } from "react-router-dom";
import { OrgBillingTab } from "./OrgBillingTab";
import { ApiClientError } from "../../api/client";
import type { OrgResponse } from "../../api/orgs";

const portalMock = vi.hoisted(() => vi.fn());
vi.mock("../../api/orgs", () => ({ orgsApi: { portal: portalMock } }));

function org(over: Partial<OrgResponse> = {}): OrgResponse {
  return {
    id: "org-1",
    name: "Acme",
    slug: "acme",
    createdBy: "u1",
    createdAt: "2026-12-01T00:00:00Z",
    updatedAt: "2026-12-01T00:00:00Z",
    status: "active",
    planId: "team",
    subscriptionStatus: "active",
    memberCount: 4,
    ...over,
  } as OrgResponse;
}

function renderTab(o: OrgResponse) {
  return render(
    <MemoryRouter initialEntries={["/orgs/acme/billing"]}>
      <Routes>
        <Route path="/orgs/:slug" element={<Outlet context={{ org: o, isAdmin: true }} />}>
          <Route path="billing" element={<OrgBillingTab />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );
}

let hrefSetter: ReturnType<typeof vi.fn>;
let originalLocation: PropertyDescriptor | undefined;

beforeEach(() => {
  portalMock.mockReset();
  hrefSetter = vi.fn();
  originalLocation = Object.getOwnPropertyDescriptor(window, "location");
  Object.defineProperty(window, "location", { value: {}, writable: true, configurable: true });
  Object.defineProperty(window.location, "href", {
    get: () => "https://localhost/orgs/acme/billing",
    set: hrefSetter,
    configurable: true,
  });
});

afterEach(() => {
  if (originalLocation) Object.defineProperty(window, "location", originalLocation);
});

describe("OrgBillingTab", () => {
  it("renders the plan, subscription status and member count", () => {
    renderTab(org());
    expect(screen.getByText("team")).toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.getByText("4")).toBeInTheDocument();
  });

  it.each([
    ["trialing", "Trial"],
    ["past_due", "Past Due"],
    ["canceled", "canceled"],
    ["unpaid", "unpaid"],
    ["", "Inactive"],
  ])("labels subscription status %j as %s", (status, label) => {
    renderTab(org({ subscriptionStatus: status as OrgResponse["subscriptionStatus"] }));
    expect(screen.getByText(label)).toBeInTheDocument();
  });

  it("redirects to the Stripe portal session URL", async () => {
    portalMock.mockResolvedValue({ url: "https://billing.stripe.com/session/abc" });
    renderTab(org());
    await userEvent.click(screen.getByRole("button", { name: "Manage in Stripe" }));
    await waitFor(() => expect(hrefSetter).toHaveBeenCalledWith("https://billing.stripe.com/session/abc"));
    expect(portalMock).toHaveBeenCalledWith("org-1");
  });

  it("shows the portal load failure and lets the user retry", async () => {
    portalMock.mockRejectedValueOnce(new ApiClientError(409, { error: "no billing account for this organization" }));
    renderTab(org());
    const button = screen.getByRole("button", { name: "Manage in Stripe" });
    await userEvent.click(button);

    expect(await screen.findByText("no billing account for this organization")).toBeInTheDocument();
    expect(hrefSetter).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Manage in Stripe" })).toBeEnabled();

    portalMock.mockResolvedValueOnce({ url: "https://billing.stripe.com/session/retry" });
    await userEvent.click(screen.getByRole("button", { name: "Manage in Stripe" }));
    await waitFor(() => expect(hrefSetter).toHaveBeenCalledWith("https://billing.stripe.com/session/retry"));
    expect(screen.queryByText("no billing account for this organization")).not.toBeInTheDocument();
  });

  it("falls back to a generic message for a non-Error rejection", async () => {
    portalMock.mockRejectedValueOnce("network down");
    renderTab(org());
    await userEvent.click(screen.getByRole("button", { name: "Manage in Stripe" }));
    expect(await screen.findByText("Failed to open billing portal")).toBeInTheDocument();
  });

  it("disables the button while the portal session is loading", async () => {
    let resolve!: (v: { url: string }) => void;
    portalMock.mockReturnValue(new Promise((r) => { resolve = r; }));
    renderTab(org());
    await userEvent.click(screen.getByRole("button", { name: "Manage in Stripe" }));
    expect(await screen.findByRole("button", { name: "Opening…" })).toBeDisabled();
    resolve({ url: "https://billing.stripe.com/session/x" });
    await waitFor(() => expect(hrefSetter).toHaveBeenCalled());
  });
});
