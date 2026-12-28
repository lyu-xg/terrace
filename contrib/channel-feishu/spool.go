package main

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

type incoming struct {
	ID, Chat, Kind, Thread, Root, Parent string
	Sender                               sender
	Type, Content                        string
	Mention, MentionKnown                bool
	PlatformRoot                         *string `json:",omitempty"`
	Names                                mentionNames
	RequiresPerTopic                     bool
}

type directAnchor struct {
	Root   string
	LastAt time.Time
}

type draft struct {
	// Staged during preparation. Only freeze may commit it.
	recent        *directAnchor
	WaitingPolicy string `json:",omitempty"`
	ID            string
	Due           time.Time
	Messages      []incoming
}

type spool struct {
	*bolt.DB
	unmentionedGroups groupFilter
}

func openSpool(dir string) (*spool, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0700 {
		return nil, errors.New("spool must be a private mode-0700 directory")
	}
	db, err := bolt.Open(filepath.Join(dir, "spool.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{"directRecent", "pendingIDs", "recentIDs", "recentOrder", "ignoredIDs", "ignoredOrder", "topics", "open", "drafts", "discoveries", "frozen", "held", "outgoing", "uploads", "failureNotices", "failureIDs"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		return migrateSeen(tx)
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &spool{DB: db}, nil
}

func tuple(parts ...string) []byte { b, _ := json.Marshal(parts); return b }

func putJSON(bucket *bolt.Bucket, key []byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return bucket.Put(key, b)
}

func (m incoming) quoteRoot() string {
	if m.Thread == "" {
		return m.Root
	}
	return ""
}

// A parent-only quote can anchor a fork without supplying an observed root.
func (m incoming) routingQuoteRoot(mode string) string {
	if mode == "on_reply" && m.Thread == "" && m.Root == "" {
		return m.Parent
	}
	return m.quoteRoot()
}

func (m incoming) observedRoot() string {
	if m.RequiresPerTopic {
		// Older provisional drafts may contain a routing root recovered from the spool.
		if m.PlatformRoot == nil {
			return ""
		}
		return *m.PlatformRoot
	}
	return m.Root
}

func group(m incoming) []byte { return tuple(m.Chat, m.Kind, m.Thread) }

func joinTopic(tx *bolt.Tx, chat, thread, root string) error {
	b := tx.Bucket([]byte("topics"))
	if thread != "" {
		if err := b.Put(tuple(chat, "topic", thread), []byte{1}); err != nil {
			return err
		}
	}
	if root != "" {
		return b.Put(tuple(chat, "joinedRoot", root), []byte{1})
	}
	return nil
}

func receiptKeys(chat, root, topic string) [][]byte {
	var keys [][]byte
	if root != "" {
		keys = append(keys, tuple(chat, "pendingRoot", root))
	}
	if topic != "" {
		keys = append(keys, tuple(chat, "pendingTopic", topic))
	}
	return keys
}

// Keep early follow-ups in the durable draft queue until the core has the
// opening's aliases. The lease bounds the delay if a receipt is lost.
func setPendingReceipt(tx *bolt.Tx, chat string, messages []sent, until time.Time) error {
	b := tx.Bucket([]byte("topics"))
	for _, msg := range messages {
		for _, key := range receiptKeys(chat, cmp.Or(msg.Root, msg.ID), msg.Topic) {
			if until.IsZero() {
				if err := b.Delete(key); err != nil {
					return err
				}
			} else if err := putJSON(b, key, until); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *spool) awaitingReceipt(d draft, now time.Time, mode string) (bool, error) {
	wait := false
	err := s.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("topics"))
		for _, m := range d.Messages {
			for _, key := range receiptKeys(m.Chat, cmp.Or(m.Root, m.routingQuoteRoot(mode)), m.Thread) {
				raw := b.Get(key)
				if raw == nil {
					continue
				}
				var until time.Time
				if err := json.Unmarshal(raw, &until); err != nil {
					return err
				}
				if now.Before(until) {
					wait = true
					return nil
				}
			}
		}
		return nil
	})
	return wait, err
}

func (d draft) accepts(m incoming, now time.Time) bool {
	if d.ID == "" || !now.Before(d.Due) || len(d.Messages) == 0 || len(d.Messages) >= 32 {
		return false
	}
	first := d.Messages[0]
	if first.Sender != m.Sender || first.RequiresPerTopic != m.RequiresPerTopic || first.Thread != m.Thread {
		return false
	}
	if first.quoteRoot() == m.quoteRoot() {
		return true
	}
	// The draft already contains the quoted message. Keep its top-level route.
	return first.Thread == "" && first.quoteRoot() == "" && slices.ContainsFunc(d.Messages, func(prev incoming) bool {
		return prev.ID == m.Root
	})
}

// The callback returns success only after this transaction's synchronous commit.
// The open batch can grow until its persisted deadline. No network I/O runs here.
func (s *spool) receive(m incoming, now time.Time, delay time.Duration) error {
	requireParticipation := m.Kind == "group" && !m.Mention && !s.unmentionedGroups.allows(m.Chat)
	if requireParticipation && m.Thread == "" && m.Root == "" {
		return nil
	}
	return s.Update(func(tx *bolt.Tx) error {
		pending := tx.Bucket([]byte("pendingIDs"))
		id := []byte(m.ID)
		old := tx.Bucket([]byte("seen"))
		if pending.Get(id) != nil || tx.Bucket([]byte("recentIDs")).Get(id) != nil || tx.Bucket([]byte("ignoredIDs")).Get(id) != nil || (old != nil && old.Get(id) != nil) {
			return nil
		}
		topics := tx.Bucket([]byte("topics"))
		if requireParticipation && m.Thread == "" {
			if topics.Get(tuple(m.Chat, "repliedChain", m.Root)) == nil {
				key := tuple(m.Chat, "sendingChain", m.Root)
				if raw := topics.Get(key); raw != nil {
					var until time.Time
					if err := json.Unmarshal(raw, &until); err != nil {
						return err
					}
					if now.Before(until) {
						return errors.New("quote reply is awaiting platform confirmation")
					}
					if err := topics.Delete(key); err != nil {
						return err
					}
				}
				return remember(tx, id, true)
			}
		} else if requireParticipation && topics.Get(tuple(m.Chat, "topic", m.Thread)) == nil && topics.Get(tuple(m.Chat, "joinedRoot", m.Root)) == nil {
			// A top-level mention can become a thread root in per-topic mode.
			// Preserve an early follow-up while binding discovery runs off-callback.
			m.PlatformRoot = new(m.Root)
			candidate := tuple(m.Chat, "candidateThread", m.Thread)
			if m.Root != "" && topics.Get(tuple(m.Chat, "root", m.Root)) != nil {
				if err := topics.Put(candidate, []byte(m.Root)); err != nil {
					return err
				}
			} else if root := topics.Get(candidate); root == nil || (m.Root != "" && m.Root != string(root)) {
				return remember(tx, id, true)
			} else {
				m.Root = string(root)
			}
			m.RequiresPerTopic = true
		}
		if m.Kind == "group" && m.Mention {
			if m.Thread == "" && m.Root == "" {
				if err := topics.Put(tuple(m.Chat, "root", m.ID), []byte{1}); err != nil {
					return err
				}
			} else if m.Thread != "" {
				root := m.Root
				if root == "" && m.Parent == "" {
					root = m.ID
				}
				if err := joinTopic(tx, m.Chat, m.Thread, root); err != nil {
					return err
				}
			}
		}
		open := tx.Bucket([]byte("open"))
		drafts := tx.Bucket([]byte("drafts"))
		// Keep direct thread replies on the correct side of a top-level
		// burst. Closing an open batch leaves its queued draft intact.
		if m.Kind == "direct" && m.Thread != "" {
			if err := open.Delete(tuple(m.Chat, m.Kind, "")); err != nil {
				return err
			}
		} else if m.Kind == "direct" && m.Root == "" {
			prefix := tuple(m.Chat, m.Kind)
			prefix[len(prefix)-1] = ','
			top := group(m)
			cur := open.Cursor()
			for k, _ := cur.Seek(prefix); bytes.HasPrefix(k, prefix); {
				if bytes.Equal(k, top) {
					k, _ = cur.Next()
					continue
				}
				if err := cur.Delete(); err != nil {
					return err
				}
				k, _ = cur.Seek(prefix)
			}
		}
		lane := group(m)
		key := open.Get(lane)
		var d draft
		if old := drafts.Get(key); old != nil {
			if err := json.Unmarshal(old, &d); err != nil {
				return err
			}
		}
		if !d.accepts(m, now) {
			seq, err := drafts.NextSequence()
			if err != nil {
				return err
			}
			key = binary.BigEndian.AppendUint64(nil, seq)
			d = draft{ID: rand.Text()}
			if err = open.Put(lane, key); err != nil {
				return err
			}
		}
		d.Messages = append(d.Messages, m)
		d.Due = now.Add(delay)
		if err := putJSON(drafts, key, d); err != nil {
			return err
		}
		return pending.Put(id, []byte{1})
	})
}

type entry struct{ key, value []byte }

// Read one spool entry at a time. Release the read transaction before a
// network call so a growing backlog cannot block the callback's writer.
func (s *spool) walk(name string, visit func(entry) error) error {
	var last []byte
	if err := s.View(func(tx *bolt.Tx) error {
		k, _ := tx.Bucket([]byte(name)).Cursor().Last()
		last = bytes.Clone(k)
		return nil
	}); err != nil {
		return err
	}
	var next []byte
	for last != nil {
		var e entry
		err := s.View(func(tx *bolt.Tx) error {
			k, v := tx.Bucket([]byte(name)).Cursor().Seek(next)
			if k != nil && bytes.Compare(k, last) <= 0 {
				e = entry{bytes.Clone(k), bytes.Clone(v)}
			}
			return nil
		})
		if err != nil || e.key == nil {
			return err
		}
		if err = visit(e); err != nil {
			return err
		}
		next = append(e.key, 0)
	}
	return nil
}

// Keep the original draft until a manual bind or a policy edit can route it.
func (s *spool) waitForBinding(e entry, d draft, revision string) error {
	return s.Update(func(tx *bolt.Tx) error {
		drafts := tx.Bucket([]byte("drafts"))
		if !bytes.Equal(drafts.Get(e.key), e.value) {
			return nil
		}
		d.WaitingPolicy = revision
		return putJSON(drafts, e.key, d)
	})
}

func (s *spool) freeze(e entry, d draft, events []event, mode string) error {
	return s.Update(func(tx *bolt.Tx) error {
		drafts := tx.Bucket([]byte("drafts"))
		if !bytes.Equal(drafts.Get(e.key), e.value) {
			return nil
		} // A callback extended the deadline.
		if m := d.Messages[0]; m.Kind == "direct" {
			b, key := tx.Bucket([]byte("directRecent")), []byte(m.Chat)
			if mode != "per_topic" || d.recent == nil || d.recent.Root == "" {
				if err := b.Delete(key); err != nil {
					return err
				}
			} else if err := putJSON(b, key, d.recent); err != nil {
				return err
			}
		}
		if mode == "" {
			// Freeze only metadata before any network call. A later bind or retry
			// must never turn this discarded draft into a deliverable message.
			m := d.Messages[0]
			if err := putJSON(tx.Bucket([]byte("discoveries")), e.key, conversation{ID: m.Chat, Kind: m.Kind}); err != nil {
				return err
			}
			// An unbound chat must not retain provisional participation from a mention.
			chat := tuple(d.Messages[0].Chat)
			prefix := append(chat[:len(chat)-1], ',')
			topics := tx.Bucket([]byte("topics"))
			cur := topics.Cursor()
			for k, _ := cur.Seek(prefix); bytes.HasPrefix(k, prefix); k, _ = cur.Seek(prefix) {
				if err := cur.Delete(); err != nil {
					return err
				}
			}
		}
		if mode != "" && d.Messages[0].Thread == "" {
			for _, m := range d.Messages {
				// A later threaded reply to a group mention may arrive after
				// we retire the provisional root. Keep participation without
				// turning the original flat message into a topic.
				if mode == "on_reply" && m.Kind == "group" && m.Mention && m.Root == "" && m.Parent == "" {
					if err := joinTopic(tx, m.Chat, "", m.ID); err != nil {
						return err
					}
				}
				if err := tx.Bucket([]byte("topics")).Delete(tuple(m.Chat, "root", m.ID)); err != nil {
					return err
				}
			}
		}
		for i, ev := range events {
			if ev.Topic != nil && !ev.Topic.QuoteChain {
				if err := joinTopic(tx, ev.Chat.ID, ev.Topic.ID, ev.Topic.Root); err != nil {
					return err
				}
			}
			// A per-topic binding may turn each top-level group message into its own root.
			key := binary.BigEndian.AppendUint32(bytes.Clone(e.key), uint32(i))
			if err := putJSON(tx.Bucket([]byte("frozen")), key, ev); err != nil {
				return err
			}
		}
		open := tx.Bucket([]byte("open"))
		lane := group(d.Messages[0])
		if bytes.Equal(open.Get(lane), e.key) {
			if err := open.Delete(lane); err != nil {
				return err
			}
		}
		for _, m := range d.Messages {
			if m.Thread != "" {
				if err := tx.Bucket([]byte("topics")).Delete(tuple(m.Chat, "candidateThread", m.Thread)); err != nil {
					return err
				}
			}
			if len(events) == 0 {
				if err := remember(tx, []byte(m.ID), true); err != nil {
					return err
				}
			}
			if err := tx.Bucket([]byte("uploads")).Delete([]byte(m.ID)); err != nil {
				return err
			}
		}
		return drafts.Delete(e.key)
	})
}

func (s *spool) finish(e entry, hold bool) error {
	return s.Update(func(tx *bolt.Tx) error {
		if hold {
			if err := tx.Bucket([]byte("held")).Put(e.key, e.value); err != nil {
				return err
			}
		}
		if !hold {
			var ev event
			if err := json.Unmarshal(e.value, &ev); err != nil {
				return err
			}
			for _, id := range ev.Messages {
				if err := remember(tx, []byte(id), false); err != nil {
					return err
				}
			}
		}
		return tx.Bucket([]byte("frozen")).Delete(e.key)
	})
}
