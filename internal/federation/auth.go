package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	MaxEnvelopeBytes = 32 << 10
	MaxBodyBytes     = 16 << 10
	HeaderVersion    = "X-Terrace-Fed-Version"
	HeaderInstance   = "X-Terrace-Fed-Instance"
	HeaderTimestamp  = "X-Terrace-Fed-Timestamp"
	HeaderNonce      = "X-Terrace-Fed-Nonce"
	HeaderBodyHash   = "X-Terrace-Fed-Body-SHA256"
	HeaderSignature  = "X-Terrace-Fed-Signature"
	HeaderAck        = "X-Terrace-Fed-Ack-Signature"
)

var ErrTimestampSkew = errors.New("federation timestamp outside allowed window")
var ErrAuthentication = errors.New("invalid federation signature or envelope")

func validPath(path string) bool {
	const prefix = "/api/federation/v1/"
	switch path {
	case prefix + "messages", prefix + "ping", prefix + "pair/accept", prefix + "pair/verify", prefix + "revoke":
		return true
	}
	return false
}

func canonicalRequest(method, path, target, sender, timestamp, nonce, hash string) []byte {
	return []byte(strings.Join([]string{"terrace-federation-v1", method, path, target, sender, timestamp, nonce, hash}, "\n"))
}

// SignRequest takes the API path without the deployment prefix.
func (i *Identity) SignRequest(r *http.Request, path, target string, body []byte, now time.Time) error {
	if r.Method != http.MethodPost || !validPath(path) || !instanceRE.MatchString(target) || len(body) > MaxEnvelopeBytes {
		return ErrAuthentication
	}
	var random [24]byte
	rand.Read(random[:])
	nonce := b64.EncodeToString(random[:])
	ts := strconv.FormatInt(now.Unix(), 10)
	hash, sender := digest(body), i.InstanceID()
	sig := ed25519.Sign(i.key, canonicalRequest(r.Method, path, target, sender, ts, nonce, hash))
	r.Header.Set(HeaderVersion, "1")
	r.Header.Set(HeaderInstance, sender)
	r.Header.Set(HeaderTimestamp, ts)
	r.Header.Set(HeaderNonce, nonce)
	r.Header.Set(HeaderBodyHash, hash)
	r.Header.Set(HeaderSignature, b64.EncodeToString(sig))
	return nil
}

func single(h http.Header, name string) string {
	if values := h.Values(name); len(values) == 1 {
		return values[0]
	}
	return ""
}

// VerifiedRequest must be recorded atomically before dispatch. A retry of the
// same exchange has a fresh nonce and is deduplicated separately by the store.
type VerifiedRequest struct {
	InstanceID    string
	Nonce         string
	ExpiresAtUnix int64
}

// VerifyRequest expects the prefix-stripped request and the exact wire bytes.
func VerifyRequest(r *http.Request, target string, pub ed25519.PublicKey, body []byte, now time.Time) (VerifiedRequest, error) {
	var zero VerifiedRequest
	h := r.Header
	if r.Method != http.MethodPost || !validPath(r.URL.EscapedPath()) || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		len(h.Values("Origin")) > 0 || len(body) > MaxEnvelopeBytes || single(h, HeaderVersion) != "1" ||
		!instanceRE.MatchString(target) || len(pub) != ed25519.PublicKeySize {
		return zero, ErrAuthentication
	}
	ts := single(h, HeaderTimestamp)
	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || seconds < 0 || strconv.FormatInt(seconds, 10) != ts {
		return zero, ErrAuthentication
	}
	nonce := single(h, HeaderNonce)
	if _, ok := decodeBytes(nonce, 16, 32); !ok {
		return zero, ErrAuthentication
	}
	hash, sender := single(h, HeaderBodyHash), single(h, HeaderInstance)
	if subtle.ConstantTimeCompare([]byte(hash), []byte(digest(body))) != 1 || sender != InstanceID(pub) {
		return zero, ErrAuthentication
	}
	sig, ok := decodeBytes(single(h, HeaderSignature), ed25519.SignatureSize, ed25519.SignatureSize)
	if !ok || !ed25519.Verify(pub, canonicalRequest(r.Method, r.URL.Path, target, sender, ts, nonce, hash), sig) {
		return zero, ErrAuthentication
	}
	if seconds < now.Unix()-300 || seconds > now.Unix()+300 {
		return zero, ErrTimestampSkew
	}
	return VerifiedRequest{sender, nonce, seconds + 600}, nil
}

func canonicalAck(status int, nonce string, body []byte) []byte {
	return []byte("terrace-federation-ack-v1\n" + strconv.Itoa(status) + "\n" + nonce + "\n" + digest(body))
}

func (i *Identity) SignAck(status int, nonce string, body []byte) string {
	return b64.EncodeToString(ed25519.Sign(i.key, canonicalAck(status, nonce, body)))
}

func VerifyAck(pub ed25519.PublicKey, status int, nonce string, body []byte, signature string) error {
	sig, ok := decodeBytes(signature, ed25519.SignatureSize, ed25519.SignatureSize)
	if !ok || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, canonicalAck(status, nonce, body), sig) {
		return ErrAuthentication
	}
	return nil
}
