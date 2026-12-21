import { $, state, shared, conversationPanes, escHtml, tr, CLOSE_SVG } from "./state.js";
import { bridgeById, populateBridges, runtimeDrivers } from "./bridges.js";
import { findCatalogModel, groupedVariantEffort, isGroupedEffortModel, supportedEffortsForModel, effortDisplayLabel } from "./runtime-picker.js";
import { apiJson, fmtTokens } from "./format.js";
import { getThreadLookup, renderMarkdown, toast } from "./markdown.js";
import { bindMessageActions } from "./message-element.js";
import { formatWorkDuration } from "./work-trace.js";
import { closeModal } from "./modals.js";
import { setSidebarOpen } from "./shell.js";
import { renderSidebarThreads } from "./sidebar-threads.js";
import { closeWorkerConversation, selectThread, writeThreadLocation } from "./navigation.js";
import { layoutConversations } from "./panes.js";
import { setNotesFront } from "./notes-pane.js";

function setMode(compare) {
  $("btn-single-worker").setAttribute("aria-pressed", String(!compare));
  $("btn-compare").setAttribute("aria-pressed", String(compare));
  $("thread-form").classList.toggle("hidden", compare);
  $("compare-form").classList.toggle("hidden", !compare);
  if (compare && !$("compare-rows").children.length) {
    $("compare-title").value = $("tf-title").value;
    $("compare-prompt").value = $("tf-brief").value;
    addCandidate();
    addCandidate();
  }
}

function resetCompareForm() {
  setMode(false);
  $("compare-form").reset();
  $("compare-rows").replaceChildren();
  $("compare-options").open = false;
}

function updateRowControls() {
  const rows = $("compare-rows").children;
  $("compare-add").disabled = rows.length >= 4;
  for (const row of rows) row.querySelector("button").disabled = rows.length <= 2;
}

function runtime(row) {
  const driver = row.querySelector(".compare-driver").value;
  const model = row.querySelector(".compare-model").value;
  const effort = row.querySelector(".compare-effort").value;
  const bridge = row.querySelector(".compare-bridge").value;
  const found = findCatalogModel(driver, model, { bridge_id: bridge });
  const variant = found?.model.effort_models?.[effort];
  return { driver, model: variant || model, effort: variant ? "" : effort, bridge: bridge || "local" };
}

function addCandidate() {
  const rows = $("compare-rows");
  if (rows.children.length >= 4) return;
  const row = document.createElement("div");
  row.className = "compare-row";
  const field = (name, key, required = false) => {
    const label = document.createElement("label");
    label.className = "field";
    const text = document.createElement("span");
    text.dataset.i18n = key;
    text.textContent = tr(key);
    const select = document.createElement("select");
    select.className = "select-input compare-" + name;
    select.required = required;
    label.append(text, select);
    row.append(label);
    return select;
  };
  const bridge = field("bridge", "bridge.label");
  const driver = field("driver", "thread.runtimeLabel", true);
  const model = field("model", "thread.modelLabel", true);
  const effort = field("effort", "composer.effortTitle");
  const remove = document.createElement("button");
  remove.type = "button";
  remove.className = "icon-btn";
  remove.innerHTML = CLOSE_SVG;
  remove.setAttribute("aria-label", tr("compare.remove"));
  remove.onclick = () => { row.remove(); updateRowControls(); };
  row.append(remove);

  const project = state.activeProject;
  populateBridges(bridge);
  for (const option of [...bridge.options]) {
    if (option.value && bridgeById(option.value)?.status !== "online") option.remove();
  }
  if ([...bridge.options].some(o => o.value === project.default_bridge_id)) bridge.value = project.default_bridge_id;
  const target = () => ({ bridge_id: bridge.value });
  const drivers = () => runtimeDrivers(target()).filter(d => d.available !== false && d.models?.some(m => m.id));
  const refreshEfforts = () => {
    const match = findCatalogModel(driver.value, model.value, target());
    const grouped = isGroupedEffortModel(match?.model);
    const values = supportedEffortsForModel(driver.value, model.value, target());
    const preferred = driver.value === project.worker_driver ? project.worker_effort : "";
    const saved = findCatalogModel(driver.value, project.worker_model, target());
    const tier = grouped && saved?.model.id === model.value ? groupedVariantEffort(saved, preferred) : preferred;
    effort.replaceChildren(...(grouped ? values : ["", ...values]).map(v => new Option(effortDisplayLabel(v), v)));
    effort.disabled = !values.length;
    if (values.includes(tier)) effort.value = tier;
    else if (grouped) effort.value = match.model.default_effort || values[0];
  };
  const refreshModels = () => {
    const list = drivers().find(d => d.id === driver.value)?.models || [];
    model.replaceChildren(...list.filter(m => m.id).map(m => new Option(m.label || m.id, m.id)));
    const saved = findCatalogModel(driver.value, project.worker_model, target());
    if (driver.value === project.worker_driver && saved?.model.id) model.value = saved.model.id;
    refreshEfforts();
  };
  const refreshDrivers = () => {
    const list = drivers();
    driver.replaceChildren(...list.map(d => new Option(d.label || d.id, d.id)));
    if (!list.length) driver.add(new Option(tr("bridge.noDrivers"), ""));
    if (list.some(d => d.id === project.worker_driver)) driver.value = project.worker_driver;
    refreshModels();
  };
  bridge.onchange = refreshDrivers;
  driver.onchange = refreshModels;
  model.onchange = refreshEfforts;
  refreshDrivers();
  // Prefer distinct defaults. Blind letters are assigned by the server after shuffling.
  const taken = new Set([...rows.children].map(r => JSON.stringify(runtime(r))));
  if (taken.has(JSON.stringify(runtime(row)))) {
    const next = drivers().find(d => ![...rows.children].some(r => runtime(r).driver === d.id));
    if (next) { driver.value = next.id; refreshModels(); }
    else {
      for (const opt of model.options) {
        model.value = opt.value;
        refreshEfforts();
        if (!taken.has(JSON.stringify(runtime(row)))) break;
      }
    }
  }
  rows.append(row);
  updateRowControls();
}

function wireCompare() {
  $("btn-single-worker").onclick = () => setMode(false);
  $("btn-compare").onclick = () => setMode(true);
  $("compare-add").onclick = addCandidate;
  $("compare-form").onsubmit = async event => {
    event.preventDefault();
    const project = $("thread-form").dataset.projectId;
    const visit = state.projectVisit;
    const button = event.currentTarget.querySelector('[type="submit"]');
    if (button.disabled || project !== state.activeProjectId) return;
    button.disabled = true;
    try {
      const body = {
        title: $("compare-title").value.trim(), prompt: $("compare-prompt").value, mode: "read_only",
        blind: $("compare-blind").checked, strict_sandbox: $("compare-strict").checked,
        require_diverse_families: $("compare-diverse").checked,
        candidates: [...$("compare-rows").children].map(runtime),
      };
      const { comparison } = await apiJson(`/api/projects/${project}/comparisons`, { method: "POST", body: JSON.stringify(body) });
      if (project !== state.activeProjectId || visit !== state.projectVisit) return;
      closeModal("modal-thread");
      updateComparison(comparison);
      openComparison(comparison.comparison_id);
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    } finally {
      button.disabled = false;
    }
  };
}

const groups = new Map();
let listRequest;
let comparisonView;
const isBlind = g => g.blind && !g.revealed_at;
const comparisonTitle = g => g.title === "Worker comparison" ? tr("compare.fallback") : g.title;
const letterOf = c => String.fromCharCode(65 + c.slot_index);
const candidateName = c => tr("compare.candidate", { letter: letterOf(c) });
const statusText = status => tr({
  running: "compare.running", ready: "compare.ready", cancelled: "compare.cancelled",
  resolved: "status.resolved", done: "tasks.status.done", error: "tasks.status.error",
}[status]);
const dot = status => `<i class="compare-dot ${escHtml(status)}" title="${escHtml(statusText(status))}"></i>`;

function badge(g) {
  if (g.winner_candidate_id === "none") return tr("compare.none");
  const winner = g.candidates.find(c => c.candidate_id === g.winner_candidate_id);
  if (winner) return tr("compare.winner", { letter: letterOf(winner) });
  if (g.status === "cancelled") return statusText(g.status);
  return tr(isBlind(g) ? "compare.blind" : "compare.revealed");
}

// Keep only summaries in the rail. An older list response must not undo
// a reveal or resolution delivered while the request was in flight.
function remember(g) {
  if (g.project_id !== state.activeProjectId || groups.get(g.comparison_id)?.updated_at > g.updated_at) return;
  const { prompt, resolution_summary, ...summary } = g;
  summary.candidates = (g.candidates || []).map(({ raw_output, ...candidate }) => candidate);
  groups.set(g.comparison_id, summary);
}

async function refreshComparisons(project) {
  listRequest?.abort();
  for (const [id, g] of groups) if (project !== g.project_id) groups.delete(id);
  const request = listRequest = new AbortController();
  const previous = new Map(groups);
  try {
    const { comparisons } = await apiJson(`/api/projects/${project}/comparisons`, { signal: request.signal });
    if (request.signal.aborted || project !== state.activeProjectId) return;
    for (const [id, saved] of previous) if (groups.get(id) === saved) groups.delete(id);
    for (const g of comparisons || []) remember(g);
    renderSidebarThreads();
    if (comparisonView) void loadComparison(comparisonView);
  } catch (err) {
    if (!request.signal.aborted && project === state.activeProjectId) toast(tr("error.generic", { msg: err.message }));
  }
}

function updateComparison(g) {
  remember(g);
  renderSidebarThreads();
  if (comparisonView?.id === g.comparison_id) void loadComparison(comparisonView);
}

function comparisonRows() {
  return [...groups.values()].filter(g => g.project_id === state.activeProjectId && g.candidates.length)
    .sort((a, b) => b.updated_at.localeCompare(a.updated_at));
}

function comparisonCard(g, existing) {
  const node = existing || document.createElement("button");
  node.type = "button";
  node.dataset.comparisonId = g.comparison_id;
  const selected = comparisonView?.id === g.comparison_id ||
    g.candidates.some(c => c.thread_id === conversationPanes.worker?.activeThreadId);
  node.className = "compare-card" + (selected ? " selected" : "");
  node.setAttribute("aria-pressed", String(selected));
  const content = `<strong>${escHtml(comparisonTitle(g))}</strong><span class="compare-line">${g.candidates.map(c =>
    `<span title="${escHtml(candidateName(c) + " · " + statusText(c.status))}">${dot(c.status)}${letterOf(c)}</span>`).join("")}
    <span class="compare-tag">${escHtml(badge(g))}</span></span>`;
  if (node.innerHTML !== content) node.innerHTML = content;
  node.onclick = () => openComparison(g.comparison_id);
  return node;
}

function clearComparison() {
  if (!comparisonView) return;
  comparisonView.read?.abort();
  comparisonView.inspect.abort();
  comparisonView.root.remove();
  conversationPanes.worker.root.classList.remove("comparing");
  conversationPanes.worker.comparisonId = null;
  comparisonView = null;
}

function openComparison(id) {
  if (!groups.has(id)) return;
  closeWorkerConversation({ deferSidebar: true });
  // A reconnect must never restore the previously inspected candidate under the pane.
  const owner = conversationPanes.coordinator.activeThreadId;
  if (owner) writeThreadLocation(owner, false);
  setSidebarOpen(false);
  setNotesFront(false);
  const worker = conversationPanes.worker;
  const root = document.createElement("section");
  root.className = "compare-pane";
  comparisonView = { id, root, index: 0, inspect: new AbortController() };
  worker.comparisonId = id;
  worker.root.classList.add("comparing");
  worker.root.append(root);
  shared.focusedPaneName = "worker";
  layoutConversations();
  renderSidebarThreads();
  renderComparison();
  void loadComparison(comparisonView);
}

async function loadComparison(current) {
  current.read?.abort();
  const request = current.read = new AbortController();
  try {
    const { comparison } = await apiJson(`/api/comparisons/${current.id}`, { signal: request.signal });
    if (request.signal.aborted || comparisonView !== current) return;
    current.detail = comparison;
    current.error = "";
    remember(comparison);
    renderSidebarThreads();
    renderComparison();
  } catch (err) {
    if (request.signal.aborted) return;
    current.error = err.message;
    renderComparison();
  }
}

async function decide(action, winner) {
  const current = comparisonView;
  if (!current || current.saving) return;
  current.saving = true;
  const body = winner ? {
    winner_candidate_id: winner, resolve_threads: true, summary: current.root.querySelector(".compare-note")?.value.trim() || "",
  } : {};
  current.root.querySelectorAll("[data-decision]").forEach(b => b.disabled = true);
  try {
    const { comparison } = await apiJson(`/api/comparisons/${current.id}/${action}`, {
      method: "POST", body: JSON.stringify(body),
    });
    remember(comparison);
    renderSidebarThreads();
    if (comparisonView === current) await loadComparison(current);
  } catch (err) {
    toast(tr("error.generic", { msg: err.message }));
    if (comparisonView === current) await loadComparison(current);
  } finally {
    current.saving = false;
    current.root.querySelectorAll("[data-decision]").forEach(b => b.disabled = false);
  }
}

function metrics(c) {
  const done = c.status !== "running";
  const tokens = done && (c.input_tokens || c.output_tokens || c.cache_read_tokens || c.cache_creation_tokens);
  const values = [
    [tr("compare.duration"), done && c.worked_ms > 0 ? formatWorkDuration(c.worked_ms) : "—"],
    [tr("compare.input"), tokens ? fmtTokens(c.input_tokens) : "—"],
    [tr("compare.output"), tokens ? fmtTokens(c.output_tokens) : "—"],
    [tr("compare.cache"), tokens ? fmtTokens(c.cache_read_tokens + c.cache_creation_tokens) : "—"],
    [tr("compare.cost"), done && c.cost_usd > 0 ? "$" + Number(c.cost_usd.toPrecision(3)) : "—"],
  ];
  return `<dl class="compare-metrics">${values.map(([key, value]) =>
    `<div><dt>${key}</dt><dd>${escHtml(String(value))}</dd></div>`).join("")}</dl>`;
}

function candidateColumn(g, c) {
  const letter = letterOf(c);
  const match = !isBlind(g) && findCatalogModel(c.driver, c.model, c);
  const effort = c.effort || match?.variantEffort;
  const title = isBlind(g) ? candidateName(c) : [c.driver, c.model, effort].filter(Boolean).join(" · ");
  const bridge = !isBlind(g) && c.bridge_id && (bridgeById(c.bridge_id)?.name || c.bridge_id);
  const notice = c.runtime_notice;
  const warning = !notice ? "" : notice.workspace_changed || notice.reason === "workspace_changed" ?
    tr("compare.workspace") : ["quota_exhausted", "pinned"].includes(notice.reason) ? tr("compare.quota") : tr("compare.notice");
  const winner = c.candidate_id === g.winner_candidate_id;
  return `<article class="compare-column${winner ? " winner" : ""}">
    <header class="${isBlind(g) ? "" : "named"}">
      <div class="compare-line"><strong>${isBlind(g) ? "" : letter + " · "}${escHtml(title)}</strong>
        <span class="compare-state">${dot(c.status)}${statusText(c.status)}</span></div>
      ${bridge ? `<span class="compare-tag">${tr("bridge.label")} · ${escHtml(bridge)}</span>` : ""}
      ${metrics(c)}
    </header>
    <div class="compare-output" tabindex="0">
      ${warning ? `<p class="compare-warning">${warning}</p>` : ""}
      <div class="md-body"></div>
    </div>
    <footer class="compare-line">
      <button class="btn btn-ghost btn-xs" data-inspect>${tr("compare.inspect")}</button>
      ${winner ? `<span class="compare-tag">${badge(g)}</span>` : ""}
      ${g.status === "ready" ? `<button class="btn btn-primary btn-sm" data-decision="resolve" data-winner="${escHtml(c.candidate_id)}">${tr("compare.pick", { letter })}</button>` : ""}
    </footer>
  </article>`;
}

function bindColumns(current, g) {
  const columns = current.root.querySelector(".compare-columns");
  const tabs = [...current.root.querySelectorAll(".compare-tabs button")];
  const select = index => {
    current.index = index;
    tabs.forEach((tab, i) => tab.setAttribute("aria-pressed", String(i === index)));
  };
  tabs.forEach((tab, i) => {
    tab.onclick = () => {
      select(i);
      columns.scrollTo({ left: i * columns.clientWidth, behavior: "smooth" });
    };
  });
  columns.onscroll = () => {
    if (columns.clientWidth && columns.scrollWidth > columns.clientWidth) select(Math.round(columns.scrollLeft / columns.clientWidth));
  };
  select(Math.min(current.index, tabs.length - 1));
  if (current.index > 0) columns.scrollLeft = current.index * columns.clientWidth;
  const lookup = getThreadLookup();
  columns.querySelectorAll(".compare-column").forEach((column, i) => {
    const c = g.candidates[i];
    const body = column.querySelector(".md-body");
    const context = { projectId: g.project_id, threadId: c.thread_id };
    if (c.raw_output) {
      body.innerHTML = renderMarkdown(c.raw_output, lookup, context);
      bindMessageActions(body, context);
    } else {
      body.classList.add("compare-empty");
      body.textContent = tr(c.status === "running" ? "compare.waiting" : "compare.empty");
    }
    column.querySelector("[data-inspect]").onclick = async () => {
      if (!state.threads.some(t => t.id === c.thread_id)) {
        try {
          const { thread } = await apiJson(`/api/threads/${c.thread_id}`, { signal: current.inspect.signal });
          if (comparisonView !== current) return;
          if (!state.threads.some(t => t.id === thread.id)) state.threads.push(thread);
        } catch (err) {
          if (err.name !== "AbortError") toast(tr("error.generic", { msg: err.message }));
          return;
        }
      }
      void selectThread(c.thread_id, { pushHistory: true });
    };
  });
}

function renderComparison() {
  if (!comparisonView) return;
  const { root, detail: g, error } = comparisonView;
  const promptOpen = root.querySelector("details")?.open;
  const noteEl = root.querySelector(".compare-note");
  const note = noteEl?.value || "";
  const selection = noteEl && document.activeElement === noteEl
    ? [noteEl.selectionStart, noteEl.selectionEnd, noteEl.selectionDirection] : null;
  const scroll = [...root.querySelectorAll(".compare-output")].map(el => el.scrollTop);
  const title = comparisonTitle(g || groups.get(comparisonView.id) || { title: tr("compare.fallback") });
  const header = `<div class="compare-line compare-heading">
    <h2 id="compare-heading">${escHtml(title)}</h2>
    ${g ? `<span class="compare-tag">${statusText(g.status)}</span>` : ""}
    <span class="compare-tag">${tr("worker.readOnly")}</span>
    <button type="button" class="icon-btn" data-close-compare aria-label="${tr("action.close")}">${CLOSE_SVG}</button>
  </div>`;
  root.innerHTML = header;
  root.querySelector("[data-close-compare]").onclick = () => closeWorkerConversation({ focus: true, navigate: true, rememberClosed: true });
  if (error || !g) {
    root.insertAdjacentHTML("beforeend", `<div class="compare-empty">${escHtml(error || tr("compare.loading"))}
      ${error ? `<button class="btn btn-ghost btn-sm">${tr("compare.retry")}</button>` : ""}</div>`);
    if (error) root.querySelector(".compare-empty button").onclick = () => void loadComparison(comparisonView);
    return;
  }
  root.insertAdjacentHTML("beforeend", `
    <div class="compare-context">
      <div class="compare-line compare-tools">
        <details ${promptOpen ? "open" : ""}>
          <summary>${tr("compare.prompt")} ${g.base_sha ? `<code title="${escHtml(g.base_sha)}">${escHtml(g.base_sha.slice(0, 8))}</code>` : ""}</summary>
          <div>${escHtml(g.prompt || "")}</div>
        </details>
        ${g.status === "running" ? `<button class="btn btn-ghost btn-xs" data-decision="cancel">${tr("action.cancel")}</button>` : ""}
        ${isBlind(g) ? `<button class="btn btn-ghost btn-xs" data-decision="reveal">${tr("compare.reveal")}</button>` : ""}
        ${g.status === "ready" ? `<button class="btn btn-ghost btn-xs" data-decision="resolve" data-winner="none">${tr("compare.pickNone")}</button>` : ""}
        ${g.status === "resolved" ? `<span class="compare-tag">${badge(g)}</span>` : ""}
      </div>
      ${g.status === "ready" ? `<input class="compare-note" autocomplete="off" data-1p-ignore data-lpignore="true" data-bwignore="true" data-protonpass-ignore="true" data-form-type="other" placeholder="${tr("compare.note")}" aria-label="${tr("compare.note")}">` : ""}
      ${g.resolution_summary ? `<p>${escHtml(g.resolution_summary)}</p>` : ""}
    </div>
    <div class="compare-switch compare-tabs">${g.candidates.map(c => `<button>${candidateName(c)}</button>`).join("")}</div>
    <div class="compare-columns">${g.candidates.map(c => candidateColumn(g, c)).join("")}</div>`);
  if (g.status === "ready") {
    const input = root.querySelector(".compare-note");
    input.value = note;
    if (selection) {
      input.focus({ preventScroll: true });
      input.setSelectionRange(...selection);
    }
  }
  for (const button of root.querySelectorAll("[data-decision]")) {
    button.disabled = Boolean(comparisonView.saving);
    button.onclick = () => decide(button.dataset.decision, button.dataset.winner);
  }
  bindColumns(comparisonView, g);
  root.querySelectorAll(".compare-output").forEach((el, i) => el.scrollTop = scroll[i] || 0);
}


export {
  resetCompareForm, wireCompare, refreshComparisons, updateComparison,
  comparisonRows, comparisonCard, comparisonTitle, clearComparison, renderComparison,
};
