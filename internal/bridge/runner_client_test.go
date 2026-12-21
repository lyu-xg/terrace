package bridge

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func unixEndpoint(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bridge-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "test.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	return "unix://" + path
}

func TestRunnerTerminalFailures(t *testing.T) {
	for _, status := range []int{426, 4001, 4009, 1008} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			address := unixEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get(WireHeader) != "1" || r.URL.Path != "/bridge/v1/connect" {
					t.Error("missing wire header or route")
				}
				if status == 426 {
					w.WriteHeader(status)
					return
				}
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
				var h message
				if wsjson.Read(r.Context(), ws, &h) == nil {
					ws.Close(websocket.StatusCode(status), "terminal")
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err := Run(ctx, Identity{Mode: "runner", Server: address}, RunOptions{Dir: t.TempDir(), MaxTurns: 1})
			if err == nil || calls.Load() != 1 {
				t.Fatalf("terminal %d: err=%v connects=%d", status, err, calls.Load())
			}
		})
	}
}

func TestRunnerRejectsInvalidReceipt(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	pin := b64.EncodeToString(pub)
	dir := filepath.Join(t.TempDir(), "bridge")
	address := unixEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(message{"bridge_id": "brg_test", "server_pub_b64": pin, "wire_version": version, "server_sig": "bad"})
	})
	if _, err := Pair(t.Context(), dir, PairOptions{Server: address, Code: "synthetic", Public: pin}); !errors.Is(err, errPin) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bridge.json")); !os.IsNotExist(err) {
		t.Fatal("persisted untrusted server")
	}
}

func TestRunnerAttachmentDigest(t *testing.T) {
	address := unixEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bridge/v1/turns/job/attachments/doc" || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("X-Terrace-Bridge-ID") != "b" || r.Header.Get(WireHeader) != "1" {
			t.Error("invalid attachment request")
		}
		fmt.Fprint(w, "contents")
	})
	ep, err := transport(address, "", PairOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ep.client.CloseIdleConnections()
	s := connection{client: &client{Identity: Identity{ID: "b"}, endpoint: ep, RunOptions: RunOptions{Dir: t.TempDir()}}, welcome: incoming{Token: "session"}}
	a := Attachment{ID: "doc", Name: "../test.txt", Size: 8, Hash: "bad"}
	if _, err = s.download(t.Context(), "job", a); err == nil {
		t.Fatal("bad digest accepted")
	}
	a.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte("contents")))
	doc, err := s.download(t.Context(), "job", a)
	if err != nil || doc.FilePath != filepath.Join(s.Dir, "attachments", "job", "doc") {
		t.Fatalf("attachment: %v %v", doc, err)
	}
}

func TestRunnerSpoolFence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events")
	data := "{\"seq\":1}\n{\"seq\":2,\"padding\":\"" + strings.Repeat("x", 9000) + "\"}\n{\"seq\":3"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if seq, err := spoolSequence(path); err != nil || seq != 2 {
		t.Fatalf("seq=%d err=%v", seq, err)
	}
}
