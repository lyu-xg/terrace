/* Import a binding plan through the current browser session. */
"use strict";
window.createChannelPlan = function ({ tr, apiJson, escHtml, hashText, refreshProjectChannels, viewingChannels, threadName, projectName }) {
  const $ = (id) => document.getElementById(id);
  const key = (adapter, chat) => JSON.stringify([adapter, chat]);
  const showID = (id) => id && (id !== id.trim() || /[\u0000-\u001f\u007f]/.test(id)) ? JSON.stringify(id) : id;
  let projectId, discoveries = [], revision = 0;
  let preview, results = [], message, pending;
  let bindings = [], titles = new Map(), selected = [], busy = false;
  let feedbackId = "binding-feedback";
  const disabledIDs = new Set();

  function clear() {
    revision++;
    pending = preview = message = null;
    results = [];
    $("plan-rollback-message").textContent = "";
    $("plan-ack").checked = false;
    render();
  }

  function close() {
    projectId = null;
    discoveries = [];
    $("channel-plan").open = false;
    $("plan-editor").open = true;
    $("plan-text").value = $("plan-file").value = "";
    clear();
  }

  function canApply() {
    const text = $("plan-text").value;
    return preview && !pending && !busy && preview.hash === hashText(text) && preview.text === text &&
      (!preview.needsAck || $("plan-ack").checked);
  }

  function table() {
    const columns = ["chat", "target", "modes", "owners", "result"].map((c) => escHtml(tr(`plan.${c}`)));
    const known = new Map(discoveries.map((c) => [key(c.adapter_id, c.id), c]));
    const line = (value, tag = "span") => value ? `<${tag}>${escHtml(value)}</${tag}>` : "";
    const rows = results.map(({ binding: b, status, error, reset_session, discovered_kind }) => {
      const chat = known.get(key(b.adapter_id, b.conversation_id));
      const unseen = !b.conversation_title && !b.last_seen && !discovered_kind && !chat;
      const kind = (v) => ["direct", "group"].includes(v) ? tr(`channels.${v}`) : v;
      const mode = (v) => ["shared", "per_topic", "on_reply", "queue", "steer"].includes(v) ? tr(`plan.${v}`) : v;
      const observed = discovered_kind && discovered_kind !== b.conversation_kind
        ? tr("plan.observed", { kind: kind(discovered_kind) }) : "";
      const label = status === "error" && error?.startsWith("channel binding or lease conflict") ? "conflict" : status;
      const reset = reset_session ? (status === "created" ? "resetDone" : "willReset") : "";
      const cells = [
        line(b.conversation_title || (status === "error" && chat?.title), "strong") + line(showID(b.conversation_id), "code") +
          line([showID(b.adapter_id), kind(b.conversation_kind)].filter(Boolean).join(" · ")) + line(observed) +
          line(unseen ? tr("plan.unseen") : ""),
        line(targetName(b), "strong") + line(showID(b.thread_id), "code") + line(projectName(b.project_id)),
        line(mode(b.topic_mode)) + line(mode(b.running_mode)),
        (b.owner_ids || []).map((owner) => line(showID(owner), "code")).join("") || "—",
        line(tr(`plan.${label}`), "strong") + line(b.id, "code") + line(disabledIDs.has(b.id) ? tr("rollback.disabled") : "") + line(error) +
          (reset ? `<span class="plan-reset">${escHtml(tr(`plan.${reset}`))}</span>` : ""),
      ];
      return `<tr data-status="${escHtml(label)}">${cells.map((cell, j) =>
        `<td data-label="${columns[j]}">${cell}</td>`).join("")}</tr>`;
    });
    return `<table><thead><tr>${columns.map((c) => `<th scope="col">${c}</th>`).join("")}</tr></thead><tbody>${rows.join("")}</tbody></table>`;
  }

  function render() {
    const applying = pending === "apply";
    $("plan-text").disabled = $("plan-upload").disabled = applying || busy;
    $("plan-preview").disabled = Boolean(pending) || busy || !$("plan-text").value.trim();
    $("plan-apply").disabled = !canApply();
    $("plan-apply").hidden = results.some((r) => r.status === "created" || r.status === "unchanged") && message?.key === "done";
    $("plan-disable-created").hidden = !createdBindings().length;
    $("plan-disable-created").disabled = busy;
    $("plan-confirm").hidden = !preview?.needsAck;
    $("plan-ack").disabled = applying;
    $("plan-message").textContent = message ? tr(`plan.${message.key}`, message.args) : "";
    $("plan-message").classList.toggle("plan-error", Boolean(message?.error));
    $("plan-results").innerHTML = results.length ? table() : "";
    const planned = new Set(results.map(({ binding: b }) => key(b.adapter_id, b.conversation_id)));
    const unplanned = results.length ? discoveries.filter((c) => !planned.has(key(c.adapter_id, c.id))) : [];
    $("plan-discoveries").textContent = unplanned.length ? tr("plan.unplanned", {
      chats: unplanned.map((c) => [c.title, c.id, c.adapter_id].filter(Boolean).join(" · ")).join(", "),
    }) : "";
  }

  function targetName(binding) {
    return titles.get(binding.thread_id) || threadName(binding.thread_id) || binding.thread_id || "";
  }

  function isActive(binding) {
    return !binding.disabled_at && !disabledIDs.has(binding.id);
  }

  function createdBindings() {
    return results.filter((r) => r.status === "created" && r.binding.id && isActive(r.binding)).map((r) => r.binding);
  }

  function renderBindings() {
    const filter = $("binding-adapter").value;
    const visible = bindings.filter((b) => !filter || b.adapter_id === filter);
    $("pp-channel-bound").classList.toggle("hidden", !bindings.length);
    $("disable-adapter").disabled = busy || pending === "apply" || !filter || !visible.some(isActive);
    const ordered = [...visible].sort((a, b) => Number(isActive(b)) - Number(isActive(a)) ||
      Number(b.project_id === projectId) - Number(a.project_id === projectId));
    $("pp-channel-bindings").innerHTML = ordered.map((b) => {
      const button = !isActive(b) ? "" : `<button type="button" class="btn btn-ghost btn-sm" data-disable-id="${escHtml(b.id)}"
        ${busy || pending === "apply" ? "disabled" : ""}>${escHtml(tr("rollback.single"))}</button>`;
      const when = b.disabled_at ? new Date(b.disabled_at).toLocaleString(document.documentElement.lang) : "";
      const status = when ? tr("rollback.disabledAt", { time: when }) : (!isActive(b) ? tr("rollback.disabled") : "");
      return `<div class="channel-row" data-binding-id="${escHtml(b.id)}">
        <div class="channel-details">${b.conversation_title ? `<strong>${escHtml(b.conversation_title)}</strong>` : ""}
          <code>${escHtml(showID(b.conversation_id))}</code>
          <span>${escHtml([projectName(b.project_id), targetName(b)].filter(Boolean).join(" · "))}</span>
          <span>${escHtml(showID(b.adapter_id))} · <code>${escHtml(b.id)}</code></span>
          ${status ? `<span>${escHtml(status)}</span>` : ""}
        </div>${button}</div>`;
    }).join("");
  }

  function confirmDisable(targets, fromPlan = false) {
    if (busy || pending === "apply" || !targets.length) return;
    // Snapshot immutable binding IDs. Later bindings on the same chat or adapter
    // are outside this confirmation, even if inventory changes before the click.
    selected = targets.slice();
    feedbackId = fromPlan ? "plan-rollback-message" : "binding-feedback";
    $("disable-description").textContent = tr("rollback.description", { count: selected.length });
    $("disable-targets").innerHTML = selected.map((b) =>
      `<li><strong>${escHtml(b.conversation_title || showID(b.conversation_id))}</strong>
        <span>${escHtml([showID(b.adapter_id), showID(b.conversation_id)].join(" · "))}</span>
        <span>${escHtml([projectName(b.project_id), targetName(b)].filter(Boolean).join(" · "))}</span>
        <code>${escHtml(b.id)}</code></li>`).join("");
    $("binding-disable-dialog").showModal();
  }

  async function disableSelected() {
    if (busy || !selected.length) return;
    const targets = selected;
    selected = [];
    $("binding-disable-dialog").close();
    busy = true;
    render();
    renderBindings();
    let count = 0;
    let already = 0;
    const errors = [];
    for (const b of targets) {
      $(feedbackId).textContent = tr("rollback.working", { chat: b.conversation_title || b.conversation_id });
      try {
        await apiJson(`/api/projects/${encodeURIComponent(b.project_id)}/channel-bindings/${encodeURIComponent(b.id)}`, { method: "DELETE" });
        disabledIDs.add(b.id);
        count++;
      } catch (err) {
        if (err.status === 404 && err.data?.detail === "Conversation is unbound") {
          disabledIDs.add(b.id);
          already++;
          continue;
        }
        errors.push(b.id + " · " + [err.status, err.message].filter(Boolean).join(" "));
        if (!err.status || [401, 403].includes(err.status)) break;
      }
    }
    if (viewingChannels(projectId)) await refreshProjectChannels();
    busy = false;
    const feedback = [tr("rollback.finished", { count, total: targets.length })];
    if (already) feedback.push(tr("rollback.already", { count: already }));
    if (errors.length) feedback.push(tr("rollback.failed", { reasons: errors.join("; ") }));
    $(feedbackId).textContent = feedback.join(" ");
    renderBindings();
    render();
  }

  function setInventory(inventory) {
    discoveries = inventory.discoveries || [];
    bindings = inventory.bindings || [];
    titles = new Map(Object.entries(inventory.coordinator_titles || {}));
    for (const b of bindings) {
      if (b.disabled_at) disabledIDs.add(b.id);
    }
    const filter = $("binding-adapter");
    const previous = filter.value;
    const adapters = [...new Set(bindings.map((b) => b.adapter_id))].sort();
    filter.replaceChildren(new Option(tr("rollback.allAdapters"), ""), ...adapters.map((id) => new Option(showID(id), id)));
    if (adapters.includes(previous)) filter.value = previous;
    else if (adapters.length === 1) filter.value = adapters[0];
    renderBindings();
    render();
  }


  async function run(dryRun) {
    if (busy || pending || !viewingChannels(projectId) || (!dryRun && !canApply())) return;
    const text = $("plan-text").value;
    const request = ++revision;
    const requestedProject = projectId;
    let refreshBindings = false;
    // Keep an in-flight report when the operator switches tabs. A new project
    // or an edit increments the revision and supersedes this report.
    const current = () => request === revision;
    let bindings;
    try {
      const plan = JSON.parse(text);
      if (!plan || !Array.isArray(plan.bindings) || Object.keys(plan).length !== 1) throw new Error(tr("plan.format"));
      bindings = plan.bindings;
      if (!dryRun) {
        // Use the targets and resets actually shown. Newly acquired history on
        // any other target must conflict and require another preview.
        bindings = bindings.map(({ thread_id, reset_session, ...entry }, i) => ({
          ...entry, thread_id: preview.rows[i].binding.thread_id, reset_session: Boolean(preview.rows[i].reset_session),
        }));
      }
    } catch (err) {
      clear();
      message = { key: "invalid", args: { reason: err.message }, error: true };
      render();
      return;
    }
    pending = dryRun ? "preview" : "apply";
    preview = null;
    $("plan-ack").checked = false;
    results = [];
    message = { key: dryRun ? "previewing" : "applying" };
    render();
    try {
      const data = await apiJson("/api/channel-bindings/apply", {
        method: "POST", body: JSON.stringify({ bindings, dry_run: dryRun }),
      });
      refreshBindings = !dryRun;
      if (!current()) return;
      if (!Array.isArray(data.results) || !bindings.length || data.results.length !== bindings.length ||
          !data.results.every((row) => row?.binding && (dryRun ? ["would_create", "unchanged", "already_planned"] : ["created", "unchanged"]).includes(row.status))) {
        throw new Error(tr("plan.badResponse"));
      }
      results = data.results;
      if (dryRun) {
        preview = { hash: hashText(text), text, rows: results, needsAck: results.some((r) => r.reset_session) };
      }
      $("plan-editor").open = false;
      message = { key: dryRun ? "ready" : "done" };
    } catch (err) {
      refreshBindings ||= !dryRun && err.status === 409;
      if (!current()) return;
      results = Array.isArray(err.data?.results) ? err.data.results : [];
      let key;
      if (err.status === 401) key = "unauthorized";
      else if (err.status === 403) {
        if (err.data?.detail === "Local Web Unix socket required") key = "socket";
        else if (err.data?.detail && !err.data.detail.includes("SSO")) key = "denied";
        else key = "forbidden";
      } else if (dryRun) key = "rejected";
      else if (results.length || (err.status >= 400 && err.status < 500)) key = "rolledBack";
      else key = "unknown";
      message = { key, args: { reason: err.message }, error: true };
    } finally {
      if (current()) {
        pending = null;
        render();
      }
      if (refreshBindings && viewingChannels(requestedProject)) await refreshProjectChannels();
    }
  }

  function wireEvents() {
    $("binding-adapter").addEventListener("change", renderBindings);
    $("disable-adapter").addEventListener("click", () => {
      const adapter = $("binding-adapter").value;
      if (adapter) confirmDisable(bindings.filter((b) => b.adapter_id === adapter && isActive(b)));
    });
    $("pp-channel-bindings").addEventListener("click", (event) => {
      const id = event.target.closest("[data-disable-id]")?.dataset.disableId;
      if (id) confirmDisable(bindings.filter((b) => b.id === id && isActive(b)));
    });
    $("plan-disable-created").addEventListener("click", () => confirmDisable(createdBindings(), true));
    $("disable-confirm").addEventListener("click", disableSelected);
    $("disable-cancel").addEventListener("click", () => $("binding-disable-dialog").close());
    $("binding-disable-dialog").addEventListener("close", () => { selected = []; });
    $("binding-disable-dialog").addEventListener("keydown", (event) => event.stopPropagation());
    $("plan-text").addEventListener("input", clear);
    $("plan-upload").addEventListener("click", () => $("plan-file").click());
    $("plan-file").addEventListener("change", async () => {
      const file = $("plan-file").files[0];
      if (!file) return;
      clear();
      const request = revision;
      $("plan-file").value = "";
      pending = "file";
      render();
      try {
        const text = new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer());
        if (revision !== request) return;
        $("plan-text").value = text;
      } catch (err) {
        if (revision !== request) return;
        message = { key: "readError", args: { reason: err.message }, error: true };
      } finally {
        if (revision === request) {
          pending = null;
          render();
        }
      }
    });
    $("plan-preview").addEventListener("click", () => run(true));
    $("plan-apply").addEventListener("click", () => run(false));
    $("plan-ack").addEventListener("change", () => { $("plan-apply").disabled = !canApply(); });
  }

  return {
    wireEvents,
    setProject(id) {
      if (id !== projectId) { close(); projectId = id; }
    },
    setInventory,
  };
};
