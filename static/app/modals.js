import { state, $, conversationPanes, shared } from "./state.js";
import { callbacks } from "./callbacks.js";


  // -------------------------------------------------------------------------
  // Modals & User Actions
  // -------------------------------------------------------------------------
  function openModal(id) {
    if (id !== "project-page" && shared.projectPageOpenPending) {
      shared.projectPageOpenSeq++;
      shared.projectPageOpenPending = false;
    }
    $(id).classList.remove("hidden");
  }
  function closeModal(id, options = {}) {
    if (id === "modal-file-preview" && !callbacks.preview.canDiscardFileDraft()) return false;
    $(id).classList.add("hidden");
    if (id === "project-page") {
      shared.projectPageOpenSeq++;
      shared.projectPageOpenPending = false;
      state.projectPageOpen = false;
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
    if (id === "modal-quickjump") callbacks.cancelQuickJumpSearch();
    if (id === "modal-project") {
      callbacks.resetNewWorkspacePanel();
      shared.projectModalColor = "";
    }
    if (id === "modal-usage") callbacks.usage.close();
    if (id === "modal-image") callbacks.preview.closeImage();
    if (id === "modal-library") {
      const media = $("lib-modal-media");
      if (media) {
        media.classList.add("hidden");
        media.replaceChildren();
      }
      $("lib-modal-content")?.classList.remove("hidden");
    }
    if (id === "modal-file-preview") callbacks.preview.closeFile();
    if (id === "modal-open-file") callbacks.preview.closePicker();
    if (id === "modal-diff") {
      shared.diffTargetThreadId = null;
      for (const pane of Object.values(conversationPanes)) {
        pane.el("btn-open-diff").classList.remove("is-active");
      }
      if (shared.diffReturnFocus?.checkVisibility?.()) shared.diffReturnFocus.focus();
      shared.diffReturnFocus = null;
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
