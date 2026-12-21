import { openTerraceSettings } from "./terrace-settings.js";
import { $, state, tr, i18n } from "./state.js";
import { apiJson } from "./format.js";
import { PROJECT_COLOR_PRESETS, normalizeProjectColor, setProjectColor } from "./projects.js";

function fedNode(tag, className, text) {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text != null) el.textContent = text;
  return el;
}

function fedButton(key, click, kind = "btn-ghost") {
  const button = fedNode("button", "btn btn-sm " + kind, tr(key));
  button.type = "button";
  button.onclick = click;
  return button;
}

function fedDialog(title, className) {
  const dialog = fedNode("dialog", "fed-dialog " + className);
  dialog.setAttribute("aria-label", tr(title));
  const header = fedNode("header", "fed-row");
  header.append(fedNode("h2", "", tr(title)), fedButton("action.close", () => dialog.close()));
  const body = fedNode("div", "fed-panel");
  dialog.append(header, body);
  dialog.addEventListener("close", () => dialog.remove(), { once: true });
  dialog.addEventListener("keydown", event => event.stopPropagation());
  document.body.append(dialog);
  dialog.showModal();
  return body;
}

function fedAdmin(path, method = "GET", data) {
  return apiJson("/api/federation/admin/" + path, {
    method, cache: "no-store", body: data === undefined ? undefined : JSON.stringify(data),
  });
}

function fedError(error, draft = false) {
  if (error.status === 403) return tr("fed.sso");
  if (error.status === 502) return tr("fed.unreachable");
  if (error.status === 409 && !draft) return tr("fed.conflict");
  if (error.status === 404) return tr(draft ? "fed.draftMissing" : "fed.missing");
  return error.status ? tr("error.failed", { msg: error.message }) : tr("fed.network");
}

function fedDate(value) {
  return value ? new Date(value).toLocaleString(i18n?.getLang() === "zh" ? "zh-CN" : "en", {
    dateStyle: "medium", timeStyle: "short",
  }) : tr("fed.never");
}

function fedField(parent, key, input) {
  const label = fedNode("label", "field");
  label.append(fedNode("span", "", tr(key)), input);
  parent.append(label);
  return input;
}

function fedInput(parent, key, name, slug = false) {
  const input = fedNode("input", "text-input");
  input.name = name;
  input.autocomplete = "off";
  input.spellcheck = false;
  if (slug) {
    input.pattern = "[a-z0-9][a-z0-9\\-]{0,62}";
    input.maxLength = 63;
    input.title = tr("fed.slugHelp");
  }
  return fedField(parent, key, input);
}

function fedSelect(parent, key, name, choices, value) {
  const input = fedNode("select", "select-input");
  input.name = name;
  for (const [id, text] of choices) {
    const option = fedNode("option", "", text);
    option.value = id;
    input.append(option);
  }
  if (value != null) input.value = value;
  return fedField(parent, key, input);
}

function fedGroup(parent, title) {
  const details = fedNode("details", "fed-group");
  details.append(fedNode("summary", "", tr(title)));
  parent.append(details);
  return details;
}

function fedColorPicker(parent, initial) {
  const picker = fedNode("div", "fed-colors");
  const swatches = fedNode("div", "fed-swatches");
  const hex = fedInput(picker, "fed.color", "accent_color");
  hex.pattern = "#[a-fA-F0-9]{6}";
  hex.placeholder = "#rrggbb";
  hex.maxLength = 7;
  const native = fedNode("input");
  native.type = "color";
  native.setAttribute("aria-label", tr("fed.customColor"));
  picker.append(native, swatches);
  parent.append(picker);
  let selected;
  function choose(value) {
    selected = normalizeProjectColor(value);
    hex.value = selected.startsWith("#") ? selected : "";
    native.value = hex.value || PROJECT_COLOR_PRESETS.find(p => p.id === selected)?.hex || "#64748b";
    for (const button of swatches.children) button.setAttribute("aria-pressed", String(button.value === selected));
  }
  for (const item of [{ id: "", hex: "#64748b", labelKey: "fed.neutral" }, ...PROJECT_COLOR_PRESETS]) {
    const button = fedButton(item.labelKey, () => choose(item.id), "fed-swatch");
    button.value = item.id;
    button.title = tr(item.labelKey);
    button.style.backgroundColor = item.hex;
    swatches.append(button);
  }
  native.oninput = () => choose(native.value);
  hex.oninput = () => {
    selected = "";
    for (const button of swatches.children) button.setAttribute("aria-pressed", "false");
    if (hex.validity.valid) choose(hex.value);
  };
  choose(initial);
  return () => selected;
}

function fedBadge(value) {
  const badge = fedNode("span", "fed-badge", tr(`fed.${value}`));
  badge.dataset.state = value;
  return badge;
}

function fedIdentity(parent, label, value) {
  const row = fedNode("div", "fed-identity");
  const copy = fedButton("action.copy", async () => {
    try {
      await navigator.clipboard.writeText(value);
      copy.textContent = tr("fed.copied");
    } catch {
      copy.textContent = tr("fed.copyFailed");
    }
  });
  row.append(fedNode("span", "", tr(label)), fedNode("code", "", value), copy);
  parent.append(row);
}

function fedActions(parent, item, type, save) {
  const actions = fedNode("div", "fed-actions");
  parent.append(actions);
  if (!["active", "paused"].includes(item.state)) return;
  const peer = type === "peers";
  const path = type + "/" + encodeURIComponent(item.id);
  const pause = item.state === "active";
  if (peer && pause) {
    actions.append(fedButton("fed.ping", () => save(() => fedAdmin(path + "/ping", "POST"), {
      message: result => tr("fed.pong", { ms: result.peer.last_ping_ms }),
    })));
  }
  actions.append(fedButton(pause ? "fed.pause" : "fed.resume", () => save(() => peer
    ? fedAdmin(path + (pause ? "/pause" : "/resume"), "POST")
    : fedAdmin(path, "PATCH", { state: pause ? "paused" : "active" }))));
  actions.append(fedButton("fed.revoke", () => {
    const confirmation = fedDialog("fed.revoke", "fed-confirm");
    confirmation.append(fedNode("p", "", tr(peer ? "fed.confirmPeer" : "fed.confirmLink")));
    confirmation.append(fedButton("fed.revoke", () => {
      confirmation.parentElement.close();
      save(() => peer ? fedAdmin(path + "/revoke", "POST") : fedAdmin(path, "DELETE"));
    }, "btn-primary"));
  }, "btn-ghost fed-danger"));
}

function fedForm(parent, title, submit) {
  const group = fedGroup(parent, title);
  const form = fedNode("form", "fed-form");
  form.autocomplete = "off";
  form.onsubmit = event => {
    event.preventDefault();
    submit();
  };
  const button = fedButton(title, null, "btn-primary");
  button.type = "submit";
  group.append(form);
  return { form, button };
}

// A new render owns its callbacks. A response from a previous project or a
// dismissed dialog must never populate the current panel.
async function renderFederation(root, projectId, notice, token) {
  const panel = fedNode("div", "fed-content");
  const status = fedNode("p", "fed-note", tr("fed.loading"));
  status.setAttribute("role", "status");
  panel.append(status);
  root.replaceChildren(panel);
  if (!state.federationAdmin) {
    status.textContent = tr(state.federationEnabled ? "fed.sso" : "fed.disabled");
    return;
  }
  async function save(action, { message = () => tr("fed.saved"), sync } = {}) {
    if (panel.inert || !panel.isConnected) return;
    const focus = document.activeElement;
    panel.inert = true;
    status.classList.remove("fed-danger", "fed-success");
    status.textContent = tr("fed.loading");
    try {
      const result = await action();
      if (!panel.isConnected) return;
      if (sync) {
        sync(result);
        status.textContent = message(result);
        status.classList.add("fed-success");
        panel.inert = false;
        if (focus && panel.contains(focus)) focus.focus({ preventScroll: true });
      } else {
        await renderFederation(root, projectId, message(result), result.invite ? result : token);
      }
    } catch (error) {
      panel.inert = false;
      status.classList.add("fed-danger");
      status.textContent = fedError(error);
      status.scrollIntoView({ block: "nearest" });
    }
  }
  try {
    const [{ peers }, data, history] = await Promise.all([
      fedAdmin("peers"), fedAdmin(projectId ? "links" : "status"),
      projectId ? null : fedAdmin("invites?include_redeemed=1"),
    ]);
    if (!panel.isConnected) return;
    status.textContent = notice || "";
    status.classList.toggle("fed-success", Boolean(notice));
    if (projectId) {
      renderRemotePeers(panel, projectId, peers || [], data.links || [], save);
    } else {
      renderConnectedInstances(panel, data, peers || [], history.invites || [], save, token);
    }
  } catch (error) {
    status.textContent = fedError(error);
    panel.append(fedButton("boot.retry", () => renderFederation(root, projectId, notice, token)));
  }
}

function renderConnectedInstances(panel, self, peers, invites, save, token) {
  const identity = fedNode("section", "fed-section");
  identity.append(fedNode("h3", "", self.display_name || tr("fed.this")));
  fedIdentity(identity, "fed.instanceId", self.instance_id);
  fedIdentity(identity, "fed.url", self.public_url);
  fedIdentity(identity, "fed.fingerprint", self.public_key_fingerprint);
  panel.append(identity);
  if (token && invites.some(invite => invite.id === token.id && !invite.redeemed_at)) {
    const box = fedNode("div", "fed-section fed-token");
    box.append(fedNode("p", "fed-note", tr("fed.once")));
    fedIdentity(box, "fed.token", token.invite);
    panel.append(box);
  }
  const create = fedForm(panel, "fed.create", () =>
    save(() => fedAdmin("invites", "POST", { slug_hint: hint.value, ttl_minutes: Number(ttl.value) })));
  const hint = fedInput(create.form, "fed.label", "slug_hint", true);
  const ttl = fedInput(create.form, "fed.ttl", "ttl_minutes");
  Object.assign(ttl, { type: "number", min: "1", max: "15", value: "15", required: true });
  create.form.append(fedNode("p", "fed-note", tr("fed.slugHelp")), create.button);

  const pair = fedForm(panel, "fed.pair", () => save(() => fedAdmin("peers/accept", "POST", {
    invite: invite.value.trim(), slug: slug.value, display_name: name.value.trim(), accent_color: accent(),
  })));
  const invite = fedField(pair.form, "fed.token", fedNode("textarea", "textarea-input"));
  Object.assign(invite, { name: "invite", required: true, spellcheck: false, rows: 2 });
  const slug = fedInput(pair.form, "fed.slug", "slug", true);
  const name = fedInput(pair.form, "fed.name", "display_name");
  const accent = fedColorPicker(pair.form, "");
  pair.form.append(fedNode("p", "fed-note", tr("fed.slugHelp")), pair.button);

  panel.append(fedNode("h3", "", tr("fed.paired")));
  if (!peers.length) panel.append(fedNode("p", "fed-note", tr("fed.noPeers")));
  for (const peer of peers) {
    const card = fedNode("section", "fed-section fed-peer");
    const head = fedNode("div", "fed-row");
    const dot = fedNode("span", "fed-dot");
    const tag = normalizeProjectColor(peer.accent_color);
    if (tag) setProjectColor(dot, tag);
    head.append(dot, fedNode("strong", "", peer.display_name || peer.slug), fedBadge(peer.state));
    card.append(head, fedNode("p", "fed-note", peer.slug + " · " + peer.instance_id));
    fedIdentity(card, "fed.url", peer.endpoint_url);
    fedIdentity(card, "fed.fingerprint", peer.public_key_fingerprint);
    card.append(fedNode("p", "fed-note", tr("fed.seen", { time: fedDate(peer.last_seen_at) })));
    if (["active", "paused"].includes(peer.state)) {
      const edit = fedForm(card, "fed.edit", () => save(() =>
        fedAdmin("peers/" + encodeURIComponent(peer.id), "PATCH", { accent_color: color() })));
      const color = fedColorPicker(edit.form, peer.accent_color);
      edit.button.textContent = tr("fed.saveColor");
      edit.form.append(edit.button);
    }
    fedActions(card, peer, "peers", save);
    panel.append(card);
  }
  panel.append(fedNode("h3", "", tr("fed.invites")));
  if (!invites.length) panel.append(fedNode("p", "fed-note", tr("fed.noInvites")));
  for (const item of invites) {
    const row = fedNode("div", "fed-row fed-invite");
    row.append(fedNode("strong", "", item.slug_hint || item.id), fedBadge(item.redeemed_at ? "used" : "active"),
      fedNode("span", "fed-note", tr(item.redeemed_at ? "fed.redeemed" : "fed.expires", {
        time: fedDate(item.redeemed_at || item.expires_at),
      })));
    if (!item.redeemed_at) row.append(fedButton("fed.revoke", () =>
      save(() => fedAdmin("invites/" + encodeURIComponent(item.id), "DELETE")), "btn-ghost fed-danger"));
    panel.append(row);
  }
}

function fedPolicy(parent, link = {}, update) {
  const fields = fedNode("div", "fed-policy");
  const choices = keys => keys.map(value => [value, tr(`fed.${value}`)]);
  const direction = fedSelect(fields, "fed.direction", "direction",
    choices(["bidirectional", "outbound_only", "inbound_only"]), link.direction);
  const mode = fedSelect(fields, "fed.mode", "inbound_mode", choices(["read_only", "standard", "trusted"]), link.inbound_mode);
  const reply = fedSelect(fields, "fed.replyPolicy", "reply_policy",
    choices(["require_approval", "auto_allow_replies", "auto_allow_all"]), link.reply_policy || "require_approval");
  const warning = fedNode("p", "fed-note");
  const label = fedNode("label", "fed-toggle");
  const ordinary = fedNode("input");
  Object.assign(ordinary, { type: "checkbox", name: "allow_ordinary_text", checked: link.allow_ordinary_text === true });
  label.append(ordinary, fedNode("span", "", tr("fed.ordinary")));
  const explanation = fedNode("p", "fed-note");
  fields.append(warning, label, explanation);
  parent.append(fields);
  function explain() {
    const trusted = mode.value === "trusted";
    warning.textContent = tr(trusted ? "fed.trustedHelp" : mode.value === "standard" ? "fed.standardHelp" : "fed.readOnlyHelp");
    warning.classList.toggle("fed-warning", trusted || mode.value === "standard");
    explanation.textContent = reply.value === "auto_allow_all" ? tr("fed.allowAllHelp") : tr("fed.policyHelp", {
      outbound: tr(ordinary.checked ? "fed.directHelp" : "fed.askHelp"),
      reply: tr(reply.value === "auto_allow_replies" ? "fed.replyHelp" : "fed.reviewReplyHelp"),
    });
  }
  function reflect(saved) {
    Object.assign(link, saved);
    direction.value = link.direction;
    mode.value = link.inbound_mode;
    reply.value = link.reply_policy || "require_approval";
    ordinary.checked = link.allow_ordinary_text;
    explain();
  }
  explain();
  for (const field of [direction, mode, reply, ordinary]) {
    field.disabled = Boolean(link.revoked_at || link.state?.startsWith("revoked"));
    field.onchange = () => {
      if (!update) return explain();
      const value = field === ordinary ? ordinary.checked : field.value;
      // Display the persisted policy until the server confirms the change.
      reflect(link);
      update({ [field.name]: value });
    };
  }
  return {
    reflect,
    values: () => ({
      direction: direction.value, inbound_mode: mode.value, reply_policy: reply.value, allow_ordinary_text: ordinary.checked,
    }),
  };
}

function renderRemotePeers(panel, projectId, peers, allLinks, save) {
  const links = allLinks.filter(link => link.project_id === projectId);
  const threads = state.threads.filter(t => t.project_id === projectId && t.role === "coordinator" &&
    t.id !== state.svp?.id && t.status !== "resolved");
  const threadName = t => (t.title || tr("sidebar.coordinator")) + " · " + t.driver;
  const peerName = peer => peer.display_name ? peer.display_name + " · " + peer.slug : peer.slug;
  const active = peers.filter(peer => peer.state === "active");
  const top = fedNode("div", "fed-row");
  top.append(fedNode("span", "fed-note", tr("fed.bilateral")), fedButton("fed.connected", () => {
    const dialog = openTerraceSettings("federation");
    dialog.addEventListener("close", () => {
      if (panel.isConnected) renderFederation(panel.parentElement, projectId);
    }, { once: true });
  }));
  panel.append(top);
  if (active.length && threads.length) {
    const add = fedForm(panel, "fed.add", () => save(() => fedAdmin("links", "POST", {
      peer_id: peer.value, project_id: projectId, thread_id: thread.value,
      local_alias: local.value, remote_alias: remote.value, ...policy(),
    })));
    const peer = fedSelect(add.form, "fed.instance", "peer_id", active.map(p => [p.id, peerName(p)]));
    const thread = fedSelect(add.form, "fed.coordinator", "thread_id", threads.map(t => [t.id, threadName(t)]));
    const local = fedInput(add.form, "fed.localAlias", "local_alias", true);
    const remote = fedInput(add.form, "fed.alias", "remote_alias", true);
    local.required = remote.required = true;
    add.form.append(fedNode("p", "fed-note", tr("fed.slugHelp")));
    const { values: policy } = fedPolicy(add.form);
    const note = fedNode("p", "fed-note fed-warning", tr("fed.agy"));
    add.form.append(note, add.button);
    const checkDriver = () => {
      note.hidden = threads.find(t => t.id === thread.value)?.driver !== "agy" || policy().inbound_mode !== "read_only";
      add.button.disabled = !note.hidden;
    };
    add.form.addEventListener("change", checkDriver);
    checkDriver();
    if (!links.length) add.form.parentElement.open = true;
  } else {
    panel.append(fedNode("p", "fed-note", tr(active.length ? "fed.noCoord" : "fed.noActive")));
  }
  // Links to the same project, peer and remote alias share the ordinary-text
  // rule. Each link keeps its own reply policy.
  const policies = new Map();
  function syncPolicy({ link: saved }) {
    for (const [link, policy] of policies) {
      if (link.id === saved.id) policy.reflect(saved);
      else if (!link.revoked_at && link.peer_id === saved.peer_id && link.remote_alias === saved.remote_alias) {
        policy.reflect({ allow_ordinary_text: saved.allow_ordinary_text });
      }
    }
  }
  for (const link of links) {
    const peer = peers.find(p => p.id === link.peer_id);
    const thread = state.threads.find(t => t.id === link.thread_id);
    const card = fedNode("section", "fed-section fed-link");
    const head = fedNode("div", "fed-row");
    head.append(fedNode("strong", "", (peer?.display_name || peer?.slug || link.peer_id) + " / " + link.remote_alias),
      fedBadge(link.state));
    if (peer && peer.state !== "active" && !link.revoked_at) {
      head.append(fedNode("span", "fed-warning", tr("fed.peerState", { state: tr(`fed.${peer.state}`) })));
    }
    card.append(head, fedNode("p", "fed-note", (thread ? threadName(thread) : link.thread_id) + " / " + link.local_alias));
    policies.set(link, fedPolicy(card, link, data =>
      save(() => apiJson("/api/federation/links/" + encodeURIComponent(link.id), {
        method: "PATCH", cache: "no-store", body: JSON.stringify(data),
      }), { sync: syncPolicy })));
    fedActions(card, link, "links", save);
    panel.append(card);
  }
}

function openConnectedInstances() {
  void renderFederation($("settings-instances"));
}

function bindRemotePeers(projectId, reset) {
  const details = $("pp-remote-peers");
  const root = $("pp-federation");
  if (reset) {
    details.open = false;
    root.replaceChildren();
  }
  details.ontoggle = () => {
    if (details.open) void renderFederation(root, projectId);
    else root.replaceChildren();
  };
}

function configureFederation(meta) {
  state.federationAdmin = meta.federation_admin === true;
  state.federationEnabled = state.federationAdmin || meta.federation_enabled === true;
  const button = $("settings-tab-federation");
  if (!button) return;
  button.classList.toggle("hidden", !state.federationEnabled);
  if (!state.federationEnabled && button.ariaSelected === "true" && $("modal-terrace-settings").open) {
    openTerraceSettings();
  }
  const details = $("pp-remote-peers");
  details.classList.toggle("hidden", meta.federation_enabled == null && !state.federationEnabled);
  if (details.open && !state.federationAdmin) details.ontoggle?.();
}

export { openConnectedInstances, configureFederation, bindRemotePeers, fedNode, fedDialog, fedAdmin, fedButton, fedError };
