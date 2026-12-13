import {
  state, escHtml, tr, CHEVRON_SVG, TOOL_TERMINAL_SVG, TOOL_WEB_SVG, TOOL_FILE_SVG, TOOL_EDIT_SVG,
  TOOL_SEARCH_SVG, TOOL_WORKER_SVG, TOOL_GENERIC_SVG, workTraceUserChoice, openWorkToolGroups,
  toolCallsByThread, THREAD_ID,
} from "./state.js";
import { threadStatusDot } from "./thread-status.js";
import { getThreadLookup, threadRefInfo, renderMessageMarkdown } from "./markdown.js";
import { apiJson } from "./format.js";
import { syncMessageDispatchRows } from "./dispatch.js";
import { bindMessageActions } from "./message-element.js";
import { preview } from "./boot.js";

  let liveWorkTimerId = null;

  const DISPATCH_TOOL_RE = /(?:^|[:./_-])(?:spawn_worker_thread|message_worker_thread)$/;

  function extractThreadIdFromToolOutput(output, depth = 0) {
    if (output == null || depth > 3) return "";
    if (typeof output === "object") {
      if (typeof output.thread_id === "string" && THREAD_ID.test(output.thread_id)) {
        return output.thread_id;
      }
      if (Array.isArray(output.content)) {
        for (const entry of output.content) {
          const found = extractThreadIdFromToolOutput(entry?.text ?? entry, depth + 1);
          if (found) return found;
        }
      }
      if (typeof output.text === "string") {
        const found = extractThreadIdFromToolOutput(output.text, depth + 1);
        if (found) return found;
      }
      return "";
    }
    const raw = String(output).trim();
    if (!raw) return "";
    const firstChar = raw.charCodeAt(0);
    if (firstChar === 123 || firstChar === 91) {
      try {
        const parsed = JSON.parse(raw);
        const found = extractThreadIdFromToolOutput(parsed, depth + 1);
        if (found) return found;
      } catch {
        // Fall through to regex extraction for truncated/partial JSON strings.
      }
    }
    const m = raw.match(/\\?"thread_id\\?"\s*:\s*\\?"(thr_[a-zA-Z0-9_-]+)\\?"/);
    return m && THREAD_ID.test(m[1]) ? m[1] : "";
  }

  const WORK_TOOL_ICONS = {
    command: TOOL_TERMINAL_SVG,
    web: TOOL_WEB_SVG,
    read: TOOL_FILE_SVG,
    edit: TOOL_EDIT_SVG,
    search: TOOL_SEARCH_SVG,
    worker: TOOL_WORKER_SVG,
    tool: TOOL_GENERIC_SVG,
  };

  const WORK_STATUS_KEYS = {
    command: "work.statusCommand",
    web: "work.statusWeb",
    read: "work.statusRead",
    edit: "work.statusEdit",
    search: "work.statusSearch",
    worker: "work.statusWorker",
    tool: "work.statusTool",
  };

  const WORK_ACTION_KEYS = {
    command: {
      doneOne: "work.action.commandOne",
      doneMany: "work.action.commandMany",
      runOne: "work.action.commandRunningOne",
      runMany: "work.action.commandRunningMany",
    },
    web: {
      doneOne: "work.action.web",
      doneMany: "work.action.web",
      runOne: "work.action.webRunning",
      runMany: "work.action.webRunning",
    },
    read: {
      doneOne: "work.action.readOne",
      doneMany: "work.action.readMany",
      runOne: "work.action.readRunningOne",
      runMany: "work.action.readRunningMany",
    },
    edit: {
      doneOne: "work.action.editOne",
      doneMany: "work.action.editMany",
      runOne: "work.action.editRunningOne",
      runMany: "work.action.editRunningMany",
    },
    search: {
      doneOne: "work.action.search",
      doneMany: "work.action.search",
      runOne: "work.action.searchRunning",
      runMany: "work.action.searchRunning",
    },
    worker: {
      doneOne: "work.action.worker",
      doneMany: "work.action.worker",
      runOne: "work.action.workerRunning",
      runMany: "work.action.workerRunning",
    },
    tool: {
      doneOne: "work.action.toolOne",
      doneMany: "work.action.toolMany",
      runOne: "work.action.toolRunningOne",
      runMany: "work.action.toolRunningMany",
    },
  };

  function classifyWorkToolCategory(rawName, params) {
    const toolName = String(params?.ToolName || params?.tool_name || rawName || "").trim().toLowerCase();
    if (!toolName) return "tool";
    if (toolName.includes("command") || toolName === "bash" || toolName === "shell" || toolName === "exec" || toolName === "terminal") {
      return "command";
    }
    if (toolName.includes("web") || toolName.includes("url") || toolName.includes("fetch") || toolName.includes("browser")) {
      return "web";
    }
    if (DISPATCH_TOOL_RE.test(toolName) || toolName.includes("worker") || toolName.includes("report_to_coordinator") ||
        toolName.includes("sibling") || toolName === "update_plan") {
      return "worker";
    }
    if (toolName.includes("grep") || toolName.includes("ripgrep") || toolName.includes("search")) {
      return "search";
    }
    if (toolName.includes("write") || toolName.includes("edit") || toolName.includes("replace") ||
        toolName.includes("file_change") || toolName.includes("patch")) {
      return "edit";
    }
    if (toolName.includes("read") || toolName.includes("view") || toolName.includes("find") ||
        toolName.includes("glob") || toolName.includes("list") || toolName === "ls") {
      return "read";
    }
    return "tool";
  }

  function formatWorkDuration(ms) {
    const raw = Number(ms);
    if (!Number.isFinite(raw) || raw < 0) return tr("work.durSeconds", { s: 0 });
    if (raw > 0 && raw < 1000) return tr("work.durSubSecond");
    const totalSec = Math.floor(raw / 1000);
    if (totalSec < 60) return tr("work.durSeconds", { s: totalSec });
    const totalMin = Math.floor(totalSec / 60);
    const remSec = totalSec % 60;
    if (totalMin < 60) {
      if (remSec === 0) return tr("work.durMinutes", { m: totalMin });
      return tr("work.durMinutesSeconds", { m: totalMin, s: remSec });
    }
    const hours = Math.floor(totalMin / 60);
    const remMin = totalMin % 60;
    return tr("work.durHoursMinutes", { h: hours, m: remMin });
  }

  function activeStart(message) {
    const start = Date.parse(message.created_at);
    return message.waited_ms && Number.isFinite(start)
      ? new Date(start + message.waited_ms).toISOString()
      : message.created_at;
  }

  function formatElapsedSince(createdAtIso, nowMs = Date.now()) {
    const started = Date.parse(createdAtIso || "");
    if (!Number.isFinite(started)) return tr("work.durSeconds", { s: 0 });
    const elapsedSec = Math.max(0, Math.floor((nowMs - started) / 1000));
    return formatWorkDuration(elapsedSec * 1000);
  }

  function summarizeToolCalls(toolCalls) {
    let runningTool = null;
    let totalDur = 0;
    const dispatchedIds = [];
    const seenIds = new Set();

    for (const tc of toolCalls || []) {
      if (tc.status === "running") runningTool = tc;
      if (tc.duration_seconds) totalDur += Number(tc.duration_seconds) || 0;
      const rawName = String(tc.name || "");
      const toolName = String(tc.parameters?.ToolName || tc.parameters?.tool_name || rawName).trim().toLowerCase();

      if (DISPATCH_TOOL_RE.test(toolName)) {
        if (tc.status !== "error" && !tc.error) {
          const tid =
            extractThreadIdFromToolOutput(tc.output) ||
            tc.parameters?.thread_id ||
            tc.parameters?.Arguments?.thread_id ||
            "";
          if (tid && THREAD_ID.test(tid) && !seenIds.has(tid)) {
            seenIds.add(tid);
            const title =
              tc.parameters?.title ||
              tc.parameters?.Arguments?.title ||
              state.threads.find((x) => x.id === tid)?.title ||
              tid;
            dispatchedIds.push({ id: tid, title });
          }
        }
      }
    }

    return {
      runningTool,
      totalDur,
      dispatchedIds,
    };
  }

  function renderSingleToolCardHtml(tc) {
    const paramStr =
      typeof tc.parameters === "string"
        ? tc.parameters
        : JSON.stringify(tc.parameters || {}, null, 2);
    const preview =
      tc.parameters?.CommandLine ||
      tc.parameters?.command ||
      tc.parameters?.title ||
      tc.parameters?.Arguments?.title ||
      tc.parameters?.Path ||
      tc.parameters?.path ||
      tc.parameters?.query ||
      tc.parameters?.ToolName ||
      "";
    const dur = tc.duration_seconds ? ` · ${Number(tc.duration_seconds).toFixed(1)}s` : "";
    const outStr = String(tc.output || "");
    const displayName = tc.parameters?.ToolName || tc.name;
    const toolStatus = tc.status || "done";
    const toolLabel = toolStatus === "interrupted" ? tr("msg.toolInterrupted") : toolStatus;

    return `
      <details class="tool-card">
        <summary>
          <span class="tool-name">${escHtml(displayName)}</span>
          <span class="tool-preview">${escHtml(String(preview).slice(0, 90))}</span>
          <span class="tool-state ${escHtml(toolStatus)}">${escHtml(toolLabel + dur)}</span>
        </summary>
        <div class="tool-body"><strong>${escHtml(tr("msg.toolInput"))}</strong>\n${escHtml(paramStr)}${
      outStr ? `\n\n<strong>${escHtml(tr("msg.toolOutput"))}</strong>\n${escHtml(outStr)}` : ""
    }${tc.output_truncated ? `\n… ${escHtml(tr("msg.cachedOutputTruncated"))}` : ""
    }${tc.error ? `\n\n<strong>${escHtml(tr("msg.toolError"))}</strong>\n${escHtml(JSON.stringify(tc.error))}` : ""}</div>
      </details>
    `;
  }

  function toolCallsCount(message) {
    return message.tool_calls_count ?? message.tool_calls?.length ?? 0;
  }

  function hasWorkTrace(message) {
    return Boolean(
      (Array.isArray(message?.work_trace) && message.work_trace.length > 0) ||
      toolCallsCount(message) > 0 ||
      (typeof message?.thinking === "string" && message.thinking.trim())
    );
  }

  function formatLiveWorkStatus(message) {
    const info = summarizeToolCalls(message?.tool_calls);
    if (info.runningTool) {
      const cat = classifyWorkToolCategory(info.runningTool.name, info.runningTool.parameters || info.runningTool.input);
      return tr(WORK_STATUS_KEYS[cat] || "work.statusTool");
    }
    const trace = Array.isArray(message?.work_trace) ? message.work_trace : [];
    const last = trace[trace.length - 1];
    if (last?.kind === "thinking") return tr("work.statusThinking");
    if (!trace.length && !toolCallsCount(message) && !String(message?.content || "").trim()) {
      return tr("work.statusThinking");
    }
    return tr("work.statusWorking");
  }

  function formatSettledWorkLabel(message) {
    const ms = Number(message?.worked_ms) || 0;
    const hasDur = ms > 0;
    const duration = hasDur ? formatWorkDuration(ms) : "";
    if (message?.status === "error") {
      return hasDur ? tr("work.failedAfter", { duration }) : tr("work.failed");
    }
    if (isProgressOnly(message) && !message.work_trace?.some(isPublicCommentary)) {
      return hasDur ? tr("work.activityDuration", { duration }) : tr("work.activity");
    }
    return hasDur ? tr("work.workedFor", { duration }) : tr("work.trace");
  }

  function summarizeToolGroup(items) {
    const order = [];
    const counts = {};
    const runningCounts = {};
    let firstRunningCat = null;
    let hasError = false;

    for (const entry of items || []) {
      const call = entry.call || null;
      const name = call?.name || entry.tool_name || "tool";
      const params = call?.parameters || call?.input;
      const cat = classifyWorkToolCategory(name, params);
      if (!(cat in counts)) {
        order.push(cat);
        counts[cat] = 0;
        runningCounts[cat] = 0;
      }
      counts[cat]++;
      if (call?.status === "running") {
        runningCounts[cat]++;
        if (!firstRunningCat) firstRunningCat = cat;
      }
      if (call?.status === "error" || call?.error) hasError = true;
    }

    const clauses = order.map((cat) => {
      const spec = WORK_ACTION_KEYS[cat] || WORK_ACTION_KEYS.tool;
      const isRun = runningCounts[cat] > 0;
      const cnt = counts[cat];
      const key = isRun ? (cnt > 1 ? spec.runMany : spec.runOne) : (cnt > 1 ? spec.doneMany : spec.doneOne);
      return tr(key);
    });
    let label = clauses.join(tr("work.listSep"));
    if (label && /^[a-z]/.test(label)) {
      label = label[0].toUpperCase() + label.slice(1);
    }
    return {
      iconSvg: WORK_TOOL_ICONS[firstRunningCat || order[0] || "tool"] || TOOL_GENERIC_SVG,
      label,
      running: Boolean(firstRunningCat),
      hasError,
      count: (items || []).length,
    };
  }

  function buildWorkTraceTimeline(message) {
    const toolCalls = Array.isArray(message?.tool_calls) ? message.tool_calls : [];
    const toolById = new Map();
    for (const tc of toolCalls) {
      if (tc?.id) toolById.set(tc.id, tc);
    }
    const trace = Array.isArray(message?.work_trace) ? message.work_trace : [];
    const timeline = [];
    if (trace.length > 0) {
      const usedToolIds = new Set();
      let groupIndex = 0;
      let currentTools = null;
      const flushTools = () => {
        if (!currentTools || !currentTools.length) return;
        const key = currentTools[0]?.tool_id || `tg_${groupIndex}`;
        timeline.push({ kind: "tool_group", key, items: currentTools });
        groupIndex++;
        currentTools = null;
      };
      for (const item of trace) {
        if (!item || typeof item !== "object") continue;
        if (item.kind === "tool") {
          const toolId = String(item.tool_id || "");
          if (toolId) usedToolIds.add(toolId);
          (currentTools ||= []).push({
            tool_id: toolId,
            tool_name: item.tool_name || "",
            call: toolId ? (toolById.get(toolId) || null) : null,
          });
        } else if (item.kind === "commentary" || item.kind === "thinking") {
          const text = String(item.text || "").trim();
          if (!text) continue;
          flushTools();
          timeline.push({ kind: item.kind, id: item.id || "", text });
        }
      }
      for (const tc of toolCalls) {
        if (tc?.id && usedToolIds.has(tc.id)) continue;
        (currentTools ||= []).push({
          tool_id: tc?.id || "",
          tool_name: tc?.name || "",
          call: tc,
        });
      }
      flushTools();
      return timeline;
    }

    if (typeof message?.thinking === "string" && message.thinking.trim()) {
      timeline.push({ kind: "thinking", id: "legacy_thinking", text: message.thinking.trim() });
    }
    const count = toolCallsCount(message);
    if (count > 0) {
      timeline.push({
        kind: "legacy_tools",
        count,
        calls: toolCalls,
        omitted: Boolean(message.tool_calls_omitted),
      });
    }
    return timeline;
  }

  function workTraceSummaryHtml(message) {
    if (message.wait_started_ms) {
      return `<span class="work-trace-label">${escHtml(tr("status.waiting"))}</span>
        <span class="work-trace-caret fold-caret" aria-hidden="true">${CHEVRON_SVG}</span>`;
    }
    if (message?.status === "streaming") {
      const liveLabel = formatLiveWorkStatus(message);
      const elapsed = formatElapsedSince(activeStart(message));
      return `
        <span class="work-trace-label work-trace-shimmer">${escHtml(liveLabel)}</span>
        <span class="work-trace-sep" aria-hidden="true">·</span>
        <span class="work-trace-elapsed" data-started-at="${escHtml(activeStart(message) || "")}">${escHtml(elapsed)}</span>
        <span class="work-trace-caret fold-caret" aria-hidden="true">${CHEVRON_SVG}</span>
      `;
    }
    return `
      <span class="work-trace-label">${escHtml(formatSettledWorkLabel(message))}</span>
      <span class="work-trace-caret fold-caret" aria-hidden="true">${CHEVRON_SVG}</span>
    `;
  }

  function buildLiveStatusElement(message) {
    const row = document.createElement("div");
    row.className = "work-live-status";
    row.setAttribute("role", "status");
    row.setAttribute("aria-live", "polite");
    const sync = (nextMsg) => {
      if (nextMsg.wait_started_ms) {
        row.innerHTML = `<span class="work-trace-label">${escHtml(tr("status.waiting"))}</span>`;
        return;
      }
      const label = formatLiveWorkStatus(nextMsg);
      const elapsed = formatElapsedSince(activeStart(nextMsg));
      const labelEl = row.querySelector(".work-trace-label");
      const elapsedEl = row.querySelector(".work-trace-elapsed");
      if (labelEl && elapsedEl) {
        if (labelEl.textContent !== label) labelEl.textContent = label;
        if (elapsedEl.textContent !== elapsed) elapsedEl.textContent = elapsed;
      } else {
        row.innerHTML = `
          <span class="work-trace-label work-trace-shimmer">${escHtml(label)}</span>
          <span class="work-trace-sep" aria-hidden="true">·</span>
          <span class="work-trace-elapsed" data-started-at="${escHtml(activeStart(nextMsg) || "")}">${escHtml(elapsed)}</span>
        `;
      }
    };
    row._syncLiveStatus = sync;
    sync(message);
    return row;
  }

  function syncLiveWorkTimers() {
    if (typeof document === "undefined") return;
    const nodes = document.querySelectorAll(".work-trace-elapsed[data-started-at]");
    if (!nodes.length) {
      if (liveWorkTimerId !== null) {
        clearInterval(liveWorkTimerId);
        liveWorkTimerId = null;
      }
      return;
    }
    if (liveWorkTimerId === null) {
      liveWorkTimerId = setInterval(() => {
        const active = document.querySelectorAll(".work-trace-elapsed[data-started-at]");
        if (!active.length) {
          clearInterval(liveWorkTimerId);
          liveWorkTimerId = null;
          return;
        }
        const nowMs = Date.now();
        for (const el of active) {
          const next = formatElapsedSince(el.dataset.startedAt, nowMs);
          if (el.textContent !== next) el.textContent = next;
        }
      }, 1000);
    }
  }

  function buildDispatchedStrip(dispatchedIds, threadLookup) {
    if (!dispatchedIds.length) return null;
    const strip = document.createElement("div");
    strip.className = "dispatched-strip";
    strip.innerHTML = `<span>${escHtml(tr("msg.workersLabel"))}</span>`;
    for (const item of dispatchedIds) {
      const liveThread = threadLookup.get(item.id);
      const label = liveThread ? liveThread.title : item.title;
      const ref = threadRefInfo(item.id, threadLookup);
      const chip = document.createElement("button");
      chip.type = "button";
      chip.className = "dispatch-chip";
      chip.classList.toggle("is-missing", ref.missing);
      chip.dataset.jumpThread = item.id;
      chip.title = ref.title;
      chip.innerHTML = `${threadStatusDot(ref.status, ref.role)}<span class="dispatch-chip-title">${escHtml(label)}</span><span>↗</span>`;
      strip.appendChild(chip);
    }
    return strip;
  }

  function fetchMessageToolCalls(threadId, messageId) {
    if (!toolCallsByThread.has(threadId)) toolCallsByThread.set(threadId, new Map());
    const entries = toolCallsByThread.get(threadId);
    if (!entries.has(messageId)) {
      const path = `/api/threads/${encodeURIComponent(threadId)}/messages/${encodeURIComponent(messageId)}/tool-calls`;
      const entry = {};
      entry.request = apiJson(path).then((data) => {
        // Keep loaded calls across transcript snapshots and cached preview replacement.
        entry.loaded = {
          tool_calls: data.tool_calls,
          tool_calls_count: data.tool_calls_count,
          tool_calls_omitted: false,
        };
        return entry.loaded;
      }, (error) => {
        entries.delete(messageId);
        throw error;
      });
      entries.set(messageId, entry);
    }
    return entries.get(messageId).request;
  }

  function desiredWorkTraceOpen(message, fallbackOpen = false) {
    const choice = workTraceUserChoice.get(message.id);
    if (message.status === "streaming" && !message.wait_started_ms) {
      return choice ? choice === "open" : true;
    }
    if (choice) return choice === "open";
    return Boolean(fallbackOpen);
  }

  function isProgressOnly(message) {
    return message?.role === "assistant" && message.status === "done" &&
      !String(message.content || "").trim() && !message.attachments?.length;
  }

  function isPublicCommentary(item) {
    return item?.kind === "commentary" && typeof item.text === "string" && item.text.trim() !== "";
  }

  function buildCommentary(text, lookup, mediaContext, cacheable) {
    const el = document.createElement("div");
    el.className = "work-trace-commentary md-body";
    el.innerHTML = renderMessageMarkdown(text, lookup || getThreadLookup(), mediaContext, {
      cacheable,
      partitionBlocks: false,
    });
    return el;
  }

  function buildActivityElement(pane, message, threadLookup, open, opts = {}) {
    // A steer can close a segment with progress but no answer. Older transcripts
    // have no split marker, so use only the public text actually present.
    const progress = isProgressOnly(message) && message.work_trace?.filter(isPublicCommentary);
    if (!progress?.length) return buildActivityFold(pane, message, threadLookup, open, opts);

    const frag = document.createDocumentFragment();
    if (toolCallsCount(message) || message.work_trace.some(item => item?.kind === "tool" || item?.kind === "thinking")) {
      frag.appendChild(buildActivityFold(pane, message, threadLookup, open, opts));
    } else if (message.worked_ms > 0) {
      const label = document.createElement("div");
      label.className = "work-progress-label";
      label.textContent = formatSettledWorkLabel(message);
      frag.appendChild(label);
    }
    const body = document.createElement("div");
    body.className = "work-trace-body";
    const context = { projectId: state.activeProjectId, threadId: message.thread_id || pane.activeThreadId };
    for (const item of progress) {
      body.appendChild(buildCommentary(item.text.trim(), threadLookup, context, true));
    }
    frag.appendChild(body);
    return frag;
  }

  function buildActivityFold(pane, message, threadLookup, open, opts) {
    const threadId = message.thread_id || pane.activeThreadId;
    const hideDispatchStrip = Boolean(opts.hideDispatchStrip);
    if (message.tool_calls_omitted) {
      const cached = toolCallsByThread.get(threadId)?.get(message.id)?.loaded;
      if (cached) Object.assign(message, cached);
    }
    if (!hasWorkTrace(message)) return null;
    const info = summarizeToolCalls(message.tool_calls);
    const fold = document.createElement("details");
    const syncFoldClasses = (m) => {
      fold.className = "activity-fold work-trace";
      if (m.status === "streaming" && !m.wait_started_ms) fold.classList.add("is-live");
      else if (m.status === "error") fold.classList.add("is-failed");
    };
    syncFoldClasses(message);
    const summary = document.createElement("summary");
    summary.className = "work-trace-summary";
    summary.innerHTML = workTraceSummaryHtml(message);
    fold.appendChild(summary);

    let body = null;
    let loading = false;
    let retryRequired = false;
    let dispatchedKey = JSON.stringify(info.dispatchedIds);
    const isCurrent = () => fold.isConnected && pane.activeThreadId === threadId;

    function updateSummary(nextMsg) {
      syncFoldClasses(nextMsg);
      const nextHtml = workTraceSummaryHtml(nextMsg);
      if (nextMsg.status === "streaming" && !nextMsg.wait_started_ms) {
        const labelEl = summary.querySelector(":scope > .work-trace-label");
        const elapsedEl = summary.querySelector(":scope > .work-trace-elapsed");
        if (labelEl && elapsedEl) {
          const nextLabel = formatLiveWorkStatus(nextMsg);
          const nextElapsed = formatElapsedSince(activeStart(nextMsg));
          if (labelEl.textContent !== nextLabel) labelEl.textContent = nextLabel;
          if (elapsedEl.textContent !== nextElapsed) elapsedEl.textContent = nextElapsed;
          return;
        }
      }
      summary.innerHTML = nextHtml;
    }

    function captureOpenCards(root) {
      const map = new Map();
      if (!root) return map;
      root.querySelectorAll(".activity-tools-inner").forEach((innerEl, innerIdx) => {
        const key = innerEl.closest(".work-tool-group")?.dataset.groupKey || `__legacy_${innerIdx}`;
        const openIdx = new Set();
        Array.from(innerEl.children).forEach((child, index) => {
          if (child.classList.contains("tool-card") && child.open) openIdx.add(index);
        });
        if (openIdx.size) map.set(key, openIdx);
      });
      return map;
    }

    function renderToolStatusMarkup(innerEl) {
      if (loading) {
        innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
        return true;
      }
      if (retryRequired) {
        innerEl.innerHTML = `<div class="activity-tools-status" role="status">
          <span>${escHtml(tr("msg.toolCallsLoadFailed"))}</span>
          <button type="button" class="inline-open-btn activity-tools-retry">${escHtml(tr("msg.retryToolCalls"))}</button>
        </div>`;
        innerEl.querySelector("button")?.addEventListener("click", () => void loadTools());
        return true;
      }
      return false;
    }

    function renderBody(lookup) {
      if (!body) {
        body = document.createElement("div");
        body.className = "work-trace-body";
        fold.appendChild(body);
      }
      const openCards = captureOpenCards(body);
      const prevScrolls = new Map();
      body.querySelectorAll(".activity-tools-inner").forEach((innerEl, idx) => {
        if (innerEl.scrollTop) {
          const key = innerEl.closest(".work-tool-group")?.dataset.groupKey || `__legacy_${idx}`;
          prevScrolls.set(key, innerEl.scrollTop);
        }
      });
      const prevThinkScrolls = new Map();
      body.querySelectorAll(".work-trace-thinking[data-trace-id]").forEach((thinkEl) => {
        if (thinkEl.scrollTop) prevThinkScrolls.set(thinkEl.dataset.traceId, thinkEl.scrollTop);
      });

      const timeline = buildWorkTraceTimeline(message);
      const mediaContext = { projectId: state.activeProjectId, threadId };
      const cacheable = message.status !== "streaming";
      const msgOpenGroups = openWorkToolGroups.get(message.id);
      const frag = document.createDocumentFragment();

      for (const entry of timeline) {
        if (entry.kind === "commentary") {
          if (!isProgressOnly(message)) frag.appendChild(buildCommentary(entry.text, lookup, mediaContext, cacheable));
        } else if (entry.kind === "thinking") {
          const el = document.createElement("div");
          el.className = "work-trace-thinking activity-thinking";
          if (entry.id) el.dataset.traceId = entry.id;
          el.textContent = entry.text;
          frag.appendChild(el);
        } else if (entry.kind === "tool_group") {
          const meta = summarizeToolGroup(entry.items);
          const groupEl = document.createElement("details");
          groupEl.className = `work-tool-group${meta.running ? " is-running" : ""}`;
          groupEl.dataset.groupKey = entry.key;
          const groupSummary = document.createElement("summary");
          groupSummary.className = "work-tool-group-summary";
          groupSummary.innerHTML = `
            <span class="work-tool-ico" aria-hidden="true">${meta.iconSvg}</span>
            <span class="work-tool-label">${escHtml(meta.label)}</span>
          `;
          groupEl.appendChild(groupSummary);
          const innerEl = document.createElement("div");
          innerEl.className = "activity-tools-inner";
          const populateGroupCards = () => {
            if (message.tool_calls_omitted) {
              if (!renderToolStatusMarkup(innerEl)) {
                innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
              }
              return;
            }
            const calls = entry.items.map((it) => it.call || {
              id: it.tool_id,
              name: it.tool_name || "tool",
              parameters: {},
              output: "",
              status: "done",
            });
            innerEl.innerHTML = calls.map(renderSingleToolCardHtml).join("");
            const savedOpen = openCards.get(entry.key);
            if (savedOpen?.size) {
              Array.from(innerEl.children).forEach((child, index) => {
                if (savedOpen.has(index) && child.classList.contains("tool-card")) child.open = true;
              });
            }
            const savedScroll = prevScrolls.get(entry.key);
            if (savedScroll) innerEl.scrollTop = savedScroll;
          };
          groupEl.appendChild(innerEl);
          const isGroupOpen = Boolean(msgOpenGroups?.has(entry.key));
          groupEl.open = isGroupOpen;
          let syncedGroupOpen = isGroupOpen;
          if (isGroupOpen) populateGroupCards();
          groupEl.addEventListener("toggle", () => {
            if (groupEl.open === syncedGroupOpen) return;
            syncedGroupOpen = groupEl.open;
            let set = openWorkToolGroups.get(message.id);
            if (!set) {
              set = new Set();
              openWorkToolGroups.set(message.id, set);
            }
            if (groupEl.open) {
              set.add(entry.key);
              if (message.status === "streaming") workTraceUserChoice.set(message.id, "open");
              populateGroupCards();
              if (message.tool_calls_omitted && !retryRequired) void loadTools();
            } else {
              set.delete(entry.key);
              if (!set.size) openWorkToolGroups.delete(message.id);
            }
          });
          frag.appendChild(groupEl);
        } else if (entry.kind === "legacy_tools") {
          const innerEl = document.createElement("div");
          innerEl.className = "activity-tools-inner";
          if (message.tool_calls_omitted) {
            if (!renderToolStatusMarkup(innerEl)) {
              innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
            }
          } else {
            innerEl.innerHTML = (message.tool_calls || []).map(renderSingleToolCardHtml).join("");
            const savedOpen = openCards.get("__legacy_0");
            if (savedOpen?.size) {
              Array.from(innerEl.children).forEach((child, index) => {
                if (savedOpen.has(index) && child.classList.contains("tool-card")) child.open = true;
              });
            }
            const savedScroll = prevScrolls.get("__legacy_0");
            if (savedScroll) innerEl.scrollTop = savedScroll;
          }
          frag.appendChild(innerEl);
        }
      }
      body.replaceChildren(frag);
      if (prevThinkScrolls.size) {
        body.querySelectorAll(".work-trace-thinking[data-trace-id]").forEach((thinkEl) => {
          const saved = prevThinkScrolls.get(thinkEl.dataset.traceId);
          if (saved) thinkEl.scrollTop = saved;
        });
      }
      bindMessageActions(body, mediaContext);
    }

    async function loadTools() {
      if (!isCurrent() || !fold.open || loading) return;
      if (!message.tool_calls_omitted) {
        renderBody(getThreadLookup());
        return;
      }

      loading = true;
      retryRequired = false;
      renderBody(getThreadLookup());
      try {
        Object.assign(message, await fetchMessageToolCalls(threadId, message.id));
        if (!isCurrent()) return;
        const updated = summarizeToolCalls(message.tool_calls);
        updateSummary(message);
        if (hideDispatchStrip) {
          const wrap = fold.closest(".msg-wrap");
          if (wrap) syncMessageDispatchRows(wrap, message, getThreadLookup(), threadId);
        } else {
          const strip = buildDispatchedStrip(updated.dispatchedIds, getThreadLookup());
          if (strip) {
            const oldStrip = fold.nextElementSibling?.classList.contains("dispatched-strip") ? fold.nextElementSibling : null;
            if (oldStrip) oldStrip.remove();
            fold.after(strip);
            bindMessageActions(strip, { projectId: state.activeProjectId, threadId });
          }
        }
        if (fold.open) renderBody(getThreadLookup());
        else if (body) body.replaceChildren();
      } catch {
        if (!isCurrent()) return;
        retryRequired = true;
        loading = false;
        if (fold.open) renderBody(getThreadLookup());
        return;
      } finally {
        loading = false;
      }
    }

    fold._syncSummary = (nextMessage) => {
      message = nextMessage;
      updateSummary(message);
    };

    fold._syncActivity = (nextMessage, nextLookup) => {
      message = nextMessage;
      const nextInfo = summarizeToolCalls(message.tool_calls);
      updateSummary(message);
      if (fold.open) renderBody(nextLookup);
      const nextKey = JSON.stringify(nextInfo.dispatchedIds);
      if (nextKey !== dispatchedKey) {
        dispatchedKey = nextKey;
        const oldStrip = fold.nextElementSibling?.classList.contains("dispatched-strip") ? fold.nextElementSibling : null;
        if (oldStrip) oldStrip.remove();
        if (!hideDispatchStrip) {
          const nextStrip = buildDispatchedStrip(nextInfo.dispatchedIds, nextLookup);
          if (nextStrip) {
            fold.after(nextStrip);
            bindMessageActions(nextStrip, { projectId: state.activeProjectId, threadId });
          }
        }
      }
    };

    const initialOpen = desiredWorkTraceOpen(message, open);
    let syncedOpen = initialOpen;
    if (initialOpen) {
      fold.open = true;
      renderBody(threadLookup);
      if (message.tool_calls_omitted && !retryRequired) {
        queueMicrotask(() => {
          if (isCurrent() && fold.open) void loadTools();
        });
      }
    }

    fold.addEventListener("toggle", () => {
      if (fold.open === syncedOpen) return;
      syncedOpen = fold.open;
      workTraceUserChoice.set(message.id, fold.open ? "open" : "closed");
      if (!fold.open || !isCurrent()) return;
      renderBody(threadLookup);
      if (message.tool_calls_omitted && !retryRequired) void loadTools();
    });

    if (hideDispatchStrip) return fold;
    const strip = buildDispatchedStrip(info.dispatchedIds, threadLookup);
    if (!strip) return fold;
    const frag = document.createDocumentFragment();
    frag.append(fold, strip);
    return frag;
  }

export {
  summarizeToolCalls, toolCallsCount, hasWorkTrace, isPublicCommentary, buildLiveStatusElement, syncLiveWorkTimers,
  fetchMessageToolCalls, buildActivityElement,
};
