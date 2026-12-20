import { ensureBoard } from "./board.js";
import {
  API, state, $, escHtml, i18n, tr, REOPEN_SVG, CLOSE_SVG, conversationPanes, focusedPane, paneForThread,
  hasSplitView, hasLibraryFile, isLibraryImageItem, revokeObjectUrlSafely, libraryInlineImageUrls, bindLibraryImageFallback,
  diffReviewDrafts, shared,
} from "./state.js";
import { applyNoAutofillAttrs } from "./panes.js";
import { statusLabel, isThreadRunning, displayThreadTitle } from "./thread-status.js";
import { downloadLink, escPathAttribute, toast } from "./markdown.js";
import { apiJson, fmtBytes, formatRelativeTime } from "./format.js";
import {
  displayProjectId, resolveDisplayProjectColor, setProjectColor, composerRunningSendMode, setProjectSwitcherOpen,
} from "./projects.js";
import { renderChangesBranchReview } from "./branch-review.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderProjectTokenSummary } from "./chat-header.js";
import { refreshMemory, refreshLibrary, loadProject } from "./data.js";
import { openModal, closeModal } from "./modals.js";
import { loadProjectPageSettings } from "./project-settings.js";
import { isRuntimeSaving } from "./runtime-picker.js";
import { sendCurrentMessage, uploadSingleLibraryFile } from "./send.js";
import { closeAllHeaderMenus, setSidebarOpen, coordinatorThread } from "./shell.js";
import { channelPlan } from "./boot.js";
import { renderProjectPushSetting } from "./push.js";
import { cancelCapabilities, refreshCapabilities } from "./capabilities.js";

  let displayedDiff = null;
  let diffRequest = 0;

  // -------------------------------------------------------------------------
  // Project Page & Standalone Diff Modal Renderers
  // -------------------------------------------------------------------------
  function isWorktreeSplit() {
    if (!hasSplitView()) return false;
    const coord = getActiveThread(conversationPanes.coordinator);
    const worker = getActiveThread(conversationPanes.worker);
    return Boolean(coord && worker && worker.workspace_mode === "worktree" && worker.branch_name);
  }

  function getDiffThread() {
    if (shared.diffTargetThreadId) {
      const explicit = state.threads.find((t) => t.id === shared.diffTargetThreadId);
      if (explicit) return explicit;
    }
    return getActiveThread() || coordinatorThread() || state.threads[0] || null;
  }

  function syncDiffScopeUI() {
    const switcher = $("diff-scope-switcher");
    if (!isWorktreeSplit()) {
      switcher.classList.add("hidden");
      return;
    }
    const coord = getActiveThread(conversationPanes.coordinator);
    const worker = getActiveThread(conversationPanes.worker);
    const current = getDiffThread();
    const wtBtn = $("btn-diff-scope-worktree");
    const wsBtn = $("btn-diff-scope-workspace");
    switcher.classList.remove("hidden");
    wtBtn.textContent = tr("changes.scopeWorktree", { branch: worker.branch_name });
    wtBtn.title = worker.branch_name;
    const isWt = current?.id === worker.id;
    wtBtn.classList.toggle("active", isWt);
    wtBtn.setAttribute("aria-pressed", String(isWt));
    const isWs = current?.id === coord.id;
    wsBtn.classList.toggle("active", isWs);
    wsBtn.setAttribute("aria-pressed", String(isWs));
  }

  function openDiffModal({ threadId = null, trigger = null, fromSplitHeader = false } = {}) {
    if (!state.activeProjectId) return;
    closeAllHeaderMenus();
    if (threadId) {
      shared.diffTargetThreadId = threadId;
    } else if (isWorktreeSplit() && fromSplitHeader) {
      shared.diffTargetThreadId = conversationPanes.worker.activeThreadId;
    } else {
      shared.diffTargetThreadId = focusedPane()?.activeThreadId || coordinatorThread()?.id || null;
    }
    shared.diffReturnFocus = trigger || document.activeElement;
    for (const pane of Object.values(conversationPanes)) {
      pane.el("btn-open-diff").classList.add("is-active");
    }
    openModal("modal-diff");
    syncDiffScopeUI();
    renderChangesBranchReview();
    void refreshDiff();
  }

  function renderProjectPageHeader(projectOverride = null) {
    const project = projectOverride || state.projects.find((item) => item.id === displayProjectId()) || state.activeProject;
    const name = project?.name || tr("project.noneYet");
    const workspace = project?.workspace_path || "";
    $("project-page-title").textContent = name;
    $("project-page-title").title = name;
    $("project-page-workspace").textContent = workspace;
    $("project-page-workspace").title = workspace;
    const pageDot = $("project-page-dot");
    if (pageDot) {
      pageDot.classList.toggle("hidden", !project);
      setProjectColor(pageDot, resolveDisplayProjectColor(project));
    }
    renderProjectTokenSummary();
  }

  function ensureProjectPageTabData(tab = state.projectPageTab) {
    if (!state.projectPageOpen) return;
    if (tab !== "capabilities" || !state.activeProjectId) cancelCapabilities();
    for (const button of document.querySelectorAll(".project-page-tab")) {
      button.disabled = !state.activeProjectId && button.dataset.ppTab !== "settings";
    }
    if (tab === "settings") {
      renderProjectPushSetting();
      void loadProjectPageSettings();
      return;
    }
    if (!state.activeProjectId) return;
    if (tab === "board") {
      ensureBoard();
    } else if (tab === "memory") {
      if (state.memoryProjectId !== state.activeProjectId) void refreshMemory();
      else renderMemory();
    } else if (tab === "library") {
      if (state.libraryProjectId !== state.activeProjectId) void refreshLibrary();
      else renderLibrary();
    } else if (tab === "channels") {
      void refreshProjectChannels();
    } else if (tab === "capabilities") {
      void refreshCapabilities();
    }
  }

  function setProjectPageTab(tab) {
    const tabs = [...document.querySelectorAll(".project-page-tab")];
    const selected = tabs.find((btn) => btn.dataset.ppTab === tab) || tabs[0];
    state.projectPageTab = selected.dataset.ppTab;
    tabs.forEach((btn) => {
      const active = btn === selected;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-selected", String(active));
      btn.tabIndex = active ? 0 : -1;
    });
    const panelId = selected.getAttribute("aria-controls");
    document.querySelectorAll(".project-page-panel").forEach((panel) => {
      panel.classList.toggle("active", panel.id === panelId);
    });
    if (state.projectPageOpen) ensureProjectPageTabData(state.projectPageTab);
    return selected;
  }

  function openProjectPage(tab, focusTarget = null, { returnFocus = null } = {}) {
    if (!displayProjectId()) return;
    closeAllHeaderMenus();
    setSidebarOpen(false);
    if (!state.projectPageOpen) {
      shared.projectPageReturnFocus = returnFocus || document.activeElement;
    }
    state.projectPageOpen = true;
    renderProjectPageHeader();
    const selected = setProjectPageTab(tab);
    openModal("project-page");
    (focusTarget || selected).focus({ preventScroll: true });
  }

  async function openProjectPageForProject(projectId, { tab, returnFocus = null } = {}) {
    if (!projectId) return;
    if (projectId === state.activeProjectId || (projectId === state.pendingProjectId && !state.projectTransition?.failed)) {
      openProjectPage(tab, null, { returnFocus });
      return;
    }
    setProjectSwitcherOpen(false, false);
    const openSeq = ++shared.projectPageOpenSeq;
    shared.projectPageOpenPending = true;
    try {
      // loadProject claims the destination synchronously. The picker already
      // has its metadata, even when neither pane has a transcript yet.
      const loading = loadProject(projectId, true, {
        pushHistory: true,
        restoreLast: "panes",
        refresh: true,
        deferCachedView: true,
        // A cached project is already active when revalidation fails. Retry
        // the read itself, without reopening a dialog the user has closed.
        retry: () => state.activeProjectId === projectId
          ? loadProject(projectId, false)
          : openProjectPageForProject(projectId, { tab, returnFocus }),
      });
      if (displayProjectId() === projectId && (!tab || tab === "settings") &&
          state.projects.some(item => item.id === projectId)) {
        shared.projectPageOpenPending = false;
        openProjectPage(tab, null, { returnFocus });
      }
      await loading;
      if (openSeq !== shared.projectPageOpenSeq || !shared.projectPageOpenPending ||
          state.projectTransition || state.activeProjectId !== projectId ||
          document.querySelector(".modal-backdrop:not(.hidden)")) return;
      openProjectPage(tab, null, { returnFocus });
    } catch (err) {
      if (openSeq === shared.projectPageOpenSeq) toast(tr("error.failed", { msg: err.message }));
    } finally {
      if (openSeq === shared.projectPageOpenSeq) shared.projectPageOpenPending = false;
    }
  }

  function closeProjectPage({ restoreFocus = true } = {}) {
    if (!state.projectPageOpen && $("project-page").classList.contains("hidden")) return;
    closeModal("project-page", { restoreFocus });
  }

  function viewingChannels(projectId) {
    return state.activeProjectId === projectId && state.projectPageOpen && state.projectPageTab === "channels";
  }

  async function bindDiscoveredChat(projectId, chat, thread, button) {
    if (!thread || !viewingChannels(projectId)) return;
    const path = `/api/projects/${projectId}/channel-bindings`;
    const body = { adapter_id: chat.adapter_id, conversation_id: chat.id, conversation_kind: chat.kind, thread_id: thread.id };
    const post = (payload) => apiJson(path, { method: "POST", body: JSON.stringify(payload) });
    button.disabled = true;
    try {
      try {
        await post(body);
      } catch (err) {
        if (err.status !== 409 || !err.message.includes("reset_session")) throw err;
        if (!button.isConnected || !viewingChannels(projectId)) return;
        if (!confirm(tr("channels.reset", { thread: displayThreadTitle(thread), chat: chat.id }))) return;
        await post({ ...body, reset_session: true });
      }
      if (viewingChannels(projectId)) await refreshProjectChannels();
    } catch (err) {
      if (viewingChannels(projectId)) toast(err.status === 409 ? tr("channels.conflict") : tr("error.failed", { msg: err.message }));
    } finally {
      button.disabled = false;
    }
  }

  let channelListRequest = 0;
  async function refreshProjectChannels() {
    const projectId = state.activeProjectId;
    channelPlan.setProject(projectId);
    const request = ++channelListRequest;
    const list = $("pp-channel-discoveries");
    const select = $("pp-channel-coordinator");
    const previous = select.dataset.projectId === projectId ? select.value : "";
    const path = `/api/projects/${projectId}/channel-bindings?scope=all`;
    list.textContent = tr("channels.loading");
    $("pp-channel-target").classList.add("hidden");
    $("pp-channel-bound").classList.add("hidden");
    try {
      const inventory = await apiJson(path);
      const { discoveries = [], bindings } = inventory;
      if (request !== channelListRequest || !viewingChannels(projectId)) return;
      channelPlan.setInventory(inventory);
      const active = bindings.filter((b) => !b.disabled_at);
      const used = new Set(active.map((b) => b.thread_id));
      const targets = state.threads.filter((t) => t.project_id === projectId && t.role === "coordinator" &&
        !used.has(t.id) && !t.channel_running_mode && !t.is_running && !t.pending_request && !["resolved", "running"].includes(t.status));
      select.dataset.projectId = projectId;
      select.replaceChildren(...targets.map((t) => new Option(displayThreadTitle(t), t.id)));
      if (targets.some((t) => t.id === previous)) select.value = previous;
      $("pp-channel-target").classList.toggle("hidden", !discoveries.length || !targets.length);
      list.textContent = discoveries.length ? "" : tr("channels.empty");
      if (discoveries.length && !targets.length) list.textContent = tr("channels.unavailable");
      for (const chat of discoveries) {
        const row = document.createElement("div");
        row.className = "channel-row";
        const kind = tr(chat.kind === "group" ? "channels.group" : "channels.direct");
        row.innerHTML = `<div class="channel-details">
          ${chat.title ? `<strong>${escHtml(chat.title)}</strong>` : ""}
          <code>${escHtml(chat.id)}</code>
          <span>${escHtml(chat.adapter_id)} · ${escHtml(kind)}</span>
          <span>${escHtml(tr("channels.seen", { time: formatRelativeTime(chat.last_seen), count: chat.count }))}</span>
        </div><button type="button" class="btn btn-primary btn-sm">${escHtml(tr("channels.bind"))}</button>`;
        const button = row.querySelector("button");
        button.disabled = !targets.length;
        button.addEventListener("click", () => {
          const thread = targets.find((t) => t.id === select.value);
          void bindDiscoveredChat(projectId, chat, thread, button);
        });
        list.append(row);
      }
    } catch (err) {
      if (request === channelListRequest && viewingChannels(projectId)) list.textContent = tr("error.failed", { msg: err.message });
    }
  }

  function renderMemory() {
    const list = $("memory-list");
    list.innerHTML = "";
    if (!state.memory.length) {
      list.innerHTML = `<div style="font-size:12.5px;color:var(--text-faint);padding:8px 2px">${escHtml(tr("memory.empty"))}</div>`;
      return;
    }
    for (const m of state.memory) {
      const card = document.createElement("div");
      card.className = "info-card";
      const catKey = `memory.cat.${m.category}`;
      const catLabel = tr(catKey) === catKey ? m.category : tr(catKey);
      card.innerHTML = `
        <div class="info-card-head">
          <span class="cat-badge">${escHtml(catLabel)}</span>
          <button class="thread-del-btn" style="display:inline-block" title="${escHtml(tr("memory.deleteTitle"))}" aria-label="${escHtml(tr("memory.deleteTitle"))}">${CLOSE_SVG}</button>
        </div>
        <div class="info-card-title">${escHtml(m.key)}</div>
        <div class="info-card-body">${escHtml(m.snippet || m.content)}</div>
      `;
      card.querySelector(".thread-del-btn").addEventListener("click", async () => {
        await apiJson(`/api/projects/${state.activeProjectId}/memory/${m.id}`, { method: "DELETE" });
        await refreshMemory();
      });
      card.addEventListener("dblclick", () => {
        $("mem-category").value = m.category;
        $("mem-key").value = m.key;
        $("mem-content").value = m.content;
        $("memory-form").classList.remove("hidden");
      });
      list.appendChild(card);
    }
  }

  function readPendingLibraryUploads(projectId = state.activeProjectId) {
    return (projectId && state.pendingLibraryUploadsByProject[projectId]) || [];
  }

  function removePendingLibraryUpload(projectId, localId) {
    const list = state.pendingLibraryUploadsByProject[projectId];
    if (!list) return;
    const idx = list.findIndex((entry) => entry.localId === localId);
    if (idx < 0) return;
    const [removed] = list.splice(idx, 1);
    if (removed?.previewUrl) {
      revokeObjectUrlSafely(removed.previewUrl);
      removed.previewUrl = "";
    }
    if (!list.length) delete state.pendingLibraryUploadsByProject[projectId];
  }

  function renderLibrary() {
    const list = $("library-list");
    if (!list) return;
    list.innerHTML = "";
    const projectId = state.activeProjectId;
    const pendingUploads = readPendingLibraryUploads(projectId);
    if (!pendingUploads.length && !state.library.length) {
      list.innerHTML = `<div style="font-size:12.5px;color:var(--text-faint);padding:8px 2px">${escHtml(tr("library.empty"))}</div>`;
      return;
    }
    for (const entry of pendingUploads) {
      const card = document.createElement("div");
      const isErr = entry.status === "error";
      card.className = `info-card library-upload-card ${isErr ? "is-upload-error" : "is-uploading"}`;
      card.dataset.uploadLocalId = entry.localId;
      card.dataset.uploadStatus = entry.status;
      const size = fmtBytes(entry.sizeBytes);
      const statusLabel = isErr ? tr("library.uploadFailedShort") : tr("library.uploading");
      const cancelLabel = isErr
        ? tr("library.dismissFailedUpload", { name: entry.filename })
        : tr("library.cancelUpload", { name: entry.filename });
      const retryLabel = tr("library.retryUpload", { name: entry.filename });
      const thumb = entry.isImage && entry.previewUrl
        ? `<div class="library-card-thumb-wrap"><img class="library-card-thumb" src="${escHtml(entry.previewUrl)}" alt="${escHtml(entry.filename)}" /></div>`
        : "";
      card.innerHTML = `
        <div class="info-card-head">
          <span class="library-upload-status${isErr ? " is-error" : ""}">
            ${isErr ? "" : `<span class="att-upload-spinner att-upload-spinner-xs" aria-hidden="true"></span>`}
            <span>${escHtml(statusLabel)}</span>
          </span>
          <div class="library-card-actions">
            ${isErr ? `<button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>` : ""}
            <button type="button" class="thread-del-btn" style="display:inline-block" title="${escHtml(cancelLabel)}" aria-label="${escHtml(cancelLabel)}">${CLOSE_SVG}</button>
          </div>
        </div>
        <div class="library-card-media-row">
          ${thumb}
          <div class="library-card-media-text">
            <div class="info-card-title">${escHtml(entry.filename)}</div>
            <div class="info-card-body">${escHtml(isErr && entry.errorMsg ? `${size} · ${entry.errorMsg}` : size)}</div>
          </div>
        </div>
      `;
      card.querySelector(".att-chip-retry")?.addEventListener("click", (e) => {
        e.stopPropagation();
        if (entry.status !== "error") return;
        entry.status = "uploading";
        entry.errorMsg = "";
        entry.cancelled = false;
        entry.controller = typeof AbortController === "function" ? new AbortController() : null;
        renderLibrary();
        void uploadSingleLibraryFile(entry);
      });
      card.querySelector(".thread-del-btn")?.addEventListener("click", (e) => {
        e.stopPropagation();
        entry.cancelled = true;
        try { entry.controller?.abort(); } catch {}
        removePendingLibraryUpload(projectId, entry.localId);
        renderLibrary();
      });
      list.appendChild(card);
    }
    for (const it of state.library) {
      const card = document.createElement("div");
      card.className = "info-card";
      card.style.cursor = "pointer";
      const tags = (it.tags || []).map((tg) => `#${tg}`).join(" ");
      const kindKey = `library.kind.${it.kind}`;
      const kindLabel = tr(kindKey) === kindKey ? it.kind : tr(kindKey);
      const downloadUrl = API(`/api/projects/${projectId}/library/${it.id}/download`);
      const hasFile = hasLibraryFile(it);
      const isImg = isLibraryImageItem(it);
      const imgUrls = isImg ? libraryInlineImageUrls(projectId, it) : { primary: "", fallback: "" };
      const bodyText = isImg
        ? [it.filename, it.size_bytes ? fmtBytes(it.size_bytes) : ""].filter(Boolean).join(" · ")
        : (it.snippet || it.preview || "");
      const bodyMarkup = isImg && imgUrls.primary
        ? `<div class="library-card-media-row">
            <div class="library-card-thumb-wrap"><img class="library-card-thumb" src="${escHtml(imgUrls.primary)}" alt="${escHtml(it.filename || it.title)}" loading="lazy" /></div>
            <div class="library-card-media-text">
              <div class="info-card-title">${escHtml(it.title)}</div>
              <div class="info-card-body">${escHtml(bodyText)}</div>
            </div>
          </div>`
        : `<div class="info-card-title">${escHtml(it.title)}</div>
          <div class="info-card-body">${escHtml(bodyText)}</div>`;
      card.innerHTML = `
        <div class="info-card-head">
          <span class="cat-badge ${escHtml(it.kind)}">${escHtml(kindLabel)}</span>
          <div class="library-card-actions">
            ${hasFile ? downloadLink(downloadUrl, it.filename || `${it.title}.md`) : ""}
            <button class="thread-del-btn" style="display:inline-block" title="${escHtml(tr("library.deleteTitle"))}" aria-label="${escHtml(tr("library.deleteTitle"))}">${CLOSE_SVG}</button>
          </div>
        </div>
        ${bodyMarkup}
        ${tags ? `<div style="font-size:11px;color:var(--text-faint);margin-top:4px">${escHtml(tags)}</div>` : ""}
      `;
      if (isImg) {
        const thumbImg = card.querySelector(".library-card-thumb");
        bindLibraryImageFallback(thumbImg, imgUrls.fallback, () => {
          thumbImg?.closest(".library-card-thumb-wrap")?.remove();
        });
      }
      card.querySelector(".thread-del-btn")?.addEventListener("click", async (e) => {
        e.stopPropagation();
        await apiJson(`/api/projects/${projectId}/library/${it.id}`, { method: "DELETE" });
        await refreshLibrary();
      });
      card.querySelector(".download-btn")?.addEventListener("click", (e) => e.stopPropagation());
      card.addEventListener("click", async () => {
        const visit = state.projectVisit;
        const res = await apiJson(`/api/projects/${projectId}/library/${it.id}`);
        if (state.activeProjectId !== projectId || visit !== state.projectVisit) return;
        const itemKindKey = `library.kind.${res.item.kind}`;
        const itemKindLabel = tr(itemKindKey) === itemKindKey ? res.item.kind : tr(itemKindKey);
        $("lib-modal-title").textContent = res.item.title;
        $("lib-modal-meta").textContent = `${itemKindLabel} · ${res.item.filename} · ${fmtBytes(res.item.size_bytes)}`;
        const media = $("lib-modal-media");
        const contentEl = $("lib-modal-content");
        if (media && isLibraryImageItem(res.item)) {
          const previewUrls = libraryInlineImageUrls(projectId, res.item);
          media.replaceChildren();
          const img = document.createElement("img");
          img.className = "lib-modal-image";
          img.src = previewUrls.primary;
          img.alt = res.item.filename || res.item.title || "";
          bindLibraryImageFallback(img, previewUrls.fallback, () => {
            media.classList.add("hidden");
            media.replaceChildren();
            if (contentEl) {
              contentEl.textContent = res.item.content_text || tr("library.emptyContent");
              contentEl.classList.remove("hidden");
            }
          });
          media.appendChild(img);
          media.classList.remove("hidden");
          if (contentEl) {
            contentEl.textContent = "";
            contentEl.classList.add("hidden");
          }
        } else {
          if (media && res.item.kind === "evidence" && res.item.mime_type === "application/pdf" && window.navigator?.pdfViewerEnabled) {
            const pdf = document.createElement("object");
            pdf.type = "application/pdf";
            pdf.className = "lib-modal-pdf";
            pdf.title = res.item.filename;
            pdf.data = downloadUrl + "?inline=1";
            media.replaceChildren(pdf);
            media.classList.remove("hidden");
          } else if (media) {
            media.classList.add("hidden");
            media.replaceChildren();
          }
          if (contentEl) {
            contentEl.textContent = res.item.content_text || tr("library.emptyContent");
            contentEl.classList.remove("hidden");
          }
        }
        const dl = $("lib-modal-download");
        dl.href = downloadUrl;
        dl.download = res.item.filename || `${res.item.title}.md`;
        dl.classList.remove("hidden");
        openModal("modal-library");
      });
      list.appendChild(card);
    }
  }

  function diffHeaderPath(header, prefix) {
    let name = header.slice(4).split("\t")[0];
    if (name === "/dev/null") return "";
    if (name.startsWith('"') && name.endsWith('"')) {
      // Git quotes UTF-8 bytes as octal escapes in patch headers.
      const bytes = [];
      const encoder = new TextEncoder();
      const escaped = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, "\\": 92 };
      for (const part of name.slice(1, -1).match(/\\[0-7]{3}|\\.|[^\\]/gu) || []) {
        if (part.length === 4 && part[0] === "\\") bytes.push(parseInt(part.slice(1), 8));
        else if (part[0] === "\\") bytes.push(escaped[part[1]]);
        else bytes.push(...encoder.encode(part));
      }
      name = new TextDecoder().decode(Uint8Array.from(bytes));
    }
    return name.startsWith(prefix) ? name.slice(prefix.length) : name;
  }

  function parseReviewDiff(diff) {
    let oldPath = "", newPath = "", hunkHeader = "", section = "", revision = "";
    let oldLine = 0, newLine = 0;
    return diff.split("\n").map((lineText) => {
      if (lineText.startsWith("### ") || lineText.startsWith("diff --git ")) {
        if (lineText.startsWith("### ")) {
          section = lineText;
          revision = "";
        } else {
          revision = lineText;
        }
        oldPath = newPath = hunkHeader = "";
      }
      const hunk = lineText.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (hunk) {
        hunkHeader = lineText;
        oldLine = Number(hunk[1]);
        newLine = Number(hunk[2]);
      } else if (hunkHeader && /^[ +\-]/.test(lineText)) {
        const removed = lineText.startsWith("-");
        const number = removed ? oldLine : newLine;
        if (!lineText.startsWith("+")) oldLine++;
        if (!removed) newLine++;
        const path = removed ? oldPath || newPath : newPath || oldPath;
        if (path) {
          const key = JSON.stringify([section, revision, path, hunkHeader, number, lineText]);
          return { path, lineText, hunkHeader, number, key };
        }
      } else if (!hunkHeader && lineText.startsWith("--- ")) {
        oldPath = diffHeaderPath(lineText, "a/");
      } else if (!hunkHeader && lineText.startsWith("+++ ")) {
        newPath = diffHeaderPath(lineText, "b/");
      }
      return { lineText, heading: Boolean(hunk) || lineText.startsWith("### ") };
    });
  }

  function renderReviewDiff(diff, threadId) {
    const lang = i18n?.getLang();
    if (displayedDiff?.threadId === threadId && displayedDiff.diff === diff && displayedDiff.lang === lang) return;
    const rows = parseReviewDiff(diff);
    displayedDiff = { threadId, diff, rows, lang };
    $("diff-viewer").innerHTML = rows.map((row, index) => {
      const { path, lineText, heading } = row;
      const added = lineText.startsWith("+") && (path || !lineText.startsWith("+++"));
      const removed = lineText.startsWith("-") && (path || !lineText.startsWith("---"));
      const lineClass = heading ? " diff-line-hunk" : added ? " diff-line-add" : removed ? " diff-line-del" : "";
      if (!path) {
        return `<div class="diff-review-meta${lineClass}">${escHtml(lineText)}</div>`;
      }
      const label = tr("changes.reviewAdd", { path, line: row.number });
      return `<div class="diff-review-line" data-review-line="${index}">
        <button type="button" class="diff-review-add" aria-label="${escHtml(label)}" title="${escHtml(label)}">+</button>
        <code class="diff-review-code${lineClass}">${escHtml(lineText)}</code>
      </div>`;
    }).join("");
    renderDiffReview();
  }

  function renderDiffReview(focus = false) {
    const thread = getDiffThread();
    const threadId = thread?.id;
    const draft = diffReviewDrafts.get(threadId);
    const tray = $("diff-review-tray");
    const viewer = $("diff-viewer");
    const { notes = [], editor, sending } = draft || {};
    viewer.querySelector(".diff-review-editor")?.remove();
    const lineIndex = editor && displayedDiff?.threadId === threadId
      ? displayedDiff.rows.findIndex((row) => row.key === editor.anchor.key)
      : -1;
    const line = lineIndex >= 0 ? viewer.querySelector(`[data-review-line="${lineIndex}"]`) : null;
    tray.classList.toggle("hidden", !notes.length && (!editor || Boolean(line)));
    const sendLabel = tr(notes.length === 1 ? "changes.reviewSendOne" : "changes.reviewSend", { n: notes.length });
    tray.innerHTML = `
      <div class="diff-review-toolbar">
        <strong>${escHtml(tr("changes.reviewDraft"))}</strong>
        ${notes.length ? `<button type="button" id="diff-review-send" class="btn btn-primary btn-xs" ${sending || editor || isRuntimeSaving(threadId) ? "disabled" : ""}>${escHtml(sendLabel)}</button>` : ""}
      </div>
      ${notes.map(({ anchor, text }, index) => `
        <div class="diff-review-note" data-review-note="${index}">
          <code>${escHtml(`${anchor.path}:${anchor.number} · ${anchor.lineText}`)}</code>
          <p>${escHtml(text)}</p>
          <div class="diff-review-controls">
            <button type="button" class="btn btn-ghost btn-xs diff-review-edit" ${sending ? "disabled" : ""}>${escHtml(tr("preview.edit"))}</button>
            <button type="button" class="btn btn-ghost btn-xs diff-review-remove" ${sending || editor?.index === index ? "disabled" : ""}>${escHtml(tr("changes.reviewRemove"))}</button>
          </div>
        </div>`).join("")}`;
    if (!editor) return;
    const note = tray.querySelector(`[data-review-note="${editor.index}"]`);
    const form = applyNoAutofillAttrs(document.createElement("form"));
    form.className = "diff-review-editor";
    form.innerHTML = `
      ${!note && !line ? `<code>${escHtml(`${editor.anchor.path}:${editor.anchor.number} · ${editor.anchor.lineText}`)}</code>` : ""}
      <textarea name="diff-review-comment" class="diff-review-input" rows="2" autocomplete="off" data-1p-ignore data-lpignore="true" data-bwignore="true" data-protonpass-ignore="true" data-form-type="other" aria-label="${escHtml(tr("changes.reviewComment"))}" placeholder="${escHtml(tr("changes.reviewComment"))}"></textarea>
      <div class="diff-review-controls">
        <button type="button" class="btn btn-ghost btn-xs diff-review-cancel">${escHtml(tr("action.cancel"))}</button>
        <button type="submit" class="btn btn-primary btn-xs diff-review-save">${escHtml(tr(editor.index === undefined ? "changes.reviewAddDraft" : "changes.reviewSave"))}</button>
      </div>`;
    if (note) note.appendChild(form);
    else if (line) line.after(form);
    else tray.appendChild(form);
    const textarea = form.querySelector("textarea");
    const save = form.querySelector(".diff-review-save");
    textarea.value = editor.text;
    save.disabled = !editor.text.trim();
    const close = () => {
      draft.editor = null;
      renderDiffReview();
      if (note) tray.querySelector(`[data-review-note="${editor.index}"] .diff-review-edit`)?.focus();
      else line?.querySelector(".diff-review-add")?.focus({ preventScroll: true });
    };
    textarea.addEventListener("input", () => {
      editor.text = textarea.value;
      save.disabled = !editor.text.trim();
    });
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      const text = textarea.value.trim();
      if (!text || threadId !== getDiffThread()?.id) return;
      const item = { anchor: editor.anchor, text };
      if (editor.index === undefined) draft.notes.push(item);
      else draft.notes[editor.index] = item;
      close();
    });
    form.querySelector(".diff-review-cancel").addEventListener("click", close);
    form.addEventListener("keydown", (event) => {
      if (event.key !== "Escape" || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      event.stopPropagation();
      close();
    });
    if (focus) textarea.focus();
  }

  function editReviewNote(anchor, index) {
    if (!anchor) return;
    const threadId = getDiffThread()?.id;
    if (!threadId) return;
    const draft = diffReviewDrafts.get(threadId) || { notes: [] };
    if (draft.sending) return;
    if (draft.editor) {
      $("modal-diff").querySelector(".diff-review-input")?.focus();
      return;
    }
    draft.editor = { anchor, index, text: draft.notes[index]?.text || "" };
    diffReviewDrafts.set(threadId, draft);
    renderDiffReview(true);
  }

  function formatDiffReview(notes) {
    const code = (value, maxLength) => {
      const text = value.length > maxLength ? value.slice(0, maxLength) + "…" : value;
      const ticks = "`".repeat(1 + Math.max(0, ...(text.match(/`+/g) || []).map((run) => run.length)));
      const pad = /^[` ]|[` ]$/.test(text) ? " " : "";
      return `${ticks}${pad}${text}${pad}${ticks}`;
    };
    const comments = notes.map(({ anchor, text }, index) => {
      const { path, lineText, hunkHeader, number } = anchor;
      const file = /[\r\n]/.test(path) ? JSON.stringify(path) : path;
      return [
        `### ${index + 1}. ${code(`${file}:${number}`, Infinity)}`,
        `> ${code(hunkHeader, 180)}`,
        `> ${code(lineText, 220)}`,
        "",
        text,
      ].join("\n");
    });
    return [tr("changes.reviewFollowup"), ...comments].join("\n\n");
  }

  async function sendDiffReview() {
    const thread = getDiffThread();
    const threadId = thread?.id;
    const draft = diffReviewDrafts.get(threadId);
    if (!threadId || !draft?.notes.length || draft.editor || draft.sending || state.busyComposers.has(threadId) ||
        isRuntimeSaving(threadId)) return;
    const targetPane = paneForThread(threadId) || focusedPane();
    draft.sending = true;
    renderDiffReview();
    const sent = await sendCurrentMessage(targetPane, isThreadRunning(thread) ? composerRunningSendMode(thread) : "auto", formatDiffReview(draft.notes));
    draft.sending = false;
    if (sent) diffReviewDrafts.delete(threadId);
    if (getDiffThread()?.id === threadId) renderDiffReview();
  }

  async function refreshDiff() {
    const request = ++diffRequest;
    const t = getDiffThread();
    const sum = $("diff-summary");
    const viewer = $("diff-viewer");
    syncDiffScopeUI();
    if (!t) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("changes.selectThreadHint");
      renderDiffReview();
      return;
    }
    $("diff-branch-label").textContent = t.branch_name
      ? tr("changes.branchDiff", { branch: t.branch_name })
      : tr("changes.workspaceDiff");
    if (t.role === "worker" && t.branch_name && !t.worktree_cleaned) {
      $("diff-actions").classList.remove("hidden");
    } else {
      $("diff-actions").classList.add("hidden");
    }
    if (t.worktree_cleaned) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("land.cleaned");
      renderDiffReview();
      return;
    }
    if (sum.dataset.threadId !== t.id) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("changes.loading");
      renderDiffReview();
    }
    try {
      const d = await apiJson(`/api/threads/${t.id}/diff`);
      if (getDiffThread()?.id !== t.id || request !== diffRequest) return;
      sum.dataset.threadId = t.id;
      if (!d.is_git) {
        displayedDiff = null;
        sum.innerHTML = `<span>${escHtml(tr("changes.notGit"))}</span>`;
        viewer.textContent = tr("changes.noDiffAvailable");
        renderDiffReview();
        return;
      }
      sum.innerHTML =
        `<div><strong>${escHtml(d.branch)}</strong> · ${escHtml(tr("changes.aheadCommits", { n: d.ahead_commits }))} · <span class="diff-add">+${d.additions}</span> <span class="diff-del">-${d.deletions}</span></div>` +
        (d.files || [])
          .map(
            (f) =>
              `<button type="button" class="diff-file-row" data-file-path="${escPathAttribute(f.path)}"><span title="${escHtml(f.path)}">${escHtml(f.path)}</span><span>${
                f.untracked
                  ? escHtml(tr("changes.newFile"))
                  : `<span class="diff-add">+${f.additions}</span> <span class="diff-del">-${f.deletions}</span>`
              }</span></button>`
          )
          .join("");
      if (!d.diff) {
        displayedDiff = null;
        viewer.textContent = tr("changes.cleanTree");
        renderDiffReview();
      } else {
        renderReviewDiff(d.diff, t.id);
      }
    } catch (err) {
      if (getDiffThread()?.id !== t.id || request !== diffRequest) return;
      displayedDiff = null;
      viewer.textContent = tr("changes.loadFailed", { msg: err.message });
      renderDiffReview();
    }
  }

export {
  displayedDiff, getDiffThread, syncDiffScopeUI, openDiffModal, renderProjectPageHeader,
  ensureProjectPageTabData, setProjectPageTab, openProjectPage, openProjectPageForProject, closeProjectPage,
  viewingChannels, refreshProjectChannels, renderMemory, removePendingLibraryUpload, renderLibrary,
  renderDiffReview, editReviewNote, sendDiffReview, refreshDiff,
};
