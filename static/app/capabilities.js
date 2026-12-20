import { state, $, tr } from "./state.js";
import { apiJson } from "./format.js";

let capabilityRequest = null;

function cancelCapabilities() {
  capabilityRequest?.abort();
  capabilityRequest = null;
}

async function refreshCapabilities() {
  cancelCapabilities();
  const project = state.activeProjectId;
  if (!project) return;
  const panel = $("pp-capabilities");
  const controller = new AbortController();
  capabilityRequest = controller;
  const current = () => controller === capabilityRequest && state.projectPageOpen &&
    state.projectPageTab === "capabilities" && project === state.activeProjectId;
  panel.textContent = tr("boot.loadingShort");
  panel.scrollTop = 0;
  try {
    const inventory = await apiJson(`/api/capabilities?project_id=${encodeURIComponent(project)}`, {
      signal: controller.signal,
    });
    if (current()) renderCapabilities(panel, inventory);
  } catch (err) {
    if (!current() || err?.name === "AbortError") return;
    panel.textContent = tr("capabilities.failed");
    const retry = document.createElement("button");
    retry.type = "button";
    retry.className = "btn btn-sm";
    retry.textContent = tr("boot.retry");
    retry.onclick = refreshCapabilities;
    panel.append(retry);
  } finally {
    if (controller === capabilityRequest) capabilityRequest = null;
  }
}

function renderCapabilities(panel, { drivers, mcp_tools: tools, skills, secret_guard: guard }) {
  // Workspace metadata and tool descriptions are plain, untrusted text.
  function add(parent, tag, text = "", className = "") {
    const node = document.createElement(tag);
    node.textContent = text;
    node.className = className;
    parent.append(node);
    return node;
  }
  function section(title, count) {
    const group = add(panel, "section");
    const heading = add(group, "h3", title);
    if (count != null) add(heading, "span", count, "cap-count");
    return group;
  }
  function entry(parent, item) {
    const row = add(parent, "li");
    const name = add(row, "code", item.name);
    add(row, "p", item.description);
    return name;
  }

  panel.replaceChildren();
  const policy = section(tr("capabilities.guard"));
  policy.className = "cap-policy";
  add(policy, "p", tr("capabilities.guardHelp"));
  const mode = guard.mode;
  add(policy, "strong", mode === "redact" ? tr("capabilities.redact") :
    mode === "block" ? tr("capabilities.block") : tr("capabilities.off"),
    mode === "off" ? "cap-pill inactive" : "cap-pill");

  const agents = section(tr("capabilities.agents"));
  const driverList = add(agents, "ul", "", "cap-drivers");
  if (!drivers.length) add(agents, "p", tr("capabilities.empty"));
  for (const driver of drivers) {
    const row = add(driverList, "li");
    add(row, "span", driver.label);
    add(row, "small", driver.available ? tr("capabilities.models") + " · " + driver.model_count : "");
    add(row, "span", driver.available ? tr("capabilities.available") : tr("usage.unavailable"),
      driver.available ? "cap-status available" : "cap-status");
  }

  const discovered = section(tr("capabilities.skills"), skills.length);
  if (!skills.length) add(discovered, "p", tr("capabilities.noSkills"));
  const skillList = add(discovered, "ul");
  for (const skill of skills) {
    const name = entry(skillList, skill);
    add(name, "span", skill.scope === "workspace" ? tr("capabilities.workspace") : tr("capabilities.user"),
      "cap-scope").title = skill.source;
  }

  const mcp = section(tr("capabilities.tools"));
  const roles = add(mcp, "div", "", "cap-roles");
  roles.setAttribute("role", "group");
  roles.setAttribute("aria-label", tr("capabilities.tools"));
  add(mcp, "p", tr("capabilities.toolHelp"));
  const toolList = add(mcp, "ul");
  for (const [role, label] of [["coordinator", tr("tasks.roleCoordinator")], ["worker", tr("tasks.roleWorker")]]) {
    const items = tools.filter(tool => tool.role === role);
    const button = add(roles, "button", label + " · " + items.length);
    button.type = "button";
    button.onclick = () => {
      for (const other of roles.children) other.setAttribute("aria-pressed", String(other === button));
      toolList.replaceChildren();
      for (const tool of items) entry(toolList, tool);
      if (!items.length) add(toolList, "li", tr("capabilities.empty"));
    };
  }
  roles.firstElementChild.click();
}

export { cancelCapabilities, refreshCapabilities };
