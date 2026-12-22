package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func routesTopics(mode string) bool {
	return mode == "per_topic" || mode == "on_reply"
}

type conversation struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
}

type topic struct {
	QuoteChain bool   `json:"quote_chain,omitempty"`
	ID         string `json:"id,omitempty"`
	Root       string `json:"root_id,omitempty"`
}

type sender struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Tenant string `json:"tenant"`

	// ID remains the binding's owner-list principal. StableID is additional
	// identity metadata supplied by the adapter for the turn context.
	StableID     string `json:"stable_id,omitempty"`
	StableIDType string `json:"stable_id_type,omitempty"`
	TenantKey    string `json:"tenant_key,omitempty"`
}

type quote struct {
	ID   string `json:"id"`
	Name string `json:"sender_name,omitempty"`
	Text string `json:"text"`
}

type event struct {
	PlatformRootID *string      `json:"platform_root_id,omitempty"`
	MentionedBot   *bool        `json:"mentioned_bot,omitempty"`
	ID             string       `json:"event_id"`
	Messages       []string     `json:"message_ids"`
	Reply          string       `json:"reply_to_id"`
	Chat           conversation `json:"conversation"`
	Topic          *topic       `json:"topic,omitempty"`
	Sender         sender       `json:"sender"`
	Text           string       `json:"text"`
	Quoted         []quote      `json:"quoted,omitempty"`
	Attachments    []string     `json:"attachment_ids,omitempty"`
	Seed           *quote       `json:"seed,omitempty"`
}

type target struct {
	QuoteChain bool   `json:"quote_chain,omitempty"`
	Chat       string `json:"conversation_id"`
	Topic      string `json:"topic_id"`
	Root       string `json:"root_id"`
	Reply      string `json:"reply_to_id"`
}

type item struct {
	ContentKind      string    `json:"content_kind,omitempty"`
	PlatformRootID   *string   `json:"platform_root_id,omitempty"`
	BindingID        string    `json:"binding_id"`
	ThreadID         string    `json:"thread_id"`
	TopicMode        string    `json:"topic_mode,omitempty"`
	ConversationKind string    `json:"conversation_kind,omitempty"`
	ID               string    `json:"id"`
	Lease            string    `json:"lease_id"`
	Until            time.Time `json:"lease_until"`
	Kind             string    `json:"kind"`
	Content          string    `json:"content"`
	Target           target    `json:"target"`
}

type ack struct {
	PlatformRootID string   `json:"platform_root_id,omitempty"`
	Lease          string   `json:"lease_id"`
	Status         string   `json:"status"`
	IDs            []string `json:"platform_message_ids,omitempty"`
	Topic          string   `json:"topic_id,omitempty"`
	Root           string   `json:"root_id,omitempty"`
	Retryable      bool     `json:"retryable,omitempty"`
	Error          string   `json:"error,omitempty"`
}

type core struct {
	client *http.Client
	token  string
}

func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 {
		return "", errors.New("secret must be a regular mode-0600 file")
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if len(b) > 4096 || v == "" || strings.ContainsAny(v, "\n\r") {
		return "", errors.New("invalid secret file")
	}
	return v, nil
}

func channelClient(socket, token string) *core {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	return &core{&http.Client{Transport: transport, Timeout: 40 * time.Second, CheckRedirect: noRedirect}, token}
}

func noRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

type httpFailure int

func (e httpFailure) Error() string { return fmt.Sprintf("channel HTTP %d", int(e)) }

func (c *core) request(ctx context.Context, method, path string, data []byte, filename string, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://channel/channel/v1/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if filename != "" {
		req.Header.Set("X-Filename", url.PathEscape(filename))
		req.Header.Set("Content-Type", "application/octet-stream")
	} else if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpFailure(resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(result)
}

type chatBinding struct{ mode, revision string }

func (c *core) binding(ctx context.Context, chat string) (chatBinding, error) {
	var result struct {
		Revision string `json:"autobind_revision"`
		Bindings []struct {
			Chat string `json:"conversation_id"`
			Mode string `json:"topic_mode"`
		} `json:"bindings"`
	}
	err := c.request(ctx, "GET", "bindings?conversation_id="+url.QueryEscape(chat), nil, "", &result)
	if err != nil {
		return chatBinding{}, err
	}
	if result.Bindings == nil {
		return chatBinding{}, errors.New("missing bindings list")
	}
	state := chatBinding{revision: result.Revision}
	for _, b := range result.Bindings {
		if b.Chat == "" || (b.Mode != "shared" && !routesTopics(b.Mode)) {
			return chatBinding{}, errors.New("invalid binding in channel response")
		}
		if b.Chat == chat {
			state.mode = b.Mode
		}
	}
	return state, nil
}

func (c *core) upload(ctx context.Context, chat, name string, b []byte) (string, error) {
	var result struct {
		Attachment struct {
			ID string `json:"id"`
		} `json:"attachment"`
	}
	err := c.request(ctx, "POST", "attachments?conversation_id="+url.QueryEscape(chat), b, name, &result)
	if err == nil && result.Attachment.ID == "" {
		err = errors.New("missing attachment id")
	}
	return result.Attachment.ID, err
}

func (c *core) submit(ctx context.Context, b []byte) error {
	var result struct{ Status, Reason string }
	err := c.request(ctx, "POST", "events", b, "", &result)
	if err != nil {
		return err
	}
	if result.Status == "accepted" || result.Status == "duplicate" || (result.Status == "ignored" && result.Reason == "unbound") {
		return nil
	}
	return errors.New("unexpected event status")
}

func (c *core) claim(ctx context.Context) ([]item, error) {
	var result struct {
		Items []item `json:"items"`
	}
	err := c.request(ctx, "GET", "outbox?wait=30&limit=1", nil, "", &result)
	return result.Items, err
}

func (c *core) ack(ctx context.Context, id string, a ack) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return c.request(ctx, "POST", "outbox/"+url.PathEscape(id)+"/ack", b, "", nil)
}
