import { $, conversationPanes } from "./state.js";
import { callbacks } from "./callbacks.js";
import { clearActiveBlocks, closeBlockMoreMenu } from "./message-blocks.js";


  function setHeaderMenuOpen(pane, open) {
    if (open) {
      for (const other of Object.values(conversationPanes)) {
        if (other !== pane) setHeaderMenuOpen(other, false);
      }
    }
    pane.el("header-actions-menu").classList.toggle("open", open);
    pane.el("btn-header-more").setAttribute("aria-expanded", open ? "true" : "false");
  }

  function closeAllHeaderMenus() {
    for (const pane of Object.values(conversationPanes)) setHeaderMenuOpen(pane, false);
  }

  function setSidebarOpen(open) {
    if (!open) {
      callbacks.setProjectSwitcherOpen(false);
      callbacks.closeThemePicker(false);
    }
    $("sidebar").classList.toggle("open", open);
    $("sidebar-backdrop").classList.toggle("open", open);
    if (open) {
      closeAllHeaderMenus();
      closeBlockMoreMenu();
      clearActiveBlocks();
    }
  }

export { setHeaderMenuOpen, closeAllHeaderMenus, setSidebarOpen };
