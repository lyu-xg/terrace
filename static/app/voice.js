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
  pane.el("voice-cancel").onclick = () => cancelVoice(pane);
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
  if (pane !== focusedPane() || !isPaneVisible(pane) || pane.activeThreadId !== thread) cancelVoice();
}

function releaseVoice(session) {
  clearInterval(session.timer);
  try {
    if (session.recorder?.state === "recording") session.recorder.stop();
  } finally {
    for (const track of session.stream?.getTracks() || []) track.stop();
    session.stream = null;
  }
}

function cancelVoice(pane) {
  const session = voiceSession;
  if (!session || (pane && session.pane !== pane)) return;
  voiceSession = null;
  session.abort.abort();
  session.pane.el("voice-bar").classList.add("hidden");
  session.pane.el("btn-voice").classList.toggle("hidden", !voiceEnabled);
  releaseVoice(session);
}

function voiceStatus(pane, message, recording) {
  pane.el("btn-voice").classList.add("hidden");
  pane.el("voice-bar").classList.remove("hidden");
  pane.el("voice-bar").classList.toggle("is-recording", recording);
  pane.el("voice-stop").classList.toggle("hidden", !recording);
  pane.el("voice-status").textContent = message;
}

async function startVoice(pane) {
  if (!voiceEnabled || !pane.activeThreadId) return;
  cancelVoice();
  const session = { pane, thread: pane.activeThreadId, abort: new AbortController(), chunks: [] };
  voiceSession = session;
  voiceStatus(pane, tr("voice.requesting"), false);
  try {
    session.stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    // Permission can resolve after cancellation or a thread change.
    if (session !== voiceSession) return releaseVoice(session);
    const types = ["audio/webm;codecs=opus", "audio/webm", "audio/mp4", "audio/ogg;codecs=opus"];
    const mimeType = types.find(type => MediaRecorder.isTypeSupported?.(type));
    const recorder = new MediaRecorder(session.stream, mimeType ? { mimeType } : {});
    session.recorder = recorder;
    recorder.ondataavailable = event => {
      if (session === voiceSession && event.data.size) session.chunks.push(event.data);
    };
    recorder.onerror = () => {
      if (session !== voiceSession) return;
      cancelVoice();
      toast(tr("voice.recordError"));
    };
    recorder.onstop = () => {
      if (session === voiceSession) void uploadVoice(session);
    };
    recorder.start();
    session.started = Date.now();
    voiceStatus(pane, "00:00", true);
    session.timer = setInterval(() => {
      const seconds = Math.floor((Date.now() - session.started) / 1000);
      if (seconds >= 300) return stopVoice(session);
      pane.el("voice-status").textContent = [Math.floor(seconds / 60), seconds % 60]
        .map(value => String(value).padStart(2, "0")).join(":");
    }, 500);
  } catch (err) {
    if (session !== voiceSession) return;
    cancelVoice();
    toast(tr(err.name === "NotAllowedError" ? "voice.denied" : "voice.recordError"));
  }
}

function stopVoice(session) {
  if (session !== voiceSession || session.uploading) return;
  session.uploading = true;
  voiceStatus(session.pane, tr("voice.transcribing"), false);
  releaseVoice(session);
}

async function uploadVoice(session) {
  const { pane, recorder, chunks, abort } = session;
  try {
    // A device can also stop the recorder independently.
    stopVoice(session);
    if (!chunks.length || Date.now() - session.started < 300) return toast(tr("voice.empty"));
    const type = recorder.mimeType || chunks[0].type || "";
    const ext = { "audio/mp4": "m4a", "audio/x-m4a": "m4a", "audio/ogg": "ogg",
      "audio/webm": "webm", "audio/wav": "wav", "audio/mpeg": "mp3" }[type.split(";")[0].toLowerCase()];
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
    setComposerPreview(pane, false);
    const input = pane.el("composer-input");
    focusComposerInput(input, { preventScroll: true });
    const draft = getComposerInputValue(input);
    const { end } = getComposerSelection(input);
    const before = /[a-z0-9]$/i.test(draft.slice(0, end)) && /^[a-z0-9]/i.test(text);
    const after = /[a-z0-9]$/i.test(text) && /^[a-z0-9]/i.test(draft.slice(end));
    const insert = (before ? " " : "") + text + (after ? " " : "");
    const caret = end + insert.length;
    replaceComposerTextRange(input, end, end, insert, caret, caret, "none");
    composerDraftChanged(pane);
  } catch {
    if (session === voiceSession) toast(tr("voice.failed"));
  } finally {
    if (session === voiceSession) cancelVoice();
  }
}

export { wireVoice, setVoiceAvailable, syncVoicePane, cancelVoice };
