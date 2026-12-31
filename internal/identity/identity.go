// Package identity issues and verifies short-lived Terrace turn credentials.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

type Principal struct {
	BindingID        string `json:"binding_id,omitempty"`
	SenderID         string `json:"sender_id,omitempty"`
	StableID         string `json:"stable_id,omitempty"`
	StableIDType     string `json:"stable_id_type,omitempty"`
	SenderRole       string `json:"sender_role,omitempty"`
	ConversationID   string `json:"conversation_id,omitempty"`
	ConversationKind string `json:"conversation_kind,omitempty"`
}

func (p Principal) HasSender() bool {
	return p.SenderID != "" || p.StableID != "" && p.StableIDType != ""
}

type Claims struct {
	Issuer    string `json:"iss"`
	Audience  string `json:"aud"`
	IssuedAt  int64  `json:"iat"`
	NotBefore int64  `json:"nbf"`
	ExpiresAt int64  `json:"exp"`
	JTI       string `json:"jti"`
	ProjectID string `json:"project_id"`
	ThreadID  string `json:"thread_id"`
	TurnID    string `json:"turn_id"`
	Role      string `json:"role"`
	ActorKind string `json:"actor_kind"`
	Principal
}

type header struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

var raw = base64.RawURLEncoding.Strict()
var invalid = errors.New("invalid turn identity")

func kid(pub ed25519.PublicKey) string {
	digest := sha256.Sum256(pub)
	return raw.EncodeToString(digest[:16])
}

type Signer struct {
	key ed25519.PrivateKey
	ttl time.Duration
}

func (s *Signer) Public() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

func (c Claims) valid() bool {
	id, err := hex.DecodeString(c.JTI)
	return err == nil && len(id) == 16 && c.Issuer == "terrace" && c.Audience != "" &&
		c.ProjectID != "" && c.ThreadID != "" && c.TurnID != "" && (c.Role == "worker" || c.Role == "coordinator") &&
		(c.ActorKind == "user" && c.HasSender() || c.ActorKind == "service" && c.SenderID == "" && c.SenderRole == "" && c.StableID == "" && c.StableIDType == "") &&
		(c.ConversationID == "" && c.ConversationKind == "" || c.ConversationID != "" && (c.ConversationKind == "direct" || c.ConversationKind == "group")) &&
		c.IssuedAt > 0 && c.IssuedAt == c.NotBefore && c.ExpiresAt > c.IssuedAt && c.ExpiresAt-c.IssuedAt <= 7200
}

func (s *Signer) Sign(c Claims, now time.Time) (string, error) {
	if s == nil {
		return "", errors.New("turn identity signer unavailable")
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	c.Issuer, c.JTI = "terrace", hex.EncodeToString(nonce[:])
	c.IssuedAt, c.NotBefore, c.ExpiresAt = now.Unix(), now.Unix(), now.Unix()+int64(s.ttl/time.Second)
	if !c.valid() {
		return "", invalid
	}
	h, err := json.Marshal(header{"EdDSA", "JWT", kid(s.Public())})
	if err != nil {
		return "", err
	}
	p, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	body := raw.EncodeToString(h) + "." + raw.EncodeToString(p)
	return body + "." + raw.EncodeToString(ed25519.Sign(s.key, []byte(body))), nil
}

func validHeader(data []byte, pub ed25519.PublicKey) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	// Consume each exact key once. Struct decoding folds case and accepts duplicates.
	remaining := map[string]string{"alg": "EdDSA", "typ": "JWT", "kid": kid(pub)}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		want, ok := remaining[key]
		if !ok {
			return false
		}
		if value, err := dec.Token(); err != nil || value != want {
			return false
		}
		delete(remaining, key)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(remaining) != 0 {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

func Verify(pub ed25519.PublicKey, token, expectedAud string, now time.Time) (Claims, error) {
	parts := strings.SplitN(token, ".", 4)
	// Strict raw base64url rejects other non-alphabet bytes but ignores CR/LF.
	if len(pub) != ed25519.PublicKeySize || len(parts) != 3 || strings.ContainsAny(token, "=\r\n") {
		return Claims{}, invalid
	}
	sig, err := raw.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return Claims{}, invalid
	}
	h, err := raw.DecodeString(parts[0])
	if err != nil || !validHeader(h, pub) {
		return Claims{}, invalid
	}
	p, err := raw.DecodeString(parts[1])
	// Unmarshal checks the entire input, including any trailing tokens.
	if err != nil || !bytes.HasPrefix(bytes.TrimSpace(p), []byte("{")) {
		return Claims{}, invalid
	}
	var c Claims
	if json.Unmarshal(p, &c) != nil || !c.valid() || c.Audience != expectedAud || now.Unix() < c.NotBefore || now.Unix() >= c.ExpiresAt {
		return Claims{}, invalid
	}
	return c, nil
}
