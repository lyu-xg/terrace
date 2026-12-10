// Package webpush sends Web Push messages with the Go standard library only:
// message encryption per RFC 8291 (aes128gcm, RFC 8188) and VAPID
// authentication per RFC 8292.
package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

const (
	// recordSize is the aes128gcm record size advertised in the header. The
	// whole message is one record, so it bounds the plaintext.
	recordSize = 4096
	// headerSize is salt (16) + record size (4) + key id length (1) + the
	// uncompressed P-256 public key (65).
	headerSize = 86
	// MaxPlaintext is the largest payload that fits the 4096-octet body every
	// push service must accept: one record minus the header, the padding
	// delimiter and the GCM tag.
	MaxPlaintext = recordSize - headerSize - 1 - 16
)

var (
	ErrPayloadTooLarge = errors.New("web push payload is too large")
	ErrInvalidKeys     = errors.New("invalid push subscription keys")
)

// Keys are a subscription's p256dh public key and auth secret as the browser
// reports them (base64url, padding optional).
type Keys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// DecodeB64 accepts base64url with or without padding, which is how browsers
// and push libraries variously encode subscription keys.
func DecodeB64(value string) ([]byte, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "=")
	return base64.RawURLEncoding.DecodeString(value)
}

// ParseKeys validates a subscription's keys.
func ParseKeys(keys Keys) (*ecdh.PublicKey, []byte, error) {
	rawPub, err := DecodeB64(keys.P256dh)
	if err != nil || len(rawPub) != 65 {
		return nil, nil, ErrInvalidKeys
	}
	pub, err := ecdh.P256().NewPublicKey(rawPub)
	if err != nil {
		return nil, nil, ErrInvalidKeys
	}
	auth, err := DecodeB64(keys.Auth)
	if err != nil || len(auth) != 16 {
		return nil, nil, ErrInvalidKeys
	}
	return pub, auth, nil
}

// Encrypt encrypts plaintext for one subscription with a fresh ephemeral key
// and salt, returning the aes128gcm message body.
func Encrypt(keys Keys, plaintext []byte) ([]byte, error) {
	uaPublic, auth, err := ParseKeys(keys)
	if err != nil {
		return nil, err
	}
	asPrivate, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(uaPublic, auth, asPrivate, salt, plaintext)
}

// encrypt is the deterministic core, exposed to tests for the RFC 8291
// Appendix A vector.
func encrypt(uaPublic *ecdh.PublicKey, auth []byte, asPrivate *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, ErrPayloadTooLarge
	}
	if len(salt) != 16 || len(auth) != 16 {
		return nil, ErrInvalidKeys
	}
	secret, err := asPrivate.ECDH(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("web push ECDH: %w", err)
	}
	uaRaw := uaPublic.Bytes()
	asRaw := asPrivate.PublicKey().Bytes()

	// RFC 8291 §3.3: combine the ECDH secret with the auth secret.
	keyInfo := append([]byte("WebPush: info\x00"), uaRaw...)
	keyInfo = append(keyInfo, asRaw...)
	ikm, err := hkdf.Key(sha256.New, secret, auth, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	// RFC 8188 §2.2–2.3: derive the content key and nonce from the salt.
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	body := make([]byte, 0, headerSize+len(plaintext)+1+gcm.Overhead())
	body = append(body, salt...)
	body = binary.BigEndian.AppendUint32(body, recordSize)
	body = append(body, byte(len(asRaw)))
	body = append(body, asRaw...)
	// A single, final record: plaintext then the 0x02 padding delimiter.
	record := append(append(make([]byte, 0, len(plaintext)+1), plaintext...), 0x02)
	return gcm.Seal(body, nonce, record, nil), nil
}
