package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

func messageContent(kind, content string) (string, []resource) {
	var v struct {
		Text, Title string
		Image       string `json:"image_key"`
		File        string `json:"file_key"`
		Name        string `json:"file_name"`
		Content     [][]struct {
			Tag, Text, Href string
			Image           string `json:"image_key"`
			User            string `json:"user_name"`
		}
	}
	if json.Unmarshal([]byte(content), &v) != nil {
		return "[invalid " + kind + " content]", nil
	}
	switch kind {
	case "text":
		return v.Text, nil
	case "image":
		if v.Image != "" {
			return "[image]", []resource{{v.Image, "image", "image"}}
		}
	case "file", "audio", "media":
		if v.File != "" {
			if v.Name == "" {
				v.Name = kind + ".bin"
			}
			return "[" + kind + "]", []resource{{v.File, "file", v.Name}}
		}
	case "post":
		var lines []string
		var files []resource
		if v.Title != "" {
			lines = append(lines, v.Title)
		}
		for _, row := range v.Content {
			var line strings.Builder
			for _, node := range row {
				switch node.Tag {
				case "img":
					line.WriteString("[image]")
					if node.Image != "" {
						files = append(files, resource{node.Image, "image", "image"})
					}
				case "at":
					line.WriteString("@" + node.User)
				case "a":
					line.WriteString(node.Text + " (" + node.Href + ")")
				default:
					line.WriteString(node.Text)
				}
			}
			lines = append(lines, line.String())
		}
		return strings.Join(lines, "\n"), files
	}
	return "[" + kind + "]", nil
}

type adapter struct {
	s           *spool
	c           *core
	p           *feishu
	failureText string
}

func (a *adapter) prepare(ctx context.Context, d draft, mode string) ([]event, error) {
	var events []event
	for i, m := range d.Messages {
		newRoot := mode == "per_topic" && m.Kind == "group" && m.Thread == ""
		if i == 0 || newRoot {
			ev := event{ID: d.ID + fmt.Sprintf("-%d", i+1), Chat: conversation{ID: m.Chat, Kind: m.Kind}, Sender: m.Sender}
			ev.Sender.Name = a.p.name(ctx, m.Sender.ID)
			if m.Kind == "group" {
				ev.Chat.Title = a.p.title(ctx, m.Chat)
			}
			if m.Thread != "" {
				root := m.Root
				if root == "" && m.Parent == "" {
					root = m.ID
				}
				ev.Topic = &topic{ID: m.Thread, Root: root}
			} else if newRoot {
				ev.Topic = &topic{Root: m.ID}
			}
			events = append(events, ev)
		}
		ev := &events[len(events)-1]
		ev.Messages = append(ev.Messages, m.ID)
		ev.Reply = m.ID
		text, files := messageContent(m.Type, m.Content)
		for _, r := range files {
			id, err := a.attachment(ctx, m, r)
			if permanent(err) {
				text += " [attachment unavailable]"
				continue
			}
			if errors.Is(err, httpFailure(413)) {
				text += " [attachment exceeds upload limit]"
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
		if ev.Topic != nil && ev.Topic.Root != "" && ev.Seed == nil {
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
		if m.Parent != "" {
			q, err := a.p.quoted(ctx, m.Parent)
			if err != nil {
				return nil, err
			}
			ev.Quoted = append(ev.Quoted, *q)
		}
	}
	return events, nil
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
	// Drain earlier frozen events first, even when binding discovery is down.
	if err := a.flush(ctx); err != nil {
		return err
	}
	var modes map[string]string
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
		if now.Before(d.Due) || blocked[lane] {
			blocked[lane] = true
			return nil
		}
		if modes == nil {
			var err error
			modes, err = a.c.bindings(ctx)
			if err != nil {
				return err
			}
		}
		mode, bound := modes[m.Chat]
		if !bound {
			return a.s.freeze(e, d, nil)
		}
		events, err := a.prepare(ctx, d, mode)
		if err != nil {
			blocked[lane] = true
			prepareErr = err
			return nil
		}
		return a.s.freeze(e, d, events)
	})
	if err != nil {
		return err
	}
	if err = a.flush(ctx); err != nil {
		return err
	}
	return prepareErr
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
