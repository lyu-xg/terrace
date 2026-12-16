package federation

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func identity(t *testing.T) *Identity {
	t.Helper()
	i, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestIdentityAtomicStorage(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for range cap(ids) {
		wg.Go(func() {
			i, err := LoadOrCreateIdentity(dir)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- i.InstanceID()
		})
	}
	wg.Wait()
	close(ids)
	i, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	for got := range ids {
		if got != i.InstanceID() {
			t.Fatal("concurrent starts published different identities")
		}
	}
	folder := filepath.Join(dir, "federation")
	path := filepath.Join(folder, "identity_ed25519.pem")
	for name, mode := range map[string]os.FileMode{folder: 0700, path: 0600} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("wrong permissions: %v", err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil || !k.(ed25519.PrivateKey).Public().(ed25519.PublicKey).Equal(i.PublicKey()) {
		t.Fatal("invalid PKCS #8 identity")
	}
	sum := sha256.Sum256(i.PublicKey())
	if i.InstanceID() != "inst_"+hex.EncodeToString(sum[:8]) || Fingerprint(i.PublicKey()) != hex.EncodeToString(sum[:]) ||
		i.PublicKeyBase64() != base64.RawURLEncoding.EncodeToString(i.PublicKey()) {
		t.Fatal("incorrect public key encoding")
	}
	for name, mode := range map[string]os.FileMode{folder: 0700, path: 0600} {
		if err := os.Chmod(name, mode|0040); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateIdentity(dir); err == nil {
			t.Fatal("accepted insecure permissions")
		}
		if err := os.Chmod(name, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateIdentity(dir); err == nil {
		t.Fatal("replaced malformed key")
	}
}

const messagesPath = "/api/federation/v1/messages"

func TestSignedRequestAndAck(t *testing.T) {
	a, b := identity(t), identity(t)
	now := time.Unix(1800000000, 0)
	body := []byte(`{"body":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, messagesPath, nil)
	if err := a.SignRequest(req, messagesPath, b.InstanceID(), body, now); err != nil {
		t.Fatal(err)
	}
	nonce := req.Header.Get(HeaderNonce)
	canonical := fmt.Sprintf("terrace-federation-v1\nPOST\n/api/federation/v1/messages\n%s\n%s\n1800000000\n%s\n%x", b.InstanceID(), a.InstanceID(), nonce, sha256.Sum256(body))
	sig, err := base64.RawURLEncoding.DecodeString(req.Header.Get(HeaderSignature))
	if err != nil || !ed25519.Verify(a.PublicKey(), []byte(canonical), sig) {
		t.Fatal("wrong request wire format")
	}
	for _, offset := range []int{-301, -300, 0, 300, 301} {
		got, err := VerifyRequest(req, b.InstanceID(), a.PublicKey(), body, now.Add(time.Duration(offset)*time.Second))
		if offset < -300 || offset > 300 {
			if err == nil {
				t.Fatalf("accepted skew %d", offset)
			}
		} else if err != nil || got.Nonce != nonce || got.InstanceID != a.InstanceID() || got.ExpiresAtUnix != now.Unix()+600 {
			t.Fatalf("invalid verification at %d: %+v %v", offset, got, err)
		}
	}
	for name, mutate := range map[string]func(*http.Request){
		"path":      func(r *http.Request) { r.URL.Path = "/api/federation/v1/ping" },
		"encoded":   func(r *http.Request) { r.URL.RawPath = "/api/federation/v1/%6dessages" },
		"query":     func(r *http.Request) { r.URL.RawQuery = "x" },
		"method":    func(r *http.Request) { r.Method = "GET" },
		"origin":    func(r *http.Request) { r.Header.Set("Origin", "") },
		"duplicate": func(r *http.Request) { r.Header.Add(HeaderNonce, nonce) },
		"instance":  func(r *http.Request) { r.Header.Set(HeaderInstance, b.InstanceID()) },
		"timestamp": func(r *http.Request) { r.Header.Set(HeaderTimestamp, "+1800000000") },
		"version":   func(r *http.Request) { r.Header.Set(HeaderVersion, "2") },
		"digest":    func(r *http.Request) { r.Header.Set(HeaderBodyHash, strings.Repeat("0", 64)) },
		"signature": func(r *http.Request) { r.Header.Del(HeaderSignature) },
	} {
		r := req.Clone(t.Context())
		mutate(r)
		if _, err := VerifyRequest(r, b.InstanceID(), a.PublicKey(), body, now); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if _, err := VerifyRequest(req, a.InstanceID(), a.PublicKey(), body, now); err == nil {
		t.Fatal("accepted another target")
	}
	if _, err := VerifyRequest(req, b.InstanceID(), a.PublicKey(), []byte("changed"), now); err == nil {
		t.Fatal("accepted changed body")
	}
	for _, n := range []int{15, 16, 32, 33} {
		r := req.Clone(t.Context())
		v := b64.EncodeToString(make([]byte, n))
		r.Header.Set(HeaderNonce, v)
		msg := canonicalRequest("POST", messagesPath, b.InstanceID(), a.InstanceID(), r.Header.Get(HeaderTimestamp), v, digest(body))
		r.Header.Set(HeaderSignature, b64.EncodeToString(ed25519.Sign(a.key, msg)))
		if _, err := VerifyRequest(r, b.InstanceID(), a.PublicKey(), body, now); (err == nil) != (n >= 16 && n <= 32) {
			t.Errorf("nonce size %d", n)
		}
	}
	ack := b.SignAck(202, nonce, body)
	wire := fmt.Sprintf("terrace-federation-ack-v1\n202\n%s\n%x", nonce, sha256.Sum256(body))
	sig, err = base64.RawURLEncoding.DecodeString(ack)
	if err != nil || !ed25519.Verify(b.PublicKey(), []byte(wire), sig) || VerifyAck(b.PublicKey(), 202, nonce, body, ack) != nil {
		t.Fatal("invalid ack")
	}
	if VerifyAck(a.PublicKey(), 202, nonce, body, ack) == nil || VerifyAck(b.PublicKey(), 200, nonce, body, ack) == nil ||
		VerifyAck(b.PublicKey(), 202, nonce+"x", body, ack) == nil || VerifyAck(b.PublicKey(), 202, nonce, nil, ack) == nil {
		t.Fatal("accepted forged ack")
	}
}

func TestInvite(t *testing.T) {
	id := identity(t)
	now := time.Unix(1800000000, 0)
	encoded, hash, err := id.SignInvite("inv_abc", "Alice", "https://ALICE.example/terrace/", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseInvite(encoded, now)
	if err != nil || b.EndpointURL != "https://alice.example/terrace" || b.InstanceID != id.InstanceID() || hash != digest([]byte(b.Secret)) {
		t.Fatalf("invite round trip: %v", err)
	}
	if hash != HashInviteSecret(b.Secret) || strings.Contains(fmt.Sprintf("%v %+v %#v", b, *b, b), b.Secret) {
		t.Fatal("invite hashing or redaction failed")
	}
	if _, err := ParseInvite(encoded, now.Add(time.Minute)); err == nil {
		t.Fatal("accepted expired invite")
	}
	for name, edit := range map[string]func(*InviteBundle){
		"tampered": func(v *InviteBundle) { v.DisplayName = "Bob" },
		"instance": func(v *InviteBundle) { v.InstanceID = "inst_0011223344556677" },
		"url":      func(v *InviteBundle) { v.EndpointURL = "https://alice.example/../admin" },
		"secret":   func(v *InviteBundle) { v.Secret = "short" },
	} {
		v := *b
		edit(&v)
		if name != "tampered" {
			v.Signature = b64.EncodeToString(ed25519.Sign(id.key, v.canonical()))
		}
		raw, _ := json.Marshal(v)
		if _, err := ParseInvite(invitePrefix+b64.EncodeToString(raw), now); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestValidation(t *testing.T) {
	for _, id := range []string{"0", "fex_abc", "corr_test", "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		"123e4567-e89b-12d3-a456-426614174000", strings.Repeat("A", 128)} {
		if !ValidExchangeIDs(id, id) {
			t.Errorf("rejected exchange identifier %q", id)
		}
	}
	for _, id := range []string{"", "_abc", "-abc", "a b", "a\n", "a\r\nb", "a/b", "..", "a..b",
		"a?b", "a#b", "a%2fb", "a:b", "aé", strings.Repeat("a", 129)} {
		if ValidExchangeIDs(id, "corr_test") || ValidExchangeIDs("ex_test", id) {
			t.Errorf("accepted exchange identifier %q", id)
		}
	}
	for _, url := range []string{"http://127.0.0.1", "https://", "https://alice@host.example", "https://host.example/a?", "https://host.example/#",
		"https://host.example/..", "https://host.example/%2e%2e", "https://host.example/%252e%252e", "https://host.example//a", "https://host.example:99999"} {
		if _, err := NormalizeEndpointURL(url); err == nil {
			t.Errorf("accepted %q", url)
		}
	}
	for _, slug := range []string{"", "-a", "Alice", "a_b", "a\n", "a/b", strings.Repeat("a", 64)} {
		if ValidSlug(slug) {
			t.Errorf("accepted slug %q", slug)
		}
	}
	target, err := ApprovalTarget("peer_bob", "research-collab")
	if err != nil || target != "federation:peer_bob/research-collab" || !ValidApprovalTarget(target) ||
		ValidApprovalTarget("federation:peer_bob/*") || ValidApprovalTarget("federation:peer_BOB/a") ||
		!ValidSlug(strings.Repeat("a", 63)) || ValidAccentColor("red") {
		t.Fatal("invalid approval or accent validation")
	}
	for _, color := range []string{"", "pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone",
		"crimson", "coral", "gold", "cocoa", "lime", "mint", "sky", "orchid", "#127AaC"} {
		if !ValidAccentColor(color) {
			t.Error(color)
		}
	}
}
