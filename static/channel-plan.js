/* Import a binding plan through the current browser session. */
"use strict";
window.createChannelPlan = function ({ tr, apiJson, escHtml, hashText, refreshProjectChannels, viewingChannels, threadName, projectName }) {
  const $ = (id) => document.getElementById(id);
  const key = (adapter, chat) => JSON.stringify([adapter, chat]);
  let projectId, discoveries = [], revision = 0;
  let preview, results = [], message, pending, resetEntries = [];

  function clear() {
    revision++;
    pending = preview = message = null;
    results = [];
    resetEntries = [];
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
    return preview && !pending && preview.hash === hashText(text) && preview.text === text &&
      (!resetEntries.some(Boolean) || $("plan-ack").checked);
  }

  function table() {
    const columns = ["chat", "target", "modes", "owners", "result"].map((c) => escHtml(tr(`plan.${c}`)));
    const known = new Map(discoveries.map((c) => [key(c.adapter_id, c.id), c]));
    const line = (value, tag = "span") => value ? `<${tag}>${escHtml(value)}</${tag}>` : "";
    const rows = results.map(({ binding: b, status, error, reset_session, discovered_kind }, i) => {
      const chat = known.get(key(b.adapter_id, b.conversation_id));
      const kind = (v) => ["direct", "group"].includes(v) ? tr(`channels.${v}`) : v;
      const mode = (v) => ["shared", "per_topic", "queue", "steer"].includes(v) ? tr(`plan.${v}`) : v;
      const observed = discovered_kind && discovered_kind !== b.conversation_kind
        ? tr("plan.observed", { kind: kind(discovered_kind) }) : "";
      const label = status === "error" && error?.startsWith("channel binding or lease conflict") ? "conflict" : status;
      const reset = reset_session ? (status === "created" ? "resetDone" : "willReset") : (resetEntries[i] ? "mayReset" : "");
      const cells = [
        line(b.conversation_title || chat?.title, "strong") + line(b.conversation_id, "code") +
          line([b.adapter_id, kind(b.conversation_kind)].filter(Boolean).join(" · ")) + line(observed),
        line(threadName(b.thread_id), "strong") + line(b.thread_id, "code") + line(projectName(b.project_id)),
        line(mode(b.topic_mode)) + line(mode(b.running_mode)),
        (b.owner_ids || []).map((owner) => line(owner, "code")).join("") || "—",
        line(tr(`plan.${label}`), "strong") + line(error) +
          (reset ? `<span class="plan-reset">${escHtml(tr(`plan.${reset}`))}</span>` : ""),
      ];
      return `<tr data-status="${escHtml(label)}">${cells.map((cell, j) =>
        `<td data-label="${columns[j]}">${cell}</td>`).join("")}</tr>`;
    });
    return `<table><thead><tr>${columns.map((c) => `<th scope="col">${c}</th>`).join("")}</tr></thead><tbody>${rows.join("")}</tbody></table>`;
  }

  function render() {
    const applying = pending === "apply";
    $("plan-text").disabled = $("plan-upload").disabled = applying;
    $("plan-preview").disabled = Boolean(pending) || !$("plan-text").value.trim();
    $("plan-apply").disabled = !canApply();
    $("plan-confirm").hidden = !preview || !resetEntries.some(Boolean);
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

  async function run(dryRun) {
    if (pending || !viewingChannels(projectId) || (!dryRun && !canApply())) return;
    const text = $("plan-text").value;
    const request = ++revision;
    const current = () => request === revision && viewingChannels(projectId);
    let bindings;
    try {
      const plan = JSON.parse(text);
      if (!plan || !Array.isArray(plan.bindings) || Object.keys(plan).length !== 1) throw new Error(tr("plan.format"));
      bindings = plan.bindings;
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
    resetEntries = [];
    message = { key: dryRun ? "previewing" : "applying" };
    render();
    try {
      const data = await apiJson("/api/channel-bindings/apply", {
        method: "POST", body: JSON.stringify({ bindings, dry_run: dryRun }),
      });
      if (!current()) return;
      if (!Array.isArray(data.results) || !bindings.length || data.results.length !== bindings.length ||
          !data.results.every((row) => row?.binding && (dryRun ? ["would_create", "unchanged", "already_planned"] : ["created", "unchanged"]).includes(row.status))) {
        throw new Error(tr("plan.badResponse"));
      }
      results = data.results;
      if (dryRun) {
        // History may change between transactions. A plan permitting a future reset
        // also needs consent, even if the simulation did not clear a session.
        resetEntries = results.map((r, i) => r.reset_session || Object.entries(bindings[i]).some(
          ([k, v]) => k.toLowerCase() === "reset_session" && v === true));
        preview = { hash: hashText(text), text };
      }
      $("plan-editor").open = false;
      message = { key: dryRun ? "ready" : "done" };
      if (!dryRun) await refreshProjectChannels();
    } catch (err) {
      if (!current()) return;
      results = err.data?.results || [];
      let key;
      if (err.status === 401) key = "unauthorized";
      else if (err.status === 403) key = "forbidden";
      else if (dryRun) key = "rejected";
      else if (results.length || (err.status >= 400 && err.status < 500) || err.data?.detail === "Internal server error") key = "rolledBack";
      else key = "unknown";
      message = { key, args: { reason: err.message }, error: true };
    } finally {
      if (current()) {
        pending = null;
        render();
      }
    }
  }

  function wireEvents() {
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
        const text = await file.text();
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
    wireEvents, close,
    setProject(id) {
      if (id !== projectId) { close(); projectId = id; }
    },
    setDiscoveries(chats) { discoveries = chats; render(); },
  };
};
