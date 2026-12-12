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

  // Listener off: explain what it does and how an operator turns it on.
  function renderDisabled() {
    const assigned = data.assigned;
    let recovery = null;
    if (assigned) {
      const local = el("button", {
        type: "button", class: "btn btn-primary btn-xs", text: tr("runner.moveLocal"),
        onclick: async () => {
          local.disabled = true;
          try {
            data = await send("place", { runner: "" });
            info(tr("runner.placedLocal"));
            renderDisabled();
            onPlaced?.();
          } catch (err) { fail(err); local.disabled = false; }
        },
      });
      recovery = el("section", { class: "runner-confirm" },
        el("p", { text: tr("runner.off.assigned", { name: assigned.name || tr("runner.revokedMachine") }) }),
        assigned.unsynced ? el("p", { class: "land-error", text: tr("runner.unsynced") }) : null,
        el("div", { class: "runner-confirm-actions" }, local));
    }
    fill(body, 
      recovery,
      el("section", { class: "runner-section" },
        el("h3", { text: tr("runner.off.title") }),
        el("p", { text: tr("runner.off.what") }),
        el("p", { text: tr("runner.off.how") }),
        command("TERRACE_RUNNER_LISTEN=100.100.100.10:9443", tr("runner.off.envLabel")),
        el("p", { class: "runner-hint", text: tr("runner.off.example") }),
        el("ul", { class: "runner-list" },
          el("li", { text: tr("runner.off.private") }),
          el("li", { text: tr("runner.off.policy") }),
          el("li", { text: tr("runner.off.sso") }),
          el("li", { text: tr("runner.off.version", { version: buildLabel() }) })),
        el("p", { class: "runner-hint", text: tr("runner.docs") })),
    );
  }

  function buildLabel() {
    const rev = shortRevision(data.revision);
    return rev ? `${data.version} (${rev})` : data.version || "";
  }

  // Enabled: placement, machines, add a machine, troubleshooting.
  const placement = el("section", { class: "runner-section", "aria-labelledby": "runner-where" });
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
    if (!supported) notes.push(el("p", { class: "runner-hint", text: tr("runner.driverUnsupported") }));
    if (chosen?.drivers?.length && !chosen.drivers.includes(thread.driver)) {
      notes.push(el("p", { class: "land-error", text: tr("runner.missingDriver", { name: chosen.name, driver: driverName }) }));
    }
    if (chosen?.build && chosen.build !== st.build) {
      notes.push(el("p", { class: "land-error", text: tr("runner.mismatch", { name: chosen.name, runner: chosen.build, server: st.build }) }));
    }
    const switching = choice !== st.runner;
    if (st.unsynced && switching) notes.push(el("p", { class: "land-error", text: tr("runner.unsynced") }));
    else notes.push(el("p", { class: "runner-hint", text: tr("runner.note") }));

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
            focusChoice();
          } catch (err) { fail(err); yes.disabled = false; }
        },
      });
      yes.dataset.focusKey = "revoke-yes";
      const no = el("button", { type: "button", class: "btn btn-ghost btn-xs", text: tr("runner.cancel"), onclick: () => { confirmRevoke = ""; renderPlacement(); } });
      revokeBox = el("div", { class: "runner-confirm", role: "group", "aria-label": tr("runner.revoke") },
        el("p", { text: tr("runner.revokeWarn", { name: target.name, n: target.workers }) }), el("div", { class: "runner-confirm-actions" }, yes, no));
    }

    const assign = el("button", {
      type: "button", class: "btn btn-primary btn-xs",
      text: tr(st.unsynced && switching ? "runner.assignAnyway" : "runner.assign"),
      onclick: async () => {
        assign.disabled = true;
        try {
          await send("place", { runner: choice });
          data = await send("status");
          choice = data.status.runner;
          const placed = data.status.runners.find((r) => r.id === choice);
          info(placed ? tr("runner.placedRemote", { name: placed.name }) : tr("runner.placedLocal"));
          renderPlacement(true);
          focusChoice();
          onPlaced?.();
        } catch (err) { fail(err); assign.disabled = false; }
      },
    });
    assign.dataset.focusKey = "assign";
    const where = current ? current.name : st.runner ? tr("runner.revokedMachine") : tr("runner.local");
    fill(placement, 
      el("h3", { id: "runner-where", text: tr("runner.where") }),
      el("p", { class: "runner-current" }, tr("runner.current"), " ", el("strong", { text: where })),
      options, ...notes, revokeBox,
      switching ? el("div", { class: "runner-row-actions" }, assign) : null);
    if (!focused) return;
    // Keep focus in the dialog when the focused control is replaced or disabled.
    const refocus = placement.querySelector(`[data-focus-key="${CSS.escape(focusKey || "")}"]`);
    if (target && focusKey?.startsWith("revoke:")) placement.querySelector('[data-focus-key="revoke-yes"]')?.focus();
    else if (refocus && !refocus.disabled) refocus.focus();
    else (placement.querySelector("input[type=radio]:checked") || placement.querySelector("input[type=radio]"))?.focus();
  }

  // A disabled button drops focus to the page; return it to the host list.
  function focusChoice() {
    (placement.querySelector("input[type=radio]:checked:not(:disabled)") || placement.querySelector("input[type=radio]"))?.focus();
  }

  function step(n, title, ...content) {
    return el("li", { class: "runner-step" },
      el("h4", {}, el("span", { class: "runner-step-n", "aria-hidden": "true", text: String(n) }), title),
      ...content);
  }

  const pairBox = el("div", { class: "runner-pair" });

  function renderAdd() {
    const st = data.status;
    const host = hostOf(st.address);
    const rev = data.revision;
    add.open = st.runners.length === 0 || add.open;
    // A published release installs with the release installer, no Go needed.
    // A preview build has no release artifact, so the runner builds the same revision.
    const install = data.release
      ? `curl -fsSL ${INSTALLER_URL} | TERRACE_VERSION=${data.version} TERRACE_INSTALL_DIR="$HOME/.local/bin" sh\n${EXE} version`
      : rev
        ? `git clone ${SOURCE_URL} terrace\ncd terrace\ngit checkout ${rev}\nmkdir -p "$HOME/.local/bin"\ngo build -o ${EXE} ./cmd/terrace\n${EXE} version`
        : `mkdir -p "$HOME/.local/bin"\ngo build -o ${EXE} ./cmd/terrace\n${EXE} version`;
    fill(add, 
      el("summary", { text: tr("runner.add") }),
      el("ol", { class: "runner-steps" },
        step(1, tr("runner.step.account"),
          el("p", { text: tr("runner.account.intro") }),
          el("p", {}, el("strong", { text: tr("runner.account.existing") }), " ", tr("runner.account.existingText")),
          el("p", {}, el("strong", { text: tr("runner.account.isolated") }), " ", tr("runner.account.isolatedText"))),
        step(2, tr("runner.step.network"),
          el("p", { text: tr(isLoopback(host) ? "runner.network.loopback" : "runner.network.text", { address: st.address }) }),
          isLoopback(host) ? null : command(`tailscale ping ${host}`, tr("runner.step.network"))),
        step(3, tr("runner.step.install"),
          el("p", { text: tr(data.release ? "runner.install.release" : rev ? "runner.install.preview" : "runner.install.devel", { version: buildLabel() }) }),
          command(install, tr("runner.step.install")),
          el("p", { class: "runner-hint", text: tr(data.release ? "runner.install.releaseHint" : "runner.install.previewHint") })),
        // Provider sign-in is local to the runner and separate from pairing.
        step(4, tr("runner.step.cli"),
          el("p", { text: tr("runner.cli.separate") }),
          el("p", { text: thread.driver === "codex" ? tr("runner.cli.codex") : thread.driver === "claude" ? tr("runner.cli.claude") : tr("runner.cli.any") }),
          command(thread.driver === "claude" ? "claude" : `${EXE} runner login codex\n${EXE} runner status codex`, tr("runner.step.cli"))),
        step(5, tr("runner.step.pair"), pairBox),
        step(6, tr("runner.step.start"),
          command(`${EXE} runner`, tr("runner.step.start")),
          el("p", { text: tr("runner.start.text") }),
          el("p", { class: "runner-hint", text: tr("runner.start.login") }))),
    );
    renderPair();
  }

  function renderPair() {
    if (!pairing) {
      const name = el("input", { type: "text", id: `runner-name-${thread.id}`, maxLength: 80, autocomplete: "off", placeholder: tr("runner.namePlaceholder") });
      const create = el("button", { type: "submit", class: "btn btn-primary btn-xs", text: tr("runner.createCode") });
      const form = el("form", {
        class: "runner-name-form",
        onsubmit: async (event) => {
          event.preventDefault();
          const value = name.value.trim();
          if (!value) { name.focus(); fail(tr("runner.nameRequired")); return; }
          create.disabled = true;
          try {
            const issued = await send("pair", { name: value });
            const known = new Set(data.status.runners.map((r) => r.id));
            pairing = { name: value, code: issued.code, deadline: performance.now() + (issued.expires - issued.now) * 1000, known, state: "waiting" };
            info("");
            renderPair();
            pairBox.querySelector(".runner-code-copy")?.focus();
            startTick();
          } catch (err) { fail(err); create.disabled = false; }
        },
      }, el("label", { for: name.id, text: tr("runner.name") }), el("div", { class: "runner-name-row" }, name, create));
      fill(pairBox, el("p", { text: tr("runner.pair.intro") }), form);
      return;
    }
    if (pairing.state === "paired") {
      fill(pairBox, 
        el("p", { class: "runner-ok", text: tr("runner.pair.done", { name: pairing.name }) }),
        el("button", { type: "button", class: "btn btn-ghost btn-xs", text: tr("runner.pair.another"), onclick: () => { pairing = null; renderPair(); } }));
      return;
    }
    if (pairing.state === "expired") {
      fill(pairBox, 
        el("p", { class: "land-error", text: tr("runner.pair.expired") }),
        el("button", { type: "button", class: "btn btn-primary btn-xs", text: tr("runner.pair.again"), onclick: () => { pairing = null; renderPair(); pairBox.querySelector("input")?.focus(); } }));
      return;
    }
    const field = el("input", { type: "password", readOnly: true, value: pairing.code, class: "runner-code-field", autocomplete: "off", "aria-label": tr("runner.codeLabel") });
    const status = el("span", { class: "runner-copy-status", role: "status" });
    const copy = el("button", {
      type: "button", class: "btn btn-primary btn-xs runner-code-copy", text: tr("runner.copyCode"),
      onclick: async () => {
        if (!pairing) return;
        const ok = await copyText(pairing.code);
        if (!ok) { field.type = "text"; field.select(); }
        status.textContent = tr(ok ? "runner.copied" : "runner.copySelect");
      },
    });
    const timer = el("span", { class: "runner-countdown" });
    pairing.timer = timer;
    fill(pairBox, 
      el("div", { class: "runner-code" }, field, copy, status),
      el("p", { class: "runner-hint" }, tr("runner.code.warn"), " ", timer),
      el("p", { text: tr("runner.pair.run") }),
      command(`${EXE} runner --pair`, tr("runner.step.pair")),
      el("p", { class: "runner-hint", text: tr("runner.pair.hidden") }),
      el("p", { class: "runner-waiting", role: "status", text: tr("runner.pair.waiting", { name: pairing.name }) }));
    updateCountdown();
  }

  function updateCountdown() {
    if (!pairing || pairing.state !== "waiting") return;
    const left = Math.max(0, Math.round((pairing.deadline - performance.now()) / 1000));
    if (left === 0) {
      pairing = { ...pairing, code: "", state: "expired" };
      renderPair();
      return;
    }
    if (pairing.timer) pairing.timer.textContent = tr("runner.code.expires", { time: `${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}` });
  }

  function startTick() {
    clearInterval(tickTimer);
    tickTimer = setInterval(updateCountdown, 1000);
  }

  function renderHelp() {
    const st = data.status;
    const item = (title, text, cmd) => [el("dt", { text: title }), el("dd", {}, el("p", { text }), cmd ? command(cmd, title) : null)];
    fill(help, 
      el("summary", { text: tr("runner.help") }),
      el("dl", { class: "runner-help-list" },
        item(tr("runner.help.unreachable"), tr("runner.help.unreachableText", { address: st.address }), `${EXE} runner --check`),
        item(tr("runner.help.expired"), tr("runner.help.expiredText")),
        item(tr("runner.help.offline"), tr("runner.help.offlineText")),
        item(tr("runner.help.version"), tr("runner.help.versionText", { version: buildLabel() })),
        item(tr("runner.help.codex"), tr("runner.help.codexText"), `${EXE} runner status codex\n${EXE} runner login codex`),
        item(tr("runner.help.revoke"), tr("runner.help.revokeText"))),
    );
  }

  async function poll() {
    if (!dialog.open) return;
    if (document.visibilityState === "visible") {
      try {
        const next = await send("status");
        if (!dialog.open) return;
        if (!next.enabled || !data.enabled) {
          const changed = next.enabled !== data.enabled;
          data = next;
          if (changed) render();
        } else {
          data = next;
          if (pairing?.state === "waiting" && next.status.runners.some((r) => !pairing.known.has(r.id) && r.name === pairing.name)) {
            pairing = { name: pairing.name, state: "paired" };
            renderPair();
          }
          renderPlacement();
        }
      } catch {
        // The next poll retries. Actions report their own errors.
      }
    }
    pollTimer = setTimeout(poll, POLL_MS);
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
    dialog.remove();
  });
  render();
  document.body.append(dialog);
  dialog.showModal();
  pollTimer = setTimeout(poll, POLL_MS);
  return dialog;
}

export { openRunnerDialog };
