// Package bridge serves the private Agent Bridge protocol on dedicated listeners.
package bridge

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

const WireHeader = "X-Terrace-Bridge-Wire-Version"
const version = model.BridgeWireVersion

var b64 = base64.StdEncoding

type Hooks interface {
	BridgeUpdated(string)
	BridgeFrame(*Session, Frame) error
	BridgeDisconnected(*Session)
	BridgeJob(*Session, string) *Job
}
type Server struct {
	db               *db.Database
	hooks            Hooks
	key              ed25519.PrivateKey
	certPEM, address string
	http             *http.Server
	listeners        []net.Listener
	mu               sync.Mutex
	connects         sync.WaitGroup
	closed           bool
	sessions         map[string]*Session
	window           time.Time
	attempts         int
}

func validAddress(addr string) bool {
	a, err := netip.ParseAddrPort(addr)
	if err != nil {
		return false
	}
	ip := a.Addr().Unmap()
	return ip.IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
}

func New(d *db.Database, h Hooks, root, listen, socket string) (*Server, error) {
	if listen == "" && socket == "" {
		return nil, nil
	}
	if listen != "" && !validAddress(listen) {
		return nil, errors.New("bridge requires a loopback or tailnet address")
	}
	dir := filepath.Join(root, "bridge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "server.ed25519")
	seed, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		seed = make([]byte, ed25519.SeedSize)
		rand.Read(seed)
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, e
		}
		_, err = f.Write(seed)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid bridge server key")
	}
	if err = os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	s := &Server{db: d, hooks: h, key: ed25519.NewKeyFromSeed(seed), sessions: make(map[string]*Session)}
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: time.Minute}
	if socket != "" {
		if err = mcp.PrepareUnixSocket(socket, 0700); err != nil {
			return nil, err
		}
		l, e := net.Listen("unix", socket)
		if e != nil {
			return nil, e
		}
		if err = os.Chmod(socket, 0600); err != nil {
			l.Close()
			return nil, err
		}
		s.address = "unix://" + socket
		s.listeners = append(s.listeners, l)
	}
	if listen != "" {
		if err = s.tcp(listen); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}
func (s *Server) tcp(addr string) error {
	host, _, _ := net.SplitHostPort(addr)
	// Deterministic Ed25519 certificate for a stable pin across restarts.
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.ParseIP(host)}, NotBefore: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2125, 1, 1, 0, 0, 0, 0, time.UTC), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, s.key.Public(), s.key)
	if err != nil {
		return err
	}
	s.certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	l, err := tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: s.key}}})
	if err != nil {
		return err
	}
	s.address = "https://" + l.Addr().String()
	s.listeners = append(s.listeners, l)
	return nil
}

func (s *Server) Start(failed chan<- error) {
	for _, l := range s.listeners {
		go func() {
			if err := s.http.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}
}
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for _, c := range s.sessions {
		c.cancel()
	}
	s.mu.Unlock()
	s.http.Close()
	for _, l := range s.listeners {
		l.Close()
	}
	// net/http stops tracking upgraded sockets. Their disconnect hooks still
	// need the store, which the caller may close as soon as we return.
	s.connects.Wait()
}
func (s *Server) Session(id string) *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.sessions[id]
	if c == nil || !c.ready || c.ctx.Err() != nil || time.Since(c.pong) >= Lease {
		return nil
	}
	return c
}
func (s *Server) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.RevokeBridge(id); err != nil {
		return err
	}
	if c := s.sessions[id]; c != nil {
		// Fence bulk requests immediately. Send a terminal close without
		// holding the scheduler lock while waiting for the peer.
		c.ready = false
		go func() { defer c.cancel(); c.conn.Close(1008, "bridge revoked") }()
	}
	return nil
}

func randomSecret() string {
	var v [32]byte
	rand.Read(v[:])
	return base64.RawURLEncoding.EncodeToString(v[:])
}
func hashCode(code string) string   { return fmt.Sprintf("%x", sha256.Sum256([]byte(code))) }
func (s *Server) publicKey() string { return b64.EncodeToString(s.key.Public().(ed25519.PublicKey)) }

type Ticket struct {
	Address     string `json:"address"`
	ServerPub   string `json:"server_pub_b64"`
	ServerCert  string `json:"server_cert_pem,omitempty"`
	Code        string `json:"code"`
	WireVersion int    `json:"wire_version"`
	Mode        string `json:"mode"`
}

func (s *Server) Pairing(p model.BridgePairing) (string, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len(p.Name) > 128 || p.AllowedMode != "runner" && p.AllowedMode != "agent" || p.Policy.MaxTurns < 0 {
		return "", errors.New("invalid bridge pairing")
	}
	code := randomSecret()
	if err := s.db.CreateBridgePairing(hashCode(code), p); err != nil {
		return "", err
	}
	data, err := json.Marshal(Ticket{s.address, s.publicKey(), s.certPEM, code, version, p.AllowedMode})
	return base64.RawURLEncoding.EncodeToString(data), err
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if raw := r.Header.Get(WireHeader); raw != strconv.Itoa(version) || len(r.Header.Values(WireHeader)) != 1 {
		n, _ := strconv.Atoi(raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(426)
		json.NewEncoder(w).Encode(map[string]any{"error": "wire_version_mismatch", "detail": "Incompatible bridge wire version. Upgrade client or server.", "server_wire_version": version, "min_wire_version": version, "max_wire_version": version, "client_wire_version": n})
		return
	}
	switch {
	case r.Method == "POST" && r.URL.Path == "/bridge/v1/pair":
		s.pair(w, r)
	case r.Method == "GET" && r.URL.Path == "/bridge/v1/connect":
		s.connect(w, r)
	case strings.HasPrefix(r.URL.Path, "/bridge/v1/turns/"):
		s.bulk(w, r)
	default:
		http.NotFound(w, r)
	}
}

func verify(pub, sig, message string) bool {
	k, e := b64.DecodeString(pub)
	signature, err := b64.DecodeString(sig)
	return e == nil && err == nil && len(k) == ed25519.PublicKeySize && b64.EncodeToString(k) == pub && ed25519.Verify(k, []byte(message), signature)
}
func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if time.Since(s.window) > time.Minute {
		s.window = time.Now()
		s.attempts = 0
	}
	s.attempts++
	limited := s.attempts > 30
	s.mu.Unlock()
	if limited {
		w.WriteHeader(429)
		return
	}
	var p struct {
		Wire  int    `json:"wire_version"`
		Code  string `json:"code"`
		Key   string `json:"public_key_b64"`
		Mode  string `json:"mode"`
		Proof string `json:"proof_sig"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&p) != nil || p.Wire != version {
		w.WriteHeader(400)
		return
	}
	hash := hashCode(p.Code)
	proof := fmt.Sprintf("terrace-bridge-pair-v1\n%d\n%s\n%s\n%s", version, hash, p.Key, p.Mode)
	if !verify(p.Key, p.Proof, proof) {
		w.WriteHeader(403)
		return
	}
	id, err := s.db.RedeemBridgePairing(hash, p.Mode, p.Key)
	if err != nil {
		w.WriteHeader(403)
		return
	}
	s.hooks.BridgeUpdated(id)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"server_sig": b64.EncodeToString(ed25519.Sign(s.key, []byte(receipt(proof, id)))), "bridge_id": id, "server_pub_b64": s.publicKey(), "wire_version": version})
}
