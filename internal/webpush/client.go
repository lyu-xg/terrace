package webpush

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Urgency values from RFC 8030 §5.3.
const (
	UrgencyHigh   = "high"
	UrgencyNormal = "normal"
	UrgencyLow    = "low"
)

var (
	ErrEndpointNotAllowed = errors.New("push endpoint is not a known push service")
	// ErrGone means the push service no longer knows the subscription
	// (404 or 410); the caller should delete it.
	ErrGone = errors.New("push subscription is gone")
)

// pushServiceSuffixes are the push services browsers use today. Only HTTPS
// endpoints on these hosts are contacted, so a forged subscription cannot make
// the server request an arbitrary URL.
var pushServiceSuffixes = []string{
	".push.apple.com",            // Safari and iOS/iPadOS Home Screen web apps
	".push.services.mozilla.com", // Firefox
	".notify.windows.com",        // Edge on Windows (WNS)
}

// pushServiceHosts are exact hosts: Chrome and other Chromium browsers use FCM.
var pushServiceHosts = []string{"fcm.googleapis.com", "android.googleapis.com"}

// Message is one push request.
type Message struct {
	Payload []byte
	TTL     time.Duration
	Urgency string
	// Topic lets the push service replace an undelivered message with the same
	// topic. It is hashed before sending, so it never reveals its text.
	Topic string
}

// Error carries a push service's rejection.
type Error struct {
	Status     int
	Reason     string
	RetryAfter time.Duration
}

// TransportError is a request that got no response. It never carries the
// endpoint URL, whose path is the subscription's secret.
type TransportError struct{ timeout bool }

func (e *TransportError) Error() string {
	if e.timeout {
		return "push service timed out"
	}
	return "push service unreachable"
}

func (e *TransportError) Timeout() bool { return e.timeout }

func (e *Error) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("push service returned %d: %s", e.Status, e.Reason)
	}
	return fmt.Sprintf("push service returned %d", e.Status)
}

// Client posts encrypted messages to push services.
type Client struct {
	VAPID *VAPID
	HTTP  *http.Client
	// ExtraHosts lists additional "host:port" endpoints that are allowed,
	// including plain HTTP on loopback. Tests use it for a fake push service;
	// production leaves it empty.
	ExtraHosts []string
	Now        func() time.Time
}

// NewClient returns a client that does not follow redirects.
func NewClient(vapid *VAPID) *Client {
	return &Client{
		VAPID: vapid,
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Allowed reports whether endpoint is a push service this client contacts.
func (c *Client) Allowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Opaque != "" || u.Host == "" || u.Fragment != "" || len(endpoint) > 2048 {
		return false
	}
	if slices.Contains(c.ExtraHosts, u.Host) {
		host := u.Hostname()
		ip := net.ParseIP(host)
		return u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback()))
	}
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if !dnsName(host) {
		return false
	}
	if slices.Contains(pushServiceHosts, host) {
		return true
	}
	for _, suffix := range pushServiceSuffixes {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

// dnsName reports whether host is a plain DNS name, so the suffix checks
// cannot be met by an IP literal, an IPv6 zone or other host syntax.
func dnsName(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.' {
			return false
		}
	}
	return true
}

// TopicHeader hashes a topic into the 32-character URL-safe value RFC 8030
// allows.
func TopicHeader(topic string) string {
	sum := sha256.Sum256([]byte(topic))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:32]
}

// Send encrypts and posts one message. It returns ErrGone when the
// subscription should be deleted and *Error for other rejections.
func (c *Client) Send(ctx context.Context, endpoint string, keys Keys, msg Message) error {
	if !c.Allowed(endpoint) {
		return ErrEndpointNotAllowed
	}
	body, err := Encrypt(keys, msg.Payload)
	if err != nil {
		return err
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	auth, err := c.VAPID.Authorization(endpoint, now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return ErrEndpointNotAllowed
	}
	ttl := int(msg.TTL / time.Second)
	if ttl < 0 {
		ttl = 0
	}
	req.Header.Set("TTL", strconv.Itoa(ttl))
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", auth)
	if msg.Urgency != "" {
		req.Header.Set("Urgency", msg.Urgency)
	}
	if msg.Topic != "" {
		req.Header.Set("Topic", TopicHeader(msg.Topic))
	}
	client := c.HTTP
	if client == nil {
		client = NewClient(c.VAPID).HTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		var timeout interface{ Timeout() bool }
		return &TransportError{timeout: errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()}
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	}
	return &Error{Status: resp.StatusCode, Reason: reasonCode(reply), RetryAfter: retryAfter(resp.Header.Get("Retry-After"), now())}
}

// maxRetryAfter bounds how long a push service can defer a retry.
const maxRetryAfter = time.Hour

// retryAfter reads a Retry-After header in seconds or as an HTTP date.
func retryAfter(value string, now time.Time) time.Duration {
	var wait time.Duration
	if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	}
	return min(max(wait, 0), maxRetryAfter)
}

var reasonPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _.-]{0,63}$`)

// reasonCode keeps only a short machine-readable reason, such as Apple's
// {"reason":"BadJwtToken"}. Free text is dropped: an error page can echo the
// request path, which is the device's secret address.
func reasonCode(body []byte) string {
	var parsed struct {
		Reason any `json:"reason"`
		Error  any `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	for _, value := range []any{parsed.Reason, parsed.Error} {
		if text, ok := value.(string); ok && reasonPattern.MatchString(text) {
			return text
		}
	}
	return ""
}
