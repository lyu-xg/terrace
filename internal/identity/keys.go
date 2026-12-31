package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	KeyFile = "turn_identity_ed25519.key"
	PubFile = "turn_identity_ed25519.pub"
)

func Export(pub ed25519.PublicKey, format string) ([]byte, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, invalid
	}
	switch format {
	case "pem":
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return nil, err
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
	case "jwks":
		return json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": kid(pub), "x": raw.EncodeToString(pub)}}})
	default:
		return nil, errors.New("expected pem or jwks")
	}
}

func load(path string) (ed25519.PrivateKey, error) {
	f, err := openPrivateKey(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("turn identity key must be a private regular file (0600)")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" || !bytes.HasPrefix(data, []byte("-----BEGIN PRIVATE KEY-----")) || len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("expected PKCS#8 Ed25519 private key")
	}
	return key, nil
}

// ReadPublic derives the public key without creating or changing either file.
func ReadPublic(path string) (ed25519.PublicKey, error) {
	key, err := load(path)
	if err != nil {
		return nil, err
	}
	return key.Public().(ed25519.PublicKey), nil
}

func publish(path string, data []byte, private bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".turn-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil && !private {
		err = f.Chmod(0644)
	}
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	if private {
		// Publish only if absent. A concurrent creator must never rotate the key.
		return os.Link(f.Name(), path)
	}
	return os.Rename(f.Name(), path)
}

func Open(path, pubPath string, ttl time.Duration) (*Signer, error) {
	if ttl < time.Minute || ttl > 2*time.Hour {
		return nil, errors.New("turn identity TTL must be between 1m and 2h")
	}
	key, err := load(path)
	if errors.Is(err, os.ErrNotExist) {
		_, k, genErr := ed25519.GenerateKey(rand.Reader)
		if genErr != nil {
			return nil, genErr
		}
		der, marshalErr := x509.MarshalPKCS8PrivateKey(k)
		if marshalErr != nil {
			return nil, marshalErr
		}
		if err = publish(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), true); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		key, err = load(path)
	}
	if err != nil {
		return nil, err
	}
	s := &Signer{key, ttl}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if dst, err := os.Stat(pubPath); err == nil && os.SameFile(info, dst) {
		return nil, errors.New("turn identity key paths must differ")
	}
	data, err := Export(s.Public(), "pem")
	if err != nil {
		return nil, err
	}
	if err = publish(pubPath, data, false); err != nil {
		return nil, err
	}
	return s, nil
}
