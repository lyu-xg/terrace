package webpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// VAPID is an application server's P-256 signing key (RFC 8292).
type VAPID struct {
	key     *ecdsa.PrivateKey
	public  string // uncompressed point, base64url without padding
	subject string

	mu     sync.Mutex
	tokens map[string]cachedToken
}

type cachedToken struct {
	value   string
	expires time.Time
}

// tokenLifetime keeps the JWT well inside the 24-hour limit of RFC 8292 and
// the stricter limits some push services apply. Tokens are reused for half of
// it, so the expiry seen by the push service is always at least 30 min away.
const tokenLifetime = time.Hour

// LoadOrCreateVAPID reads the PEM-encoded PKCS #8 key at path or creates one
// with mode 0600. The key is never logged.
func LoadOrCreateVAPID(path, subject string) (*VAPID, error) {
	// A bad subject fails before a key is written for it.
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		block, _ := pem.Decode(raw)
		if block == nil || block.Type != "PRIVATE KEY" {
			return nil, fmt.Errorf("VAPID key %s is not a PEM private key", path)
		}
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse VAPID key %s: %w", path, err)
		}
		key, ok := parsed.(*ecdsa.PrivateKey)
		if !ok || key.Curve != elliptic.P256() {
			return nil, fmt.Errorf("VAPID key %s is not a P-256 ECDSA key", path)
		}
		if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(path, 0o600); err != nil {
				return nil, fmt.Errorf("restrict VAPID key permissions: %w", err)
			}
		}
		return NewVAPID(key, subject)
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Write to a private temporary file and link it into place, so a
	// concurrent start never reads a partial key and never replaces one.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vapid-*.pem")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := pem.Encode(tmp, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return LoadOrCreateVAPID(path, subject)
		}
		return nil, err
	}
	return NewVAPID(key, subject)
}

// NewVAPID wraps an existing P-256 key. subject is the contact URI sent as
// the JWT "sub" claim; it must be an https: or mailto: URI.
func NewVAPID(key *ecdsa.PrivateKey, subject string) (*VAPID, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return nil, errors.New("VAPID requires a P-256 key")
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return nil, err
	}
	return &VAPID{
		key: key, subject: subject,
		public: base64.RawURLEncoding.EncodeToString(pub.Bytes()),
		tokens: map[string]cachedToken{},
	}, nil
}

// checkSubject accepts the contact RFC 8292 asks for: an https: URL with a
// host or a mailto: address.
func checkSubject(subject string) error {
	u, err := url.Parse(subject)
	switch {
	case err != nil:
	case u.Scheme == "https" && u.Host != "":
		return nil
	case u.Scheme == "mailto":
		local, domain, ok := strings.Cut(u.Opaque, "@")
		if ok && local != "" && domain != "" && !strings.ContainsAny(u.Opaque, " \t\r\n") {
			return nil
		}
	}
	return errors.New("VAPID subject must be an https: URL or a mailto: address")
}

// origin serializes an endpoint's origin as RFC 6454 does: lowercase, with
// the scheme's default port dropped. It is the JWT audience.
func origin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}

// PublicKey is the applicationServerKey for PushManager.subscribe.
func (v *VAPID) PublicKey() string { return v.public }

// Authorization returns the "vapid t=…, k=…" header value for an endpoint.
func (v *VAPID) Authorization(endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid push endpoint")
	}
	audience := origin(u)
	v.mu.Lock()
	defer v.mu.Unlock()
	if cached, ok := v.tokens[audience]; ok && now.Add(tokenLifetime/2).Before(cached.expires) {
		return "vapid t=" + cached.value + ", k=" + v.public, nil
	}
	expires := now.Add(tokenLifetime).Truncate(time.Second)
	token, err := v.sign(audience, expires)
	if err != nil {
		return "", err
	}
	v.tokens[audience] = cachedToken{value: token, expires: expires}
	return "vapid t=" + token + ", k=" + v.public, nil
}

func (v *VAPID) sign(audience string, expires time.Time) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{audience, expires.Unix(), v.subject})
	if err != nil {
		return "", err
	}
	signing := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	// JWS ES256 uses the fixed-width R || S form, not ASN.1 (RFC 7518 §3.4).
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// verifyES256 checks a compact JWS with the public key; tests use it.
func verifyES256(pub *ecdsa.PublicKey, token string) bool {
	var dots []int
	for i := range len(token) {
		if token[i] == '.' {
			dots = append(dots, i)
		}
	}
	if len(dots) != 2 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(token[dots[1]+1:])
	if err != nil || len(sig) != 64 {
		return false
	}
	digest := sha256.Sum256([]byte(token[:dots[1]]))
	return ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}
