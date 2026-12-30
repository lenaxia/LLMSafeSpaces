import { useCallback, useEffect, useRef, useState } from "react";
import type { Dispatch, RefObject, SetStateAction } from "react";
import { useLocation } from "react-router-dom";
import { useIsMobile } from "./useMediaQuery";
import { useSwipeableSidebar } from "./useSwipeableSidebar";

// The mobile drawer covers 90% of the viewport width (was a fixed 256px,
// ~50-65% of a phone screen). The remaining 10% stays the tappable
// backdrop that closes the drawer. MOBILE_DRAWER_VW is the CSS truth
// (SidebarDrawer renders `width: 90vw`); sidebarWidth below is the same
// value in px for the swipe hook's translate/settle math.
export const MOBILE_DRAWER_VW = 90;

function mobileDrawerPx(): number {
  return typeof window === "undefined"
    ? 0
    : Math.round((window.innerWidth * MOBILE_DRAWER_VW) / 100);
}

export interface CollapsibleSidebarState {
  isMobile: boolean;
  open: boolean;
  setOpen: Dispatch<SetStateAction<boolean>>;
  close: () => void;
  containerRef: RefObject<HTMLDivElement | null>;
  sidebarRef: RefObject<HTMLDivElement | null>;
  overlayRef: RefObject<HTMLDivElement | null>;
  /** The mobile drawer width in px (MOBILE_DRAWER_VW of the viewport). */
  sidebarWidth: number;
}

export function useCollapsibleSidebar(): CollapsibleSidebarState {
  const isMobile = useIsMobile();
  const [sidebarWidth, setSidebarWidth] = useState(mobileDrawerPx);
  useEffect(() => {
    const onResize = () => setSidebarWidth(mobileDrawerPx());
    onResize();
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);
  const [open, setOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const sidebarRef = useRef<HTMLDivElement>(null);
  const overlayRef = useRef<HTMLDivElement>(null);
  const location = useLocation();
  const isInitialMount = useRef(true);

  useSwipeableSidebar({
    containerRef,
    sidebarRef,
    overlayRef,
    isOpen: open,
    setIsOpen: setOpen,
    enabled: isMobile,
    sidebarWidth,
  });

  useEffect(() => {
    if (isInitialMount.current) {
      isInitialMount.current = false;
      return;
    }
    setOpen(false);
  }, [location.pathname]);

  const close = useCallback(() => setOpen(false), []);

  return {
    isMobile,
    open,
    setOpen,
    close,
    containerRef,
    sidebarRef,
    overlayRef,
    sidebarWidth,
  };
}
