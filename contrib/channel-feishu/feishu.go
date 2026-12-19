package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	im "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	ws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

const feishuDomain = "https://open.feishu.cn"
const maxAttachment = 25 << 20
const downloadTimeout = 2 * time.Minute

type feishu struct {
	domain, app, secret, bot, tenant string
	http                             *http.Client
	mu                               sync.Mutex
	token                            string
	expires                          time.Time
	roots                            rootCache
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (p *feishu) receive(ctx context.Context, s *spool, debounce time.Duration, e *im.P2MessageReceiveV1Data) error {
	if e == nil || e.Sender == nil || e.Message == nil {
		return errors.New("incomplete message event")
	}
	from, m := e.Sender, e.Message
	if value(from.SenderType) != "user" {
		return nil
	}
	if from.SenderId == nil || value(m.MessageId) == "" || value(m.ChatId) == "" {
		return errors.New("missing message identity")
	}
	kind := "group"
	switch value(m.ChatType) {
	case "p2p":
		kind = "direct"
	case "group":
	default:
		return nil
	}
	membership := "external"
	if p.tenant != "" && value(from.TenantKey) == p.tenant {
		membership = "internal"
	}
	in := incoming{
		ID: value(m.MessageId), Chat: value(m.ChatId), Kind: kind,
		Thread: value(m.ThreadId), Root: value(m.RootId), Parent: value(m.ParentId),
		Sender: sender{ID: value(from.SenderId.OpenId), Tenant: membership, TenantKey: value(from.TenantKey)},
		Type:   value(m.MessageType), Content: value(m.Content),
	}
	id := from.SenderId
	switch {
	case value(id.UnionId) != "":
		in.Sender.StableID, in.Sender.StableIDType = value(id.UnionId), "union_id"
	case value(id.UserId) != "" && value(from.TenantKey) != "":
		in.Sender.StableID, in.Sender.StableIDType = value(id.UserId), "user_id"
	case in.Sender.ID != "":
		in.Sender.StableID, in.Sender.StableIDType = in.Sender.ID, "open_id"
	default:
		return errors.New("missing sender identity")
	}
	in.MentionKnown = true
	other := false
	resolved := make(map[string]bool, len(m.Mentions))
	for _, mention := range m.Mentions {
		if mention == nil {
			in.MentionKnown = false
			continue
		}
		in.Names.add(value(mention.Key), value(mention.Name))
		broadcast := value(mention.Key) == "@_all" || (mention.Id != nil &&
			(value(mention.Id.OpenId) == "all" || value(mention.Id.UserId) == "all"))
		if kind == "group" && broadcast {
			return nil
		}
		if mention.Id != nil && value(mention.Id.OpenId) != "" {
			for _, key := range []string{value(mention.Key), value(mention.Id.OpenId), value(mention.Id.UserId), value(mention.Id.UnionId)} {
				if key != "" {
					resolved[key] = true
				}
			}
		}
		if mention.Id != nil && value(mention.Id.OpenId) == p.bot {
			in.Mention = true
		} else {
			other = true
			if !broadcast && (mention.Id == nil || value(mention.Id.OpenId) == "") {
				in.MentionKnown = false
			}
			if kind == "group" && value(mention.MentionedType) == "bot" {
				return nil
			}
		}
	}
	unresolved, broadcast := contentMentions(in.Type, in.Content, resolved)
	if unresolved {
		in.MentionKnown = false
	}
	if kind == "group" && (broadcast || (!in.Mention && (other || unresolved))) {
		return nil
	}
	// A reply under a root this bot posted joins that topic or quote chain.
	// Look it up outside the spool transaction; on failure keep the drop.
	if kind == "group" && !in.Mention && in.Root != "" && !s.participating(in) {
		bot, err := p.botRoot(ctx, in.Root)
		if err != nil {
			log.Printf("dropping unmentioned reply %s: root %s sender lookup failed: %v", in.ID, in.Root, err)
		}
		in.BotRoot = bot
	}
	return s.receive(in, time.Now(), debounce)
}

func (p *feishu) listen(ctx context.Context, s *spool, debounce time.Duration) error {
	handler := dispatcher.NewEventDispatcher("", "").OnP2MessageReceiveV1(func(ctx context.Context, e *im.P2MessageReceiveV1) error {
		return p.receive(ctx, s, debounce, e.Event)
	})
	client := ws.NewClient(p.app, p.secret, ws.WithLogLevel(larkcore.LogLevelInfo), ws.WithEventHandler(handler), ws.WithDomain(p.domain), ws.WithHttpClient(p.http))
	return client.Start(ctx)
}

type platformError struct{ status, code int }

func (e platformError) Error() string {
	return fmt.Sprintf("Feishu HTTP %d, code %d", e.status, e.code)
}

func (e platformError) temporary() bool {
	return e.status == 408 || e.status == 429 || e.status >= 500 || e.code == 99991400 || e.code == 99991663 || e.code == 99991668 || e.code == 230020 || e.code == 230049
}

// Token acquisition is shared by all messages. A credentials outage is
// retryable at the item level even when the credential request was rejected.
type tokenFailure struct{ cause platformError }

func (e tokenFailure) Error() string { return "Feishu token request: " + e.cause.Error() }
func (e tokenFailure) Unwrap() error { return e.cause }
func permanent(err error) bool {
	var token tokenFailure
	var p platformError
	return !errors.As(err, &token) && errors.As(err, &p) && !p.temporary()
}

func (p *feishu) access(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.expires) {
		return p.token, nil
	}
	b, _ := json.Marshal(map[string]string{"app_id": p.app, "app_secret": p.secret})
	req, err := http.NewRequestWithContext(ctx, "POST", p.domain+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var v struct {
		Code   int
		Token  string `json:"tenant_access_token"`
		Expire int
	}
	decodeErr := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v)
	if res.StatusCode != http.StatusOK || v.Code != 0 {
		return "", tokenFailure{platformError{res.StatusCode, v.Code}}
	}
	if decodeErr != nil {
		return "", decodeErr
	}
	if v.Token == "" {
		return "", errors.New("missing Feishu tenant access token")
	}
	p.token = v.Token
	p.expires = time.Now().Add(time.Duration(v.Expire-60) * time.Second)
	return p.token, nil
}

func (p *feishu) request(ctx context.Context, client *http.Client, method, path string, body any) (*http.Response, error) {
	token, err := p.access(ctx)
	if err != nil {
		return nil, err
	}
	var data []byte
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, p.domain+"/open-apis/"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		var v struct{ Code int }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v)
		p.invalidate(v.Code, token)
		return nil, platformError{resp.StatusCode, v.Code}
	}
	return resp, nil
}

func (p *feishu) invalidate(code int, token string) {
	if code != 99991663 && code != 99991668 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if token == p.token {
		p.expires = time.Time{}
	}
}

func (p *feishu) api(ctx context.Context, method, path string, body, out any) error {
	resp, err := p.request(ctx, p.http, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var envelope struct {
		Code *int
		Data json.RawMessage
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&envelope); err != nil {
		return err
	}
	if envelope.Code == nil {
		return errors.New("missing Feishu response code")
	}
	if *envelope.Code != 0 {
		p.invalidate(*envelope.Code, strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer "))
		return platformError{resp.StatusCode, *envelope.Code}
	}
	return json.Unmarshal(envelope.Data, out)
}

func (p *feishu) title(ctx context.Context, chat string) string {
	var v struct{ Name string }
	if err := p.api(ctx, "GET", "im/v1/chats/"+url.PathEscape(chat), nil, &v); err != nil {
		return ""
	}
	return v.Name
}

func (p *feishu) name(ctx context.Context, id, idType string) string {
	var v struct{ User struct{ Name string } }
	if err := p.api(ctx, "GET", "contact/v3/users/"+url.PathEscape(id)+"?user_id_type="+url.QueryEscape(idType), nil, &v); err != nil {
		return ""
	}
	return v.User.Name
}

func (p *feishu) quoted(ctx context.Context, id string) (*quote, error) {
	var v struct {
		Items []struct {
			ID     string `json:"message_id"`
			Type   string `json:"msg_type"`
			Sender struct {
				ID   string
				Type string `json:"sender_type"`
			}
			Body     struct{ Content string }
			Mentions []struct{ Key, Name string }
		}
	}
	err := p.api(ctx, "GET", "im/v1/messages/"+url.PathEscape(id), nil, &v)
	if err != nil {
		if permanent(err) {
			return &quote{ID: id, Text: "[message unavailable]"}, nil
		}
		return nil, err
	}
	for _, m := range v.Items {
		if m.ID == id {
			q := &quote{ID: id}
			var names mentionNames
			for _, n := range m.Mentions {
				names.add(n.Key, n.Name)
			}
			q.Text, _ = messageContent(m.Type, m.Body.Content, names)
			if m.Sender.Type == "user" {
				q.Name = p.name(ctx, m.Sender.ID, "open_id")
			}
			return q, nil
		}
	}
	return &quote{ID: id, Text: "[message unavailable]"}, nil
}

type resource struct{ key, kind, name string }

func (p *feishu) resource(ctx context.Context, id string, r resource) ([]byte, error) {
	path := "im/v1/messages/" + url.PathEscape(id) + "/resources/" + url.PathEscape(r.key) + "?type=" + r.kind
	// Share the transport and redirect policy, but allow large files time to stream.
	client := *p.http
	client.Timeout = downloadTimeout
	resp, err := p.request(ctx, &client, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachment+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxAttachment {
		return nil, platformError{413, 0}
	}
	// The resource itself can be a JSON document. Only treat a nonzero API error envelope as an error on JSON responses.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && resp.Header.Get("Content-Disposition") == "" {
		var v struct {
			Code int
			Msg  string
		}
		if json.Unmarshal(b, &v) == nil && v.Code != 0 && v.Msg != "" {
			p.invalidate(v.Code, strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer "))
			return nil, platformError{resp.StatusCode, v.Code}
		}
	}
	return b, nil
}

var errMissingAnchor = errors.New("thread reply has no parent message id")

type sent struct {
	ID    string `json:"message_id"`
	Topic string `json:"thread_id"`
	Root  string `json:"root_id"`
}

func (p *feishu) send(ctx context.Context, t target, uuid, text string, post bool) (sent, error) {
	kind := "text"
	payload := map[string]any{"text": text}
	if post {
		kind = "post"
		// Feishu requires md to occupy its own row. Native inline at tags
		// use the same syntax as text and stay in the Markdown source.
		node := map[string]string{"tag": "md", "text": text}
		payload = map[string]any{"zh_cn": map[string]any{"content": [][]map[string]string{{node}}}}
	}
	content, _ := json.Marshal(payload)
	body := map[string]any{"msg_type": kind, "content": string(content), "uuid": uuid}
	path := "im/v1/messages?receive_id_type=chat_id"
	parent := t.Reply
	if parent == "" {
		parent = t.Root
	}
	if parent != "" {
		path = "im/v1/messages/" + url.PathEscape(parent) + "/reply"
		body["reply_in_thread"] = !t.QuoteChain && (t.Root != "" || t.Topic != "")
	} else {
		if t.Topic != "" {
			return sent{}, errMissingAnchor
		}
		body["receive_id"] = t.Chat
	}
	var result sent
	err := p.api(ctx, "POST", path, body, &result)
	if err == nil && result.ID == "" {
		err = errors.New("missing platform message id")
	}
	return result, err
}
