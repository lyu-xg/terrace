import { $, tr, state, conversationPanes, isPaneVisible } from "./state.js";

  // Snapshot reads must not create a navigation transition. In particular, WS
  // recovery waits for transitions, and a boot read can outlive a user switch.
  let snapshotSync = null;
  let stopElapsed = null;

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
    // The shared status above the preview supplies the indicator and live
    // label, including when both panes are loading at the same time.
    const preview = pane.root.querySelector(":scope > .project-transcript-placeholder").cloneNode(true);
    preview.classList.add("thread-loading");
    list.replaceChildren(preview);
  }

  function renderLoadStatus() {
    const app = $("app");
    const status = $("project-load-status");
    const panes = Object.values(conversationPanes);
    const transition = state.projectTransition;
    const sync = currentSnapshotSync();
    const syncing = sync && !sync.retry;
    const thread = panes.find(pane => pane.loadPhase && isPaneVisible(pane));
    const phase = transition?.phase || (syncing ? "refreshing" : thread?.loadPhase) ||
      (sync?.retry ? "error" : "");
    const failed = phase === "error";
    const busy = Boolean(phase && !failed);
    for (const pane of panes) {
      const list = pane.el("message-list");
      if (busy && (transition || syncing || pane.loadPhase)) list.setAttribute("aria-busy", "true");
      else list.removeAttribute("aria-busy");
    }

    if (busy) {
      stopElapsed ??= startElapsedCue($("load-elapsed"));
    } else if (stopElapsed) {
      stopElapsed();
      stopElapsed = null;
    }

    if (phase) app.dataset.projectLoad = phase;
    else delete app.dataset.projectLoad;
    const retry = $("btn-project-retry");
    retry.hidden = !failed;
    retry.onclick = failed ? () => void (transition || sync).retry() : null;
    status.hidden = !phase;
    if (!phase) return;
    status.setAttribute("role", failed ? "alert" : "status");
    status.setAttribute("aria-live", failed ? "assertive" : "polite");
    const label = $("project-load-label");
    const key = failed ? (transition ? "project.switchFailed" : "project.syncFailed")
      : phase === "refreshing" ? "project.syncing"
      : transition ? "project.switchLoading" : "thread.loadingConversation";
    if (label.dataset.i18n !== key) {
      label.dataset.i18n = key;
      label.textContent = tr(key);
    }
  }

export { beginSnapshotSync, currentSnapshotSync, startElapsedCue, showThreadSkeleton, renderLoadStatus };
