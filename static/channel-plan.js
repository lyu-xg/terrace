/* Import a binding plan through the current browser session. */
"use strict";
window.createChannelPlan = function ({ tr, apiJson, escHtml, hashText, refreshProjectChannels, viewingChannels, threadName, projectName }) {
  const $ = (id) => document.getElementById(id);
  const key = (adapter, chat) => JSON.stringify([adapter, chat]);
  const showID = (id) => id && (id !== id.trim() || /[\u0000-\u001f\u007f]/.test(id)) ? JSON.stringify(id) : id;
  let projectId, discoveries = [], revision = 0;
  let preview, results = [], message, pending;

  function clear() {
    revision++;
    pending = preview = message = null;
    results = [];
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
      (!preview.needsAck || $("plan-ack").checked);
  }

  function table() {
    const columns = ["chat", "target", "modes", "owners", "result"].map((c) => escHtml(tr(`plan.${c}`)));
    const known = new Map(discoveries.map((c) => [key(c.adapter_id, c.id), c]));
    const line = (value, tag = "span") => value ? `<${tag}>${escHtml(value)}</${tag}>` : "";
    const rows = results.map(({ binding: b, status, error, reset_session, reset_allowed, discovered_kind }) => {
      const chat = known.get(key(b.adapter_id, b.conversation_id));
      const unseen = !b.conversation_title && !b.last_seen && !discovered_kind && !chat;
      const kind = (v) => ["direct", "group"].includes(v) ? tr(`channels.${v}`) : v;
      const mode = (v) => ["shared", "per_topic", "queue", "steer"].includes(v) ? tr(`plan.${v}`) : v;
      const observed = discovered_kind && discovered_kind !== b.conversation_kind
        ? tr("plan.observed", { kind: kind(discovered_kind) }) : "";
      const label = status === "error" && error?.startsWith("channel binding or lease conflict") ? "conflict" : status;
      const reset = reset_session ? (status === "created" ? "resetDone" : "willReset") : (reset_allowed && status !== "error" ? "mayReset" : "");
      const cells = [
        line(b.conversation_title || (status === "error" && chat?.title), "strong") + line(showID(b.conversation_id), "code") +
          line([showID(b.adapter_id), kind(b.conversation_kind)].filter(Boolean).join(" · ")) + line(observed) +
          line(unseen ? tr("plan.unseen") : ""),
        line(threadName(b.thread_id), "strong") + line(showID(b.thread_id), "code") + line(projectName(b.project_id)),
        line(mode(b.topic_mode)) + line(mode(b.running_mode)),
        (b.owner_ids || []).map((owner) => line(showID(owner), "code")).join("") || "—",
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

  async function run(dryRun) {
    if (pending || !viewingChannels(projectId) || (!dryRun && !canApply())) return;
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
        // History may change between transactions. A plan permitting a future reset
        // also needs consent, even if the simulation did not clear a session.
        preview = { hash: hashText(text), text, needsAck: results.some((r) => r.reset_allowed || r.reset_session) };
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
    setDiscoveries(chats) { discoveries = chats; render(); },
  };
};
