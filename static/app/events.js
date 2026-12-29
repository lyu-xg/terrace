import { chatListCloseMenu } from "./chat-sidebar.js";
import { chatModeWire, chatModeFocusSearch, chatModeShortcutNewChat, chatModeVerifyLiveness } from "./chat-mode.js";
import { openTerraceSettings, wireTerraceSettings } from "./terrace-settings.js";
import { wireCompare } from "./compare.js";
import { wireBridges } from "./bridges.js";
import {
  state, $, i18n, tr, WS_DEFAULT_RETRY_BASE_MS, wsTiming, desktopConversations, conversationPanes,
  focusedPane, hasSplitView, isPaneVisible, diffReviewDrafts, shared,
} from "./state.js";
import { wireConversationPanes, setWorkerMaximized, setWorkerThreadsOpen } from "./panes.js";
import { isThreadRunning, isResolvableDone } from "./thread-status.js";
import { toast } from "./markdown.js";
import { wireStandalonePwaDownloads } from "./downloads.js";
import { readPreference, writePreference, flushBootSnapshotSave } from "./storage.js";
import { apiJson } from "./format.js";
import { populateModelSelect, populateEffortSelect } from "./runtime-select.js";
import {
  wireProjectColorPicker, handleProjectPageApprovalModeChange, applyApprovalModeToAllProjects,
  handleProjectPageCoordRunningModeChange, toggleAttentionNotifications, setProjectSwitcherOpen,
  bindProjectSwitcher, switchPinnedProject,
} from "./projects.js";
import {
  reviewReason, renderChangesBranchReview, activateBranchAction, wireBranchReview,
} from "./branch-review.js";
import { revealOpenSidebarThread, openCrossProjectThread, getActiveThread } from "./sidebar-threads.js";
import { clearActiveBlocks, blockMoreMenuState, closeBlockMoreMenu } from "./message-blocks.js";
import { closeSelectionToolbar, wireMessageSelection } from "./message-selection.js";
import {
  displayedDiff, getDiffThread, syncDiffScopeUI, setProjectPageTab, refreshProjectChannels, renderDiffReview,
  editReviewNote, sendDiffReview, refreshDiff,
} from "./project-page.js";
import { refreshMemory, refreshLibrary, loadProject } from "./data.js";
import {
  renderQuickJumpList, renderQuickJumpSearch, openQuickJump, closeWorkerConversation, selectThread,
  dismissResolvedThread, hydratePane,
} from "./navigation.js";
import { refreshWsSnapshot, forceReconnectWs, verifyWsLiveness } from "./ws.js";
import { closeModal } from "./modals.js";
import {
  resetNewWorkspacePanel, toggleNewWorkspacePanel,
  createWorkspace, openProjectModal, wireDiskPanel, wireHousekeeping, refreshProjectPageApprovalRules, createProjectPageCustomApprovalRule,
  setProjectPageRepoEditor, changeProjectPageRepo, saveProjectPageSettings, deleteProjectById,
  submitProjectForm, applyRuntimeToAllProjects,
} from "./project-settings.js";
import {
  compactSession, openNewThreadModal, updateThreadRepoMode, updateThreadRuntime, updateRemoteModels, openThreadTitleForm, submitThreadTitle, resolveOrReopenThread,
} from "./thread-modals.js";
import { getComposerInputValue, focusComposerInput } from "./composer-input.js";
import { setComposerDraft } from "./composer.js";
import { isGroupedEffortModel, findCatalogModel, closeRuntimePicker } from "./runtime-picker.js";
import { closeWorkerGitMenu, scheduleWorkerDiffStat } from "./git-bar.js";
import { uploadFiles } from "./send.js";
import {
  applyLanguage, sidebarOverlayMq, closeAllHeaderMenus, setSidebarOpen, wireSwipeNavigation,
} from "./shell.js";
import { wireThemeSystemListener } from "./theme.js";
import { toggleSidebarCollapsed, wireSidebarCollapse } from "./sidebar-collapse.js";
import { bootLoadInFlight, channelPlan, usage, preview } from "./boot.js";
import { wireNotesEvents, toggleNoteList } from "./notes.js";
import { toggleNotesPane, isNotesPaneShown } from "./notes-pane.js";
import { wireWebPush } from "./push.js";
import { isTasksViewOpen, toggleTasksView, wireTasksViewEvents } from "./tasks-view.js";


  function bindProjectRuntimeSelects(prefix) {
    for (const role of ["coord", "worker"]) {
      const drvEl = $(`${prefix}-${role}-driver`);
      const modEl = $(`${prefix}-${role}-model`);
      const effEl = $(`${prefix}-${role}-effort`);
      drvEl.addEventListener("change", (e) => {
        populateModelSelect(modEl, e.target.value, "", { resolveVariant: true });
        populateEffortSelect(effEl, e.target.value, effEl.disabled ? "" : effEl.value, modEl.value, { disableWhenEmpty: true });
      });
      modEl.addEventListener("change", () => {
        populateEffortSelect(effEl, drvEl.value, effEl.disabled ? "" : effEl.value, modEl.value, { disableWhenEmpty: true });
      });
    }
  }

  function wireLanguageEvents() {
    $("btn-lang").addEventListener("click", () => {
      const next = i18n && i18n.getLang() === "zh" ? "en" : "zh";
      applyLanguage(next);
    });
  }

  function wireSidebarEvents() {
    if (sidebarOverlayMq) {
      const onSidebarMq = (e) => {
        if (!e.matches) {
          setSidebarOpen(false);
          closeAllHeaderMenus();
        }
      };
      if (sidebarOverlayMq.addEventListener) sidebarOverlayMq.addEventListener("change", onSidebarMq);
      else if (sidebarOverlayMq.addListener) sidebarOverlayMq.addListener(onSidebarMq);
    }

    wireSidebarCollapse();
    $("btn-close-sidebar").addEventListener("click", () => setSidebarOpen(false));
    $("sidebar-backdrop").addEventListener("click", () => setSidebarOpen(false));
    $("btn-sidebar-search").addEventListener("click", () => {
      setSidebarOpen(false);
      openQuickJump();
    });
    wireSwipeNavigation();
    const resolvedSection = $("resolved-section");
    resolvedSection.open = ["1", "true"].includes(readPreference("resolved_open"));
    resolvedSection.addEventListener("toggle", () => {
      writePreference("resolved_open", resolvedSection.open ? "1" : "0");
      if (resolvedSection.open && conversationPanes.worker?.activeThreadId) {
        revealOpenSidebarThread(conversationPanes.worker.activeThreadId);
      }
    });
    const recentsSection = $("recents-section");
    recentsSection.open = ["1", "true"].includes(readPreference("recents_open"));
    recentsSection.addEventListener("toggle", () => {
      writePreference("recents_open", recentsSection.open ? "1" : "0");
    });
    $("recents-list").addEventListener("click", (event) => {
      const item = event.target.closest(".recent-thread-item[data-project-id][data-thread-id]");
      if (!item) return;
      void openCrossProjectThread(item.dataset.projectId, item.dataset.threadId)
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
  }

  function wireThreadLifecycleEvents() {
    $("resolve-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const thread = state.threads.find((item) => item.id === event.currentTarget.dataset.threadId);
      const button = event.currentTarget.querySelector('[type="submit"]');
      if (!thread || button.disabled) return;
      button.disabled = true;
      try {
        await resolveOrReopenThread(thread, $("resolve-cleanup").checked);
      } finally {
        button.disabled = false;
      }
    });
    $("compact-session-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const modal = shared.compactModalState;
      const button = event.currentTarget.querySelector('[type="submit"]');
      if (!modal || button.disabled) return;
      button.disabled = true;
      try {
        const thread = state.threads.find(t => t.id === modal.threadId);
        if (await compactSession(thread, $("compact-focus").value) && shared.compactModalState === modal) closeModal("modal-compact-session");
      } finally {
        button.disabled = false;
      }
    });
    $("reset-session-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const threadId = shared.resetModalState?.threadId || event.currentTarget.dataset.threadId;
      const button = $("btn-reset-session-confirm");
      if (!threadId || button.disabled) return;
      button.disabled = true;
      try {
        await apiJson(`/api/threads/${threadId}/reset`, { method: "POST" });
        closeModal("modal-reset-session");
        toast(tr("composer.resetToast"));
      } catch (err) {
        toast(tr("error.failed", { msg: err.message }));
      } finally {
        button.disabled = false;
      }
    });
    $("btn-resolve-done").addEventListener("click", async () => {
      const projectId = state.activeProjectId;
      if (!projectId || !state.threads.some(isResolvableDone)) return;
      const navigation = state.projectLoadSeq;
      const workerId = conversationPanes.worker.activeThreadId;
      try {
        const { threads } = await apiJson(`/api/projects/${projectId}/resolve-done`, { method: "POST" });
        if (threads.length) toast(tr("thread.resolvedManyToast", { n: threads.length }));
        const resolved = threads.find((thread) => thread.id === workerId);
        if (resolved) await dismissResolvedThread(resolved, navigation);
      } catch (err) {
        toast(tr("error.failed", { msg: err.message }));
      }
    });
  }

  function wireProjectPageNavigationEvents() {
    $("btn-attention-notifications").addEventListener("click", () => {
      void toggleAttentionNotifications().catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    const tabs = [...document.querySelectorAll(".project-page-tab")];
    tabs.forEach((btn, index) => {
      btn.addEventListener("click", () => {
        if (btn.dataset.ppTab !== state.projectPageTab) setProjectPageTab(btn.dataset.ppTab);
      });
      btn.addEventListener("keydown", (event) => {
        if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
        let next;
        switch (event.key) {
          case "ArrowLeft": next = tabs[(index + tabs.length - 1) % tabs.length]; break;
          case "ArrowRight": next = tabs[(index + 1) % tabs.length]; break;
          case "Home": next = tabs[0]; break;
          case "End": next = tabs[tabs.length - 1]; break;
          default: return;
        }
        event.preventDefault();
        next.click();
        next.focus();
      });
    });
  }

  function wireModalEvents() {
    document.querySelectorAll(".modal-close").forEach((b) => {
      b.addEventListener("click", () => closeModal(b.dataset.close));
    });
    document.querySelectorAll(".modal-backdrop").forEach((bg) => {
      bg.addEventListener("click", (e) => {
        if (e.target === bg) closeModal(bg.id);
      });
    });
  }

  function wireShortcutEvents() {
    $("quickjump-input").addEventListener("input", (e) => {
      renderQuickJumpList(e.target.value);
      renderQuickJumpSearch();
    });
    $("quickjump-include-resolved").addEventListener("change", renderQuickJumpSearch);
    $("quickjump-input").addEventListener("keydown", (e) => {
      if (e.isComposing || e.keyCode === 229) return;
      const results = $("quickjump-results");
      const active = results.querySelector(".is-keyboard-active");
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        if (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
        const rows = [...results.querySelectorAll(".thread-item")];
        if (!rows.length) return;
        e.preventDefault();
        const step = e.key === "ArrowDown" ? 1 : -1;
        const index = active ? rows.indexOf(active) : (step === 1 ? -1 : 0);
        const next = rows[(index + step + rows.length) % rows.length];
        active?.classList.remove("is-keyboard-active");
        next.classList.add("is-keyboard-active");
        e.currentTarget.setAttribute("aria-activedescendant", next.id);
        next.scrollIntoView({ block: "nearest" });
      } else if (e.key === "Enter") {
        const first = active || $("quickjump-messages").querySelector("button")
          || $("quickjump-list").querySelector(".thread-item")
          || $("quickjump-global-results").querySelector("button");
        if (first) {
          e.preventDefault();
          first.click();
        }
      }
    });

    document.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing || $("runtime-dialog").open || $("modal-terrace-settings").open) return;
      if (state.appMode === "chat" && (e.ctrlKey || e.metaKey) && ["j", "p", "b"].includes(e.key.toLowerCase())) return;
      const typing = Boolean(e.target.closest?.("textarea, input, select, [contenteditable]"));
      const inNotes = Boolean(e.target.closest?.("#notes-pane"));
      if ((e.metaKey || e.ctrlKey) && e.shiftKey && !e.altKey && e.key.toLowerCase() === "b") {
        if (state.activeProjectId && !document.querySelector(".modal-backdrop:not(.hidden)")) {
          e.preventDefault();
          toggleNotesPane({ focus: !typing, board: true });
        }
        return;
      }
      const plainShortcut = (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey;
      if (plainShortcut && e.key === "," && !typing && !document.querySelector("dialog[open], .modal-backdrop:not(.hidden)")) {
        e.preventDefault();
        openTerraceSettings();
        return;
      }
      if (plainShortcut && e.key.toLowerCase() === "j") {
        // Ctrl/⌘J toggles the notes from anywhere, a note included, and never reaches the
        // browser's Downloads. From the composer the caret stays put.
        e.preventDefault();
        if (state.activeProjectId && !document.querySelector(".modal-backdrop:not(.hidden)")) {
          toggleNotesPane({ focus: !typing });
        }
        return;
      }
      if (plainShortcut && (e.key === "\\" || e.code === "Backslash")) {
        // Ctrl/⌘\ folds the panel beside the focus: the note list from inside the notes, the
        // left sidebar everywhere else (a phone has no sidebar to fold).
        const modalOpen = Boolean(document.querySelector("dialog[open], .modal-backdrop:not(.hidden)"));
        if (inNotes && isNotesPaneShown() && !$("notes-layout").hidden && !modalOpen) {
          // Focus in the notes keeps the shortcut there, even where a compact pane has no list to fold.
          e.preventDefault();
          toggleNoteList();
        } else if (!modalOpen && toggleSidebarCollapsed()) {
          e.preventDefault();
        }
        return;
      }
      // Keys typed in a note stay in the note: no other app shortcut fires from its fields.
      if (inNotes && typing) {
        if (plainShortcut && ["k", "p"].includes(e.key.toLowerCase())) e.preventDefault();
        return;
      }
      if (!typing && !inNotes && e.altKey && e.shiftKey && !e.ctrlKey && !e.metaKey && (e.code === "KeyN" || e.key.toLowerCase() === "n") &&
          !document.querySelector("dialog[open], .modal-backdrop:not(.hidden)")) {
        e.preventDefault();
        if (!e.repeat) chatModeShortcutNewChat();
        return;
      }
      const shortcut = e.metaKey || e.ctrlKey;
      if (state.appMode !== "chat" && shortcut && e.altKey && !e.shiftKey && !(e.metaKey && e.ctrlKey)) {
        // Option produces curly quotes on macOS. Prefer the physical bracket keys.
        const previous = e.code ? e.code === "BracketLeft" : e.key === "[";
        const next = e.code ? e.code === "BracketRight" : e.key === "]";
        if (previous || next) {
          // Windows can report AltGr as Ctrl+Alt while typing brackets.
          if (e.ctrlKey && e.getModifierState?.("AltGraph")) return;
          if (document.querySelector(".modal-backdrop:not(.hidden)") || document.querySelector("dialog[open]")) return;
          switchPinnedProject(e, previous ? -1 : 1);
          return;
        }
      }
      const key = e.key.toLowerCase();
      if (e.key === "Escape") {
        if (closeSelectionToolbar() || chatListCloseMenu({ restoreFocus: true })) {
          e.preventDefault();
          return;
        }
        const openModals = document.querySelectorAll(".modal-backdrop:not(.hidden)");
        if (openModals.length) {
          e.preventDefault();
          closeModal(openModals[openModals.length - 1].id);
        } else if (shared.projectPageOpenPending) {
          e.preventDefault();
          shared.projectPageOpenSeq++;
          shared.projectPageOpenPending = false;
        } else if (blockMoreMenuState.open) {
          e.preventDefault();
          closeBlockMoreMenu({ restoreFocus: true });
        } else if (Object.values(conversationPanes).some((p) => p.runtimePicker)) {
          e.preventDefault();
          for (const p of Object.values(conversationPanes)) closeRuntimePicker(p, p === focusedPane());
        } else if (conversationPanes.worker?.workerGitMenuOpen) {
          e.preventDefault();
          closeWorkerGitMenu(conversationPanes.worker, true);
        } else if ($("btn-worker-threads")?.getAttribute("aria-expanded") === "true") {
          e.preventDefault();
          setWorkerThreadsOpen(false, true);
        } else if ($("btn-project-switcher").getAttribute("aria-expanded") === "true") {
          e.preventDefault();
          setProjectSwitcherOpen(false, true);
        } else if (document.querySelector(".header-actions-menu.open")) {
          closeAllHeaderMenus();
        } else if ($("sidebar").classList.contains("open")) {
          setSidebarOpen(false);
        } else if (inNotes) {
          // Escape among the notes' buttons leaves the conversations alone.
        } else if (state.workerMaximized && conversationPanes.worker.activeThreadId && desktopConversations?.matches) {
          e.preventDefault();
          setWorkerMaximized(false, { focus: true });
        } else if (hasSplitView() && shared.focusedPaneName === "worker") {
          closeWorkerConversation({ navigate: true, focus: true, rememberClosed: true });
        }
      } else if (shortcut && key === "s" && preview.isEditing) {
        e.preventDefault();
        void preview.saveFile();
      } else if (shortcut && key === "p" && state.activeProjectId) {
        e.preventDefault();
        setProjectSwitcherOpen(false);
        preview.openPicker();
      } else if (shortcut && e.shiftKey && !e.altKey && !(e.metaKey && e.ctrlKey) && key === "k") {
        if (typing || document.querySelector("dialog[open]")) return;
        const otherModal = [...document.querySelectorAll(".modal-backdrop:not(.hidden)")]
          .some((el) => el.id !== "modal-tasks");
        if (otherModal && !isTasksViewOpen()) return;
        e.preventDefault();
        toggleTasksView();
      } else if (shortcut && !e.shiftKey && !e.altKey && key === "k") {
        e.preventDefault();
        if (!chatModeFocusSearch()) openQuickJump();
      } else if (!shortcut && !e.altKey && !e.target.closest("textarea, input, select, [contenteditable]")) {
        const imgCtrl = preview.getActiveImagePreviewController();
        if (imgCtrl) {
          if (e.key === "+" || e.key === "=") {
            e.preventDefault();
            imgCtrl.zoomIn();
            return;
          }
          if (e.key === "-" || e.key === "_") {
            e.preventDefault();
            imgCtrl.zoomOut();
            return;
          }
          if (e.key === "0") {
            e.preventDefault();
            imgCtrl.setFit();
            return;
          }
          if (e.key === "1") {
            e.preventDefault();
            imgCtrl.setActual();
            return;
          }
        }
        // "/" jumps to the composer only while both conversations are on screen, and never from the notes.
        if ($("app").classList.contains("has-conversation-split") && key === "/" && !inNotes &&
            !e.target.closest("dialog, .modal-backdrop")) {
          const pane = focusedPane();
          const input = pane.el("composer-input");
          if (getComposerInputValue(input)) return;
          e.preventDefault();
          focusComposerInput(input, { toEnd: true });
          setComposerDraft(pane.activeThreadId, "/");
        }
      }
    });

    document.addEventListener("click", (e) => {
      const target = e.target instanceof Element ? e.target : e.target?.parentElement;
      if (target?.closest?.(".md-block.block-active, .msg-wrap.block-active, .block-more-menu")) return;
      clearActiveBlocks();
    });
  }

  function wireProjectFormEvents() {
    $("btn-new-project").addEventListener("click", () => openProjectModal());
    bindProjectSwitcher();

    bindProjectRuntimeSelects("pf");
    $("btn-toggle-new-workspace").addEventListener("click", toggleNewWorkspacePanel);
    $("btn-cancel-new-workspace").addEventListener("click", () => {
      resetNewWorkspacePanel();
      $("btn-toggle-new-workspace").focus();
    });
    $("btn-create-workspace").addEventListener("click", createWorkspace);
    $("nw-path").addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.isComposing) {
        e.preventDefault();
        void createWorkspace();
      }
    });

    wireProjectColorPicker("pf");
    wireProjectColorPicker("pp");
    $("pf-worker-playbook").addEventListener("input", (event) => {
      $("btn-playbook-template").disabled = Boolean(event.target.value.trim());
    });
    $("btn-playbook-template").addEventListener("click", () => {
      const playbook = $("pf-worker-playbook");
      if (playbook.value.trim()) return;
      playbook.value = tr("project.workerPlaybookTemplate");
      $("btn-playbook-template").disabled = true;
      playbook.focus();
    });
    $("project-form").addEventListener("submit", submitProjectForm);
  }

  function wireProjectSettingsEvents() {
    wireDiskPanel();
    wireHousekeeping();
    channelPlan.wireEvents();
    $("pp-channels-refresh").addEventListener("click", () => void refreshProjectChannels());
    $("pp-settings-form").addEventListener("submit", saveProjectPageSettings);
    $("btn-pp-delete-project").addEventListener("click", () => void deleteProjectById(state.activeProjectId));
    $("pp-approvals").addEventListener("toggle", () => void refreshProjectPageApprovalRules());
    $("pp-approval-mode").addEventListener("change", handleProjectPageApprovalModeChange);
    $("pp-coord-running-mode").addEventListener("change", handleProjectPageCoordRunningModeChange);
    $("btn-pp-approval-apply-all").addEventListener("click", () => void applyApprovalModeToAllProjects());
    $("pp-approval-create-custom").addEventListener("click", createProjectPageCustomApprovalRule);
    for (const field of ["pp-approval-rule-target", "pp-approval-rule-expiry"]) {
      $(field).addEventListener("keydown", (event) => {
        if (event.key === "Enter" && !event.isComposing) {
          event.preventDefault();
          $("pp-approval-create-custom").click();
        }
      });
    }
    bindProjectRuntimeSelects("pp");
    $("btn-pp-coord-apply-all").addEventListener("click", () => void applyRuntimeToAllProjects("coordinator"));
    $("btn-pp-worker-apply-all").addEventListener("click", () => void applyRuntimeToAllProjects("worker"));
    $("btn-pp-add-repo").addEventListener("click", () => setProjectPageRepoEditor({}));
    $("btn-pp-cancel-repo").addEventListener("click", () => setProjectPageRepoEditor(null));
    $("btn-pp-save-repo").addEventListener("click", () => {
      const { repoId: id, originalPath } = $("pp-repo-editor").dataset;
      const name = $("pp-repo-name").value.trim();
      const path = $("pp-repo-path").value.trim();
      if (!name || !path) return $(name ? "pp-repo-path" : "pp-repo-name").focus();
      const body = id && path === originalPath ? { name } : { name, path };
      void changeProjectPageRepo(id ? `/${id}` : "", id ? "PATCH" : "POST", body);
    });
    $("pp-repo-editor").addEventListener("keydown", (event) => {
      if (event.key === "Enter" && !event.isComposing && event.target.tagName === "INPUT") {
        event.preventDefault();
        $("btn-pp-save-repo").click();
      }
    });
    $("pp-pinned").addEventListener("change", () => { shared.ppPinEdited = true; });
    $("pp-worker-playbook").addEventListener("input", (event) => {
      $("btn-pp-playbook-template").disabled = Boolean(event.target.value.trim());
    });
    $("btn-pp-playbook-template").addEventListener("click", () => {
      const playbook = $("pp-worker-playbook");
      if (playbook.value.trim()) return;
      playbook.value = tr("project.workerPlaybookTemplate");
      $("btn-pp-playbook-template").disabled = true;
      playbook.focus();
    });
  }

  function wireThreadFormEvents() {
    wireCompare();
    wireBridges();
    $("tf-bridge").addEventListener("change", updateThreadRuntime);
    $("btn-new-coordinator").addEventListener("click", () => openThreadTitleForm());
    $("thread-charter-input").addEventListener("input", e => e.target.setCustomValidity(""));
    $("thread-title-form").addEventListener("submit", submitThreadTitle);
    $("btn-new-thread").addEventListener("click", () => void openNewThreadModal());
    $("tf-driver").addEventListener("change", (e) => {
      if ($("tf-bridge").value) return updateRemoteModels();
      populateModelSelect($("tf-model"), e.target.value, "", { resolveVariant: true });
      populateEffortSelect($("tf-effort"), e.target.value, $("tf-effort").value, $("tf-model").value);
    });
    $("tf-model").addEventListener("change", () => {
      if ($("tf-bridge").value) return;
      populateEffortSelect($("tf-effort"), $("tf-driver").value, $("tf-effort").value, $("tf-model").value);
    });

    $("tf-repo").addEventListener("change", updateThreadRepoMode);
    $("thread-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const projectId = e.currentTarget.dataset.projectId;
      const visit = state.projectVisit;
      const brief = $("tf-brief").value.trim();
      const tfDriver = $("tf-driver").value;
      let tfModel = $("tf-model").value;
      let tfEffort = $("tf-effort-field").classList.contains("hidden") ? "" : $("tf-effort").value;
      const tfFound = !$("tf-bridge").value && findCatalogModel(tfDriver, tfModel);
      if (tfFound && isGroupedEffortModel(tfFound.model)) {
        tfModel = tfFound.model.effort_models[tfEffort] || tfModel;
        tfEffort = "";
      }
      const payload = {
        title: $("tf-title").value.trim(),
        brief,
        workspace_mode: $("tf-mode").value,
        bridge_id: $("tf-bridge").value,
        driver: tfDriver,
        model: tfModel,
        effort: tfEffort,
        auto_start: Boolean(brief),
      };
      if ($("tf-repo").value) payload.repo = $("tf-repo").value;
      try {
        const res = await apiJson(`/api/projects/${projectId}/threads`, {
          method: "POST",
          body: JSON.stringify(payload),
        });
        if (state.activeProjectId !== projectId || visit !== state.projectVisit) return;
        closeModal("modal-thread");
        await loadProject(projectId, false);
        if (state.activeProjectId === projectId) await selectThread(res.thread.id, { pushHistory: true });
      } catch (err) {
        toast(tr("thread.createFailedToast", { msg: err.message }));
      }
    });
  }

  function wireMemoryEvents() {
    $("btn-add-memory").addEventListener("click", () => {
      $("mem-key").value = "";
      $("mem-content").value = "";
      $("memory-form").classList.toggle("hidden");
    });
    $("btn-cancel-memory").addEventListener("click", () => $("memory-form").classList.add("hidden"));
    $("memory-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!state.activeProjectId) return;
      await apiJson(`/api/projects/${state.activeProjectId}/memory`, {
        method: "POST",
        body: JSON.stringify({
          category: $("mem-category").value,
          key: $("mem-key").value.trim(),
          content: $("mem-content").value.trim(),
        }),
      });
      $("memory-form").classList.add("hidden");
      await refreshMemory();
      toast(tr("memory.savedToast"));
    });
    $("memory-search").addEventListener("input", () => refreshMemory());
  }

  function wireLibraryEvents() {
    $("btn-add-note").addEventListener("click", () => {
      $("note-title").value = "";
      $("note-tags").value = "";
      $("note-content").value = "";
      $("note-form").classList.toggle("hidden");
    });
    $("btn-cancel-note").addEventListener("click", () => $("note-form").classList.add("hidden"));
    $("note-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!state.activeProjectId) return;
      const tags = $("note-tags").value.split(",").map((s) => s.trim()).filter(Boolean);
      await apiJson(`/api/projects/${state.activeProjectId}/library/note`, {
        method: "POST",
        body: JSON.stringify({
          title: $("note-title").value.trim(),
          content: $("note-content").value,
          tags,
        }),
      });
      $("note-form").classList.add("hidden");
      await refreshLibrary();
      toast(tr("library.addedNoteToast"));
    });
    $("library-search").addEventListener("input", () => refreshLibrary());

    const dz = $("dropzone");
    const fi = $("file-input");
    $("btn-browse-files").addEventListener("click", () => fi.click());
    fi.addEventListener("change", () => {
      if (fi.files?.length) uploadFiles(Array.from(fi.files));
      fi.value = "";
    });
    dz.addEventListener("dragover", (e) => {
      e.preventDefault();
      dz.classList.add("dragover");
    });
    dz.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget || !dz.contains(e.relatedTarget)) {
        dz.classList.remove("dragover");
      }
    });
    dz.addEventListener("drop", (e) => {
      e.preventDefault();
      dz.classList.remove("dragover");
      if (e.dataTransfer?.files?.length) uploadFiles(Array.from(e.dataTransfer.files));
    });
  }

  function wireChangesEvents() {
    wireBranchReview();
    $("diff-summary").addEventListener("click", (event) => {
      const row = event.target.closest(".diff-file-row");
      const thread = getDiffThread();
      if (row && thread && $("diff-summary").dataset.threadId === thread.id) {
        const root = thread?.checkout_path || (thread?.workspace_mode === "shared" && thread?.repo_path);
        const prefix = root ? root.replace(/\/$/, "") + "/" : "./";
        preview.openFile(prefix + row.dataset.filePath, "", { literal: true, threadId: thread.id });
      }
    });
    $("btn-diff-scope-worktree").addEventListener("click", () => {
      const worker = getActiveThread(conversationPanes.worker);
      if (!worker || shared.diffTargetThreadId === worker.id) return;
      shared.diffTargetThreadId = worker.id;
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    });
    $("btn-diff-scope-workspace").addEventListener("click", () => {
      const coord = getActiveThread(conversationPanes.coordinator);
      if (!coord || shared.diffTargetThreadId === coord.id) return;
      shared.diffTargetThreadId = coord.id;
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    });

    $("btn-refresh-diff").addEventListener("click", () => {
      const t = getDiffThread();
      void refreshDiff();
      if (t?.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
      void activateBranchAction("refresh", t).catch(() => {});
    });
    $("diff-viewer").addEventListener("click", (event) => {
      const line = event.target.closest(".diff-review-add")?.closest("[data-review-line]");
      const threadId = getDiffThread()?.id;
      if (line && threadId && displayedDiff?.threadId === threadId) {
        editReviewNote(displayedDiff.rows[Number(line.dataset.reviewLine)]);
      }
    });
    $("diff-review-tray").addEventListener("click", (event) => {
      if (event.target.closest("#diff-review-send")) {
        sendDiffReview();
        return;
      }
      const row = event.target.closest("[data-review-note]");
      const draft = diffReviewDrafts.get(getDiffThread()?.id);
      if (!row || !draft || draft.sending) return;
      const index = Number(row.dataset.reviewNote);
      if (event.target.closest(".diff-review-edit")) {
        editReviewNote(draft.notes[index]?.anchor, index);
      } else if (event.target.closest(".diff-review-remove")) {
        draft.notes.splice(index, 1);
        if (draft.editor?.index > index) draft.editor.index--;
        renderDiffReview();
      }
    });
    $("btn-commit-wt").addEventListener("click", async () => {
      const t = getDiffThread();
      if (!t) return;
      const msg = prompt(tr("changes.commitPrompt"), tr("changes.commitDefault", { title: t.title }));
      if (msg === null) return;
      try {
        const res = await apiJson(`/api/threads/${t.id}/commit`, {
          method: "POST",
          body: JSON.stringify({ commit_message: msg }),
        });
        toast(res.ok ? res.message || tr("changes.committedToast") : tr("changes.commitFailedToast", { msg: res.error }));
        void refreshDiff();
        if (t.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
        void activateBranchAction("refresh", t).catch(() => {});
      } catch (err) {
        toast(tr("changes.commitFailedToast", { msg: reviewReason(err.data?.code) }));
      }
    });
  }

  function wireWsRecoveryEvents() {
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "hidden") {
        state.wsLastHiddenAt = Date.now();
        flushBootSnapshotSave();
        return;
      }
      if (document.visibilityState !== "visible") return;
      const now = Date.now();
      if (state.appMode === "chat") chatModeVerifyLiveness();
      const hiddenMs = state.wsLastHiddenAt ? now - state.wsLastHiddenAt : 0;
      state.wsLastHiddenAt = 0;
      verifyWsLiveness({ resyncOnReconnect: true });
      if (state.bootNeedsResync && !bootLoadInFlight) {
        void refreshWsSnapshot().then(() => { state.wsNeedsSnapshot = false; }).catch(() => {});
        return;
      }
      if (state.activeProjectId && !bootLoadInFlight) {
        const minInterval = wsTiming("visibilitySyncMinIntervalMs", 1000);
        const allowVisibleSync = hiddenMs >= 5000 || (now - (state.lastVisibilityHydrateAt || 0) >= minInterval);
        let hydratedAny = false;
        for (const pane of Object.values(conversationPanes)) {
          const tid = pane.activeThreadId;
          if (!tid) continue;
          const thread = state.threads.find((t) => t.id === tid);
          const msgs = state.messagesByThread[tid] || [];
          const hasLiveWork = isThreadRunning(thread) || msgs.some((m) => m.status === "streaming" || m._optimistic);
          if ((isPaneVisible(pane) && allowVisibleSync) || (hiddenMs >= 5000 && hasLiveWork)) {
            hydratedAny = true;
            void hydratePane(pane, tid);
          }
        }
        if (hydratedAny) state.lastVisibilityHydrateAt = now;
      }
    });
    window.addEventListener("online", () => {
      state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
      verifyWsLiveness({ resyncOnReconnect: true });
      if (state.bootNeedsResync && !bootLoadInFlight) {
        void refreshWsSnapshot().then(() => { state.wsNeedsSnapshot = false; }).catch(() => {});
      }
    });
    window.addEventListener("pageshow", (event) => {
      if (event.persisted) {
        forceReconnectWs({ resync: true });
        if (state.activeProjectId && !bootLoadInFlight) {
          for (const pane of Object.values(conversationPanes)) {
            if (pane.activeThreadId && isPaneVisible(pane)) void hydratePane(pane, pane.activeThreadId);
          }
        }
      }
    });
  }

  function wireEvents() {
    wireConversationPanes();
    chatModeWire();
    wireWsRecoveryEvents();
    if (i18n) i18n.applyDomTranslations();
    wireLanguageEvents();
    usage.wireEvents();
    wireTerraceSettings();
    wireWebPush();
    wireThemeSystemListener();
    wireSidebarEvents();
    wireThreadLifecycleEvents();
    wireProjectPageNavigationEvents();
    wireModalEvents();
    wireTasksViewEvents();
    wireStandalonePwaDownloads();
    preview.wireEvents();
    wireShortcutEvents();
    wireMessageSelection();
    wireProjectFormEvents();
    wireProjectSettingsEvents();
    wireThreadFormEvents();
    wireMemoryEvents();
    wireLibraryEvents();
    wireNotesEvents();
    wireChangesEvents();
  }

export {
  wireEvents,
};
