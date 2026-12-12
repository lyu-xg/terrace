import { i18n, tr } from "./state.js";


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

  function hashText(text) {
    let h = 2166136261;
    const s = String(text || "");
    for (let i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return h >>> 0;
  }

  function firstLinePreview(text, maxLen = 130) {
    const lines = String(text || "")
      .replace(/\r\n/g, "\n")
      .split("\n")
      .map((l) => l.replace(/^[#>*\-\s`]+/, "").replace(/\*\*/g, "").trim())
      .filter((l) => l && !l.startsWith("[Worker Update") && !l.startsWith("Branch:") && !l.startsWith("Status:"));
    const pick = lines[0] || "";
    return pick.length > maxLen ? pick.slice(0, maxLen - 1) + "…" : pick;
  }

  const workspaceBasename = (path = "") => path.replace(/\/+$/, "").split("/").pop() || path;

  function visibleMessageContent(m) {
    const content = String(m.content || "");
    if (m.role !== "assistant" || m.status !== "interrupted") return content;
    // Stop appends this marker to the stored transcript, outside the assistant's reply.
    return content.replace(/(^|\n\n)\*\[Turn stopped by user\]\*$/, "");
  }

export {
  fmtTokens, fmtBytes, shortTime, fullTime, formatRelativeTime, localDateKey, formatDateDividerLabel,
  buildDateDivider, hashText, firstLinePreview, workspaceBasename, visibleMessageContent,
};
