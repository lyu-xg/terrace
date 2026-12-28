import { $, state, escHtml, tr, isChatThread } from "./state.js";
import { apiJson } from "./format.js";
import { chatModeDrivers } from "./chat-mode.js";

let bridges = [];
let revision = 0;
let timer;
let editing;
const bridgeById = id => bridges.find(b => b.id === id);

function runtimeDrivers(thread) {
  if (isChatThread(thread)) return chatModeDrivers();
  if (!thread?.bridge_id) return state.catalog?.drivers || [];
  const caps = bridgeById(thread.bridge_id)?.capabilities;
  return (caps?.drivers || []).map(d => ({
    id: d.name, label: d.name, available: d.logged_in, efforts: d.efforts || [],
    models: [{ id: "", label: tr("usage.defaultModel") },
      ...(d.models || []).filter(Boolean).map(id => ({ id, label: id }))],
  }));
}

function populateBridges(select, value = "") {
  const options = bridges.filter(b => b.status !== "revoked" &&
    (!b.policy?.project_allowlist?.length || b.policy.project_allowlist.includes(state.activeProjectId)));
  select.replaceChildren(new Option(tr("bridge.local"), ""),
    ...options.map(b => new Option(`${b.name} · ${tr(`bridge.${b.status}`)}`, b.id)));
  if (value && !options.some(b => b.id === value)) {
    const unavailable = new Option(tr("bridge.missing"), value);
    unavailable.disabled = true;
    select.add(unavailable);
  }
  select.value = value;
}

function renderBridges() {
  $("bridge-list").innerHTML = bridges.map(b => {
    const caps = b.capabilities || {};
    const warning = /clone trap/i.test(b.last_error) ? tr("bridge.clone") : b.last_error;
    return `<article data-id="${escHtml(b.id)}">
      <div class="bridge-row"><strong>${escHtml(b.name)}</strong>
        <span class="bridge-pill ${escHtml(b.status)}">${tr(`bridge.${b.status}`)}</span></div>
      <span class="bridge-muted">${escHtml([b.mode, caps.os, caps.arch, b.id].filter(Boolean).join(" · "))}</span>
      ${(caps.drivers || []).map(d => `<div>${escHtml(d.name)} ${escHtml(d.version || "")} ·
        <span class="bridge-muted">${escHtml(d.logged_in ? (d.models || []).join(", ") || tr("usage.defaultModel") : tr("bridge.signedOut"))}</span></div>`).join("")}
      ${warning ? `<div class="bridge-warning">${escHtml(warning)}</div>` : ""}
      ${b.status === "revoked" ? "" : `<div>
        <button type="button" class="btn btn-ghost btn-xs" data-action="edit">${tr("bridge.edit")}</button>
        <button type="button" class="btn btn-ghost btn-xs" data-action="revoke">${tr("bridge.revoke")}</button></div>`}
    </article>`;
  }).join("") || `<p class="bridge-muted">${tr("bridge.empty")}</p>`;
}

async function refreshBridges() {
  if (!state.approvalDecisions) return;
  const request = ++revision;
  try {
    const data = await apiJson("/api/bridges");
    if (request !== revision) return;
    bridges = data.bridges || [];
    if (bridgesVisible()) renderBridges();
    for (const id of ["pp-bridge", "tf-bridge"]) {
      if ($(id)) populateBridges($(id), $(id).value);
    }
  } catch (err) {
    if (bridgesVisible()) $("bridge-error").textContent = err.message;
  }
}

function view(name) {
  clearInterval(timer);
  $("bridge-command").value = "";
  $("bridge-error").textContent = "";
  for (const part of ["overview", "form", "ticket"]) $("bridge-" + part).classList.toggle("hidden", name !== part);
  $("bridge-heading").textContent = tr(name === "overview" ? "bridge.title" : editing ? "bridge.edit" : "bridge.pair");
}

function edit(b) {
  editing = b;
  view("form");
  $("bridge-name").value = b?.name || "";
  $("bridge-mode").value = b?.mode || "runner";
  $("bridge-mode").disabled = Boolean(b);
  $("bridge-max").value = b ? b.policy.max_turns || 0 : 1;
  $("bridge-unrestricted").checked = Boolean(b?.policy?.allow_unrestricted);
  $("bridge-submit").textContent = tr(b ? "bridge.save" : "bridge.generate");
  $("bridge-name").focus();
}

function showTicket(ticket, start) {
  view("ticket");
  const raw = atob(ticket.replaceAll("-", "+").replaceAll("_", "/"));
  const { address } = JSON.parse(new TextDecoder().decode(Uint8Array.from(raw, c => c.charCodeAt(0))));
  const server = "'" + address.replaceAll("'", "'\\''") + "'";
  $("bridge-command").value = `terrace bridge pair --server ${server} --code ${ticket}`;
  $("bridge-copy").textContent = tr("bridge.copy");
  $("bridge-copy").disabled = false;
  const tick = () => {
    const left = Math.ceil((start + 600000 - Date.now()) / 1000);
    if (left <= 0) {
      clearInterval(timer);
      $("bridge-expiry").textContent = tr("bridge.expired");
      $("bridge-command").value = "";
      $("bridge-copy").disabled = true;
      return;
    }
    $("bridge-expiry").textContent = tr("bridge.expires", { time: `${Math.floor(left/60)}:${String(left%60).padStart(2, "0")}` });
  };
  timer = setInterval(tick, 1000);
  tick();
}

function bridgesVisible() {
  return $("modal-terrace-settings")?.open && !$("settings-bridges").classList.contains("hidden");
}

function closeBridges() {
  view("overview");
}

function openBridges() {
  view("overview");
  $("bridge-pair").disabled = !state.approvalDecisions;
  if (!state.approvalDecisions) {
    $("bridge-list").replaceChildren();
    $("bridge-error").textContent = tr("bridge.sso");
    return;
  }
  void refreshBridges();
}

function wireBridges() {
  $("bridge-pair").onclick = () => edit(null);
  $("bridge-done").onclick = $("bridge-cancel").onclick = () => view("overview");
  $("bridge-copy").onclick = async () => {
    try {
      await navigator.clipboard.writeText($("bridge-command").value);
      $("bridge-copy").textContent = tr("bridge.copied");
    } catch { $("bridge-command").select(); }
  };
  $("bridge-list").onclick = async event => {
    const button = event.target.closest("[data-action]");
    if (!button) return;
    const b = bridgeById(button.closest("article").dataset.id);
    if (button.dataset.action === "edit") return edit(b);
    if (!confirm(tr("bridge.confirm", {name: b.name}))) return;
    try {
      await apiJson(`/api/bridges/${b.id}/revoke`, {method: "POST"});
      await refreshBridges();
    } catch (err) { $("bridge-error").textContent = err.message; }
  };
  $("bridge-form").onsubmit = async event => {
    event.preventDefault();
    const b = editing;
    const policy = {...b?.policy, max_turns: Number($("bridge-max").value), allow_unrestricted: $("bridge-unrestricted").checked};
    const body = {name: $("bridge-name").value.trim(), policy};
    if (!b) body.mode = $("bridge-mode").value;
    $("bridge-submit").disabled = true;
    const start = Date.now();
    try {
      const data = await apiJson(b ? `/api/bridges/${b.id}` : "/api/bridges/pairings",
        {method: b ? "PATCH" : "POST", body: JSON.stringify(body)});
      if (!bridgesVisible() || $("bridge-form").classList.contains("hidden")) return;
      if (b) { view("overview"); await refreshBridges(); }
      else showTicket(data.ticket, start);
    } catch (err) { $("bridge-error").textContent = err.message; }
    finally { $("bridge-submit").disabled = false; }
  };
}

function renderBridgeBadge(notice, thread) {
  let badge = notice.parentElement?.querySelector(".bridge-badge");
  if (!thread?.bridge_id) { badge?.remove(); return; }
  if (!badge) {
    badge = document.createElement("span");
    badge.className = "bridge-badge";
    notice.before(badge);
  }
  const b = bridgeById(thread.bridge_id);
  // Reconciliation changes the worker's sync state without updating either timestamp.
  const key = JSON.stringify([thread.id, thread.updated_at, thread.bridge_id, b?.updated_at, revision]);
  if (badge.dataset.key === key) return;
  badge.dataset.key = key;
  badge.classList.remove("bridge-warning");
  badge.textContent = b?.name || thread.bridge_id;
  if (!state.approvalDecisions) return;
  const path = `/api/threads/${thread.id}/bridge`;
  apiJson(path).then(({worker}) => {
    if (badge.dataset.key !== key || !["unknown", "unsynced"].includes(worker?.sync_state)) return;
    badge.classList.add("bridge-warning");
    // Translate the existing warning in place, even when the device is offline.
    const status = document.createElement("span");
    status.dataset.i18n = `bridge.${worker.sync_state}`;
    status.textContent = tr(status.dataset.i18n);
    badge.append(" · ", status);
    const reset = document.createElement("button");
    reset.className = "btn btn-ghost btn-xs";
    reset.dataset.i18n = "bridge.reset";
    reset.textContent = tr(reset.dataset.i18n);
    reset.onclick = async () => {
      if (!confirm(tr("bridge.resetConfirm"))) return;
      try {
        await apiJson(path, {method:"PATCH", body:JSON.stringify({bridge_id:thread.bridge_id, reconcile:true})});
        badge.remove();
        renderBridgeBadge(notice, thread);
      } catch (err) { alert(err.message); }
    };
    badge.append(reset);
  }).catch(() => {});
}

export { openBridges, closeBridges, bridgeById, runtimeDrivers, populateBridges, refreshBridges, wireBridges, renderBridgeBadge };
