package federation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	maxResponseBytes = 16 << 10
	dialTimeout      = 5 * time.Second
)

var (
	metadataIP    = netip.MustParseAddr("fd00:ec2::254")
	sharedNetwork = netip.MustParsePrefix("100.64.0.0/10")
	nat64         = netip.MustParsePrefix("64:ff9b::/96")
	alwaysBlocked = []netip.Prefix{
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("100.100.100.200/32"),
	}
	errRedirect         = errors.New("federation redirects forbidden")
	errBlocked          = errors.New("blocked federation endpoint")
	errResponseTooLarge = errors.New("federation response exceeds 16 KiB")
)

// ControlContext receives the actual numeric address for each connection
// attempt after DNS resolution. No second resolution or proxy can bypass it.
func endpointGuard(allowPrivate bool) func(context.Context, string, string, syscall.RawConn) error {
	return func(_ context.Context, _, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || ap.Addr().Zone() != "" {
			return errBlocked
		}
		ip := ap.Addr().Unmap()
		if nat64.Contains(ip) {
			b := ip.As16()
			ip = netip.AddrFrom4([4]byte(b[12:]))
		}
		for _, prefix := range alwaysBlocked {
			if prefix.Contains(ip) {
				return errBlocked
			}
		}
		if ip == metadataIP || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() ||
			(ip.Is4() && ip.As4()[0] == 0) || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
			return errBlocked
		}
		if !allowPrivate && (ip.IsPrivate() || ip.IsLoopback() || sharedNetwork.Contains(ip)) {
			return errBlocked
		}
		return nil
	}
}

// Client binds an endpoint, address policy and pinned key together. It never
// takes headers or cookies from an incoming request.
type Client struct {
	http     *http.Client
	identity *Identity
	endpoint string
	target   string
	pub      ed25519.PublicKey
}

func NewClient(identity *Identity, peer model.FederationPeer) (*Client, error) {
	return NewClientWithRoots(identity, peer, nil)
}

// NewClientWithRoots keeps endpoint checks and signature verification intact
// when a private CA is used for HTTPS.
func NewClientWithRoots(identity *Identity, peer model.FederationPeer, roots *x509.CertPool) (*Client, error) {
	endpoint, err := NormalizeEndpointURL(peer.EndpointURL)
	if err != nil {
		return nil, err
	}
	pub, err := ParsePublicKey(peer.PublicKeyB64)
	if err != nil || InstanceID(pub) != peer.InstanceID || identity == nil {
		return nil, ErrAuthentication
	}
	dialer := &net.Dialer{Timeout: dialTimeout, ControlContext: endpointGuard(peer.AllowPrivateEndpoint)}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirect
		},
		Transport: &http.Transport{
			DialContext: dialer.DialContext, TLSHandshakeTimeout: dialTimeout,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: maxResponseBytes,
			DisableCompression: true,
		},
	}
	return &Client{client, identity, endpoint, peer.InstanceID, pub}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// Keep only the status and a recognized pause signal from an unsigned
// error response. Never return remote error text to the caller or logs.
type deliveryError struct {
	status     int
	linkPaused bool
}

func (e *deliveryError) Error() string { return fmt.Sprintf("federation HTTP status %d", e.status) }

func RetryableDelivery(err error) bool {
	var response *deliveryError
	if errors.As(err, &response) {
		return response.linkPaused || response.status == http.StatusTooManyRequests || response.status >= 500 && response.status < 600
	}
	if errors.Is(err, errRedirect) || errors.Is(err, errBlocked) {
		return false
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// PostSignedJSON sends the exact approved bytes. Only a signed 2xx response
// counts as delivery. Error responses expose status but never untrusted text.
func (c *Client) PostSignedJSON(ctx context.Context, path string, body []byte) (int, []byte, error) {
	if !validPath(path) || len(body) > MaxEnvelopeBytes {
		return 0, nil, ErrAuthentication
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.identity.SignRequest(req, path, c.target, body, time.Now()); err != nil {
		return 0, nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status < 200 || status >= 300 {
		failure := &deliveryError{status: status}
		if status == http.StatusForbidden {
			var payload struct {
				Detail string `json:"detail"`
			}
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
			failure.linkPaused = readErr == nil && len(data) <= maxResponseBytes && json.Unmarshal(data, &payload) == nil && payload.Detail == "link_paused"
		}
		return status, nil, failure
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return status, nil, err
	}
	if len(data) > maxResponseBytes {
		return status, nil, errResponseTooLarge
	}
	if err := VerifyAck(c.pub, status, req.Header.Get(HeaderNonce), data, single(resp.Header, HeaderAck)); err != nil {
		return status, nil, err
	}
	return status, data, nil
}
