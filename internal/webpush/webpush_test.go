package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func b64(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := DecodeB64(strings.Join(strings.Fields(value), ""))
	if err != nil {
		t.Fatalf("decode %q: %v", value, err)
	}
	return raw
}

// TestRFC8291AppendixA checks the encryption against the RFC's worked example.
func TestRFC8291AppendixA(t *testing.T) {
	plaintext := b64(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")
	if string(plaintext) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("plaintext = %q", plaintext)
	}
	asPrivate, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	wantASPublic := b64(t, "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIg Dll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8")
	if !bytes.Equal(asPrivate.PublicKey().Bytes(), wantASPublic) {
		t.Fatal("as_public does not match as_private")
	}
	uaPublic, err := ecdh.P256().NewPublicKey(b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV- JvLexhqUzORcx aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	salt := b64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	auth := b64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	got, err := encrypt(uaPublic, auth, asPrivate, salt, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	header := b64(t, `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z 9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6Tlz AC8wEqKK6PBru3jl7A8`)
	ciphertext := b64(t, `8pfeW0KbunFT06SuDKoJH9Ql87S1QUrd irN6GcG7sFz1y1sqLgVi1VhjVkHsUoEs
		bI_0LpXMuGvnzQ`)
	want := append(append([]byte{}, header...), ciphertext...)
	if !bytes.Equal(got, want) {
		t.Fatalf("encrypt mismatch\n got %s\nwant %s",
			base64.RawURLEncoding.EncodeToString(got), base64.RawURLEncoding.EncodeToString(want))
	}
	// The user agent side recovers the plaintext from its private key.
	uaPrivate, err := ecdh.P256().NewPrivateKey(b64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	if out := decryptForTest(t, uaPrivate, auth, got); !bytes.Equal(out, plaintext) {
		t.Fatalf("decrypt = %q", out)
	}
}

// decryptForTest is an independent receiver implementation of RFC 8291.
func decryptForTest(t *testing.T, uaPrivate *ecdh.PrivateKey, auth, body []byte) []byte {
	t.Helper()
	if len(body) < headerSize+17 {
		t.Fatalf("body too short: %d", len(body))
	}
	salt := body[:16]
	if rs := binary.BigEndian.Uint32(body[16:20]); rs != recordSize {
		t.Fatalf("record size = %d", rs)
	}
	if body[20] != 65 {
		t.Fatalf("key id length = %d", body[20])
	}
	asPublic, err := ecdh.P256().NewPublicKey(body[21:86])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := uaPrivate.ECDH(asPublic)
	if err != nil {
		t.Fatal(err)
	}
	info := append([]byte("WebPush: info\x00"), uaPrivate.PublicKey().Bytes()...)
	info = append(info, asPublic.Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, secret, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	record, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatalf("open record: %v", err)
	}
	record = bytes.TrimRight(record, "\x00")
	if len(record) == 0 || record[len(record)-1] != 0x02 {
		t.Fatal("missing final-record delimiter")
	}
	return record[:len(record)-1]
}

func newSubscriber(t *testing.T) (*ecdh.PrivateKey, []byte, Keys) {
	t.Helper()
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return private, auth, Keys{
		P256dh: base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()),
		// Browsers may pad; accept both forms.
		Auth: base64.URLEncoding.EncodeToString(auth),
	}
}

func TestEncryptRoundTripAndLimits(t *testing.T) {
	private, auth, keys := newSubscriber(t)
	payload := []byte(`{"title":"Synthetic project · Example thread","body":"May I run the example job?"}`)
	body, err := Encrypt(keys, payload)
	if err != nil {
		t.Fatal(err)
	}
	if got := decryptForTest(t, private, auth, body); !bytes.Equal(got, payload) {
		t.Fatalf("round trip = %q", got)
	}
	other, err := Encrypt(keys, payload)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(body[:16], other[:16]) || bytes.Equal(body[21:86], other[21:86]) {
		t.Fatal("salt and ephemeral key must be fresh for every message")
	}
	max := bytes.Repeat([]byte("x"), MaxPlaintext)
	full, err := Encrypt(keys, max)
	if err != nil || len(full) != 4096 {
		t.Fatalf("max payload: len=%d err=%v", len(full), err)
	}
	if _, err := Encrypt(keys, append(max, 'x')); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversize err = %v", err)
	}
	for _, bad := range []Keys{
		{P256dh: "", Auth: keys.Auth},
		{P256dh: keys.P256dh, Auth: "AAAA"},
		{P256dh: base64.RawURLEncoding.EncodeToString(make([]byte, 65)), Auth: keys.Auth},
		{P256dh: "not base64!", Auth: keys.Auth},
	} {
		if _, err := Encrypt(bad, payload); !errors.Is(err, ErrInvalidKeys) {
			t.Fatalf("Encrypt(%+v) err = %v", bad, err)
		}
	}
}

func TestVAPIDKeyFileAndToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets", "vapid.pem")
	v, err := LoadOrCreateVAPID(path, "https://terrace.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %v", info.Mode().Perm())
	}
	if parent, _ := os.Stat(filepath.Dir(path)); parent.Mode().Perm() != 0o700 {
		t.Fatalf("key dir mode = %v", parent.Mode().Perm())
	}
	again, err := LoadOrCreateVAPID(path, "https://terrace.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	if again.PublicKey() != v.PublicKey() {
		t.Fatal("reloading the key file must keep the same key")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateVAPID(path, "https://terrace.example.invalid"); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("a readable key file must be restricted again, mode = %v", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("leftover temporary files: %v", entries)
	}

	rawPub, err := base64.RawURLEncoding.DecodeString(v.PublicKey())
	if err != nil || len(rawPub) != 65 || rawPub[0] != 4 {
		t.Fatalf("public key is not an uncompressed point: %v", err)
	}
	now := time.Unix(1_800_000_000, 0)
	header, err := v.Authorization("https://web.push.apple.com/QExample-token", now)
	if err != nil {
		t.Fatal(err)
	}
	token, k, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(header, "vapid t=") || k != v.PublicKey() {
		t.Fatalf("header = %q", header)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token = %q", token)
	}
	var jwtHeader map[string]string
	rawHeader, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if json.Unmarshal(rawHeader, &jwtHeader) != nil || jwtHeader["alg"] != "ES256" || jwtHeader["typ"] != "JWT" {
		t.Fatalf("JWT header = %s", rawHeader)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	rawClaims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(rawClaims, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != "https://web.push.apple.com" || claims.Sub != "https://terrace.example.invalid" ||
		claims.Exp != now.Add(time.Hour).Unix() {
		t.Fatalf("claims = %+v", claims)
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), rawPub) //nolint:staticcheck // test-only point decode
	if !verifyES256(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, token) {
		t.Fatal("JWT signature does not verify with the public key")
	}
	// A token is reused while it has at least half its lifetime left.
	if same, _ := v.Authorization("https://web.push.apple.com/other", now.Add(20*time.Minute)); same != header {
		t.Fatal("token for the same audience should be cached")
	}
	if fresh, _ := v.Authorization("https://web.push.apple.com/other", now.Add(31*time.Minute)); fresh == header {
		t.Fatal("token past half its lifetime should be replaced")
	}
	if fcm, _ := v.Authorization("https://fcm.googleapis.com/fcm/send/x", now); fcm == header {
		t.Fatal("each audience needs its own token")
	}
	for _, subject := range []string{"", "http://insecure.example", "terrace", "https://", "mailto:", "mailto:@example.invalid", "mailto:push@", "mailto:push"} {
		if _, err := NewVAPID(v.key, subject); err == nil {
			t.Fatalf("subject %q should be rejected", subject)
		}
	}
	// A rejected subject must not leave a key behind.
	fresh := filepath.Join(t.TempDir(), "vapid.pem")
	if _, err := LoadOrCreateVAPID(fresh, "mailto:"); err == nil {
		t.Fatal("an empty mailto: subject was accepted")
	}
	if _, err := os.Stat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a key was written for a rejected subject: %v", err)
	}
}

func TestAllowedEndpoints(t *testing.T) {
	c := &Client{ExtraHosts: []string{"127.0.0.1:9999"}}
	for endpoint, want := range map[string]bool{
		"https://web.push.apple.com/QAbc":                         true,
		"https://fcm.googleapis.com/fcm/send/abc":                 true,
		"https://updates.push.services.mozilla.com/wpush/v2/abc":  true,
		"https://wns2-par02p.notify.windows.com/w/?token=abc":     true,
		"http://web.push.apple.com/QAbc":                          false,
		"https://web.push.apple.com:8443/QAbc":                    false,
		"https://push.apple.com.attacker.example/QAbc":            false,
		"https://storage.googleapis.com/bucket":                   false,
		"https://user:pass@web.push.apple.com/QAbc":               false,
		"https://.push.apple.com/x":                               false,
		"https://169.254.169.254/latest/meta-data":                false,
		"https://[fe80::1%25.push.apple.com]/QAbc":                false,
		"https://[::1]/push.apple.com":                            false,
		"https://WEB.PUSH.APPLE.COM/QAbc":                         true,
		"https://web.push.apple.com./QAbc":                        false,
		"https:web.push.apple.com/QAbc":                           false,
		"http://127.0.0.1:9999/push/abc":                          true,
		"http://127.0.0.1:9998/push/abc":                          false,
		"file:///etc/passwd":                                      false,
		"https://web.push.apple.com/" + strings.Repeat("a", 2100): false,
	} {
		if got := c.Allowed(endpoint); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

func TestSendHeadersAndStatuses(t *testing.T) {
	private, auth, keys := newSubscriber(t)
	v, err := LoadOrCreateVAPID(filepath.Join(t.TempDir(), "vapid.pem"), "mailto:push@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	type seen struct {
		header http.Header
		body   []byte
	}
	got := make(chan seen, 8)
	status := http.StatusCreated
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- seen{r.Header.Clone(), body}
		switch status {
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "120")
		case http.StatusForbidden:
			w.WriteHeader(status)
			io.WriteString(w, `{"reason":"BadJwtToken"}`+"\n")
			return
		case http.StatusBadRequest:
			w.WriteHeader(status)
			io.WriteString(w, "bad request for "+r.URL.Path+"\n")
			return
		case http.StatusFound:
			w.Header().Set("Location", "http://169.254.169.254/")
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	endpoint := server.URL + "/push/synthetic-device"
	host, _ := url.Parse(server.URL)
	c := NewClient(v)
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: []byte("x")}); !errors.Is(err, ErrEndpointNotAllowed) {
		t.Fatalf("unlisted endpoint err = %v", err)
	}
	c.ExtraHosts = []string{host.Host}
	payload := []byte(`{"title":"Synthetic"}`)
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload, TTL: 4 * time.Hour, Urgency: UrgencyHigh, Topic: "req/example"}); err != nil {
		t.Fatal(err)
	}
	first := <-got
	for name, want := range map[string]string{
		"TTL": "14400", "Urgency": "high", "Content-Encoding": "aes128gcm",
		"Content-Type": "application/octet-stream", "Topic": TopicHeader("req/example"),
	} {
		if first.header.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, first.header.Get(name), want)
		}
	}
	if topic := first.header.Get("Topic"); len(topic) != 32 || strings.Contains(topic, "example") {
		t.Errorf("topic must be a 32-char hash, got %q", topic)
	}
	if !strings.HasPrefix(first.header.Get("Authorization"), "vapid t=") {
		t.Errorf("Authorization = %q", first.header.Get("Authorization"))
	}
	if out := decryptForTest(t, private, auth, first.body); !bytes.Equal(out, payload) {
		t.Fatalf("server received %q", out)
	}

	status = http.StatusGone
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.Is(err, ErrGone) {
		t.Fatalf("410 err = %v", err)
	}
	<-got
	status = http.StatusNotFound
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.Is(err, ErrGone) {
		t.Fatalf("404 err = %v", err)
	}
	<-got
	status = http.StatusTooManyRequests
	var pushErr *Error
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.As(err, &pushErr) || pushErr.RetryAfter != 2*time.Minute {
		t.Fatalf("429 err = %v", err)
	}
	<-got
	status = http.StatusForbidden
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.As(err, &pushErr) ||
		pushErr.Status != 403 || pushErr.Reason != "BadJwtToken" {
		t.Fatalf("403 err = %v", err)
	}
	<-got
	// Free-text bodies can echo the request path (the device's secret
	// address), so they are dropped.
	status = http.StatusBadRequest
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.As(err, &pushErr) ||
		pushErr.Status != 400 || pushErr.Reason != "" || strings.Contains(err.Error(), "synthetic-device") {
		t.Fatalf("400 err = %v", err)
	}
	<-got
	status = http.StatusFound
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.As(err, &pushErr) || pushErr.Status != http.StatusFound {
		t.Fatalf("redirects must not be followed, err = %v", err)
	}
	<-got
	if len(got) != 0 {
		t.Fatal("a redirect was followed")
	}
	// A request that gets no response reports neither the URL nor its path.
	server.Close()
	var transportErr *TransportError
	if err := c.Send(context.Background(), endpoint, keys, Message{Payload: payload}); !errors.As(err, &transportErr) ||
		strings.Contains(err.Error(), "synthetic-device") || strings.Contains(err.Error(), host.Host) {
		t.Fatalf("closed server err = %v", err)
	}
}

func TestRetryAfterAndReason(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"120":                           2 * time.Minute,
		"0":                             0,
		"-5":                            0,
		"":                              0,
		"soon":                          0,
		"Tue, 01 Dec 2026 12:05:00 GMT": 5 * time.Minute,
		"Tue, 01 Dec 2026 11:00:00 GMT": 0,
		"86400":                         maxRetryAfter,
	} {
		if got := retryAfter(value, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", value, got, want)
		}
	}
	for body, want := range map[string]string{
		`{"reason":"BadJwtToken"}`:                        "BadJwtToken",
		`{"code":404,"errno":102,"error":"Not Found"}`:    "Not Found",
		`{"reason":"see https://example.invalid/push/x"}`: "",
		`{"reason":42}`:           "",
		"plain text /push/secret": "",
	} {
		if got := reasonCode([]byte(body)); got != want {
			t.Errorf("reasonCode(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestAudienceIsSerializedOrigin(t *testing.T) {
	for endpoint, want := range map[string]string{
		"https://web.push.apple.com/QAbc":     "https://web.push.apple.com",
		"https://Web.Push.Apple.com:443/QAbc": "https://web.push.apple.com",
		"http://127.0.0.1:9999/push/abc":      "http://127.0.0.1:9999",
		"http://[::1]:9999/push/abc":          "http://[::1]:9999",
	} {
		u, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		if got := origin(u); got != want {
			t.Errorf("origin(%q) = %q, want %q", endpoint, got, want)
		}
	}
}
