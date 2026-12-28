import { $, tr } from "./state.js";
import { writePreference } from "./storage.js";
import { keepReadingPosition } from "./timeline.js";
import { refreshConversationSplit } from "./panes.js";
import { applyNotesWidth } from "./notes-pane.js";
import { sidebarOverlayMq } from "./shell.js";
import { setProjectSwitcherOpen } from "./projects.js";


  // Desktop only: above 760px the left sidebar can fold away so the conversations and the notes get
  // its width. The state lives on <html data-sidebar-collapsed="1"> so the head script can set it
  // before first paint; the slide-over drawer at 760px and below never reads it.
  const SIDEBAR_COLLAPSED_PREF = "sidebar_collapsed";
  let sidebarAttentionCount = 0;

  function isSidebarCollapsed() {
    return document.documentElement?.dataset?.sidebarCollapsed === "1";
  }

  function sidebarExpandLabel() {
    const label = tr("sidebar.expandTitle");
    return sidebarAttentionCount > 0 ? `${label} · ${tr("attention.count", { n: sidebarAttentionCount })}` : label;
  }

  function syncSidebarCollapseUi() {
    const collapsed = isSidebarCollapsed();
    $("btn-collapse-sidebar")?.setAttribute("aria-expanded", String(!collapsed));
    const label = sidebarExpandLabel();
    for (const button of document.querySelectorAll(".sidebar-expand-btn")) {
      button.title = label;
      button.setAttribute("aria-label", label);
      button.setAttribute("aria-expanded", String(!collapsed));
      button.classList.toggle("has-attention", sidebarAttentionCount > 0);
    }
  }

  // The quiet dot on the expand button: projects waiting on the user while the sidebar is out of sight.
  function renderSidebarExpandAttention(needsYou) {
    const count = Math.max(0, Number(needsYou) || 0);
    if (count === sidebarAttentionCount) return;
    sidebarAttentionCount = count;
    syncSidebarCollapseUi();
  }

  function setSidebarCollapsed(collapsed, { persist = true } = {}) {
    if (collapsed === isSidebarCollapsed()) {
      syncSidebarCollapseUi();
      return;
    }
    if (collapsed) setProjectSwitcherOpen(false);
    // The conversations change width without the shell changing size, so no observer fires.
    keepReadingPosition(() => {
      if (collapsed) document.documentElement.dataset.sidebarCollapsed = "1";
      else delete document.documentElement.dataset.sidebarCollapsed;
      applyNotesWidth();
      refreshConversationSplit();
    });
    if (persist) writePreference(SIDEBAR_COLLAPSED_PREF, collapsed ? "1" : "0");
    syncSidebarCollapseUi();
  }

  // Returns false where there is no desktop sidebar to fold (the phone drawer).
  function toggleSidebarCollapsed() {
    if (sidebarOverlayMq?.matches) return false;
    const before = document.activeElement;
    const collapsing = !isSidebarCollapsed();
    setSidebarCollapsed(collapsing);
    // Focus on a control that just left the screen moves to the one that brings it back.
    if (collapsing && $("sidebar").contains(before)) {
      [...document.querySelectorAll(".sidebar-expand-btn")].find((button) => button.checkVisibility())?.focus({ preventScroll: true });
    } else if (!collapsing && before?.classList?.contains("sidebar-expand-btn")) {
      $("btn-collapse-sidebar").focus({ preventScroll: true });
    }
    return true;
  }

  function wireSidebarCollapse() {
    document.addEventListener("click", (event) => {
      if (event.target.closest?.("#btn-collapse-sidebar, .sidebar-expand-btn")) toggleSidebarCollapsed();
    });
    syncSidebarCollapseUi();
  }

export {
  isSidebarCollapsed, setSidebarCollapsed, toggleSidebarCollapsed, syncSidebarCollapseUi,
  renderSidebarExpandAttention, wireSidebarCollapse,
};
