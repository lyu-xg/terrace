import { state, $, conversationPanes, shared } from "./state.js";
import { cancelQuickJumpSearch } from "./navigation.js";
import { resetNewWorkspacePanel } from "./project-settings.js";
import { preview } from "./boot.js";
import { onCloseTasksModal } from "./tasks-view.js";
import { cancelCapabilities } from "./capabilities.js";
import { syncWebPushPresence } from "./push.js";


  // -------------------------------------------------------------------------
  // Modals & User Actions
  // -------------------------------------------------------------------------
  function openModal(id) {
    if (id !== "project-page" && shared.projectPageOpenPending) {
      shared.projectPageOpenSeq++;
      shared.projectPageOpenPending = false;
    }
    $(id).classList.remove("hidden");
    if (id === "project-page") syncWebPushPresence();
  }
  function closeModal(id, options = {}) {
    if (id === "modal-file-preview" && !preview.canDiscardFileDraft()) return false;
    $(id).classList.add("hidden");
    if (id === "project-page") {
      cancelCapabilities();
      shared.projectPageOpenSeq++;
      shared.projectPageOpenPending = false;
      state.projectPageOpen = false;
      syncWebPushPresence();
      const returnFocus = shared.projectPageReturnFocus;
      shared.projectPageReturnFocus = null;
      if (options.restoreFocus !== false) {
        const resolved = typeof returnFocus === "function" ? returnFocus() : returnFocus;
        const fallback = $("btn-toggle-sidebar")?.checkVisibility?.()
          ? $("btn-toggle-sidebar")
          : $("btn-project-switcher");
        const target = resolved?.isConnected && resolved.checkVisibility?.() ? resolved : fallback;
        target?.focus({ preventScroll: true });
      }
    }
    if (id === "modal-quickjump") cancelQuickJumpSearch();
    if (id === "modal-tasks") onCloseTasksModal(options);
    if (id === "modal-project") {
      resetNewWorkspacePanel();
      shared.projectModalColor = "";
    }
    if (id === "modal-image") preview.closeImage();
    if (id === "modal-library") {
      const media = $("lib-modal-media");
      if (media) {
        media.classList.add("hidden");
        media.replaceChildren();
      }
      $("lib-modal-content")?.classList.remove("hidden");
    }
    if (id === "modal-file-preview") preview.closeFile();
    if (id === "modal-open-file") preview.closePicker();
    if (id === "modal-diff") {
      shared.diffTargetThreadId = null;
      for (const pane of Object.values(conversationPanes)) {
        pane.el("btn-open-diff").classList.remove("is-active");
      }
      if (shared.diffReturnFocus?.checkVisibility?.()) shared.diffReturnFocus.focus();
      shared.diffReturnFocus = null;
    }
    if (id === "modal-compact-session") {
      const target = shared.compactModalState?.returnFocus;
      shared.compactModalState = null;
      $("compact-focus").value = "";
      if (target?.checkVisibility?.()) target.focus();
    }
    if (id === "modal-reset-session") {
      const returnFocus = shared.resetModalState?.returnFocus;
      shared.resetModalState = null;
      $("reset-session-form").dataset.threadId = "";
      if (returnFocus?.checkVisibility?.()) returnFocus.focus();
    }
    return true;
  }

export {
  openModal, closeModal,
};
