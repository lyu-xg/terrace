import { state, tr, paneForThread } from "./state.js";
import { apiJson } from "./format.js";
import { toast } from "./markdown.js";
import { renderMessages } from "./timeline.js";
import { renderComposerQueue } from "./composer.js";
import { hydratePane } from "./navigation.js";

  const choicesByThread = new Map();
  const inFlightChoices = new Set();
  const choiceDrafts = new Map();

  // A split can arrive before the card, or after a GET already moved it.
  // Keep the edge independently so a stale response cannot undo the split.
  const splitAnchors = new Map();

  function retainSplitAnchor(request, threadId = request.thread_id) {
    const anchor = splitAnchors.get(threadId)?.get(request.id);
    if (!anchor) return request;
    const moved = request.source_message_id === anchor.from
      ? { ...request, source_message_id: anchor.to } : request;
    return request.approval?.source_message_id === anchor.from
      ? { ...moved, approval: { ...request.approval, source_message_id: anchor.to } } : moved;
  }

  function retainPendingAnchor(thread) {
    if (thread.pending_request) thread.pending_request = retainSplitAnchor(thread.pending_request, thread.id);
    return thread;
  }

  function rememberChoice(request) {
    if (!request?.choice) return;
    let items = choicesByThread.get(request.thread_id);
    if (!items) choicesByThread.set(request.thread_id, items = new Map());
    // A slow hydration response may arrive after a terminal WS event.
    const previous = items.get(request.id);
    if (previous && previous.status !== "pending" && request.status === "pending") return;
    items.set(request.id, retainSplitAnchor(request));
    if (request.status !== "pending") choiceDrafts.delete(request.id);
  }

  function hasChoiceInput(threadId) {
    for (const id of choicesByThread.get(threadId)?.keys() || []) {
      // Rendering a pending card also creates an empty draft.
      const draft = choiceDrafts.get(id);
      if (inFlightChoices.has(id) || draft?.ids.size || draft?.text || draft?.expanded) return true;
    }
    return false;
  }

  function forgetChoices(threadId) {
    for (const id of choicesByThread.get(threadId)?.keys() || []) {
      choiceDrafts.delete(id);
      inFlightChoices.delete(id);
    }
    choicesByThread.delete(threadId);
    splitAnchors.delete(threadId);
  }

  function applyChoiceUpdate(request) {
    rememberChoice(request);
    const pane = paneForThread(request.thread_id);
    if (!pane) return;
    renderMessages(pane);
    if (state.queueByThread[request.thread_id]?.length) renderComposerQueue(pane);
  }

  function messageChoices(message, threadId = message.thread_id) {
    return Array.from(choicesByThread.get(threadId)?.values() || [])
      .filter((item) => item.source_message_id === message.id);
  }

  function completedChoiceAnswer(threadId, item, id = item.choice_request_id) {
    if (!id || item.attachments?.length || item.reply_to) return null;
    const request = choicesByThread.get(threadId)?.get(id);
    // A queued answer can be edited before it becomes a message.
    return request?.status === "completed" && request.choice?.answer &&
      request.resolution_summary === item.content ? request : null;
  }

  function choiceAnswerFor(message, previous) {
    if (message.role !== "user") return null;
    if (message.choice_request_id) return completedChoiceAnswer(message.thread_id, message);

    // Older answers carried the ID only in server-written hidden context.
    // Matching text and timing alone could swallow a typed reply.
    const prefix = "[Choice answer]\n";
    if (previous?.role !== "assistant" || previous.thread_id !== message.thread_id ||
        typeof message.hidden_context !== "string" || !message.hidden_context.startsWith(prefix)) return null;
    let id;
    try {
      id = JSON.parse(message.hidden_context.slice(prefix.length))?.request_id;
    } catch {
      return null;
    }
    const request = completedChoiceAnswer(message.thread_id, message, id);
    if (!request || request.source_message_id !== previous.id) return null;
    // answered_at is enqueue time. created_at is assigned when the turn starts.
    const answered = request.choice.answer.answered_at;
    const elapsed = Date.parse(message.created_at) - Date.parse(answered);
    return elapsed >= 0 && elapsed <= 5000 && message.created_at >= answered ? request : null;
  }

  function choiceSignature(threadId, message, answerIds) {
    const items = message ? messageChoices(message, threadId) : Array.from(choicesByThread.get(threadId)?.values() || []);
    return items.map((r) => [r.id, r.source_message_id, r.status, answerIds?.get(r.id)].join(":")).join(",");
  }

  function choiceNode(tag, className, text) {
    const el = document.createElement(tag);
    el.className = className;
    if (tag === "button") el.type = "button";
    if (text !== undefined) {
      el.textContent = text;
      el.dir = "auto";
    }
    return el;
  }

  function syncChoiceControls(card, id) {
    const busy = inFlightChoices.has(id);
    card.setAttribute("aria-busy", String(busy));
    for (const control of card.querySelectorAll("button, input")) control.disabled = busy;
    const submit = card.querySelector(".choice-submit");
    const draft = choiceDrafts.get(id);
    if (submit && draft) submit.disabled = busy || (!draft.ids.size && !draft.text.trim());
  }

  async function answerChoice(card, request, selected, other) {
    const { id, thread_id: threadId } = request;
    if (inFlightChoices.has(id) || choicesByThread.get(threadId)?.get(id)?.status !== "pending") return;
    inFlightChoices.add(id);
    syncChoiceControls(card, id);
    const pane = paneForThread(threadId);
    if (pane) pane.el("attention-dismiss").disabled = true;
    try {
      const data = await apiJson(`/api/threads/${threadId}/choices/${id}/answer`, {
        method: "POST", body: JSON.stringify({ selected_ids: selected, other_text: other.trim() }),
      });
      if (choicesByThread.has(threadId)) applyChoiceUpdate(data.request);
    } catch (err) {
      card.querySelector('[aria-checked="true"]')?.setAttribute("aria-checked", "false");
      if (err.status === 409 && pane?.activeThreadId === threadId) void hydratePane(pane, threadId);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      inFlightChoices.delete(id);
      for (const current of document.querySelectorAll(`.choice-card[data-choice-id="${CSS.escape(id)}"][data-state="pending"]`)) {
        syncChoiceControls(current, id);
        if (pane?.activeThreadId === threadId) pane.el("attention-dismiss").disabled = false;
      }
    }
  }

  function buildChoiceCard(request) {
    const { id, choice, status } = request;
    const card = choiceNode("section", "choice-card");
    card.dataset.choiceId = id;
    card.dataset.state = status;
    const title = choiceNode("div", "choice-title", request.question);
    title.id = "choice-title-" + id;
    card.setAttribute("aria-labelledby", title.id);
    card.append(title);
    if (status !== "pending") {
      const done = status === "completed" && choice.answer;
      const summary = choiceNode("div", "choice-summary");
      summary.setAttribute("role", "status");
      if (done) {
        const labels = (done.selected_ids || []).map((key) => choice.options.find((o) => o.id === key)?.label);
        const check = choiceNode("span", "choice-check", "✓");
        check.setAttribute("aria-label", tr("choice.answered"));
        summary.append(check, choiceNode("span", "", [...labels, done.other_text].filter(Boolean).join("\n")));
      } else {
        summary.textContent = tr(request.resolution_summary === "Superseded by user message" ? "choice.superseded" : "choice.dismissed");
      }
      card.append(summary);
      return card;
    }

    const multiple = choice.allow_multiple;
    const draft = choiceDrafts.get(id) || { ids: new Set(), text: "", expanded: false };
    choiceDrafts.set(id, draft);
    const group = choiceNode("div", "choice-options");
    group.setAttribute("role", multiple ? "group" : "radiogroup");
    group.setAttribute("aria-labelledby", title.id);
    const hint = choiceNode("div", "choice-hint", tr(multiple ? "choice.multiple" : "choice.single"));
    hint.id = "choice-hint-" + id;
    group.setAttribute("aria-describedby", hint.id);
    card.append(hint, group);
    for (const option of choice.options) {
      const row = choiceNode("button", "choice-option");
      row.dataset.optionId = option.id;
      const copy = choiceNode("span", "choice-copy");
      copy.append(choiceNode("span", "choice-label", option.label));
      if (option.recommended) {
        row.classList.add("is-recommended");
        copy.append(choiceNode("span", "choice-badge", tr("choice.recommended")));
      }
      if (option.description) copy.append(choiceNode("span", "choice-description", option.description));
      if (multiple) {
        row.setAttribute("aria-pressed", String(draft.ids.has(option.id)));
        row.addEventListener("click", () => {
          if (!draft.ids.delete(option.id)) draft.ids.add(option.id);
          row.setAttribute("aria-pressed", String(draft.ids.has(option.id)));
          syncChoiceControls(card, id);
        });
      } else {
        row.setAttribute("role", "radio");
        row.setAttribute("aria-checked", "false");
        row.tabIndex = group.children.length ? -1 : 0;
        row.addEventListener("click", () => {
          row.setAttribute("aria-checked", "true");
          void answerChoice(card, request, [option.id], "");
        });
      }
      row.append(copy);
      group.append(row);
    }
    if (!multiple) group.addEventListener("keydown", (event) => {
      const delta = { ArrowUp: -1, ArrowLeft: -1, ArrowDown: 1, ArrowRight: 1 }[event.key];
      if (!delta) return;
      const rows = [...group.children];
      const idx = rows.indexOf(event.target);
      if (idx < 0) return;
      event.preventDefault();
      const next = rows[(idx + delta + rows.length) % rows.length];
      event.target.tabIndex = -1;
      next.tabIndex = 0;
      next.focus();
    });

    const actions = choiceNode("div", "choice-actions");
    const submit = choiceNode("button", "btn btn-primary choice-submit", tr("choice.submit"));
    submit.addEventListener("click", () => void answerChoice(card, request, [...draft.ids], draft.text));
    if (choice.allow_other) {
      const toggle = choiceNode("button", "btn btn-ghost choice-other", tr("choice.other"));
      const input = choiceNode("input", "choice-input");
      input.id = "choice-input-" + id;
      input.dir = "auto";
      input.value = draft.text;
      input.placeholder = tr("choice.custom");
      input.setAttribute("aria-label", input.placeholder);
      toggle.setAttribute("aria-controls", input.id);
      toggle.setAttribute("aria-expanded", String(draft.expanded));
      toggle.hidden = draft.expanded;
      input.hidden = !draft.expanded;
      toggle.addEventListener("click", () => {
        draft.expanded = true;
        toggle.setAttribute("aria-expanded", "true");
        toggle.hidden = true;
        input.hidden = submit.hidden = false;
        input.focus();
        actions.scrollIntoView({ block: "nearest" });
      });
      input.addEventListener("input", () => {
        draft.text = input.value;
        syncChoiceControls(card, id);
      });
      input.addEventListener("keydown", (event) => {
        if (event.key === "Enter" && !event.isComposing && event.keyCode !== 229) {
          event.preventDefault();
          submit.click();
        }
      });
      actions.append(toggle, input);
    }
    submit.hidden = !multiple && !draft.expanded;
    if (multiple || choice.allow_other) {
      actions.append(submit);
      card.append(actions);
    }
    syncChoiceControls(card, id);
    return card;
  }

  function appendMessageChoices(wrap, message, pane) {
    if (message.role !== "assistant") return;
    for (const request of messageChoices(message, pane.activeThreadId)) {
      const card = buildChoiceCard(request);
      const answerId = pane.choiceAnswerIds?.get(request.id);
      if (answerId) {
        // Search, scroll anchors and reply jumps use the original message ID.
        card.dataset.msgId = card.dataset.messageId = answerId;
        const search = pane.messageSearch;
        if (search?.id === answerId && search.threadId === pane.activeThreadId && search.highlight) {
          card.classList.add("message-search-highlight");
        }
      }
      wrap.append(card);
    }
  }

export {
  rememberChoice, splitAnchors, retainSplitAnchor, retainPendingAnchor, hasChoiceInput, forgetChoices, applyChoiceUpdate, messageChoices, choiceSignature,
  appendMessageChoices, completedChoiceAnswer, choiceAnswerFor, choicesByThread, inFlightChoices,
};
