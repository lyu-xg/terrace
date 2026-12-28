package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

// Preserve readable Markdown link labels, and leave ordinary HTTPS URLs alone.
// A leading slash also introduces commands and API routes. Only redact
// recognizable filesystem roots, home-relative paths and optionally drive-letter paths.
const filePrefix = `(?:/(?:home|Users|private|tmp|var|etc|data|usr|opt|srv|mnt|media|root|run|builds|Volumes|workspace|workspaces|app)/|~/)`

var localURL = regexp.MustCompile(`(?:thread|file)://[^\s<>)\]]+`)

type pathPatterns struct {
	link, path *regexp.Regexp
}

func compilePathPatterns(prefix string) pathPatterns {
	return pathPatterns{
		link: regexp.MustCompile(`!?\[([^\]]*)\]\(<?(?:thread://|file://|` + prefix + `)[^)]+\)`),
		path: regexp.MustCompile(`https?://[^[:space:]]+|(^|[[:space:](<="'` + "`" + `])` + prefix + `[^[:space:])>"'` + "`" + `]+`),
	}
}

var standardPaths = compilePathPatterns(filePrefix)
var withWindowsPaths = compilePathPatterns(`(?:` + filePrefix + `|[A-Za-z]:[\\/])`)

func (a *adapter) render(s string) string {
	patterns := standardPaths
	if a.scrubWindowsPaths {
		patterns = withWindowsPaths
	}
	s = patterns.link.ReplaceAllString(s, "$1")
	s = localURL.ReplaceAllString(s, "")
	s = patterns.path.ReplaceAllStringFunc(s, func(match string) string {
		if strings.HasPrefix(match, "https://") || strings.HasPrefix(match, "http://") {
			return match
		}
		prefix := patterns.path.FindStringSubmatch(match)[1]
		path := strings.TrimRight(match, ",.;:!?，。；：！？")
		return prefix + "[local path]" + match[len(path):]
	})
	return strings.TrimSpace(s)
}

// Old spool entries predate rich replies and must replay as text.
type progress struct {
	Post     bool
	Fallback bool
	Target   target
	Parts    []string
	Sent     []sent
}

func (it item) topicOpening() bool {
	return (it.ConversationKind == "group" || routesTopics(it.TopicMode)) && it.Target.Topic == "" && it.Target.Root == "" && it.Target.Reply == ""
}

func (a *adapter) outgoing(it item) (progress, error) {
	var p progress
	err := a.s.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("outgoing"))
		if raw := b.Get([]byte(it.ID)); raw != nil {
			if err := json.Unmarshal(raw, &p); err != nil {
				return err
			}
			if it.topicOpening() && p.Target == it.Target {
				return setPendingReceipt(tx, it.Target.Chat, p.Sent, it.Until)
			}
			return nil
		}
		p.Target = it.Target
		text := it.Content
		switch it.Kind {
		case "turn_failed":
			text = a.failureText
		case "reply":
			p.Post = a.replyFormat != "text" && it.ContentKind != "text"
		default:
			return fmt.Errorf("unknown outbox kind %q", it.Kind)
		}
		p.Parts = segments(a.render(text))
		if it.Kind == "reply" && len(p.Parts) == 0 {
			p.Parts = []string{"[Local reference omitted]"}
		}
		return putJSON(b, []byte(it.ID), p)
	})
	return p, err
}

func rejectedPost(err error) bool {
	// Only direct message API rejections, never wrapped credential failures,
	// transport errors, moderation, throttling or server errors.
	e, ok := err.(platformError)
	return ok && (e.status == 200 || e.status == 400) && (e.code == 230001 || e.code == 230025)
}

const fallbackUUIDSuffix = "t"

func segmentUUID(id string, index int, fallback bool) string {
	key := fmt.Sprintf("%s-%d", id, index)
	if fallback {
		key += fallbackUUIDSuffix
	}
	return key
}

func (a *adapter) deliver(ctx context.Context, it item) error {
	if it.ID == "" || it.Lease == "" || it.Until.IsZero() || it.Target.Chat == "" {
		return errors.New("incomplete outbox lease")
	}
	// A valid claim identifies a failed turn even after its chat lease expires.
	if it.Kind == "turn_failed" && a.failureCommand != "" {
		if err := a.s.Update(func(tx *bolt.Tx) error { return enqueueFailure(tx, it) }); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithDeadline(ctx, it.Until)
	defer cancel()
	if ctx.Err() != nil {
		return nil
	}
	p, err := a.outgoing(it)
	if err != nil {
		return err
	}
	receipt := ack{Lease: it.Lease, Status: "sent"}
	if p.Target != it.Target {
		receipt.Status = "failed"
		receipt.Error = "outbox target changed during replay"
	}
	// A post segment must have room for its text fallback UUID.
	if len(p.Parts) > 0 && utf8.RuneCountInString(segmentUUID(it.ID, len(p.Parts), p.Post)) > 50 {
		receipt = ack{Lease: it.Lease, Status: "failed", Error: "segment id exceeds platform uuid limit"}
	}
	// A user can quote a visible reply before its HTTP response reaches us.
	// Ask the gateway to retry that callback until this send is settled.
	root := cmp.Or(it.Target.Root, it.Target.Reply)
	topLevel := it.topicOpening()
	ordinary := it.Target.Topic == "" && (it.Target.Root == "" || it.Target.QuoteChain)
	if it.ConversationKind == "group" && ordinary && root != "" && receipt.Status == "sent" && len(p.Parts) > 0 && len(p.Sent) == 0 {
		key := tuple(it.Target.Chat, "sendingChain", root)
		if err := a.s.Update(func(tx *bolt.Tx) error {
			return putJSON(tx.Bucket([]byte("topics")), key, it.Until)
		}); err != nil {
			return err
		}
		defer func() {
			if err := a.s.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("topics")).Delete(key) }); err != nil {
				log.Printf("clear pending quote reply: %v", err)
			}
		}()
	}
	for i := len(p.Sent); receipt.Status == "sent" && i < len(p.Parts); i++ {
		if ctx.Err() != nil {
			return nil
		}
		key := segmentUUID(it.ID, i+1, p.Fallback)
		post := p.Post && !p.Fallback
		msg, err := a.p.send(ctx, it.Target, key, p.Parts[i], post)
		if post && rejectedPost(err) && ctx.Err() == nil {
			// Pin this segment to text before the second attempt. A lost response
			// must replay the same payload and UUID even after a restart.
			p.Fallback = true
			if err := a.s.Update(func(tx *bolt.Tx) error {
				return putJSON(tx.Bucket([]byte("outgoing")), []byte(it.ID), p)
			}); err != nil {
				return err
			}
			msg, err = a.p.send(ctx, it.Target, segmentUUID(it.ID, i+1, p.Fallback), p.Parts[i], false)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			receipt = ack{Lease: it.Lease, Status: "failed", Retryable: !permanent(err) && !errors.Is(err, errMissingAnchor), Error: "platform send failed"}
			var platform platformError
			if errors.As(err, &platform) {
				receipt.Error = platform.Error()
			}
			break
		}
		p.Fallback = false
		p.Sent = append(p.Sent, msg)
		// Keep confirmed progress even if the lease expired while reading the response.
		err = a.s.Update(func(tx *bolt.Tx) error {
			if topLevel || (it.ConversationKind == "group" && ordinary && msg.Topic == "") {
				root := cmp.Or(msg.Root, it.Target.Root, it.Target.Reply, msg.ID)
				if err := tx.Bucket([]byte("topics")).Put(tuple(it.Target.Chat, "repliedChain", root), []byte{1}); err != nil {
					return err
				}
			}
			if topLevel {
				// Each segment is a separate post. A participant can open a
				// topic on any of them without mentioning the bot again.
				if err := joinTopic(tx, it.Target.Chat, msg.Topic, cmp.Or(msg.Root, msg.ID)); err != nil {
					return err
				}
				if err := setPendingReceipt(tx, it.Target.Chat, []sent{msg}, it.Until); err != nil {
					return err
				}
			} else if msg.Topic != "" || (it.Target.Root != "" && !it.Target.QuoteChain) {
				root := msg.Root
				if root == "" {
					root = it.Target.Root
				}
				if err := joinTopic(tx, it.Target.Chat, msg.Topic, root); err != nil {
					return err
				}
			}
			return putJSON(tx.Bucket([]byte("outgoing")), []byte(it.ID), p)
		})
		if err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	receipt.Topic, receipt.Root = p.Target.Topic, p.Target.Root
	for _, m := range p.Sent {
		receipt.IDs = append(receipt.IDs, m.ID)
		if topLevel {
			continue
		}
		if m.Topic != "" {
			receipt.Topic = m.Topic
		}
		if m.Root != "" && (receipt.Topic != "" || p.Target.Root != "") {
			receipt.Root = m.Root
		}
	}
	if topLevel && len(p.Sent) > 0 {
		first := p.Sent[0]
		receipt.Topic = first.Topic
		receipt.Root = cmp.Or(receipt.Root, first.Root, first.ID)
		receipt.PlatformRootID = receipt.Root
	}
	err = a.c.ack(ctx, it.ID, receipt)
	if errors.Is(err, httpFailure(409)) {
		return nil
	}
	if err != nil {
		return err
	}
	if receipt.Status == "failed" && receipt.Retryable {
		return nil
	}
	return a.s.Update(func(tx *bolt.Tx) error {
		if topLevel {
			if err := setPendingReceipt(tx, it.Target.Chat, p.Sent, time.Time{}); err != nil {
				return err
			}
		}
		return tx.Bucket([]byte("outgoing")).Delete([]byte(it.ID))
	})
}

func (a *adapter) outbox(ctx context.Context) error {
	items, err := a.c.claim(ctx)
	if err != nil {
		return err
	}
	for _, it := range items {
		if err = a.deliver(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

func wait(ctx context.Context, delay time.Duration) bool {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
