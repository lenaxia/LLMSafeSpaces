import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderBare as render } from "../../test/utils";
import { SidebarDrawer } from "./SidebarDrawer";
import type { CollapsibleSidebarState } from "../../hooks/useCollapsibleSidebar";

function overlayEl(container: HTMLElement): HTMLElement {
  // The overlay is the full-screen scrim (inset-0) — the only aria-hidden
  // div rendered alongside the drawer.
  const el = container.querySelector("div.inset-0");
  if (!el) throw new Error("overlay not rendered");
  return el as HTMLElement;
}

function setMobileMatchMedia(isMobile: boolean) {
  vi.spyOn(window, "matchMedia").mockImplementation((query) => {
    const isMinWidthQuery = query.includes("min-width");
    return {
      matches: isMinWidthQuery ? !isMobile : false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    } as unknown as MediaQueryList;
  });
}

function makeState(overrides: Partial<CollapsibleSidebarState> = {}): CollapsibleSidebarState {
  const base: CollapsibleSidebarState = {
    isMobile: true,
    open: false,
    setOpen: vi.fn(),
    close: vi.fn(),
    containerRef: { current: null },
    sidebarRef: { current: null },
    overlayRef: { current: null },
    sidebarWidth: 256,
  };
  return { ...base, ...overrides };
}

describe("SidebarDrawer", () => {
  beforeEach(() => {
    setMobileMatchMedia(true);
  });

  // ── #1629: the inset drag-handle affordance is DELETED ───────────────
  //
  // overscroll-behavior-x: none on html/body removes the browser's
  // swipe-back navigation at the CSS level, so the full edge belongs to
  // the app again (the a56430b7 EDGE_ZONE gesture, restored in
  // useSwipeableSidebar). No visual affordance is rendered for it — the
  // left edge IS the affordance, exactly like every native-feeling PWA
  // drawer; the hamburger stays the always-works, accessible path.

  it("renders no drag-handle strip (the #1626 inset affordance is deleted)", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: false })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    expect(container.querySelector("[data-sidebar-handle]")).toBeNull();
    // No orphaned strip markup either — only the overlay + the drawer.
    expect(container.childElementCount).toBe(2);
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("renders its children", () => {
    render(
      <SidebarDrawer state={makeState()}>
        <nav data-testid="nav-content">nav</nav>
      </SidebarDrawer>,
    );
    expect(screen.getByTestId("nav-content")).toBeInTheDocument();
  });

  it("does not render an overlay on desktop", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: false })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    expect(container.querySelector('[aria-hidden="true"]')).toBeNull();
  });

  it("renders an overlay on mobile", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    expect(container.querySelector('[aria-hidden="true"]')).not.toBeNull();
  });

  it("hides overlay (pointer-events-none) when closed on mobile", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: false })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const overlay = overlayEl(container);
    expect(overlay.className).toContain("opacity-0");
    expect(overlay.className).toContain("pointer-events-none");
  });

  it("shows overlay (pointer-events-auto) when open on mobile", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: true })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const overlay = overlayEl(container);
    expect(overlay.className).toContain("opacity-100");
    expect(overlay.className).toContain("pointer-events-auto");
  });

  it("clicking the overlay calls setOpen(false)", async () => {
    const user = userEvent.setup();
    const setOpen = vi.fn();
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: true, setOpen })}>
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    await user.click(overlayEl(container));
    expect(setOpen).toHaveBeenCalledWith(false);
  });

  it("translates the drawer off-screen when closed on mobile", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: false })} ariaLabel="Sections">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer).not.toBeNull();
    expect(drawer.className).toContain("-translate-x-full");
    expect(drawer.className).toContain("fixed");
  });

  it("shows the drawer on-screen when open on mobile", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: true })} ariaLabel="Sections">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer.className).toContain("translate-x-0");
  });

  it("sets the mobile drawer width to 90vw (was a fixed ~50-65% px width)", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: true })} ariaLabel="Sections">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer.style.width).toBe("90vw");
  });

  it("keeps the full-screen overlay under the 90vw drawer so the remaining 10% closes it on tap", async () => {
    const setOpen = vi.fn();
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: true, open: true, setOpen })} ariaLabel="Sections">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const overlay = overlayEl(container);
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    // Overlay spans the whole viewport (inset-0) and is interactive while
    // open; the drawer sits above it (z-40 > z-30) over only 90vw, so the
    // uncovered 10% strip hit-tests to the overlay.
    expect(overlay.className).toContain("inset-0");
    expect(overlay.className).toContain("pointer-events-auto");
    expect(overlay.className).toContain("z-30");
    expect(drawer.className).toContain("z-40");
    await userEvent.click(overlay);
    expect(setOpen).toHaveBeenCalledWith(false);
  });

  it("sets no inline width on desktop (desktop layout unchanged)", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: false })} ariaLabel="Sections" desktopClassName="relative w-48 shrink-0">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer.style.width).toBe("");
    expect(drawer.className).toBe("relative w-48 shrink-0");
  });

  it("uses relative positioning on desktop with default desktopClassName", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: false })} ariaLabel="Sections">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer.className).toContain("relative");
    expect(drawer.className).not.toContain("fixed");
  });

  it("honours a custom desktopClassName on desktop", () => {
    const { container } = render(
      <SidebarDrawer state={makeState({ isMobile: false })} ariaLabel="Sections" desktopClassName="relative w-48 shrink-0">
        <nav>nav</nav>
      </SidebarDrawer>,
    );
    const drawer = container.querySelector('[aria-label="Sections"]') as HTMLElement;
    expect(drawer.className).toContain("w-48");
    expect(drawer.className).toContain("shrink-0");
  });
});
