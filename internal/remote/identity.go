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
	"fmt"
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

// Runners report their build and installed agent CLIs on every request so the
// master can show mismatches before a turn fails.
const (
	buildHeader   = "Terrace-Runner-Build"
	driversHeader = "Terrace-Runner-Drivers"
)

// hello answers pairing and connection checks.
type hello struct {
	Name  string `json:"name"`
	Build string `json:"build"`
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func parseDrivers(header string) []string {
	var out []string
	for _, name := range strings.Split(header, ",") {
		if name == "claude" || name == "codex" {
			out = append(out, name)
		}
	}
	return out
}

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

const pairingTime = 10 * time.Minute

// Pairing issues a single-use code. Only its hash is stored.
func (m *Master) Pairing(name string) (string, time.Time, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", time.Time{}, errors.New("invalid runner name")
	}
	t := ticket{m.address, rand.Text(), m.cert}
	expires := time.Now().Add(pairingTime)
	if err := m.db.AddPairing(hash([]byte(t.Code)), name, expires); err != nil {
		return "", time.Time{}, err
	}
	data, err := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(data), expires, err
}

type client struct {
	dir, url, address string
	http              *http.Client
	// build and drivers are reported to the master on every request.
	build, drivers string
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
	return &client{dir: dir, url: "https://" + t.Address + prefix, address: t.Address, http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// statusError is a response from a reachable master that refused the request.
type statusError struct{ code int }

func (e *statusError) Error() string { return "runner request refused: " + http.StatusText(e.code) }

func refused(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.code == http.StatusForbidden
}

// explain turns a failed request into the next step for the person at the runner.
func explain(err error, address string, pairing bool) error {
	var status *statusError
	var verify *tls.CertificateVerificationError
	host, port, _ := net.SplitHostPort(address)
	switch {
	case refused(err) && pairing:
		return errors.New("the server did not accept this pairing code. Codes are single-use and expire after 10 minutes. Run terrace runner --pair again before creating a new code in Terrace (Runner, then Add a machine)")
	case refused(err):
		return errors.New("the server no longer accepts this runner identity, usually because it was revoked. Stop any runner login service and recover local work. Pair again with a new code and a new --data-dir. Use that directory for Codex login and startup too")
	case errors.As(err, &status):
		return fmt.Errorf("the server at %s answered: %s", address, http.StatusText(status.code))
	case errors.As(err, &verify):
		return errors.New("the server certificate does not match the one in the pairing code. The server's runner identity changed; pair again with a new code")
	case errors.Is(err, context.Canceled):
		return err
	}
	return fmt.Errorf("cannot reach the Terrace server at %s (%v). Check that this machine is connected to the same private network (for example: tailscale ping %s), that the network policy lets it reach port %s, and that the server runs with TERRACE_RUNNER_LISTEN set", address, err, host, port)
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
	if c.build != "" {
		req.Header.Set(buildHeader, c.build)
	}
	if c.drivers != "" {
		req.Header.Set(driversHeader, c.drivers)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return &statusError{resp.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 20<<20)).Decode(out)
	}
	return nil
}

// Pairing is what a successful Pair or Check learned from the master.
type Pairing struct {
	Address, Name, Build string
}

func Pair(ctx context.Context, dir, code, build string) (Pairing, error) {
	var t ticket
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(code))
	if err != nil || json.Unmarshal(data, &t) != nil || t.Code == "" {
		return Pairing{}, errors.New("this is not a Terrace pairing code. Copy the whole code again from Terrace")
	}
	if paired, err := os.ReadFile(filepath.Join(dir, "master.json")); err == nil {
		var old ticket
		_ = json.Unmarshal(paired, &old)
		return Pairing{}, fmt.Errorf("%s is already paired with %s. Start it with: terrace runner. To pair another identity, pass a separate --data-dir", dir, old.Address)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Pairing{}, err
	}
	c, err := connect(dir, t)
	if err != nil {
		return Pairing{}, err
	}
	defer c.http.CloseIdleConnections()
	c.build = build
	var h hello
	if err := c.post(ctx, "pair", t.Code, &h); err != nil {
		return Pairing{}, explain(err, t.Address, true)
	}
	t.Code = ""
	data, err = json.Marshal(t)
	if err != nil {
		return Pairing{}, err
	}
	if err = privateFile(filepath.Join(dir, "master.pem"), t.ServerCert); err != nil {
		return Pairing{}, err
	}
	return Pairing{t.Address, h.Name, h.Build}, privateFile(filepath.Join(dir, "master.json"), data)
}
