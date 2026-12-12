// Package remote implements the private HTTPS worker protocol. It never mounts the web API.
package remote

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const prefix = "/runner/v1/"
const leaseTime = 45 * time.Second

func hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func privateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// Pin a self-signed leaf from the SSO join ticket. TLS proves possession of
// each private key, even on the first request that consumes the single-use code.
func identity(dir string, ip net.IP) (tls.Certificate, []byte, error) {
	path := filepath.Join(dir, "identity.pem")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		now := time.Now()
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "Terrace runner"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(3, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		if ip != nil {
			tmpl.IPAddresses = []net.IP{ip}
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		raw, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		data = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})...)
		if err = privateFile(path, data); err != nil {
			return tls.Certificate{}, nil, err
		}
	} else if err != nil {
		return tls.Certificate{}, nil, err
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return tls.Certificate{}, nil, errors.New("identity.pem must be a private 0600 file")
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	if ip != nil && cert.Leaf.VerifyHostname(ip.String()) != nil {
		return tls.Certificate{}, nil, errors.New("runner listener address changed, rotate identity and re-pair")
	}
	return cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), nil
}

func validAddress(addr string) bool {
	ap, err := netip.ParseAddrPort(addr)
	return err == nil && ap.Port() != 0 && (ap.Addr().IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(ap.Addr()) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ap.Addr()))
}

type ticket struct {
	Address, Code string
	ServerCert    []byte
}

func (m *Master) Pairing(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", errors.New("invalid runner name")
	}
	t := ticket{m.address, rand.Text(), m.cert}
	if err := m.db.AddPairing(hash([]byte(t.Code)), name, time.Now().Add(10*time.Minute)); err != nil {
		return "", err
	}
	data, err := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(data), err
}

type client struct {
	dir, url string
	http     *http.Client
}

func connect(dir string, t ticket) (*client, error) {
	roots := x509.NewCertPool()
	if !validAddress(t.Address) || !roots.AppendCertsFromPEM(t.ServerCert) {
		return nil, errors.New("invalid runner ticket")
	}
	cert, _, err := identity(dir, nil)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}}, ResponseHeaderTimeout: 30 * time.Second}
	return &client{dir, "https://" + t.Address + prefix, &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *client) post(ctx context.Context, path string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.url+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("runner request refused: " + resp.Status)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 20<<20)).Decode(out)
	}
	return nil
}

func Pair(ctx context.Context, dir, code string) error {
	var t ticket
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(code))
	if err != nil || json.Unmarshal(data, &t) != nil || t.Code == "" {
		return errors.New("invalid pairing code")
	}
	if _, err := os.Stat(filepath.Join(dir, "master.json")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("already paired")
	}
	c, err := connect(dir, t)
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
	if err := c.post(ctx, "pair", t.Code, nil); err != nil {
		return err
	}
	t.Code = ""
	data, err = json.Marshal(t)
	if err != nil {
		return err
	}
	if err = privateFile(filepath.Join(dir, "master.pem"), t.ServerCert); err != nil {
		return err
	}
	return privateFile(filepath.Join(dir, "master.json"), data)
}
