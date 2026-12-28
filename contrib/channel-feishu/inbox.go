package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

type adapter struct {
	scrubWindowsPaths bool
	dmTopicWindow     time.Duration
	now               func() time.Time
	replyFormat       string
	s                 *spool
	c                 *core
	p                 *feishu
	failureText       string
	failureCommand    string
}

func (a *adapter) prepare(ctx context.Context, d draft, mode string) ([]event, error) {
	var events []event
	var now time.Time
	if d.recent != nil {
		clock := a.now
		if clock == nil {
			clock = time.Now
		}
		now = clock()
	}
	var ev *event
	var batchRoot string
	for i, m := range d.Messages {
		newRoot := mode == "per_topic" && m.Thread == "" && m.Root == ""
		// Older spools can contain several ordinary quote chains in one draft.
		// Explicitly different platform roots belong to distinct batches,
		// including direct-message quote chains without a topic thread.
		observedRoot := m.observedRoot()
		differentRoot := ev != nil && observedRoot != "" && *ev.PlatformRootID != "" && observedRoot != *ev.PlatformRootID
		root := m.routingQuoteRoot(mode)
		// A quote within the batch adds context to the same input. Compare
		// subsequent messages to the batch root, not to the inline quote.
		inline := ev != nil && m.Thread == "" && root != "" && slices.Contains(ev.Messages, root)
		if ev == nil || !inline && ((newRoot && m.Kind == "group") || differentRoot || root != batchRoot) {
			batchRoot = root
			batch := event{PlatformRootID: new(observedRoot), MentionedBot: new(false), ID: d.ID + fmt.Sprintf("-%d", i+1), Chat: conversation{ID: m.Chat, Kind: m.Kind}, Sender: m.Sender}
			if m.Sender.ID != "" {
				if batch.Sender.StableIDType == "" { // Drafted by a previous adapter.
					batch.Sender.StableID, batch.Sender.StableIDType = m.Sender.ID, "open_id"
				}
				batch.Sender.Name = a.p.name(ctx, m.Sender.ID, "open_id")
			} else if m.Sender.StableIDType == "union_id" || m.Sender.Tenant == "internal" {
				batch.Sender.Name = a.p.name(ctx, m.Sender.StableID, m.Sender.StableIDType)
			}
			if m.Kind == "group" {
				batch.Chat.Title = a.p.title(ctx, m.Chat)
			}
			if m.Thread != "" {
				root := m.Root
				if root == "" && m.Parent == "" {
					root = m.ID
				}
				batch.Topic = &topic{ID: m.Thread, Root: root}
			} else if (m.Kind == "group" || routesTopics(mode)) && root != "" {
				batch.Topic = &topic{Root: root, QuoteChain: true}
			} else if newRoot {
				root := m.ID
				if rec := d.recent; rec != nil {
					if rec.Root != "" && a.dmTopicWindow > 0 && now.Sub(rec.LastAt) <= a.dmTopicWindow {
						root = rec.Root
					}
					*rec = directAnchor{Root: root, LastAt: now}
				}
				batch.Topic = &topic{Root: root}
			}
			events = append(events, batch)
			ev = &events[len(events)-1]
		}
		if !inline && observedRoot != "" {
			*ev.PlatformRootID = observedRoot
			if ev.Topic != nil && ev.Topic.Root == "" {
				ev.Topic.Root = observedRoot
			}
		}
		if m.Mention {
			ev.MentionedBot = new(true)
		} else if !m.MentionKnown && ev.MentionedBot != nil && !*ev.MentionedBot {
			ev.MentionedBot = nil
		}
		ev.Messages = append(ev.Messages, m.ID)
		ev.Reply = m.ID
		if mode == "per_topic" && m.Thread == "" && ev.Topic != nil && !ev.Topic.QuoteChain {
			// Feishu threads the reply under this ID. Keep the actual IDs
			// above for deduplication, including on a later batch.
			ev.Reply = ev.Topic.Root
		} else if d.recent != nil && ev.Topic != nil && ev.Topic.Root != d.recent.Root {
			*d.recent = directAnchor{}
		}
		text, files := messageContent(m.Type, m.Content, m.Names)
		for _, r := range files {
			id, err := a.attachment(ctx, m, r)
			if note := attachmentFailure(err); note != "" {
				text += " " + note
				continue
			}
			if err != nil {
				return nil, err
			}
			ev.Attachments = append(ev.Attachments, id)
		}
		if len(ev.Messages) > 1 {
			ev.Text += "\n"
		}
		ev.Text += text
		if ev.Topic != nil && (!ev.Topic.QuoteChain || mode == "on_reply") && ev.Topic.Root != "" && ev.Seed == nil {
			if ev.Topic.Root == m.ID {
				ev.Seed = &quote{ID: m.ID, Name: ev.Sender.Name, Text: text}
			} else {
				var err error
				ev.Seed, err = a.p.quoted(ctx, ev.Topic.Root)
				if err != nil {
					return nil, err
				}
			}
		}
		if m.Parent != "" && !slices.Contains(ev.Messages, m.Parent) && (ev.Seed == nil || m.Parent != ev.Seed.ID) {
			q, err := a.p.quoted(ctx, m.Parent)
			if err != nil {
				return nil, err
			}
			ev.Quoted = append(ev.Quoted, *q)
		}
	}
	return events, nil
}

func attachmentFailure(err error) string {
	var token tokenFailure
	if errors.As(err, &token) {
		return ""
	}
	var coreStatus httpFailure
	var platform platformError
	if errors.As(err, &coreStatus) {
		if coreStatus == 413 {
			return "[attachment exceeds upload limit]"
		}
		if coreStatus >= 400 && coreStatus < 500 && coreStatus != 401 && coreStatus != 403 && coreStatus != 408 && coreStatus != 429 {
			return "[attachment unavailable]"
		}
	}
	if errors.As(err, &platform) && platform.status == 413 {
		return "[attachment exceeds upload limit]"
	}
	if permanent(err) {
		return "[attachment unavailable]"
	}
	return ""
}

// Keep successful uploads across enrichment retries until the batch is frozen.
func (a *adapter) attachment(ctx context.Context, m incoming, r resource) (string, error) {
	var ids map[string]string
	key := []byte(m.ID)
	if err := a.s.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("uploads")).Get(key)
		if b == nil {
			return nil
		}
		return json.Unmarshal(b, &ids)
	}); err != nil {
		return "", err
	}
	if id := ids[r.key]; id != "" {
		return id, nil
	}
	data, err := a.p.resource(ctx, m.ID, r)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", platformError{400, 0}
	}
	if r.kind == "image" {
		ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}
		r.name += ext[http.DetectContentType(data)]
	}
	id, err := a.c.upload(ctx, m.Chat, r.name, data)
	if err != nil {
		return "", err
	}
	if ids == nil {
		ids = make(map[string]string)
	}
	ids[r.key] = id
	err = a.s.Update(func(tx *bolt.Tx) error { return putJSON(tx.Bucket([]byte("uploads")), key, ids) })
	return id, err
}

func (a *adapter) inbox(ctx context.Context, now time.Time) error {
	if err := a.s.expireLegacyIDs(now); err != nil {
		return err
	}
	// Drain earlier frozen events first, even when binding discovery is down.
	if err := a.flush(ctx); err != nil {
		return err
	}
	states := map[string]chatBinding{}
	blocked := map[string]bool{}
	var prepareErr error
	err := a.s.walk("drafts", func(e entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var d draft
		if err := json.Unmarshal(e.value, &d); err != nil {
			return err
		}
		m := d.Messages[0]
		lane := string(tuple(m.Chat, m.Thread))
		// Explicit thread switches and top-level DMs share one anchor.
		if m.Kind == "direct" {
			lane = string(tuple(m.Chat))
		}
		if now.Before(d.Due) || blocked[lane] {
			blocked[lane] = true
			return nil
		}
		state, known := states[m.Chat]
		if !known {
			var err error
			state, err = a.c.binding(ctx, m.Chat)
			if err != nil {
				return err
			}
			states[m.Chat] = state
		}
		mode, policyRevision := state.mode, state.revision
		bound := mode != ""
		if !bound && d.WaitingPolicy != "" && (policyRevision == "" || d.WaitingPolicy == policyRevision) {
			blocked[lane] = true
			return nil
		}
		if !bound && policyRevision != "" && m.Kind == "direct" && m.Sender.Tenant == "internal" && m.Sender.TenantKey != "" {
			body, err := json.Marshal(struct {
				Conversation conversation `json:"conversation"`
				Sender       sender       `json:"sender"`
			}{conversation{ID: m.Chat, Kind: m.Kind}, m.Sender})
			if err != nil {
				return err
			}
			var result struct {
				Mode            *string `json:"topic_mode"`
				AwaitingBinding bool    `json:"awaiting_binding"`
			}
			if err = a.c.request(ctx, "POST", "resolve", body, "", &result); err != nil {
				blocked[lane] = true
				prepareErr = err
				return nil
			}
			if result.Mode == nil || (*result.Mode != "" && *result.Mode != "shared" && !routesTopics(*result.Mode)) {
				return errors.New("invalid channel resolution")
			}
			if result.AwaitingBinding {
				blocked[lane] = true
				return a.s.waitForBinding(e, d, policyRevision)
			}
			mode = *result.Mode
			bound = mode != ""
			if bound {
				state.mode = mode
				states[m.Chat] = state
			}
		}
		if !bound || (m.RequiresPerTopic && !routesTopics(mode)) {
			return a.s.freeze(e, d, nil, mode)
		}
		if routesTopics(mode) {
			wait, err := a.s.awaitingReceipt(d, now, mode)
			if err != nil || wait {
				blocked[lane] = true
				return err
			}
		}
		if mode == "per_topic" && m.Kind == "direct" {
			d.recent = new(directAnchor)
			if err := a.s.View(func(tx *bolt.Tx) error {
				raw := tx.Bucket([]byte("directRecent")).Get([]byte(m.Chat))
				if raw == nil {
					return nil
				}
				return json.Unmarshal(raw, d.recent)
			}); err != nil {
				return err
			}
		}
		events, err := a.prepare(ctx, d, mode)
		if err != nil {
			blocked[lane] = true
			prepareErr = err
			return nil
		}
		return a.s.freeze(e, d, events, mode)
	})
	if err != nil {
		return err
	}
	if err = a.flush(ctx); err != nil {
		return err
	}
	return errors.Join(prepareErr, a.flushDiscoveries(ctx))
}

func (a *adapter) flushDiscoveries(ctx context.Context) error {
	return a.s.walk("discoveries", func(e entry) error {
		err := a.c.request(ctx, "POST", "discoveries", e.value, "", nil)
		switch err {
		case nil, httpFailure(http.StatusNotFound): // A pre-discovery core has no route.
		case httpFailure(http.StatusBadRequest), httpFailure(http.StatusRequestEntityTooLarge):
			log.Printf("dropping rejected conversation metadata: %v", err)
		default:
			return err
		}
		return a.s.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("discoveries")).Delete(e.key) })
	})
}

func (a *adapter) flush(ctx context.Context) error {
	return a.s.walk("frozen", func(e entry) error {
		err := a.c.submit(ctx, e.value)
		hold := errors.Is(err, httpFailure(http.StatusConflict)) || errors.Is(err, httpFailure(http.StatusBadRequest)) || errors.Is(err, httpFailure(http.StatusRequestEntityTooLarge)) || errors.Is(err, httpFailure(http.StatusUnprocessableEntity))
		if err != nil && !hold {
			return err
		}
		if hold {
			var ev event
			_ = json.Unmarshal(e.value, &ev)
			log.Printf("retaining batch %s for operator inspection: %v", ev.ID, err)
		}
		return a.s.finish(e, hold)
	})
}
