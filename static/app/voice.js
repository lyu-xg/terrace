import { API, tr, conversationPanes, focusedPane, isPaneVisible } from "./state.js";
import { toast } from "./markdown.js";
import { composerDraftChanged, setComposerPreview } from "./composer.js";
import { focusComposerInput, getComposerInputValue, getComposerSelection, replaceComposerTextRange } from "./composer-input.js";

let voiceEnabled = false;
let voiceSession = null;

function setVoiceAvailable(available) {
  voiceEnabled = available === true && typeof navigator.mediaDevices?.getUserMedia === "function"
    && typeof MediaRecorder === "function";
  if (!voiceEnabled) cancelVoice();
  for (const pane of Object.values(conversationPanes)) {
    pane?.el("btn-voice")?.classList.toggle("hidden", !voiceEnabled || voiceSession?.pane === pane);
  }
}

function wireVoice(pane) {
  const mic = pane.el("btn-voice");
  mic.classList.toggle("hidden", !voiceEnabled);
  mic.onclick = () => startVoice(pane);
  pane.el("voice-cancel").onclick = () => cancelVoice(pane, true);
  pane.el("voice-stop").onclick = () => {
    if (voiceSession?.pane === pane) stopVoice(voiceSession);
  };
  window.addEventListener("pagehide", () => cancelVoice(pane));
  document.addEventListener("visibilitychange", () => {
    if (document.hidden && !voiceSession?.uploading) cancelVoice(pane);
  });
}

function syncVoicePane() {
  if (!voiceSession) return;
  const { pane, thread } = voiceSession;
  if (!isPaneVisible(pane) || pane.activeThreadId !== thread) cancelVoice();
}

function canFocusVoice(pane) {
  return pane === focusedPane() && isPaneVisible(pane) && !document.hidden &&
    !pane.el("composer-wrap").classList.contains("hidden") &&
    !document.querySelector(".modal-backdrop:not(.hidden), dialog[open]");
}

function releaseTracks(session) {
  for (const track of session.stream?.getTracks() || []) track.stop();
  session.stream = null;
}

function finishVoice(session, restoreFocus) {
  const { pane } = session;
  voiceSession = null;
  clearInterval(session.timer);
  pane.el("voice-bar").classList.add("hidden");
  const mic = pane.el("btn-voice");
  mic.classList.toggle("hidden", !voiceEnabled);
  if (restoreFocus && voiceEnabled && canFocusVoice(pane)) mic.focus({ preventScroll: true });
}

function cancelVoice(pane, restoreFocus = false) {
  const session = voiceSession;
  if (!session || (pane && session.pane !== pane)) return;
  finishVoice(session, restoreFocus);
  session.abort.abort();
  // Ending the source also ends the recorder. Discard any late events.
  releaseTracks(session);
}

function voiceStatus(pane, message, recording) {
  pane.el("btn-voice").classList.add("hidden");
  pane.el("voice-bar").classList.remove("hidden");
  pane.el("voice-bar").classList.toggle("is-recording", recording);
  pane.el("voice-stop").classList.toggle("hidden", !recording);
  pane.el("voice-timer").classList.toggle("hidden", !recording);
  pane.el("voice-status").classList.toggle("sr-only", recording);
  pane.el("voice-status").textContent = message;
}

async function startVoice(pane) {
  if (!voiceEnabled || !pane.activeThreadId) return;
  cancelVoice();
  const session = { pane, thread: pane.activeThreadId, abort: new AbortController(), chunks: [] };
  voiceSession = session;
  voiceStatus(pane, tr("voice.requesting"), false);
  if (canFocusVoice(pane)) pane.el("voice-cancel").focus({ preventScroll: true });
  try {
    session.stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    // Permission can resolve after cancellation or a thread change.
    if (session !== voiceSession) return releaseTracks(session);
    const types = ["audio/webm;codecs=opus", "audio/webm", "audio/mp4", "audio/ogg;codecs=opus"];
    const mimeType = types.find(type => MediaRecorder.isTypeSupported?.(type));
    session.mimeType = mimeType || "";
    const recorder = new MediaRecorder(session.stream, mimeType ? { mimeType } : {});
    session.recorder = recorder;
    recorder.ondataavailable = event => {
      if (session === voiceSession && event.data.size) session.chunks.push(event.data);
    };
    recorder.onerror = () => {
      if (session !== voiceSession) return;
      cancelVoice(pane, true);
      toast(tr("voice.recordError"));
    };
    recorder.onstop = () => {
      // WebKit may still be writing the final MP4 chunk until this event.
      releaseTracks(session);
      clearInterval(session.timer);
      if (session === voiceSession) void uploadVoice(session);
    };
    recorder.start();
    session.started = Date.now();
    const timer = pane.el("voice-timer");
    timer.textContent = "00:00";
    voiceStatus(pane, tr("voice.recording"), true);
    session.timer = setInterval(() => {
      const seconds = Math.floor((Date.now() - session.started) / 1000);
      if (seconds >= 300) return stopVoice(session);
      timer.textContent = [Math.floor(seconds / 60), seconds % 60]
        .map(value => String(value).padStart(2, "0")).join(":");
    }, 1000);
  } catch (err) {
    if (session !== voiceSession) return;
    cancelVoice(pane, true);
    toast(tr(err.name === "NotAllowedError" ? "voice.denied" : "voice.recordError"));
  }
}

function stopVoice(session) {
  if (session !== voiceSession || session.stopping || session.uploading) return;
  session.stopping = true;
  clearInterval(session.timer);
  try {
    if (session.recorder.state === "recording") session.recorder.stop();
    else releaseTracks(session);
  } catch {
    cancelVoice(session.pane, true);
    toast(tr("voice.recordError"));
  }
}

async function uploadVoice(session) {
  const { pane, recorder, chunks, abort } = session;
  session.uploading = true;
  const stopFocused = document.activeElement === pane.el("voice-stop");
  voiceStatus(pane, tr("voice.transcribing"), false);
  if (stopFocused && canFocusVoice(pane)) pane.el("voice-cancel").focus({ preventScroll: true });
  let inserted = false;
  try {
    if (!chunks.length || Date.now() - session.started < 300) return toast(tr("voice.empty"));
    const type = recorder.mimeType || chunks[0]?.type || session.mimeType || "";
    const ext = { "audio/mp4": "m4a", "audio/x-m4a": "m4a", "audio/ogg": "ogg", "video/mp4": "m4a",
      "audio/webm": "webm", "video/webm": "webm", "audio/wav": "wav", "audio/mpeg": "mp3" }[type.split(";")[0].trim().toLowerCase()];
    const body = new FormData();
    body.append("audio", new Blob(chunks, { type }), ext ? "recording." + ext : "recording");
    const res = await fetch(API("/api/transcribe"), { method: "POST", body, signal: abort.signal });
    if (session !== voiceSession) return;
    if (res.status === 422) return toast(tr("voice.empty"));
    if (!res.ok) throw new Error();
    const text = (await res.json()).text.trim();
    syncVoicePane();
    if (session !== voiceSession) return;
    if (!text) return toast(tr("voice.empty"));
    const input = pane.el("composer-input");
    if (pane.el("composer-wrap").classList.contains("hidden") || input.contentEditable === "false" ||
        input.readOnly || input.disabled) return;
    setComposerPreview(pane, false);
    if (canFocusVoice(pane)) focusComposerInput(input, { preventScroll: true });
    const draft = getComposerInputValue(input);
    const { end } = getComposerSelection(input);
    const before = /[a-z0-9]$/i.test(draft.slice(0, end)) && /^[a-z0-9]/i.test(text);
    const after = /[a-z0-9]$/i.test(text) && /^[a-z0-9]/i.test(draft.slice(end));
    const insert = (before ? " " : "") + text + (after ? " " : "");
    const caret = end + insert.length;
    replaceComposerTextRange(input, end, end, insert, caret, caret, "none");
    composerDraftChanged(pane);
    inserted = true;
  } catch {
    if (session === voiceSession) toast(tr("voice.failed"));
  } finally {
    if (session === voiceSession) finishVoice(session, !inserted);
  }
}

export { wireVoice, setVoiceAvailable, syncVoicePane, cancelVoice };
