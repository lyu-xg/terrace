/* Usage ledger, provider quotas and their panel lifecycle */
(() => {
  "use strict";

  const { $, escHtml } = window.TerraceDOM;

  window.createTerraceUsage = ({ tr, i18n, apiJson }) => {
    const usagePanel = {
      window: "7d", data: null, request: null, status: "", ledgerStatus: false,
      quotaPoll: null, clock: null,
    };
    const usageNames = { agy: "Antigravity", codex: "Codex", claude: "Claude", pi: "Pi" };
    const piQuotaNames = {
      kimi_coding_api: "Pi · Kimi",
      deepseek_api: "Pi · DeepSeek",
      pi_providers: "Pi · Kimi / DeepSeek",
    };
    const usageGroups = {
      gemini: "usage.group.gemini",
      claude_gpt: "usage.group.claudeGpt",
      kimi: "usage.group.kimi",
      kimi_code: "usage.group.kimiCode",
      kimi_total: "usage.group.kimiTotal",
    };
    const usagePaceKeys = { under: "usage.paceUnder", on: "usage.paceOn", ahead: "usage.paceAhead" };
    const claudeQuotaLabels = {
      seven_day_opus: "Opus",
      seven_day_sonnet: "Sonnet",
    };
    const usageLocale = () => i18n?.getLang() === "zh" ? "zh-CN" : "en";
    const usageNumber = (value) => value.toLocaleString(usageLocale());
    const usagePercent = (value) => (value / 100).toLocaleString(usageLocale(), {
      style: "percent", maximumFractionDigits: 1,
    });
    const usageMinuteMs = 60_000;
    const clampUsagePercent = (value) => Math.max(0, Math.min(100, value));

    function formatUsageWindow(minutes) {
      if (!Number.isFinite(minutes) || minutes <= 0) return "";
      if (minutes >= 1440 && minutes % 1440 === 0) {
        return tr("usage.meterWindowDays", { n: usageNumber(minutes / 1440) });
      }
      if (minutes >= 60 && minutes % 60 === 0) {
        return tr("usage.meterWindowHours", { n: usageNumber(minutes / 60) });
      }
      return tr("usage.meterWindow", { n: usageNumber(minutes) });
    }

    function usageMeterLabel(quota, meter, index) {
      let windowLabel = formatUsageWindow(meter.window_minutes);
      if (quota.driver === "pi" && (quota.source === "kimi_coding_api" || quota.source === "pi_providers")) {
        if (meter.meter === "limit_month_code" || meter.meter === "limit_month_total") {
          windowLabel = tr("usage.monthly");
        } else if (meter.meter === "usage") {
          windowLabel = tr("usage.overall");
        }
      }
      windowLabel = windowLabel
        || (quota.driver === "codex"
          ? (meter.meter === "primary" ? tr("usage.primary") : tr("usage.secondary"))
          : tr("usage.bucket", { n: index + 1 }));
      const groupKey = Object.hasOwn(usageGroups, meter.group) ? usageGroups[meter.group] : "";
      const group = groupKey ? tr(groupKey) : quota.driver === "claude" ? claudeQuotaLabels[meter.meter] : "";
      return group ? `${group} · ${windowLabel}` : windowLabel;
    }

    function formatUsageResetCountdown(remainingMs) {
      if (remainingMs <= 0) return tr("usage.resetDue");
      const minutes = Math.floor(remainingMs / usageMinuteMs);
      if (!minutes) return tr("usage.resetSoon");
      const hours = Math.floor(minutes / 60);
      const days = Math.floor(hours / 24);
      if (days) {
        const rest = hours % 24;
        return rest ? tr("usage.resetInDaysHours", { d: days, h: rest }) : tr("usage.resetInDays", { d: days });
      }
      if (hours) {
        const rest = minutes % 60;
        return rest ? tr("usage.resetInHoursMinutes", { h: hours, m: rest }) : tr("usage.resetInHours", { h: hours });
      }
      return tr("usage.resetInMinutes", { m: minutes });
    }

    function usageMeterPacing(meter, remainingMs) {
      const reportedUsed = meter.used_percent ?? (Number.isFinite(meter.remaining_percent) ? 100 - meter.remaining_percent : null);
      const used = Number.isFinite(reportedUsed) ? clampUsagePercent(reportedUsed) : null;
      const windowMs = meter.window_minutes * usageMinuteMs;
      if (used == null || !Number.isFinite(windowMs) || !(remainingMs > 0 && remainingMs <= windowMs)) {
        return { used, cycle: null, pace: "" };
      }
      const cycle = clampUsagePercent((windowMs - remainingMs) / windowMs * 100);
      const delta = used - cycle;
      return { used, cycle, pace: delta <= -5 ? "under" : delta >= 5 ? "ahead" : "on" };
    }

    function renderUsageMeter(name, label, meter, now) {
      const resetMs = Date.parse(meter.resets_at);
      const remainingMs = resetMs - now;
      const { used, cycle, pace } = usageMeterPacing(meter, remainingMs);
      const remaining = Number.isFinite(meter.remaining_percent) ? clampUsagePercent(meter.remaining_percent)
        : used == null ? null : 100 - used;
      const usedText = used == null ? "" : tr("usage.used", { value: usagePercent(used) });
      const color = used >= 90 ? " usage-meter-danger" : pace === "ahead" ? " usage-meter-warm" : "";
      const cycleText = cycle == null ? "" : usagePercent(cycle);
      const reset = Number.isFinite(resetMs) ? new Date(resetMs) : null;
      const resetOptions = { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" };
      return `<div class="usage-meter${color}">
        <div class="usage-meter-header">
          <span class="usage-meter-label">${escHtml(label)}</span>
          ${remaining == null ? "" : `<span class="usage-meter-remaining">${escHtml(tr("usage.remaining", { value: usagePercent(remaining) }))}</span>`}
        </div>
        ${used == null ? "" : `<div class="usage-meter-track">
          <progress max="100" value="${used}" aria-label="${escHtml(`${name} · ${label}`)}" aria-valuetext="${escHtml(usedText)}"></progress>
          ${cycle == null ? "" : `<span class="usage-cycle-tick" style="--usage-cycle: ${cycle}%" title="${escHtml(tr("usage.cycleElapsed", { value: cycleText }))}" aria-hidden="true"></span>`}
        </div>
        <div class="usage-note usage-meter-comparison">
          <span>${escHtml(usedText)}</span>
          ${cycle == null ? "" : `<span>${escHtml(tr("usage.cycle", { value: cycleText }))}</span>
          <span class="usage-meter-pace">${escHtml(tr(usagePaceKeys[pace]))}</span>`}
        </div>`}
        ${meter.remaining_amount != null ? `<div class="usage-note">${escHtml(tr("usage.remainingAmount", { n: usageNumber(meter.remaining_amount) }))}</div>` : ""}
        ${reset ? `<div class="usage-note usage-meter-reset">
          <span>${escHtml(formatUsageResetCountdown(remainingMs))}</span>
          <time datetime="${escHtml(meter.resets_at)}" title="${escHtml(reset.toLocaleString(usageLocale(), {
            ...resetOptions, year: "numeric", second: "2-digit", timeZoneName: "short",
          }))}">${escHtml(reset.toLocaleString(usageLocale(), resetOptions))}</time>
        </div>` : ""}
      </div>`;
    }

    function usageMetrics(totals) {
      const metrics = [
        [tr("usage.turns"), usageNumber(totals.turns)],
        [tr("usage.input"), usageNumber(totals.input_tokens)],
        [tr("usage.output"), usageNumber(totals.output_tokens)],
        [tr("usage.cacheRead"), usageNumber(totals.cache_read_tokens)],
        [tr("usage.cacheCreation"), usageNumber(totals.cache_creation_tokens)],
        [tr("usage.thinking"), usageNumber(totals.thinking_tokens)],
        [tr("usage.coverage"), usagePercent(100 * totals.telemetry_coverage)],
      ];
      if (totals.reported_cost_usd > 0) {
        metrics.push([tr("usage.cost"), totals.reported_cost_usd.toLocaleString(usageLocale(), {
          style: "currency", currency: "USD", maximumFractionDigits: 6,
        })]);
      }
      return metrics.map(([label, value]) => `<div><dt>${escHtml(label)}</dt><dd>${escHtml(value)}</dd></div>`).join("");
    }

    function usageModelLabel(row) {
      return `${usageNames[row.driver] || row.driver} · ${row.model || tr("usage.defaultModel")}`;
    }

    function renderUsageEfficiency(efficiency) {
      if (!efficiency) return "";
      const { workers, by_model: models } = efficiency;
      const completed = workers.resolved + workers.done;
      const terminal = completed + workers.failed + workers.cancelled;
      const percent = (value) => usagePercent(100 * value);
      const average = (value) => value.toLocaleString(usageLocale(), { maximumFractionDigits: 1 });
      const metrics = [
        [tr("usage.workerCompletion"), terminal ? percent(workers.completion_rate) : "—",
          terminal ? `${usageNumber(completed)} / ${usageNumber(terminal)}` : ""],
        [tr("usage.tokenWaste"), efficiency.total_tokens ? percent(efficiency.waste_ratio) : "—"],
        [tr("usage.avgWorker"), completed && workers.avg_tokens_per_completed_worker > 0 ? average(workers.avg_tokens_per_completed_worker) : "—"],
      ];
      const rows = models.map((row) => {
        const settled = row.completed_turns + row.failed_turns;
        return `<tr>
          <th scope="row">${escHtml(usageModelLabel(row))}</th>
          <td>${settled ? `<span class="usage-pass-bar" aria-hidden="true" style="--pass: ${clampUsagePercent(row.pass_rate * 100)}%"></span>${escHtml(percent(row.pass_rate))}` : "—"}</td>
          <td>${row.total_tokens ? escHtml(average(row.avg_tokens_per_turn)) : "—"}</td>
          <td>${row.total_tokens ? escHtml(usageNumber(row.wasted_tokens)) : "—"}</td>
        </tr>`;
      }).join("");
      const columns = [tr("usage.driverModel"), tr("usage.passRate"), tr("usage.avgTurn"), tr("usage.waste")];
      return `<h3 id="usage-efficiency-title">${escHtml(tr("usage.efficiency"))}</h3>
        <dl>${metrics.map(([label, value, sample]) => `<div><dt>${escHtml(label)}</dt><dd>${escHtml(value)}${sample ? ` <small>${escHtml(sample)}</small>` : ""}</dd></div>`).join("")}</dl>
        ${rows ? `<table aria-labelledby="usage-efficiency-title">
          <thead><tr>${columns.map((label) => `<th scope="col">${escHtml(label)}</th>`).join("")}</tr></thead>
          <tbody>${rows}</tbody>
        </table><p class="usage-note">${escHtml(tr("usage.efficiencyNote"))}</p>`
          : `<p class="usage-note">${escHtml(tr("usage.empty"))}</p>`}`;
    }

    function renderPiBalances(quota) {
      if (quota.driver !== "pi" || !Array.isArray(quota.balances)) return "";
      return quota.balances.map(({ provider, currency, amount }) => {
        if (provider !== "deepseek" || !/^[A-Z]{3}$/.test(currency) || !Number.isFinite(amount)) return "";
        const formatted = amount.toLocaleString(usageLocale(), { style: "currency", currency });
        return `<div class="usage-note">${escHtml(tr("usage.deepSeekBalance", { amount: formatted }))}</div>`;
      }).join("");
    }

    function renderUsageQuotas(quotas, now = Date.now()) {
      const reasons = {
        refresh_required: "usage.refreshRequired",
        cli_missing: "usage.cliMissing",
        cli_version: "usage.cliVersion",
        claude_cli_version: "usage.claudeCliVersion",
        command_failed: "usage.commandFailed",
        timeout: "usage.timeout",
        unrecognized_response: "usage.unrecognized",
        no_local_snapshot: "usage.noSnapshot",
        no_claude_snapshot: "usage.claudeNote",
        multi_provider: "usage.piNote",
      };
      return quotas.map((quota) => {
        const name = quota.driver === "pi" && quota.status !== "unavailable" && Object.hasOwn(piQuotaNames, quota.source)
          ? piQuotaNames[quota.source] : usageNames[quota.driver] || quota.driver;
        const perProvider = quota.reason === "multi_provider";
        const stale = !perProvider && quota.status === "stale";
        const chip = perProvider ? tr("usage.perProvider")
          : quota.refreshing || quota.status === "pending" ? tr("usage.checkingQuota")
          : stale ? tr("usage.stale")
          : quota.status !== "ok" ? tr("usage.unavailable") : "";
        const meters = quota.meters.map((meter, index) =>
          renderUsageMeter(name, usageMeterLabel(quota, meter, index), meter, now)
        ).join("");
        const credits = quota.credits;
        const creditText = credits?.unlimited ? tr("usage.unlimitedCredits")
          : credits?.balance != null ? tr("usage.credits", { n: usageNumber(credits.balance) })
          : credits?.has_credits ? tr("usage.hasCredits")
          : credits?.has_credits === false ? tr("usage.noCredits") : "";
        const noteKey = quota.driver === "pi" && quota.reason === "auth_required"
          ? (quota.source === "deepseek_api" ? "usage.deepSeekSignIn" : "usage.kimiSignIn")
          : reasons[quota.reason];
        const note = noteKey ? tr(noteKey) : "";
        return `<article class="usage-quota" data-driver="${escHtml(quota.driver)}">
          <div class="usage-quota-header"><h4>${escHtml(name)}</h4>
            ${chip ? `<span class="usage-chip${stale ? " usage-chip-stale" : ""}">${escHtml(chip)}</span>` : ""}
          </div>
          ${meters}
          ${renderPiBalances(quota)}
          ${creditText ? `<div class="usage-note">${escHtml(creditText)}</div>` : ""}
          ${note ? `<div class="usage-note">${escHtml(note)}</div>` : ""}
        </article>`;
      }).join("");
    }

    function usageLedgerErrorKey(code) {
      return code === "timeout" ? "usage.ledgerTimeout" : "usage.ledgerError";
    }

    function renderUsageState() {
      const { data, request, status, ledgerStatus, window: range } = usagePanel;
      const hasLedger = Boolean(data?.ledger);
      const refreshing = Boolean(request) && status === "usage.refreshing";
      for (const id of ["usage-status", "usage-ledger-status"]) {
        const message = ledgerStatus === (id === "usage-ledger-status") ? status : "";
        const region = $(id);
        region.classList.toggle("sr-only", !message || ((id === "usage-ledger-status" ? hasLedger : Boolean(data)) && message === "usage.loading"));
        const text = message ? tr(message) : "";
        if (region.textContent !== text) region.textContent = text;
      }
      $("usage-quotas").classList.toggle("hidden", !data);
      $("usage-ledger").classList.toggle("hidden", !hasLedger);
      $("usage-quotas").setAttribute("aria-busy", String(refreshing || Boolean(request && !data)));
      $("usage-ledger").setAttribute("aria-busy", String(Boolean(request && (range !== data?.window || !hasLedger))));
      $("btn-usage-refresh").setAttribute("aria-disabled", String(refreshing));
      const displayedRange = data?.window ?? range;
      document.querySelectorAll("[data-usage-window]").forEach((button) => {
        button.setAttribute("aria-pressed", String(button.dataset.usageWindow === displayedRange));
      });
    }

    function renderUsage() {
      const { data } = usagePanel;
      if (!data) return;
      $("usage-quotas").innerHTML = renderUsageQuotas(data.quotas);
      if (!data.ledger) return;
      $("usage-totals").innerHTML = usageMetrics(data.ledger.totals);
      $("usage-efficiency").innerHTML = renderUsageEfficiency(data.efficiency);
      for (const [id, rows, label] of [
        ["usage-by-driver", data.ledger.by_driver, (row) => usageNames[row.driver] || row.driver],
        ["usage-by-model", data.ledger.by_model, usageModelLabel],
        ["usage-by-project", data.ledger.by_project, (row) => row.project_name],
      ]) {
        $(id).innerHTML = rows.length ? rows.map((row) => `<div class="usage-ledger-row">
          <h4>${escHtml(label(row))}</h4><dl>${usageMetrics(row)}</dl>
        </div>`).join("") : `<p class="usage-note">${escHtml(tr("usage.empty"))}</p>`;
      }
    }

    async function loadUsage({ refresh = false, range = usagePanel.window, pollUntil = 0 } = {}) {
      if (usagePanel.request && range === usagePanel.window && (!refresh || usagePanel.status === "usage.refreshing")) return;
      refresh ||= usagePanel.status === "usage.refreshing" && Boolean(usagePanel.request);
      clearTimeout(usagePanel.quotaPoll);
      usagePanel.quotaPoll = null;
      usagePanel.request?.abort();
      const request = new AbortController();
      const preservingLedgerError = Boolean(pollUntil && usagePanel.ledgerStatus && !refresh && range === usagePanel.window);
      Object.assign(usagePanel, {
        window: range, request,
        status: refresh ? "usage.refreshing" : preservingLedgerError ? usagePanel.status : pollUntil ? "" : "usage.loading",
        ledgerStatus: preservingLedgerError ? true : !refresh && Boolean(usagePanel.data) && (range !== usagePanel.data.window || !usagePanel.data.ledger),
      });
      renderUsageState();
      try {
        const data = await apiJson(`/api/usage?window=${range}&refresh_quota=${refresh ? 1 : 0}`, { signal: request.signal });
        if (request.signal.aborted) return;
        if (data.ledger_error || !data.ledger) {
          if (usagePanel.data?.ledger) {
            usagePanel.data = {
              ...usagePanel.data,
              generated_at: data.generated_at,
              quotas: data.quotas,
            };
            usagePanel.window = usagePanel.data.window;
          } else {
            usagePanel.data = data;
          }
          usagePanel.status = usageLedgerErrorKey(data.ledger_error);
          usagePanel.ledgerStatus = true;
        } else {
          usagePanel.data = data;
          usagePanel.status = "";
          usagePanel.ledgerStatus = false;
        }
        renderUsage();
        if (data.quotas.some((quota) => quota.refreshing)) {
          const until = pollUntil || Date.now() + 35000;
          if (Date.now() < until) {
            usagePanel.quotaPoll = setTimeout(() => void loadUsage({ pollUntil: until }), 1500);
          }
        }
      } catch (_) {
        if (request.signal.aborted) return;
        usagePanel.window = usagePanel.data?.window ?? range;
        usagePanel.status = "usage.loadError";
      }
      usagePanel.request = null;
      renderUsageState();
    }

    function openUsage() {
      usagePanel.clock ??= setInterval(() => {
        if (usagePanel.data) $("usage-quotas").innerHTML = renderUsageQuotas(usagePanel.data.quotas);
      }, 30_000);
      void loadUsage();
    }

    function closeUsage() {
      clearInterval(usagePanel.clock);
      usagePanel.clock = null;
      clearTimeout(usagePanel.quotaPoll);
      usagePanel.quotaPoll = null;
      usagePanel.request?.abort();
      usagePanel.request = null;
      usagePanel.status = "";
      usagePanel.ledgerStatus = false;
    }

    function wireEvents() {
      $("btn-usage-refresh").addEventListener("click", () => void loadUsage({ refresh: true }));
      document.querySelectorAll("[data-usage-window]").forEach((button) => {
        button.addEventListener("click", () => void loadUsage({ range: button.dataset.usageWindow }));
      });
    }

    function refreshLanguage() {
      if ($("settings-usage").classList.contains("hidden")) return;
      renderUsage();
      renderUsageState();
    }

    return {
      open: openUsage, close: closeUsage, wireEvents, refreshLanguage,
    };
  };
})();
