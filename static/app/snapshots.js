import { state, projectSnapshotCache } from "./state.js";
import { clearProjectWorkerPreference, scheduleBootSnapshotSave } from "./storage.js";


  function syncActiveProjectSnapshot() {
    if (!state.activeProjectId || !state.activeProject) return;
    const existing = projectSnapshotCache.get(state.activeProjectId);
    let totalTok = 0;
    for (const thread of state.threads) {
      totalTok += (thread.total_input_tokens || 0) + (thread.total_output_tokens || 0);
    }
    projectSnapshotCache.set(state.activeProjectId, {
      project: { ...state.activeProject },
      is_git: Boolean(state.activeProjectIsGit),
      threads: state.threads.map((t) => ({ ...t })),
      memory_count: existing?.memory_count ?? state.memory.length,
      library_count: existing?.library_count ?? state.library.length,
      project_total_tokens: totalTok,
      cachedAt: Date.now(),
    });
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
  }

  function applyWsEventToProjectSnapshot(projectId, type, data) {
    if (!projectId) return;
    if (state.pendingProjectId === projectId && state.projectTransition?.updates &&
        (type.startsWith("thread.") || type === "project.updated")) {
      state.projectTransition.updates.push([type, data]);
    }
    const snap = projectSnapshotCache.get(projectId);
    if (!snap) return;
    if (type === "project.updated" && data.project) {
      snap.project = { ...snap.project, ...data.project };
      snap.cachedAt = Date.now();
      return;
    }
    if (type === "thread.created" && data.thread) {
      if (!snap.threads.some((t) => t.id === data.thread.id)) {
        snap.threads.splice(1, 0, { ...data.thread });
        snap.cachedAt = Date.now();
      }
    } else if (type === "thread.updated" && data.thread) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread.id);
      const previous = snap.threads[idx];
      const updated = { ...data.thread };
      if (previous && updated.updated_at < previous.updated_at) return;
      if (updated.role === "worker" && updated.status === "resolved") {
        clearProjectWorkerPreference(projectId, updated.id);
      }
      if (previous?.plan && (!updated.plan || previous.plan.updated_at > updated.plan.updated_at)) {
        updated.plan = previous.plan;
      }
      if (idx >= 0) snap.threads[idx] = updated;
      else snap.threads.push(updated);
      snap.cachedAt = Date.now();
    } else if (type === "thread.plan" && data.thread_id && data.plan) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread_id);
      const thread = snap.threads[idx];
      if (!thread || thread.plan?.updated_at > data.plan.updated_at) return;
      snap.threads[idx] = { ...thread, plan: data.plan };
      snap.cachedAt = Date.now();
    } else if (type === "thread.read" && data.thread_id) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread_id);
      if (idx < 0) return;
      snap.threads[idx] = {
        ...snap.threads[idx],
        last_read_message_id: data.last_read_message_id,
        unread_count: data.unread_count,
        read_watermark_set: true,
        read_watermark_manual: Boolean(data.read_watermark_manual),
      };
      snap.cachedAt = Date.now();
    } else if (type === "thread.deleted" && data.thread_id) {
      snap.threads = snap.threads.filter((t) => t.id !== data.thread_id);
      snap.cachedAt = Date.now();
    }
  }

export { syncActiveProjectSnapshot, applyWsEventToProjectSnapshot };
