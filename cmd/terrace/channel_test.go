package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelListenerConfiguration(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tokens, err := readAdapterTokens([]string{"mock=" + token}, "channel-adapter", map[string]bool{})
	if err != nil || tokens["mock"] != "test-secret" {
		t.Fatal("private token file was rejected", err)
	}
	if _, err := readAdapterTokens([]string{"a=" + token, "b=" + token}, "channel-adapter", map[string]bool{}); err == nil {
		t.Fatal("accepted ambiguous token")
	}
	for _, flag := range []string{"--channel-adapter", "--channel-recorder"} {
		err := serve([]string{flag, "a=" + token, "--channel-recorder", "b=" + token, "--channel-listen", "invalid"})
		if err == nil || !strings.Contains(err.Error(), "distinct token") {
			t.Fatalf("ambiguous recorder credential: %v", err)
		}
	}
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readAdapterTokens([]string{"mock=" + token}, "channel-adapter", map[string]bool{}); err == nil {
		t.Fatal("accepted a public token file")
	}
	if listeners, cleanup, err := openChannelListeners("", "0.0.0.0:0"); err == nil {
		cleanup()
		t.Fatalf("non-loopback listener %v", listeners)
	}
	listeners, cleanup, err := openChannelListeners("", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(listeners) != 1 {
		t.Fatal(len(listeners))
	}
}
