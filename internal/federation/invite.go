package federation

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const invitePrefix = "terrace-pair-v1:"

var inviteIDRE = regexp.MustCompile("^inv_[a-zA-Z0-9_-]{1,128}$")

// InviteBundle contains a single-use bearer secret. Only its hash belongs
// in the store. Never log the bundle or the encoded invite.
type InviteBundle struct {
	Version     int    `json:"v"`
	InviteID    string `json:"invite_id"`
	InstanceID  string `json:"instance_id"`
	DisplayName string `json:"display_name"`
	EndpointURL string `json:"endpoint_url"`
	PublicKey   string `json:"public_key"`
	Secret      string `json:"secret"`
	ExpiresAt   string `json:"expires_at"`
	Signature   string `json:"sig,omitempty"`
}

func (b InviteBundle) String() string   { return "InviteBundle{redacted}" }
func (b InviteBundle) GoString() string { return b.String() }

func HashInviteSecret(secret string) string { return digest([]byte(secret)) }

// The canonical fields are compact Go JSON in declaration order, without sig.
// JSON escaping keeps untrusted display names from changing field boundaries.
func (b InviteBundle) canonical() []byte {
	b.Signature = ""
	fields, _ := json.Marshal(b)
	return append([]byte("terrace-pair-v1\n"), fields...)
}

func (i *Identity) SignInvite(inviteID, displayName, endpoint string, expires time.Time) (encoded, secretHash string, err error) {
	endpoint, err = NormalizeEndpointURL(endpoint)
	if err != nil || !inviteIDRE.MatchString(inviteID) || !utf8.ValidString(displayName) || len(displayName) > 1024 {
		return "", "", model.ErrFederationInviteInvalid
	}
	var secret [32]byte
	rand.Read(secret[:])
	b := InviteBundle{
		Version: 1, InviteID: inviteID, InstanceID: i.InstanceID(), DisplayName: displayName,
		EndpointURL: endpoint, PublicKey: i.PublicKeyBase64(), Secret: b64.EncodeToString(secret[:]),
		ExpiresAt: expires.UTC().Format(time.RFC3339Nano),
	}
	b.Signature = b64.EncodeToString(ed25519.Sign(i.key, b.canonical()))
	raw, err := json.Marshal(b)
	if err != nil || len(raw) > MaxEnvelopeBytes {
		return "", "", model.ErrFederationInviteInvalid
	}
	return invitePrefix + b64.EncodeToString(raw), HashInviteSecret(b.Secret), nil
}

func ParseInvite(encoded string, now time.Time) (*InviteBundle, error) {
	invalid := model.ErrFederationInviteInvalid
	s, ok := strings.CutPrefix(encoded, invitePrefix)
	if !ok {
		return nil, invalid
	}
	raw, ok := decodeBytes(s, 1, MaxEnvelopeBytes)
	if !ok || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, invalid
	}
	var b InviteBundle
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&b) != nil || b.Version != 1 || !inviteIDRE.MatchString(b.InviteID) || len(b.DisplayName) > 1024 {
		return nil, invalid
	}
	pub, err := ParsePublicKey(b.PublicKey)
	if err != nil || InstanceID(pub) != b.InstanceID {
		return nil, invalid
	}
	if _, ok := decodeBytes(b.Secret, 32, 32); !ok {
		return nil, invalid
	}
	expiry, err := time.Parse(time.RFC3339Nano, b.ExpiresAt)
	if err != nil || !now.Before(expiry) {
		return nil, invalid
	}
	endpoint, err := NormalizeEndpointURL(b.EndpointURL)
	if err != nil || endpoint != b.EndpointURL {
		return nil, invalid
	}
	sig, ok := decodeBytes(b.Signature, ed25519.SignatureSize, ed25519.SignatureSize)
	if !ok || !ed25519.Verify(pub, b.canonical(), sig) {
		return nil, invalid
	}
	return &b, nil
}
