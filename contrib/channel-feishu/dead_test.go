package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeadCommand(t *testing.T) {
	dir := t.TempDir()
	hook := filepath.Join(dir, "notify")
	path := filepath.Join(dir, "notices")
	t.Setenv("TEST_NOTICE_FILE", path)
	// Use an executable whose first invocation waits for a normal delivery,
	// then fails. The second notice must still run.
	check(t, os.WriteFile(hook, []byte(`#!/bin/sh
cat >> "$TEST_NOTICE_FILE"
while [ ! -f "$TEST_NOTICE_FILE.release" ]; do sleep 0.02; done
exit 7
`), 0700))
	var n atomic.Int32
	claimed := make(chan time.Time, 5)
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/outbox/dead/claim":
			if r.Method != "POST" {
				t.Error(r.Method)
			}
			k := n.Add(1)
			if k <= 5 {
				claimed <- time.Now()
			}
			if k == 4 {
				io.WriteString(w, `{}`)
			} else if k == 3 {
				io.WriteString(w, `{"notice":{}}`)
			} else if k <= 2 {
				fmt.Fprintf(w, `{"notice":{"outbox_id":"example-%d","conversation_id":"room","kind":"reply","attempts":8,"last_error":"Delivery lease expired","content":"private body"}}`, k)
			} else {
				io.WriteString(w, `{"notice":null}`)
			}
		case "/channel/v1/outbox/live/ack":
			io.WriteString(w, `{"ok":true}`)
		default:
			t.Error(r.URL.Path)
		}
	}), "fake-token")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan struct{})
	const interval = 50 * time.Millisecond
	go func() { defer close(done); c.deadNotices(ctx, hook, interval) }()
	defer func() { cancel(); <-done }()
	next := func() time.Time {
		t.Helper()
		select {
		case v := <-claimed:
			return v
		case <-ctx.Done():
			t.Fatal("notice worker timed out")
			return time.Time{}
		}
	}
	first := next()
	// Wait until the hook has consumed stdin and cannot finish before delivery.
	for {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			break
		}
		if !wait(ctx, 5*time.Millisecond) {
			t.Fatal("hook did not read its first notice")
		}
	}
	a := adapter{s: storeFor(t, filepath.Join(dir, "state")), c: c, p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
	})}
	check(t, a.deliver(ctx, item{ID: "live", Lease: "current", Until: time.Now().Add(time.Minute), Kind: "reply", Content: "message", Target: target{Chat: "room"}}))
	check(t, os.WriteFile(path+".release", nil, 0600))
	second, third := next(), next()
	next()
	next() // Both malformed responses passed through the worker.
	if second.Sub(first) < interval || third.Sub(second) < interval {
		t.Fatal("dead-command was not rate limited")
	}
	b, err := os.ReadFile(path)
	check(t, err)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatal(string(b))
	}
	for i, line := range lines {
		var v map[string]any
		check(t, json.Unmarshal([]byte(line), &v))
		if len(v) != 5 || v["outbox_id"] != fmt.Sprintf("example-%d", i+1) || v["conversation_id"] != "room" || v["kind"] != "reply" || v["attempts"] != float64(8) || v["last_error"] != "Delivery lease expired" {
			t.Fatal(line)
		}
	}
}
