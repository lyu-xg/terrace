package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestBridgeDialAcrossSocketSwap(t *testing.T) {
	for _, state := range []string{"absent", "refused"} {
		t.Run(state, func(t *testing.T) {
			dir := shortSocketDir(t)
			path := filepath.Join(dir, "hub.sock")
			delay := 300 * time.Millisecond
			if state == "refused" {
				// The socket is replaced after the fifth dial, before the sixth.
				delay = time.Second
				stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				stale.SetUnlinkOnClose(false)
				stale.Close()
			}
			var tokens TokenRegistry
			env := bridgeEnv{socketPath: path, token: tokens.Issue("project", "thread", "coordinator")}
			hub := NewHubServer(path, &tokens, func(_ context.Context, _ Identity, tool string, _ map[string]any) (any, error) {
				return map[string]string{"tool": tool}, nil
			})
			started := make(chan error, 1)
			time.AfterFunc(delay, func() { started <- hub.Start() })
			got, err := env.requestHub(map[string]any{"tool": "project_memory_list"}, 2*time.Second)
			if startErr := <-started; startErr != nil {
				t.Fatal(startErr)
			}
			defer hub.Close()
			if err != nil || string(got) != `{"tool":"project_memory_list"}` {
				t.Fatalf("socket swap: %s, %v", got, err)
			}
		})
	}
}

func TestBridgeDialBackoffLimit(t *testing.T) {
	env := bridgeEnv{socketPath: filepath.Join(shortSocketDir(t), "missing.sock")}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := env.dialHub(start.Add(5 * time.Second))
		if !errors.Is(err, syscall.ENOENT) || time.Since(start) != 1550*time.Millisecond {
			t.Fatalf("expected five waits totalling 1.55s, got %v, %v", time.Since(start), err)
		}
	})
}

func TestBridgeNoRetryAfterDelivery(t *testing.T) {
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(chan int, 1)
	go func() {
		count := 0
		for {
			conn, err := ln.Accept()
			if err != nil {
				delivered <- count
				return
			}
			conn.SetReadDeadline(time.Now().Add(time.Second))
			line, err := bufio.NewReader(conn).ReadBytes('\n')
			if err == nil && json.Valid(line) {
				count++
			}
			// Lose the reply after consuming a non-idempotent request.
			conn.Close()
		}
	}()
	env := bridgeEnv{socketPath: path}
	_, err = env.requestHub(map[string]any{"tool": "spawn_worker_thread"}, 2*time.Second)
	ln.Close()
	if count := <-delivered; err == nil || count != 1 {
		t.Fatalf("lost response: %v, %d deliveries", err, count)
	}
}

func TestBridgeDialDeadlineAndPermanentError(t *testing.T) {
	dir := shortSocketDir(t)
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path    string
		timeout time.Duration
		want    error
	}{
		{filepath.Join(dir, "absent"), 25 * time.Millisecond, syscall.ENOENT},
		{filepath.Join(file, "hub.sock"), 2 * time.Second, syscall.ENOTDIR},
	} {
		env := bridgeEnv{socketPath: tc.path}
		start := time.Now()
		_, err := env.requestHub(map[string]any{}, tc.timeout)
		if !errors.Is(err, tc.want) || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("dial took %s, got %v, want %v", time.Since(start), err, tc.want)
		}
	}
}

func TestBridgeCompactReads(t *testing.T) {
	var tokens TokenRegistry
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	env := bridgeEnv{socketPath: path, token: tokens.Issue("project", "thread", "coordinator")}
	hub := NewHubServer(path, &tokens, func(_ context.Context, _ Identity, _ string, _ map[string]any) (any, error) {
		return map[string]any{"rows": []int{1, 2}}, nil
	})
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if _, err := env.callHub([]byte(`{"name":"update_board","arguments":{"content":"` + "\xff" + `"}}`)); err == nil {
		t.Fatal("invalid UTF-8 reached the board handler")
	}
	for _, name := range []string{"list_worker_runtimes", "list_worker_threads", "read_worker_thread", "project_library_read", "read_note", "read_board", "project_memory_list", "project_memory_write"} {
		params, _ := json.Marshal(map[string]string{"name": name})
		got, err := env.callHub(params)
		if err != nil || !json.Valid(got) {
			t.Fatalf("%s: %s, %v", name, got, err)
		}
		if name == "project_memory_write" {
			if !bytes.Contains(got, []byte("\n")) {
				t.Fatal("write response lost indentation")
			}
		} else if string(got) != `{"rows":[1,2]}` {
			t.Fatalf("%s expanded: %s", name, got)
		}
	}
}
