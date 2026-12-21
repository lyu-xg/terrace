package bridge

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Identity struct {
	ID      string             `json:"bridge_id"`
	Server  string             `json:"server_url"`
	Public  string             `json:"server_pub_b64"`
	Mode    string             `json:"mode"`
	Private ed25519.PrivateKey `json:"client_priv_b64"`
	Boot    string             `json:"instance_boot_id"`
	Name    string             `json:"name,omitempty"`
}

type PairOptions struct {
	Server, Code, Mode, Name, Public, Fingerprint, CAFile string
	Insecure                                              bool
}

var errPin = errors.New("bridge server identity mismatch")
var errWire = errors.New("wire_version_mismatch: upgrade Terrace on both hosts")

func LoadIdentity(dir string) (Identity, error) {
	var i Identity
	path := filepath.Join(dir, "bridge.json")
	info, err := os.Lstat(path)
	if err != nil {
		return i, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return i, errors.New("bridge.json must be a private file (0600)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return i, err
	}
	if json.Unmarshal(data, &i) != nil || len(i.Private) != ed25519.PrivateKeySize || i.Public == "" || i.Boot == "" || !component.MatchString(i.ID) {
		return Identity{}, errors.New("invalid bridge identity")
	}
	return i, nil
}

type endpoint struct {
	url    string
	client *http.Client
}

func transport(address, public string, opts PairOptions) (endpoint, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return endpoint{}, errors.New("invalid bridge address")
	}
	t := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute}
	switch {
	case u.Scheme == "unix" && u.Host == "" && filepath.IsAbs(u.Path):
		t.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		}
		address = "http://localhost"
	case u.Scheme == "https" && u.Host != "" && (u.Path == "" || u.Path == "/"):
		address = "https://" + u.Host
		cfg := &tls.Config{MinVersion: tls.VersionTLS13}
		if opts.CAFile != "" {
			data, e := os.ReadFile(opts.CAFile)
			if e != nil {
				return endpoint{}, e
			}
			cfg.RootCAs = x509.NewCertPool()
			if !cfg.RootCAs.AppendCertsFromPEM(data) {
				return endpoint{}, errors.New("invalid CA file")
			}
		}
		// A pinned key also works over SSH forwarding, where the IP SAN differs.
		cfg.InsecureSkipVerify = opts.Insecure || opts.CAFile == "" && (public != "" || opts.Fingerprint != "")
		cfg.VerifyConnection = func(s tls.ConnectionState) error {
			cert := s.PeerCertificates[0]
			key, ok := cert.PublicKey.(ed25519.PublicKey)
			if !ok || public != "" && public != b64.EncodeToString(key) || opts.Fingerprint != "" && !strings.EqualFold(strings.ReplaceAll(opts.Fingerprint, ":", ""), fmt.Sprintf("%x", sha256.Sum256(cert.Raw))) {
				return errPin
			}
			return nil
		}
		t.TLSClientConfig = cfg
	default:
		return endpoint{}, errors.New("use https://host:port or unix:///path")
	}
	return endpoint{address, &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func headers() http.Header {
	h := http.Header{}
	h.Set(WireHeader, strconv.Itoa(version))
	return h
}
func receipt(proof, id string) string { return "terrace-bridge-receipt-v1\n" + proof + "\n" + id }

func Pair(ctx context.Context, dir string, p PairOptions) (Identity, error) {
	var i Identity
	if p.CAFile != "" && p.Insecure {
		return i, errors.New("choose either a CA file or insecure pairing")
	}
	if raw, e := base64.RawURLEncoding.DecodeString(p.Code); e == nil {
		var ticket Ticket
		if json.Unmarshal(raw, &ticket) == nil && ticket.Code != "" {
			if ticket.WireVersion != version {
				return i, errWire
			}
			if p.Public != "" && p.Public != ticket.ServerPub {
				return i, errPin
			}
			p.Public, p.Code = ticket.ServerPub, ticket.Code
			if p.Server == "" {
				p.Server = ticket.Address
			}
			if p.Mode == "" {
				p.Mode = ticket.Mode
			}
		}
	}
	if p.Mode == "" {
		p.Mode = "runner"
	}
	if p.Code == "" || p.Mode != "runner" && p.Mode != "agent" {
		return i, errors.New("supply a pairing code and runner or agent mode")
	}
	ep, err := transport(p.Server, p.Public, p)
	if err != nil {
		return i, err
	}
	defer ep.client.CloseIdleConnections()
	if err = os.MkdirAll(dir, 0700); err != nil {
		return i, err
	}
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return i, errors.New("use a private bridge directory (0700)")
	}
	path := filepath.Join(dir, "bridge.json")
	if _, e := os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
		return i, errors.New("bridge identity already exists or cannot be read")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return i, err
	}
	pk := b64.EncodeToString(pub)
	proof := fmt.Sprintf("terrace-bridge-pair-v1\n%d\n%s\n%s\n%s", version, hashCode(p.Code), pk, p.Mode)
	data, _ := json.Marshal(map[string]any{"code": p.Code, "wire_version": version, "mode": p.Mode, "public_key_b64": pk, "proof_sig": b64.EncodeToString(ed25519.Sign(key, []byte(proof)))})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", ep.url+"/bridge/v1/pair", bytes.NewReader(data))
	if err != nil {
		return i, err
	}
	req.Header = headers()
	req.Header.Set("Content-Type", "application/json")
	res, err := ep.client.Do(req)
	if err != nil {
		return i, err
	}
	defer res.Body.Close()
	if res.StatusCode == 426 {
		return i, errWire
	}
	if res.StatusCode != 200 {
		return i, fmt.Errorf("bridge pairing rejected (HTTP %d)", res.StatusCode)
	}
	var reply struct {
		ID        string `json:"bridge_id"`
		Public    string `json:"server_pub_b64"`
		Signature string `json:"server_sig"`
		Wire      int    `json:"wire_version"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reply) != nil || reply.Wire != version || !component.MatchString(reply.ID) || p.Public != "" && p.Public != reply.Public || !verify(reply.Public, reply.Signature, receipt(proof, reply.ID)) {
		return i, errPin
	}
	if res.TLS != nil && b64.EncodeToString(res.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)) != reply.Public {
		return i, errPin
	}
	i = Identity{reply.ID, p.Server, reply.Public, p.Mode, key, randomSecret(), p.Name}
	tmp, err := os.CreateTemp(dir, ".pair-")
	if err != nil {
		return Identity{}, err
	}
	defer os.Remove(tmp.Name())
	if err = errors.Join(json.NewEncoder(tmp).Encode(i), tmp.Sync(), tmp.Close()); err == nil {
		err = os.Link(tmp.Name(), path)
	}
	return i, err
}
