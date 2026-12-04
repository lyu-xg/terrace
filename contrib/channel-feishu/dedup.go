package main

import (
	"encoding/binary"
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Only terminal IDs enter this FIFO. Draft, frozen and held messages keep
// their own pins, regardless of the duration of an outage or a busy group.
const recentLimit = 65536
const ignoredLimit = 8192

func remember(tx *bolt.Tx, id []byte, ignored bool) error {
	if err := tx.Bucket([]byte("pendingIDs")).Delete(id); err != nil {
		return err
	}
	idBucket, orderBucket, limit := "recentIDs", "recentOrder", uint64(recentLimit)
	if ignored {
		idBucket, orderBucket, limit = "ignoredIDs", "ignoredOrder", ignoredLimit
	}
	recent := tx.Bucket([]byte(idBucket))
	if recent.Get(id) != nil {
		return nil
	}
	order := tx.Bucket([]byte(orderBucket))
	seq, err := order.NextSequence()
	if err != nil {
		return err
	}
	if seq > limit {
		old := binary.BigEndian.AppendUint64(nil, seq-limit)
		if err := recent.Delete(order.Get(old)); err != nil {
			return err
		}
		if err := order.Delete(old); err != nil {
			return err
		}
	}
	if err := order.Put(binary.BigEndian.AppendUint64(nil, seq), id); err != nil {
		return err
	}
	return recent.Put(id, []byte{1})
}

// The original seen index did not distinguish pending and terminal IDs or
// store arrival times. Recover every pending pin from the authoritative
// batches. Keep the old index read-only for one retry grace period because
// its keys cannot be ordered by arrival time. New traffic uses the bounded FIFO.
func migrateSeen(tx *bolt.Tx) error {
	old := tx.Bucket([]byte("seen"))
	if old == nil || old.Sequence() != 0 {
		return nil
	}
	pending := tx.Bucket([]byte("pendingIDs"))
	for _, bucket := range []string{"drafts", "frozen", "held"} {
		err := tx.Bucket([]byte(bucket)).ForEach(func(_, v []byte) error {
			var ids []string
			if bucket == "drafts" {
				var d draft
				if err := json.Unmarshal(v, &d); err != nil {
					return err
				}
				for _, m := range d.Messages {
					ids = append(ids, m.ID)
				}
			} else {
				var ev event
				if err := json.Unmarshal(v, &ev); err != nil {
					return err
				}
				ids = ev.Messages
			}
			for _, id := range ids {
				if err := pending.Put([]byte(id), []byte{1}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return old.SetSequence(uint64(time.Now().Add(24 * time.Hour).Unix()))
}

func (s *spool) expireLegacyIDs(now time.Time) error {
	var expired bool
	err := s.View(func(tx *bolt.Tx) error {
		old := tx.Bucket([]byte("seen"))
		expired = old != nil && int64(old.Sequence()) <= now.Unix()
		return nil
	})
	if err != nil || !expired {
		return err
	}
	return s.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("seen")) == nil {
			return nil
		}
		return tx.DeleteBucket([]byte("seen"))
	})
}
