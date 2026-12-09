package main

import (
	"container/list"
	"context"
	"net/url"
	"sync"
	"time"
)

const (
	rootCacheSize     = 4096
	rootCacheTTL      = time.Hour
	rootLookupTimeout = 5 * time.Second
)

// rootCache remembers whether a topic root was posted by this bot. Lookup
// failures are never cached, so a later reply retries the platform.
type rootCache struct {
	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
}

type rootEntry struct {
	id  string
	bot bool
	at  time.Time
}

func (c *rootCache) get(id string, now time.Time) (bot, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.items[id]
	if el == nil {
		return false, false
	}
	e := el.Value.(*rootEntry)
	if now.Sub(e.at) >= rootCacheTTL {
		c.order.Remove(el)
		delete(c.items, id)
		return false, false
	}
	c.order.MoveToFront(el)
	return e.bot, true
}

func (c *rootCache) put(id string, bot bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.order, c.items = list.New(), make(map[string]*list.Element)
	}
	if el := c.items[id]; el != nil {
		el.Value = &rootEntry{id, bot, now}
		c.order.MoveToFront(el)
		return
	}
	c.items[id] = c.order.PushFront(&rootEntry{id, bot, now})
	for c.order.Len() > rootCacheSize {
		delete(c.items, c.order.Remove(c.order.Back()).(*rootEntry).id)
	}
}

// botRoot reports whether this bot sent the given message, such as a
// proactive post that later became a topic root.
func (p *feishu) botRoot(ctx context.Context, id string) (bool, error) {
	if bot, ok := p.roots.get(id, time.Now()); ok {
		return bot, nil
	}
	ctx, cancel := context.WithTimeout(ctx, rootLookupTimeout)
	defer cancel()
	var v struct {
		Items []struct {
			ID     string `json:"message_id"`
			Sender struct {
				ID   string
				Type string `json:"sender_type"`
			}
		}
	}
	if err := p.api(ctx, "GET", "im/v1/messages/"+url.PathEscape(id), nil, &v); err != nil {
		return false, err
	}
	bot := false
	for _, m := range v.Items {
		if m.ID == id {
			bot = m.Sender.ID == p.app || (m.Sender.Type == "app" && m.Sender.ID == p.bot)
		}
	}
	p.roots.put(id, bot, time.Now())
	return bot, nil
}
