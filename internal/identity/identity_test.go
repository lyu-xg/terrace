package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeys(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, KeyFile), filepath.Join(dir, PubFile)
	for _, ttl := range []time.Duration{time.Minute - time.Second, 2*time.Hour + time.Second} {
		if _, err := Open(priv, pub, ttl); err == nil {
			t.Fatal("bad TTL")
		}
	}
	if _, err := ReadPublic(priv); !os.IsNotExist(err) {
		t.Fatal("export created a key")
	}
	signers := make(chan *Signer, 4)
	for range cap(signers) {
		go func() {
			s, err := Open(priv, pub, time.Minute)
			if err != nil {
				t.Error(err)
			}
			signers <- s
		}()
	}
	first := <-signers
	if first == nil {
		t.Fatal("missing signer")
	}
	key, err := ReadPublic(priv)
	if err != nil || !first.Public().Equal(key) {
		t.Fatal("key mismatch", err)
	}
	for range cap(signers) - 1 {
		s := <-signers
		if s == nil || !s.Public().Equal(key) {
			t.Fatal("raced key creation")
		}
	}
	for path, mode := range map[string]os.FileMode{priv: 0600, pub: 0644} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
			t.Fatal("key mode", err)
		}
	}
	data, err := os.ReadFile(pub)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" {
		t.Fatal("bad public PEM")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil || !key.Equal(k) {
		t.Fatal("bad public key")
	}
	jwks, err := Export(key, "jwks")
	var set struct{ Keys []map[string]string }
	if err != nil || json.Unmarshal(jwks, &set) != nil || len(set.Keys) != 1 {
		t.Fatal("invalid JWKS")
	}
	j := set.Keys[0]
	digest := sha256.Sum256(key)
	if j["kid"] != raw.EncodeToString(digest[:16]) || j["kty"] != "OKP" || j["crv"] != "Ed25519" || j["x"] != raw.EncodeToString(key) || j["d"] != "" {
		t.Fatal("bad JWK")
	}
	if _, err = Open(priv, priv, time.Hour); err == nil {
		t.Fatal("overwrote key")
	}
	if err = os.Chmod(priv, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(priv, pub, time.Hour); err == nil {
		t.Fatal("permissive mode")
	}
	if err = os.Chmod(priv, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked.key")
	if err := os.Symlink(priv, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, pub, time.Hour); err == nil {
		t.Fatal("accepted symlink to a valid private key")
	}
	if _, err := ReadPublic(link); err == nil {
		t.Fatal("export followed private key symlink")
	}
	if err = os.WriteFile(priv, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(priv, pub, time.Hour); err == nil {
		t.Fatal("invalid key")
	}
}

func TestVerify(t *testing.T) {
	d := t.TempDir()
	s, err := Open(filepath.Join(d, KeyFile), filepath.Join(d, PubFile), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := Claims{Audience: "example", Role: "worker", ActorKind: "service", ProjectID: "p", ThreadID: "th", TurnID: "turn"}
	token, err := s.Sign(c, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(s.Public(), token, c.Audience, now)
	if err != nil || got.Issuer != "terrace" || got.IssuedAt != now.Unix() || got.NotBefore != got.IssuedAt || got.ExpiresAt != got.IssuedAt+900 || len(got.JTI) != 32 {
		t.Fatal("bad claims", err)
	}
	parts := strings.Split(token, ".")
	data, _ := raw.DecodeString(parts[1])
	for _, name := range []string{"sender_id", "stable_id", "stable_id_type", "sender_role", "conversation_id", "conversation_kind", "binding_id"} {
		if bytes.Contains(data, []byte(name)) {
			t.Fatal("unexpected service field", name)
		}
	}
	for _, tc := range []struct {
		token, aud string
		at         time.Time
	}{
		{token, "other", now}, {token, c.Audience, now.Add(15 * time.Minute)}, {token, c.Audience, now.Add(-time.Second)},
		{token + "x", c.Audience, now}, {"bad", c.Audience, now},
	} {
		if _, err := Verify(s.Public(), tc.token, tc.aud, tc.at); err == nil {
			t.Fatal("invalid token accepted")
		}
	}
	c.SenderID = "unexpected"
	if _, err := s.Sign(c, now); err == nil {
		t.Fatal("service impersonated user")
	}
}

func TestVerifyEncoding(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, KeyFile), filepath.Join(dir, PubFile), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, err := s.Sign(Claims{Audience: "a", Role: "worker", ActorKind: "service", ProjectID: "p", ThreadID: "th", TurnID: "turn"}, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	payload, err := raw.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	// Re-sign malformed inputs so a signature failure cannot mask a parser bug.
	signed := func(h, p string) string {
		body := h + "." + p
		return body + "." + raw.EncodeToString(ed25519.Sign(s.key, []byte(body)))
	}
	checkInvalid := func(t *testing.T, token string) {
		t.Helper()
		if _, err := Verify(s.Public(), token, "a", now); err == nil {
			t.Fatal("accepted invalid encoding")
		}
	}
	h := `{"kid":"` + kid(s.Public()) + `", "typ":"JWT","alg":"EdDSA"}`
	if _, err := Verify(s.Public(), signed(raw.EncodeToString([]byte(h)), parts[1]), "a", now); err != nil {
		t.Fatal("reordered header", err)
	}
	for name, bad := range map[string]string{
		"crit":       `{"crit":["custom"],` + h[1:],
		"jku":        `{"jku":"key",` + h[1:],
		"case":       strings.Replace(h, "alg", "ALG", 1),
		"duplicate":  `{"alg":"EdDSA",` + h[1:],
		"escaped":    `{"\u0061lg":"none",` + h[1:],
		"trailing":   h + " {}",
		"garbage":    h + " !",
		"array":      "[" + h + "]",
		"non-string": strings.Replace(h, `"JWT"`, "null", 1),
		"missing":    strings.Replace(h, `"typ":"JWT",`, "", 1),
		"none":       strings.Replace(h, "EdDSA", "none", 1),
		"HS256":      strings.Replace(h, "EdDSA", "HS256", 1),
		"type":       strings.Replace(h, "JWT", "JWS", 1),
		"key":        strings.Replace(h, kid(s.Public()), "other", 1),
	} {
		t.Run(name, func(t *testing.T) { checkInvalid(t, signed(raw.EncodeToString([]byte(bad)), parts[1])) })
	}
	for name, bad := range map[string]string{
		"payload-trailing":  signed(parts[0], raw.EncodeToString(append(payload, ' ', '{', '}'))),
		"payload-array":     signed(parts[0], raw.EncodeToString([]byte("["+string(payload)+"]"))),
		"header-padding":    signed(parts[0]+"=", parts[1]),
		"payload-padding":   signed(parts[0], parts[1]+"="),
		"signature-padding": token + "==",
		"illegal":           signed(parts[0]+"+", parts[1]),
		"newline":           signed(parts[0], parts[1]+"\n"),
	} {
		t.Run(name, func(t *testing.T) { checkInvalid(t, bad) })
	}
}

func TestConcurrentSign(t *testing.T) {
	d := t.TempDir()
	s, err := Open(filepath.Join(d, KeyFile), filepath.Join(d, PubFile), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ids := make(chan string, 32)
	for range cap(ids) {
		go func() {
			token, err := s.Sign(Claims{Audience: "a", ProjectID: "p", ThreadID: "th", TurnID: "turn", ActorKind: "user", Role: "worker", Principal: Principal{StableID: "id", StableIDType: "subject"}}, now)
			if err != nil {
				t.Error(err)
			}
			c, err := Verify(s.Public(), token, "a", now)
			if err != nil {
				t.Error(err)
			}
			ids <- c.JTI
		}()
	}
	seen := map[string]bool{}
	for range cap(ids) {
		id := <-ids
		if seen[id] || id == "" {
			t.Error("invalid repeated jti")
		}
		seen[id] = true
	}
}
