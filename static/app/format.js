import { API, i18n, tr } from "./state.js";


  async function apiJson(path, opts = {}, parse) {
    const headers = new Headers(opts.headers);
    if (!headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    const res = await fetch(API(path), { ...opts, headers });
    const read = async () => parse ? parse(await res.text()) : res.json();
    if (!res.ok) {
      let detail = `${res.status} ${res.statusText}`;
      let data;
      try {
        data = await read();
        detail = data.detail || data.error || detail;
      } catch (_) {}
      throw Object.assign(new Error(detail), { status: res.status, data });
    }
    return read();
  }

  function fmtTokens(n) {
    if (!n) return "0";
    if (n >= 1000000) return `${(n / 1000000).toFixed(1)}M`;
    if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
    return String(n);
  }

  function fmtBytes(n) {
    if (!n) return "0 B";
    if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
    if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${n} B`;
  }

  function shortTime(iso) {
    if (!iso) return "";
    try {
      const d = new Date(iso);
      return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    } catch {
      return "";
    }
  }

  function fullTime(iso) {
    if (!iso) return "";
    try {
      const d = new Date(iso);
      if (Number.isNaN(d.getTime())) return "";
      return d.toLocaleString([], {
        year: "numeric",
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
      });
    } catch {
      return "";
    }
  }

  function formatRelativeTime(iso, nowMs = Date.now()) {
    if (!iso) return "";
    const ts = Date.parse(iso);
    if (!Number.isFinite(ts)) return "";
    const diffSec = Math.floor((nowMs - ts) / 1000);
    if (diffSec < 60) return tr("time.justNow");
    if (diffSec < 3600) return tr("time.minutesAgo", { n: Math.floor(diffSec / 60) });
    if (diffSec < 86400) return tr("time.hoursAgo", { n: Math.floor(diffSec / 3600) });
    if (diffSec < 86400 * 7) return tr("time.daysAgo", { n: Math.floor(diffSec / 86400) });
    try {
      const d = new Date(ts);
      return d.toLocaleDateString([], { month: "short", day: "numeric" });
    } catch {
      return "";
    }
  }

  function localDateKey(isoOrMs) {
    if (isoOrMs == null || isoOrMs === "") return "";
    const d = typeof isoOrMs === "number" ? new Date(isoOrMs) : new Date(isoOrMs);
    if (Number.isNaN(d.getTime())) return "";
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, "0");
    const day = String(d.getDate()).padStart(2, "0");
    return `${y}-${m}-${day}`;
  }

  function formatDateDividerLabel(iso, nowMs = Date.now()) {
    const targetKey = localDateKey(iso);
    if (!targetKey) return "";
    const todayDate = new Date(nowMs);
    if (targetKey === localDateKey(todayDate.getTime())) return tr("date.today");
    const yesterdayDate = new Date(todayDate.getFullYear(), todayDate.getMonth(), todayDate.getDate() - 1);
    if (targetKey === localDateKey(yesterdayDate.getTime())) return tr("date.yesterday");
    const d = new Date(iso);
    const locale = i18n?.getLang() === "zh" ? "zh-CN" : "en-US";
    const sameYear = d.getFullYear() === todayDate.getFullYear();
    try {
      return d.toLocaleDateString(
        locale,
        sameYear ? { month: "short", day: "numeric" } : { year: "numeric", month: "short", day: "numeric" }
      );
    } catch {
      return targetKey;
    }
  }

  function buildDateDivider(iso, dateKey = localDateKey(iso)) {
    const wrap = document.createElement("div");
    wrap.className = "date-divider";
    wrap.setAttribute("role", "separator");
    wrap.dataset.dateKey = dateKey;
    const label = document.createElement("span");
    label.className = "date-divider-label";
    label.textContent = formatDateDividerLabel(iso);
    wrap.appendChild(label);
    return wrap;
  }

  function refreshRelativeTimes() {
    if (typeof document === "undefined" || document.hidden) return;
    const now = Date.now();
    document.querySelectorAll("time.msg-rel-time[data-iso]").forEach((el) => {
      const next = formatRelativeTime(el.dataset.iso, now);
      if (next && el.textContent !== next) el.textContent = next;
    });
  }

  if (typeof window !== "undefined" && typeof window.setInterval === "function") {
    window.setInterval(refreshRelativeTimes, 30000);
  }

  function runtimeNotice(note) {
    if (!note) return "";
    const guard = note.guardrail && tr("guard.notice", { reason: tr(`guard.trip.${note.guardrail.kind}`) });
    const warning = [note.workspace_changed && tr("worker.workspaceChanged"), guard].filter(Boolean).join(" ");
    if (!note.reason || note.reason === "guardrail" || note.reason === "workspace_changed") return warning;
    const label = r => [r.driver, r.model].filter(Boolean).join(" ");
    const time = new Date(note.until).toLocaleString(undefined, {
      month: "short", day: "numeric", hour: "2-digit", minute: "2-digit",
    });
    const when = tr(note.estimated ? "quota.estimate" : "quota.reset", { time });
    const action = note.selected ? tr("quota.switched", { runtime: label(note.selected) })
      : tr(`quota.${note.reason}`);
    return [warning, tr("quota.notice", { primary: label(note.limited), when, action })].filter(Boolean).join(" ");
  }

  function displayAuthorLabel(message) {
    const label = message?.author_label || "";
    return message?.role === "assistant" ? label.trimEnd().replace(/:+$/, "") : label;
  }

export {
  displayAuthorLabel, runtimeNotice, apiJson, fmtTokens, fmtBytes, shortTime, fullTime, formatRelativeTime, localDateKey,
  formatDateDividerLabel, buildDateDivider,
};
