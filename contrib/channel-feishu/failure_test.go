package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestFailureCommandAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notice.jsonl")
	t.Setenv("TEST_NOTICE_FILE", path)
	hook := filepath.Join(dir, "notify ; literal")
	check(t, os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$#\" -eq 0 ] || exit 9\ncat >> \"$TEST_NOTICE_FILE\"\nexit 7\n"), 0700))
	var acks, leases atomic.Int32
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/outbox":
			fmt.Fprintf(w, `{"items":[{"id":"out-example","lease_id":"lease-%d","lease_until":%q,"kind":"turn_failed","content":"private body","binding_id":"binding","thread_id":"coordinator","platform_root_id":"root","target":{"conversation_id":"room","topic_id":"topic","root_id":"routing-root","reply_to_id":"private-reply-anchor"}}]}`, leases.Add(1), time.Now().Add(time.Minute).Format(time.RFC3339Nano))
		case "/channel/v1/outbox/out-example/ack":
			if acks.Add(1) == 1 {
				w.WriteHeader(409)
				return
			}
			io.WriteString(w, `{"ok":true}`)
		default:
			t.Error(r.URL.Path)
		}
	}), "fake-token")
	state := filepath.Join(dir, "state")
	a := adapter{s: storeFor(t, state), c: c, failureCommand: hook}
	// An empty failure-text still produces the operator notice. A stale lease
	// leaves the same failed turn eligible for replay by the next process.
	check(t, a.outbox(t.Context()))
	check(t, a.s.Close())
	a.s = storeFor(t, state)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.notifyFailure(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := a.notifyFailure(t.Context()); err == nil {
		t.Fatal("expected hook exit 7")
	}
	check(t, a.outbox(t.Context()))
	check(t, a.s.Close())
	a.s = storeFor(t, state)
	check(t, a.outbox(t.Context()))
	check(t, a.notifyFailure(t.Context()))
	if acks.Load() != 3 {
		t.Fatalf("got %d failure-text receipts", acks.Load())
	}
	f, err := os.Open(path)
	check(t, err)
	defer f.Close()
	dec := json.NewDecoder(f)
	var got map[string]any
	check(t, dec.Decode(&got))
	want := map[string]any{"outbox_id": "out-example", "binding_id": "binding", "conversation_id": "room", "thread_id": "coordinator", "topic_id": "topic", "root_id": "root", "error_class": "turn_failed"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hook payload %+v", got)
	}
	if err := dec.Decode(&got); err != io.EOF {
		t.Fatalf("additional hook invocation: %v, %v", got, err)
	}
}

func TestFailureCommandEligibility(t *testing.T) {
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state"))}
	it := item{ID: "disabled", Kind: "turn_failed", Lease: "expired", Until: time.Now().Add(-time.Second), Target: target{Chat: "room"}}
	check(t, a.deliver(t.Context(), it))
	a.failureCommand = "enabled"
	it.Kind, it.ID = "reply", "reply"
	check(t, a.deliver(t.Context(), it))
	pending, err := a.s.entries("failureNotices")
	check(t, err)
	if len(pending) != 0 {
		t.Fatal(pending)
	}
	it.Kind, it.ID = "turn_failed", "expired"
	check(t, a.deliver(t.Context(), it))
	pending, err = a.s.entries("failureNotices")
	check(t, err)
	if len(pending) != 1 {
		t.Fatal(pending)
	}
}

func TestFailureNoticeOnPlatformError(t *testing.T) {
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		var result ack
		check(t, json.NewDecoder(r.Body).Decode(&result))
		if result.Status != "failed" {
			t.Errorf("receipt %+v", result)
		}
		io.WriteString(w, `{"ok":true}`)
	}), "fake-token")
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	a := adapter{s: s, c: c, p: p, failureText: "Could not complete the turn.", failureCommand: "enabled"}
	it := item{ID: "out-failed", Kind: "turn_failed", Target: target{Chat: "room"}, Lease: "first", Until: time.Now().Add(time.Minute)}
	check(t, a.deliver(t.Context(), it))
	it.Lease = "retry"
	check(t, a.deliver(t.Context(), it))
	pending, err := s.entries("failureNotices")
	check(t, err)
	if len(pending) != 1 {
		t.Fatal(pending)
	}
}
