package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/identity"
)

func TestTurnIdentityCLI(t *testing.T) {
	d := t.TempDir()
	key := filepath.Join(d, identity.KeyFile)
	pub := filepath.Join(d, identity.PubFile)
	t.Setenv("TERRACE_TURN_IDENTITY_KEY_FILE", key)
	t.Setenv("TERRACE_TURN_IDENTITY_PUB_FILE", pub)
	t.Setenv("TERRACE_TURN_IDENTITY_TTL", "30s")
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	opts := addIdentityFlags(f)
	if _, err := opts.open(d); err == nil {
		t.Fatal("accepted invalid TTL")
	}
	if err := f.Parse([]string{"--turn-identity-ttl", "2h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.open(d); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runIdentity([]string{"public-key", "--data-dir", d}, &buf); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(pub)
	if err != nil || !bytes.Equal(data, buf.Bytes()) {
		t.Fatal("PEM mismatch")
	}
	buf.Reset()
	if err := runIdentity([]string{"public-key", "--key-file", key, "--format", "jwks"}, &buf); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(buf.Bytes()) || !bytes.Contains(buf.Bytes(), []byte(`"crv":"Ed25519"`)) {
		t.Fatal("invalid JWKS")
	}
}
