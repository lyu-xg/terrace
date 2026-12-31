package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func channelError(err error) error {
	switch {
	case errors.Is(err, model.ErrAutoBindLimit):
		return failure(http.StatusTooManyRequests, err.Error())
	case errors.Is(err, model.ErrChannelInput), errors.Is(err, model.ErrChannelSecretBlocked):
		return badRequest(err.Error())
	case errors.Is(err, model.ErrChannelConflict):
		return conflict(err.Error())
	case errors.Is(err, model.ErrChannelUnbound):
		return notFound("Conversation is unbound")
	case errors.Is(err, model.ErrChannelUnavailable):
		return failure(503, err.Error())
	case errors.Is(err, orchestrator.ErrClosed):
		return failure(503, "Server is shutting down")
	default:
		return err
	}
}

type outboundModeInput struct{ value *string }

func (m *outboundModeInput) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &m.value); err != nil || m.value == nil {
		return errors.New("outbound_mode must be a string")
	}
	return nil
}

func (s *Server) bindingAPI(w http.ResponseWriter, r *http.Request, operator bool) (any, error) {
	project := projectID(r)
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if _, err := s.project(r); err != nil {
			return nil, err
		}
		if r.URL.Query().Get("scope") == "all" {
			return s.store.ChannelInventory("")
		}
		return s.store.ChannelInventory(project)
	case "POST":
		var body struct {
			model.ChannelBinding
			Outbound     outboundModeInput `json:"outbound_mode"`
			ResetSession bool              `json:"reset_session"`
		}
		if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
			return nil, err
		}
		if strings.HasPrefix(body.ThreadID, "chat_") {
			return nil, notFound("Thread not found")
		}
		if !operator {
			if err := s.authorizeExecPolicy(r, body.ExecPolicy); err != nil {
				return nil, err
			}
		}
		// A serialized new binding carries the empty default. It cannot
		// change an existing binding. Mode changes on PATCH still require the owner.
		if body.Outbound.value != nil && *body.Outbound.value != "" {
			if !operator && !s.isInstanceOwner(r, instanceOwnerSubject()) {
				return nil, forbidden("Direct SSO as the instance owner is required for outbound_mode")
			}
			body.OutboundMode = *body.Outbound.value
		}
		body.ProjectID = project
		if body.ThreadID == "" {
			coord, err := s.store.GetCoordinatorThread(project)
			if err != nil {
				return nil, err
			}
			if coord == nil {
				return nil, badRequest("project has no default Coordinator")
			}
			body.ThreadID = coord.ID
		}
		b, err := s.orch.BindChannel(body.ChannelBinding, body.ResetSession)
		return response{"binding": b}, channelError(err)
	default:
		var body struct {
			Outbound   outboundModeInput `json:"outbound_mode"`
			Topic      *string           `json:"topic_mode"`
			Running    *string           `json:"running_mode"`
			Owners     *[]string         `json:"owner_ids"`
			ExecPolicy execPolicyInput   `json:"exec_policy"`
		}
		disable := r.Method == "DELETE"
		if !disable {
			if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
				return nil, err
			}
		}
		if !operator {
			if err := s.authorizeExecPolicy(r, body.ExecPolicy.policy); err != nil {
				return nil, err
			}
		}
		if body.Outbound.value != nil && !operator && !s.isInstanceOwner(r, instanceOwnerSubject()) {
			return nil, forbidden("Direct SSO as the instance owner is required for outbound_mode")
		}
		err := s.orch.PatchChannel(project, r.PathValue("binding_id"), model.ChannelBindingPatch{Topic: body.Topic, Running: body.Running, Outbound: body.Outbound.value, Owners: body.Owners, Disable: disable, ExecPolicy: body.ExecPolicy.policy})
		return response{"ok": true}, channelError(err)
	}
}

type adapterEndpoint func(http.ResponseWriter, *http.Request, string) (any, error)

// ChannelHandler has its own route table. Authentication on this listener never
// consumes Web proxy headers or the Unix peer identity.
func (s *Server) ChannelHandler(tokens map[string]string) http.Handler {
	return s.ChannelHandlerWithRecorders(tokens, nil)
}

// ChannelHandlerWithRecorders gives a recorder the identity of its adapter
// exclusively for recording messages already sent by another process.
func (s *Server) ChannelHandlerWithRecorders(tokens, recorders map[string]string) http.Handler {
	type credential struct {
		id         string
		digest     [sha256.Size]byte
		recordOnly bool
	}
	var credentials []credential
	for id, token := range tokens {
		credentials = append(credentials, credential{id, sha256.Sum256([]byte(token)), false})
	}
	for id, token := range recorders {
		credentials = append(credentials, credential{id, sha256.Sum256([]byte(token)), true})
	}
	type adapterKey struct{}
	mux := http.NewServeMux()
	add := func(pattern string, h adapterEndpoint) {
		route(mux, pattern, func(w http.ResponseWriter, r *http.Request) (any, error) {
			value, err := h(w, r, r.Context().Value(adapterKey{}).(string))
			return value, channelError(err)
		})
	}
	add("POST /channel/v1/outbound/send", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		return s.channelOutbound(w, r, true, id)
	})
	add("POST /channel/v1/outbound/record", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		return s.channelOutbound(w, r, false, id)
	})
	add("GET /channel/v1/bindings", func(_ http.ResponseWriter, r *http.Request, id string) (any, error) {
		return s.store.AdapterChannelState(id, r.URL.Query().Get("conversation_id"))
	})
	add("GET /channel/v1/discoveries", func(_ http.ResponseWriter, _ *http.Request, id string) (any, error) {
		items, err := s.store.AdapterDiscoveries(id)
		return response{"discoveries": items}, err
	})
	// Resolve from metadata before the adapter enriches or uploads the first DM.
	add("POST /channel/v1/resolve", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		var body struct {
			Conversation model.ChannelConversation `json:"conversation"`
			Sender       model.ChannelSender       `json:"sender"`
		}
		if err := decodeBody(w, r, &body, 8<<10, false); err != nil {
			return nil, err
		}
		if body.Conversation.ID == "" || body.Conversation.Kind != "direct" || (body.Sender.ID == "" && (body.Sender.StableID == "" || body.Sender.StableIDType == "")) {
			return nil, model.ErrChannelInput
		}
		resolution, err := s.orch.ResolveChannelConversation(id, body.Conversation, body.Sender)
		mode := ""
		if binding := resolution.Binding; binding != nil && binding.ConversationKind == body.Conversation.Kind {
			mode = binding.TopicMode
		}
		return response{"topic_mode": mode, "awaiting_binding": resolution.AwaitingBinding}, err
	})
	add("POST /channel/v1/discoveries", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		var chat model.ChannelConversation
		if err := decodeBody(w, r, &chat, 8<<10, false); err != nil {
			return nil, err
		}
		err := s.store.RecordChannelDiscovery(id, chat)
		return response{"ok": true}, err
	})
	add("POST /channel/v1/events", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		var event model.ChannelEvent
		if err := decodeBody(w, r, &event, jsonLimit, false); err != nil {
			return nil, err
		}
		result, err := s.orch.ReceiveChannelEvent(r.Context(), id, event)
		if err == nil && result.Status == "awaiting_binding" {
			return nil, failure(http.StatusUnprocessableEntity, result.Reason)
		}
		if err == nil && result.Status == "overlap" {
			writeJSON(w, 409, response{"status": "overlap", "seen_message_ids": append([]string{}, result.Seen...)})
			return nil, nil
		}
		return result, err
	})
	add("POST /channel/v1/attachments", s.channelAttachment)
	add("POST /channel/v1/outbox/dead/claim", func(_ http.ResponseWriter, _ *http.Request, id string) (any, error) {
		notice, err := s.store.ClaimChannelDeadNotice(id)
		return response{"notice": notice}, err
	})
	add("GET /channel/v1/outbox", s.channelOutbox)
	add("POST /channel/v1/outbox/{id}/ack", func(w http.ResponseWriter, r *http.Request, id string) (any, error) {
		var ack model.ChannelAck
		if err := decodeBody(w, r, &ack, jsonLimit, false); err != nil {
			return nil, err
		}
		err := s.orch.AckChannelOutbox(id, r.PathValue("id"), ack)
		return response{"ok": true}, err
	})
	// Check scope before routing, including unknown paths and wrong methods.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			writeError(w, r, failure(401, "Adapter token required"))
			return
		}
		sum := sha256.Sum256([]byte(token))
		var match *credential
		for i := range credentials {
			c := &credentials[i]
			if subtle.ConstantTimeCompare(sum[:], c.digest[:]) == 1 {
				if match != nil {
					writeError(w, r, failure(401, "Ambiguous adapter token"))
					return
				}
				match = c
			}
		}
		if match == nil || match.id == "" {
			writeError(w, r, failure(401, "Invalid adapter token"))
			return
		}
		if match.recordOnly && (r.Method != http.MethodPost || r.URL.Path != "/channel/v1/outbound/record") {
			writeError(w, r, forbidden("record_only token cannot access this endpoint"))
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), adapterKey{}, match.id)))
	})
}
func (s *Server) channelAttachment(w http.ResponseWriter, r *http.Request, id string) (any, error) {
	conversation := r.URL.Query().Get("conversation_id")
	if conversation == "" {
		return nil, model.ErrChannelUnbound
	}
	state, err := s.store.AdapterChannelState(id, conversation)
	if err != nil {
		return nil, err
	}
	if len(state.Bindings) == 0 {
		return nil, model.ErrChannelUnbound
	}
	b := state.Bindings[0]
	name := uploadFilename(r, "upload.bin")
	u, err := stageUpload(w, r, projectStorage(s.cfg.UploadsDir, b.ProjectID), name, false)
	if err != nil {
		return nil, err
	}
	defer u.close()
	text, err := u.extracted(r.Context(), name, false)
	if err != nil {
		return nil, err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	if err := u.checkLocation(); err != nil {
		return nil, err
	}
	a, err := s.store.AddChannelAttachment(id, conversation, b.ID, model.Attachment{ProjectID: b.ProjectID, Filename: name, MimeType: u.mime, SizeBytes: u.size, FilePath: u.path, IsImage: u.image, ExtractedText: text})
	if err != nil {
		return nil, err
	}
	u.persisted = true
	return response{"attachment": a.Public()}, nil
}
func channelNumber(r *http.Request, key string, fallback, low, high int) (int, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < low || n > high {
		return 0, badRequest("Invalid " + key)
	}
	return n, nil
}
func (s *Server) channelOutbox(w http.ResponseWriter, r *http.Request, id string) (any, error) {
	if r.Method != "GET" {
		w.Header().Set("Allow", "GET")
		return nil, failure(http.StatusMethodNotAllowed, "Use GET to claim channel messages")
	}
	wait, err := channelNumber(r, "wait", 0, 0, 30)
	if err != nil {
		return nil, err
	}
	limit, err := channelNumber(r, "limit", 20, 1, 100)
	if err != nil {
		return nil, err
	}
	deadline := time.NewTimer(time.Duration(wait) * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		items, updated, err := s.store.ClaimChannelOutbox(id, limit)
		for _, expiry := range updated {
			thread := expiry.Thread
			for _, m := range expiry.Messages {
				s.bus.Publish("message.updated", response{"project_id": thread.ProjectID, "thread_id": thread.ID, "message": m})
			}
			s.bus.Publish("thread.updated", response{"project_id": thread.ProjectID, "thread": s.threadView(thread)})
		}
		if err != nil || len(items) > 0 || wait == 0 {
			return response{"items": items}, err
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-s.wsContext.Done():
			return nil, orchestrator.ErrClosed
		case <-deadline.C:
			return response{"items": items}, nil
		case <-tick.C:
		}
	}
}

func (s *Server) outboundAPI(send bool) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		result, err := s.channelOutbound(w, r, send, "")
		return result, channelError(err)
	}
}

func (s *Server) channelOutbound(w http.ResponseWriter, r *http.Request, send bool, adapter string) (any, error) {
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
		return nil, err
	}
	var input model.ChannelOutboundInput
	if !utf8.Valid(raw) || json.Unmarshal(raw, &input) != nil {
		return nil, model.ErrChannelInput
	}
	if adapter != "" {
		if input.AdapterID != "" && input.AdapterID != adapter {
			return nil, forbidden("Adapter identity mismatch")
		}
		input.AdapterID = adapter
	}
	if send {
		return s.orch.SendChannelOutbound(input)
	}
	return s.orch.RecordChannelOutbound(input)
}
