// Package federation implements the signed Terrace instance-to-instance protocol.
package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
)

var b64 = base64.RawURLEncoding.Strict()

func decodeBytes(s string, min, max int) ([]byte, bool) {
	if len(s) < b64.EncodedLen(min) || len(s) > b64.EncodedLen(max) {
		return nil, false
	}
	b, err := b64.DecodeString(s)
	return b, err == nil && len(b) >= min && len(b) <= max && b64.EncodeToString(b) == s
}

func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	b, ok := decodeBytes(s, ed25519.PublicKeySize, ed25519.PublicKeySize)
	if !ok {
		return nil, errors.New("invalid federation public key")
	}
	return ed25519.PublicKey(b), nil
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func Fingerprint(pub ed25519.PublicKey) string { return digest(pub) }
func InstanceID(pub ed25519.PublicKey) string  { return "inst_" + Fingerprint(pub)[:16] }

type Identity struct{ key ed25519.PrivateKey }

func (i *Identity) PublicKey() ed25519.PublicKey { return i.key.Public().(ed25519.PublicKey) }
func (i *Identity) PublicKeyBase64() string      { return b64.EncodeToString(i.PublicKey()) }
func (i *Identity) InstanceID() string           { return InstanceID(i.PublicKey()) }
func (i Identity) String() string                { return i.InstanceID() }
func (i Identity) GoString() string              { return i.InstanceID() }

func LoadOrCreateIdentity(dataDir string) (*Identity, error) {
	dir := filepath.Join(dataDir, "federation")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("federation identity directory must have mode 0700")
	}
	path := filepath.Join(dir, "identity_ed25519.pem")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := generateIdentity(dir, path); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}

	// All concurrent creators read the winning key. Never regenerate on
	// corruption or silently accept a key that may have been exposed.
	info, err = os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("federation identity must be a regular file with mode 0600")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" || len(rest) != 0 {
		return nil, errors.New("invalid federation identity PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("expected PKCS #8 Ed25519 federation identity")
	}
	return &Identity{key: key}, nil
}

func generateIdentity(dir, path string) error {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".identity-*.pem")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := pem.Encode(tmp, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}
