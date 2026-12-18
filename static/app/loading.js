import { $, tr, state, conversationPanes, isPaneVisible } from "./state.js";

  // Snapshot reads must not create a navigation transition. In particular, WS
  // recovery waits for transitions, and a boot read can outlive a user switch.
  let snapshotSync = null;

  function startElapsedCue(el) {
    const start = Date.now();
    let timer = setTimeout(tick, 3500);
    function tick() {
      el.textContent = tr("project.loadSeconds", { n: Math.floor((Date.now() - start) / 1000) });
      timer = setTimeout(tick, 1000);
    }
    return () => {
      clearTimeout(timer);
      el.textContent = "";
    };
  }

  function beginSnapshotSync(retry = null) {
    const sync = snapshotSync = { visit: state.projectVisit, retry };
    renderLoadStatus();
    return (retry = null) => {
      if (snapshotSync !== sync) return;
      if (retry) sync.retry = retry;
      else snapshotSync = null;
      renderLoadStatus();
    };
  }

  function currentSnapshotSync() {
    return snapshotSync?.visit === state.projectVisit && state.activeProjectId ? snapshotSync : null;
  }

  function showThreadSkeleton(pane) {
    const list = pane.el("message-list");
    delete list.dataset.renderScope;
    const preview = pane.root.querySelector(":scope > .project-transcript-placeholder").cloneNode(true);
    preview.classList.add("thread-loading");
    list.replaceChildren(preview);
  }

  function renderPaneLoad(pane, phase, owner, announce) {
    if (!phase && !pane.root.dataset.paneLoad) return;
    const failed = phase === "error";
    const busy = Boolean(phase && !failed);
    const status = pane.el("project-load-status");
    const list = pane.el("message-list");
    if (busy) list.setAttribute("aria-busy", "true");
    else list.removeAttribute("aria-busy");

    // A new read can supersede another without passing through idle.
    if (pane.loadCue && (!busy || pane.loadCue.owner !== owner)) {
      pane.loadCue.stop();
      pane.loadCue = null;
    }
    if (busy && !pane.loadCue) {
      pane.loadCue = { owner, stop: startElapsedCue(pane.el("load-elapsed")) };
    }

    if (phase) pane.root.dataset.paneLoad = phase;
    else delete pane.root.dataset.paneLoad;
    const retry = pane.el("btn-project-retry");
    retry.hidden = !failed;
    retry.onclick = failed ? () => void owner.retry() : null;
    // Shared progress and failures have one live region. Both retries remain operable.
    status.setAttribute("role", !announce ? "group" : failed ? "alert" : "status");
    status.setAttribute("aria-live", !announce ? "off" : failed ? "assertive" : "polite");
    status.hidden = !phase;
    if (!phase) return;
    const label = pane.el("project-load-label");
    const key = failed ? (state.projectTransition ? "project.switchFailed" : "project.syncFailed")
      : phase === "refreshing" ? "project.syncing"
      : state.projectTransition ? "project.switchLoading" : "thread.loadingConversation";
    if (label.dataset.i18n !== key) {
      label.dataset.i18n = key;
      label.textContent = tr(key);
    }
  }

  function renderLoadStatus() {
    const transition = state.projectTransition;
    const sync = currentSnapshotSync();
    const sharedPhase = transition?.phase || (sync && !sync.retry ? "refreshing" : "");
    let appPhase = sharedPhase;
    let announcedShared = false;
    for (const pane of Object.values(conversationPanes)) {
      const phase = isPaneVisible(pane)
        ? sharedPhase || pane.loadPhase || (sync?.retry ? "error" : "") : "";
      const shared = Boolean(phase && (sharedPhase || phase === "error"));
      const owner = shared ? transition || sync : pane.selectSeq;
      renderPaneLoad(pane, phase, owner, !shared || !announcedShared);
      announcedShared ||= shared;
      if (phase && (!appPhase || appPhase === "error")) appPhase = phase;
    }

    // Keep the shell's navigation marker independent of pane styling.
    if (appPhase) $("app").dataset.projectLoad = appPhase;
    else delete $("app").dataset.projectLoad;
  }

export { beginSnapshotSync, currentSnapshotSync, startElapsedCue, showThreadSkeleton, renderLoadStatus };
