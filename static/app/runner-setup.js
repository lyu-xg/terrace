import { tr } from "./state.js";
import { apiJson, formatRelativeTime } from "./format.js";

// The Runner dialog: where a worker runs, the paired machines, and a guided path
// to add one. The pairing code lives only in this dialog's DOM and a closure. It
// is never put in a URL, a log or browser storage, and closing the dialog drops it.

const POLL_MS = 3000;
const DRIVER_NAMES = { claude: "Claude Code", codex: "Codex" };
const SOURCE_URL = "https://github.com/lyu-xg/terrace.git";
const INSTALLER_URL = "https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh";
// One user-local path for every command, whether installed or built.
const EXE = '"$HOME/.local/bin/terrace"';

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (value == null || value === false) continue;
    if (key === "class") node.className = value;
    else if (key === "text") node.textContent = value;
    else if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
    else if (key in node && key !== "list") node[key] = value;
    else node.setAttribute(key, value === true ? "" : value);
  }
  for (const child of children.flat()) if (child != null && child !== false) node.append(child);
  return node;
}

// replaceChildren that skips absent optional parts.
function fill(node, ...children) {
  node.replaceChildren(...children.flat().filter((child) => child != null && child !== false));
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

// A command block with a copy button. Commands never contain secrets.
function command(text, label) {
  const code = el("code", { text });
  const status = el("span", { class: "runner-copy-status", role: "status" });
  const button = el("button", {
    type: "button", class: "btn btn-ghost btn-xs runner-copy", text: tr("runner.copy"),
    "aria-label": `${tr("runner.copy")}: ${label}`,
    onclick: async () => {
      const ok = await copyText(text);
      if (!ok) getSelection()?.selectAllChildren(code);
      status.textContent = tr(ok ? "runner.copied" : "runner.copySelect");
      setTimeout(() => { status.textContent = ""; }, 2500);
    },
  });
  return el("div", { class: "runner-command" }, el("pre", {}, code), el("div", { class: "runner-command-actions" }, button, status));
}

function hostOf(address) {
  const match = /^\[?([^\]]+?)\]?:\d+$/.exec(address || "");
  return match ? match[1] : address || "";
}

function isLoopback(host) {
  return host === "::1" || host.startsWith("127.");
}

function shortRevision(revision) {
  return revision ? revision.slice(0, 12) : "";
}

function runnerState(r) {
  if (r.online) return "online";
  return r.seen ? "offline" : "new";
}

function runnerSummary(r, masterBuild) {
  const parts = [];
  if (r.online) parts.push(tr("runner.state.online"));
  else if (r.seen) parts.push(tr("runner.state.offline", { when: formatRelativeTime(new Date(r.seen * 1000).toISOString()) }));
  else parts.push(tr("runner.state.new"));
  if (r.drivers?.length) parts.push(r.drivers.map((d) => DRIVER_NAMES[d] || d).join(", "));
  if (r.workers) parts.push(tr("runner.workers", { n: r.workers }));
  if (r.build && masterBuild && r.build !== masterBuild) parts.push(tr("runner.buildMismatch"));
  else if (r.online && (!r.build || !masterBuild || r.build === "(devel)")) parts.push(tr("runner.buildUnknown"));
  return parts.join(" · ");
}

async function openRunnerDialog(thread, { onPlaced } = {}) {
  const send = (action, body = {}) => apiJson(`/api/runners/${action}`, {
    method: "POST", body: JSON.stringify({ thread: thread.id, ...body }),
  });
  let data = await send("status");
  const driverName = DRIVER_NAMES[thread.driver] || "";
  let pairing = null;
  let pollTimer = 0;
  let tickTimer = 0;
  let choice = data.status?.runner ?? "";
  let confirmRevoke = "";
  let acknowledged = "";
  let lastList = "";

  const dialog = el("dialog", { class: "land-dialog runner-dialog", "aria-labelledby": "runner-dialog-title" });
  const head = el("div", { class: "runner-head" },
    el("h2", { id: "runner-dialog-title", text: tr("runner.title") }),
    el("p", { class: "runner-sub", text: thread.title || "" }));
  const body = el("div", { class: "runner-body" });
  const message = el("p", { class: "runner-message", role: "status", "aria-live": "polite" });
  const close = el("button", { type: "button", class: "btn btn-ghost", text: tr("runner.close"), onclick: () => dialog.close() });
  dialog.append(head, body, message, el("div", { class: "land-dialog-actions" }, close));

  function fail(err) {
    message.textContent = err?.message || String(err);
    message.classList.add("land-error");
  }
  function info(text) {
    message.textContent = text;
    message.classList.remove("land-error");
  }

  function recoveryNote(name) {
    return el("p", {}, el("strong", { text: tr("runner.unsynced", { name }) }),
      " ", tr("runner.recover"), el("br"), el("code", { text: `~/.terrace-runner/worktrees/${thread.id}` }));
  }

  // Capture the source and destination shown alongside this control. A poll
  // may update the machine list while the operator is reading the warning.
  function placementActions(source, destination, unsynced, label) {
    const key = JSON.stringify([source, destination]);
    if (!unsynced || key !== acknowledged) acknowledged = "";
    const ack = unsynced && el("input", {
      type: "checkbox", checked: acknowledged === key,
      onchange: () => {
        acknowledged = ack.checked ? key : "";
        assign.disabled = !ack.checked;
      },
    });
    if (ack) ack.dataset.focusKey = "ack";
    const assign = el("button", {
      type: "button", class: unsynced ? "btn btn-danger btn-xs" : "btn btn-primary btn-xs",
      text: label, disabled: unsynced && !ack.checked,
      onclick: async () => {
        assign.disabled = true;
        if (ack) ack.disabled = true;
        try {
          data = await send("place", { runner: destination, source, ack_unsynced: Boolean(ack && ack.checked) });
          acknowledged = "";
          choice = data.status?.runner ?? "";
          const placed = data.status?.runners.find((r) => r.id === choice);
          info(placed ? tr("runner.placedRemote", { name: placed.name }) : tr("runner.placedLocal"));
          render();
          if (data.enabled) focusChoice();
          else close.focus();
          onPlaced?.();
        } catch (err) {
          if (err.data?.code !== "runner_changed") {
            fail(err);
            assign.disabled = false;
            if (ack) ack.disabled = false;
            return;
          }
          // Refresh the warning, never retry the move.
          acknowledged = "";
          head.after(message);
          fail(tr("runner.changed"));
          try { data = await send("status"); } catch (refreshError) { fail(refreshError); }
          choice = data.status?.runner ?? "";
          render();
          dialog.scrollTop = 0;
        }
      },
    });
    assign.dataset.focusKey = "assign";
    return el("div", { class: "runner-row-actions" },
      ack && el("label", {}, ack, " ", tr("runner.ackUnsynced")), assign);
  }

  // Listener off: explain what it does and how an operator turns it on.
  function renderDisabled() {
    const assigned = data.assigned;
    let recovery = null;
    if (assigned) {
      const name = assigned.name || tr("runner.revokedMachine");
      recovery = el("section", { class: "runner-confirm" },
        el("p", { text: tr("runner.off.assigned", { name }) }),
        assigned.unsynced ? recoveryNote(name) : null,
        placementActions(assigned.id, "", assigned.unsynced, tr("runner.moveLocal")));
    }
    fill(body,
      recovery,
      el("section", { class: "runner-section" },
        el("h3", { text: tr("runner.off.title") }),
        el("p", { text: tr("runner.off.what") }),
        el("p", { text: tr("runner.off.how") }),
        command("TERRACE_RUNNER_LISTEN=100.100.100.10:9443", tr("runner.off.envLabel")),
        el("p", { class: "runner-hint", text: tr("runner.off.example") }),
        disclosure(tr("runner.off.more"),
          el("ul", { class: "runner-list" },
            el("li", { text: tr("runner.off.private") }),
            el("li", { text: tr("runner.off.policy") }),
            el("li", { text: tr("runner.off.sso") }),
            el("li", { text: tr("runner.off.version", { version: buildLabel() }) })),
          el("p", { class: "runner-hint", text: tr("runner.docs") }))),
    );
  }

  function buildLabel() {
    const rev = shortRevision(data.revision);
    const version = data.version || tr("runner.buildUnknown");
    return rev ? `${version} (${rev})` : version;
  }

  // Enabled: placement, machines, add a machine, troubleshooting.
  const placement = el("section", { class: "runner-section" });
  const add = el("details", { class: "runner-add" });
  const help = el("details", { class: "runner-help" });

  function renderEnabled() {
    renderPlacement(true);
    renderAdd();
    renderHelp();
    fill(body, placement, add, help);
  }

  function renderPlacement(force = false) {
    const st = data.status;
    if (choice && choice !== st.runner && !st.runners.some((r) => r.id === choice)) choice = st.runner;
    const listKey = JSON.stringify([st.runners, st.runner, st.unsynced, choice, confirmRevoke, Math.floor(data.now / 60)]);
    if (!force && listKey === lastList) return;
    lastList = listKey;
    const focused = placement.contains(document.activeElement) ? document.activeElement : null;
    const focusKey = focused && (focused.dataset.focusKey || "");
    const supported = Boolean(driverName);
    const current = st.runners.find((r) => r.id === st.runner);
    const options = el("div", { class: "runner-choices", role: "radiogroup", "aria-labelledby": "runner-where" });
    const option = (id, name, summary, state) => {
      const input = el("input", {
        type: "radio", name: `runner-${thread.id}`, value: id, checked: choice === id,
        disabled: Boolean(id) && !supported,
        onchange: () => { choice = id; confirmRevoke = ""; renderPlacement(); },
      });
      input.dataset.focusKey = `choice:${id}`;
      const row = el("div", { class: "runner-choice", "data-state": state },
        el("label", {},
          input,
          el("span", { class: "runner-dot", "aria-hidden": "true" }),
          el("span", { class: "runner-choice-text" },
            el("span", { class: "runner-name", text: name }),
            el("span", { class: "runner-state", text: summary }))));
      if (id) {
        const revoke = el("button", {
          type: "button", class: "btn btn-ghost btn-xs", text: tr("runner.revoke"),
          "aria-label": `${tr("runner.revoke")}: ${name}`,
          onclick: () => { confirmRevoke = id; renderPlacement(); },
        });
        revoke.dataset.focusKey = `revoke:${id}`;
        row.append(revoke);
      }
      return row;
    };
    options.append(option("", tr("runner.local"), tr("runner.localState"), "local"));
    for (const r of st.runners) options.append(option(r.id, r.name, runnerSummary(r, st.build), runnerState(r)));

    const notes = [];
    if (st.runner && !current) notes.push(el("p", { class: "land-error", text: tr("runner.assignedRevoked") }));
    else if (current && !current.online) notes.push(el("p", { class: "land-error", text: tr("runner.assignedOffline", { name: current.name }) }));
    const chosen = st.runners.find((r) => r.id === choice);
    if (chosen && !chosen.online && chosen !== current) {
      notes.push(el("p", { class: "runner-hint", text: tr("runner.selectedOffline", { name: chosen.name }) }));
    }
    if (!supported) notes.push(el("p", { class: "runner-hint", text: tr("runner.driverUnsupported") }));
    if (chosen?.online && supported && !chosen.drivers?.includes(thread.driver)) {
      notes.push(el("p", { class: "land-error", text: tr("runner.missingDriver", { name: chosen.name, driver: driverName }) }));
    }
    if (chosen?.build && st.build && chosen.build !== st.build) {
      notes.push(el("p", { class: "land-error", text: tr("runner.mismatch", { name: chosen.name, runner: chosen.build, server: st.build }) }));
    }
    const switching = choice !== st.runner;
    if (!switching) acknowledged = "";
    else if (!st.unsynced) notes.push(el("p", { class: "runner-hint", text: tr("runner.note") }));

    let revokeBox = null;
    const target = confirmRevoke && st.runners.find((r) => r.id === confirmRevoke);
    if (target) {
      const yes = el("button", {
        type: "button", class: "btn btn-danger btn-xs", text: tr("runner.revokeConfirm", { name: target.name }),
        onclick: async () => {
          yes.disabled = true;
          try {
            data = await send("revoke", { runner: target.id });
            confirmRevoke = "";
            if (choice === target.id) choice = data.status.runner;
            info(tr("runner.revoked", { name: target.name }));
            renderPlacement(true);
            updatePairing();
            focusChoice();
          } catch (err) { fail(err); yes.disabled = false; }
        },
      });
      yes.dataset.focusKey = "revoke-yes";
      const no = el("button", { type: "button", class: "btn btn-ghost btn-xs", text: tr("runner.cancel"), onclick: () => { confirmRevoke = ""; renderPlacement(); } });
      revokeBox = el("div", { class: "runner-confirm", role: "group", "aria-label": tr("runner.revoke") },
        el("p", { text: tr("runner.revokeWarn", { name: target.name, n: target.workers }) }), el("div", { class: "runner-confirm-actions" }, yes, no));
    }

    const actions = switching ? placementActions(st.runner, choice, st.unsynced,
      tr(st.unsynced ? "runner.assignAnyway" : "runner.assign")) : null;
    const where = current ? current.name : st.runner ? tr("runner.revokedMachine") : tr("runner.local");
    const showChoices = st.runners.length || st.runner;
    if (showChoices) placement.setAttribute("aria-labelledby", "runner-where");
    else placement.removeAttribute("aria-labelledby");
    fill(placement,
      showChoices ? el("h3", { id: "runner-where", text: tr("runner.where") }) : null,
      el("p", { class: "runner-current" }, tr("runner.current"), " ", el("strong", { text: where })),
      showChoices ? options : null, ...notes, revokeBox,
      st.unsynced ? el("div", { class: "runner-confirm" },
        recoveryNote(current?.name || st.runner_name || where), actions) : actions);
    if (!focused) return;
    // Keep focus in the dialog when the focused control is replaced or disabled.
    const refocus = placement.querySelector(`[data-focus-key="${CSS.escape(focusKey || "")}"]`);
    if (target && focusKey?.startsWith("revoke:")) placement.querySelector('[data-focus-key="revoke-yes"]')?.focus();
    else if (refocus && !refocus.disabled) refocus.focus();
    else (placement.querySelector("input[type=radio]:checked") || placement.querySelector("input[type=radio]") || add.querySelector("summary"))?.focus();
  }

  // A disabled button drops focus to the page; return it to the host list.
  function focusChoice() {
    (placement.querySelector("input[type=radio]:checked:not(:disabled)") || placement.querySelector("input[type=radio]") || add.querySelector("summary"))?.focus();
  }

  function step(n, title, ...content) {
    return el("li", { class: "runner-step" },
      el("h4", {}, el("span", { class: "runner-step-n", "aria-hidden": "true", text: String(n) }), title),
      ...content);
  }

  const pairBox = el("div", { class: "runner-pair" });
  const prepare = el("details", { class: "runner-prepare", open: true });

  function disclosure(title, ...content) {
    return el("details", {}, el("summary", { text: title }), ...content);
  }

  function renderAdd() {
    const host = hostOf(data.status.address);
    const rev = data.revision;
    add.open = !data.status.runners.length && !data.status.runner;
    const install = data.release
      ? `curl -fsSL ${INSTALLER_URL} | TERRACE_VERSION=${data.version} TERRACE_INSTALL_DIR="$HOME/.local/bin" sh && ${EXE} version`
      : (rev ? `git clone ${SOURCE_URL} terrace && cd terrace && git checkout ${rev} &&\n` : "")
        + `mkdir -p "$HOME/.local/bin" && go build -o ${EXE} ./cmd/terrace && ${EXE} version`;
    const installTitle = tr("runner.step.install", { version: buildLabel() });
    const cli = thread.driver === "claude" ? "claude" : `${EXE} runner login codex && ${EXE} runner status codex`;
    fill(prepare,
      el("summary", {}, el("span", { class: "runner-step-n", "aria-hidden": "true", text: "1" }), " ", tr("runner.step.prepare")),
      el("p", { text: tr("runner.account.intro") }),
      data.release
        ? [el("p", { text: tr("runner.install.release", { version: data.version }) }), command(install, installTitle)]
        : disclosure(installTitle,
          el("p", { text: tr(rev ? "runner.install.preview" : "runner.install.devel") }),
          command(install, installTitle)),
      driverName ? el("p", { text: tr(thread.driver === "claude" ? "runner.cli.claude" : "runner.cli.codex") }) : null,
      driverName ? command(cli, tr("runner.step.cli", { driver: driverName })) : null,
      disclosure(tr("runner.account.more"),
        el("p", { text: tr("runner.account.isolatedText") }),
        el("p", { text: tr("runner.network.text") }),
        isLoopback(host) ? null : command(`tailscale ping ${host}`, tr("runner.step.network"))));
    fill(add,
      el("summary", { text: tr("runner.add") }),
      el("p", { class: "runner-master", text: tr("runner.master", { address: data.status.address, version: buildLabel() }) }),
      el("p", { class: isLoopback(host) ? "land-error" : "runner-hint",
        text: tr(isLoopback(host) ? "runner.network.loopback" : "runner.network.remote") }),
      el("ol", { class: "runner-steps" },
        el("li", { class: "runner-step" }, prepare),
        step(2, tr("runner.step.pair"), pairBox),
        step(3, tr("runner.step.verify"), el("p", { text: tr("runner.verify") }))));
    renderPair();
  }

  // Only the ticket should be copied while the prompt is waiting for it.
  function renderPair() {
    const waiting = pairing?.state === "waiting";
    for (const btn of dialog.querySelectorAll(".runner-copy")) btn.disabled = waiting;
    if (!waiting) clearInterval(tickTimer);
    if (pairing?.state === "paired") {
      fill(pairBox,
        el("p", { class: "runner-ok", role: "status", text: tr("runner.pair.done", { name: pairing.name }) }),
        command(`${EXE} runner`, tr("runner.step.start")),
        el("button", { type: "button", class: "btn btn-ghost btn-xs", text: tr("runner.pair.another"),
          onclick: () => { pairing = null; prepare.open = true; renderPair(); prepare.querySelector("summary").focus(); } }));
      return;
    }
    if (!waiting) {
      const expired = pairing?.state === "expired";
      const name = el("input", { type: "text", id: `runner-name-${thread.id}`, maxLength: 80, autocomplete: "off",
        placeholder: tr("runner.namePlaceholder"), value: pairing?.name || "" });
      const create = el("button", { type: "submit", class: "btn btn-primary btn-xs", text: tr(expired ? "runner.pair.again" : "runner.createCode") });
      const form = el("form", {
        class: "runner-name-form",
        onsubmit: async (event) => {
          event.preventDefault();
          if (create.disabled) return;
          const value = name.value.trim();
          if (!value) { name.focus(); fail(tr("runner.nameRequired")); return; }
          if (new TextEncoder().encode(value).length > 80) { name.focus(); fail(tr("runner.nameLong")); return; }
          create.disabled = true;
          const known = new Set(data.status.runners.map((r) => r.id));
          try {
            const issued = await send("pair", { name: value });
            if (!dialog.open || !form.isConnected) return;
            pairing = { name: value, code: issued.code, deadline: Date.now() + (issued.expires - issued.now) * 1000, known, state: "waiting" };
            info("");
            prepare.open = false;
            renderPair();
            pairBox.querySelector(".runner-code-copy")?.focus();
          } catch (err) { fail(err); create.disabled = false; }
        },
      }, el("label", { for: name.id, text: tr("runner.name") }), el("div", { class: "runner-name-row" }, name, create));
      const ready = disclosure(tr("runner.pair.ready"), form);
      ready.open = expired;
      ready.ontoggle = () => { if (ready.open && document.activeElement === ready.querySelector("summary")) name.focus(); };
      const pairCommand = command(`${EXE} runner --pair`, tr("runner.step.pair"));
      fill(pairBox,
        expired ? el("p", { class: "land-error", role: "status", text: tr("runner.pair.expired") })
          : el("p", { text: tr("runner.pair.run") }),
        expired ? disclosure(tr("runner.pair.restart"), pairCommand) : pairCommand, ready);
      return;
    }
    const field = el("input", { type: "password", readOnly: true, value: pairing.code, class: "runner-code-field", autocomplete: "off", "aria-label": tr("runner.codeLabel") });
    const status = el("span", { class: "runner-copy-status", role: "status" });
    const copy = el("button", {
      type: "button", class: "btn btn-primary btn-xs runner-code-copy", text: tr("runner.copyCode"),
      onclick: async () => {
        updateCountdown();
        if (pairing?.state !== "waiting") return;
        const ok = await copyText(pairing.code);
        if (!ok) { field.type = "text"; field.select(); }
        status.textContent = tr(ok ? "runner.copied" : "runner.copySelect");
      },
    });
    pairing.timer = el("span", { class: "runner-countdown" });
    fill(pairBox,
      el("p", { text: tr("runner.pair.hidden") }),
      el("div", { class: "runner-code" }, field, copy, status),
      el("p", { class: "runner-hint" }, tr("runner.code.warn"), " ", pairing.timer),
      el("p", { class: "runner-waiting", role: "status", text: tr("runner.pair.waiting", { name: pairing.name }) }));
    clearInterval(tickTimer);
    tickTimer = setInterval(updateCountdown, 1000);
    updateCountdown();
  }

  function updateCountdown() {
    if (pairing?.state !== "waiting") return;
    const left = Math.max(0, Math.ceil((pairing.deadline - Date.now()) / 1000));
    if (left === 0) {
      const focused = pairBox.contains(document.activeElement);
      pairing = { name: pairing.name, known: pairing.known, state: "expired" };
      renderPair();
      if (focused) pairBox.querySelector("button[type=submit]").focus();
      return;
    }
    pairing.timer.textContent = tr("runner.code.expires", { time: `${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}` });
  }

  function updatePairing() {
    if (!pairing) return;
    const recent = data.status.runners.find((r) => pairing.id ? r.id === pairing.id
      : !pairing.known.has(r.id) && r.name === pairing.name);
    if (!recent && !pairing.id) return;
    if (recent && !recent.online) {
      if (pairing.id) return;
      const focused = pairBox.contains(document.activeElement);
      pairing = { id: recent.id, name: recent.name, state: "paired" };
      renderPair();
      if (focused && add.open) pairBox.querySelector(".runner-copy").focus();
      return;
    }
    const focused = add.contains(document.activeElement);
    pairing = null;
    prepare.open = true;
    add.open = false;
    renderPair();
    if (recent && recent.id !== data.status.runner) info(tr("runner.online", { name: recent.name }));
    if (focused) focusChoice();
  }

  function renderHelp() {
    const st = data.status;
    const item = (title, text, cmd) => [el("dt", { text: title }), el("dd", {}, el("p", { text }), cmd ? command(cmd, title) : null)];
    fill(help,
      el("summary", { text: tr("runner.help") }),
      el("dl", { class: "runner-help-list" },
        item(tr("runner.help.unreachable"), tr("runner.help.unreachableText", { address: st.address }), `${EXE} runner --check`),
        item(tr("runner.help.expired"), tr("runner.help.expiredText")),
        item(tr("runner.help.offline"), tr("runner.help.offlineText"), `${EXE} runner`),
        item(tr("runner.help.version"), tr("runner.help.versionText", { version: buildLabel() })),
        item(tr("runner.help.codex"), tr("runner.help.codexText"), `${EXE} runner status codex`),
        item(tr("runner.help.delivery"), tr("runner.help.deliveryText")),
        item(tr("runner.help.revoke"), tr("runner.help.revokeText"))),
    );
  }

  async function poll() {
    if (!dialog.open) return;
    try {
      if (document.visibilityState === "visible") {
        const previous = data;
        const next = await send("status");
        if (!dialog.open) return;
        // Discard a poll that predates the result of a placement action.
        if (previous !== data) return;
        data = next;
        if (next.enabled !== previous.enabled) {
          acknowledged = "";
          pairing = null;
          clearInterval(tickTimer);
          pairBox.replaceChildren();
          choice = next.status?.runner ?? "";
          render();
          (body.querySelector("button, summary") || close).focus();
        } else if (JSON.stringify(next.assigned) !== JSON.stringify(previous.assigned)) {
          acknowledged = "";
          render();
        } else if (next.enabled) {
          if (previous.status.runner !== next.status.runner) choice = next.status.runner;
          renderPlacement();
          updatePairing();
        }
      }
    } catch {
      // The next poll retries. Actions report their own errors.
    } finally {
      if (dialog.open) pollTimer = setTimeout(poll, POLL_MS);
    }
  }

  function render() {
    if (data.enabled) renderEnabled();
    else renderDisabled();
  }

  // Escape closes this dialog only, not the diff modal underneath it, even if
  // focus has fallen back to the page.
  const onEscape = (event) => {
    if (event.key !== "Escape" || event.isComposing) return;
    event.preventDefault();
    event.stopPropagation();
    dialog.close();
  };
  document.addEventListener("keydown", onEscape, true);
  dialog.addEventListener("close", () => {
    document.removeEventListener("keydown", onEscape, true);
    clearTimeout(pollTimer);
    clearInterval(tickTimer);
    pairing = null;
    pairBox.replaceChildren();
    dialog.remove();
  });
  render();
  document.body.append(dialog);
  dialog.showModal();
  pollTimer = setTimeout(poll, POLL_MS);
  return dialog;
}

export { openRunnerDialog };
