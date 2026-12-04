package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

type incoming struct {
	ID, Chat, Kind, Thread, Root, Parent string
	Sender                               sender
	Type, Content                        string
	Mention                              bool
}

type draft struct {
	ID       string
	Due      time.Time
	Messages []incoming
}

type spool struct{ *bolt.DB }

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
		for _, name := range []string{"seen", "topics", "open", "drafts", "frozen", "held", "outgoing", "uploads"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &spool{db}, nil
}

func tuple(parts ...string) []byte { b, _ := json.Marshal(parts); return b }

func putJSON(bucket *bolt.Bucket, key []byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return bucket.Put(key, b)
}

func group(m incoming) []byte { return tuple(m.Chat, m.Kind, m.Thread) }

func knownTopic(tx *bolt.Tx, chat, thread, root string) bool {
	b := tx.Bucket([]byte("topics"))
	return (thread != "" && b.Get(tuple(chat, "topic", thread)) != nil) || (root != "" && b.Get(tuple(chat, "root", root)) != nil)
}

func joinTopic(tx *bolt.Tx, chat, thread, root string) error {
	b := tx.Bucket([]byte("topics"))
	if thread != "" {
		if err := b.Put(tuple(chat, "topic", thread), []byte{1}); err != nil {
			return err
		}
	}
	if root != "" {
		return b.Put(tuple(chat, "root", root), []byte{1})
	}
	return nil
}

// The callback returns success only after this transaction's synchronous commit.
// The open batch can grow until its persisted deadline. No network I/O runs here.
func (s *spool) receive(m incoming, now time.Time, delay time.Duration) error {
	return s.Update(func(tx *bolt.Tx) error {
		seen := tx.Bucket([]byte("seen"))
		if seen.Get([]byte(m.ID)) != nil {
			return nil
		}
		if m.Kind == "group" && !m.Mention && (m.Thread == "" || !knownTopic(tx, m.Chat, m.Thread, m.Root)) {
			return seen.Put([]byte(m.ID), []byte{1})
		}
		if m.Kind == "group" && m.Mention {
			root := m.Root
			if m.Thread == "" || (root == "" && m.Parent == "") {
				root = m.ID
			}
			if err := joinTopic(tx, m.Chat, m.Thread, root); err != nil {
				return err
			}
		}
		open := tx.Bucket([]byte("open"))
		drafts := tx.Bucket([]byte("drafts"))
		lane := group(m)
		key := open.Get(lane)
		var d draft
		if old := drafts.Get(key); old != nil {
			if err := json.Unmarshal(old, &d); err != nil {
				return err
			}
		}
		if d.ID == "" || !now.Before(d.Due) || len(d.Messages) >= 32 || d.Messages[0].Sender != m.Sender {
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
		return seen.Put([]byte(m.ID), []byte{1})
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

func (s *spool) freeze(e entry, d draft, events []event) error {
	return s.Update(func(tx *bolt.Tx) error {
		drafts := tx.Bucket([]byte("drafts"))
		if !bytes.Equal(drafts.Get(e.key), e.value) {
			return nil
		} // A callback extended the deadline.
		if len(events) == 0 {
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
		for i, ev := range events {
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
		return tx.Bucket([]byte("frozen")).Delete(e.key)
	})
}
