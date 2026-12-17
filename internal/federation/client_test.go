package federation

import (
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestEndpointGuard(t *testing.T) {
	for _, allow := range []bool{false, true} {
		guard := endpointGuard(allow)
		for _, addr := range []string{"169.254.169.254:443", "[fe80::1]:443", "[fd00:ec2::254]:443", "[::ffff:169.254.169.254]:443",
			"[64:ff9b::a9fe:a9fe]:443", "[64:ff9b:1::1]:443", "[fec0::1]:443",
			"240.0.0.1:443", "100.100.100.200:443", "224.0.0.1:443", "[ff02::1]:443", "[::]:443", "0.0.0.0:443", "host.example:443"} {
			if guard(t.Context(), "tcp", addr, nil) == nil {
				t.Errorf("accepted %s (private %t)", addr, allow)
			}
		}
		for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443", "192.168.1.1:443", "10.0.0.1:443",
			"172.16.0.1:443", "[fd12::1]:443", "100.64.0.1:443"} {
			if (guard(t.Context(), "tcp", addr, nil) == nil) != allow {
				t.Errorf("wrong private policy for %s", addr)
			}
		}
		if err := guard(t.Context(), "tcp", "192.0.2.1:443", nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostSignedJSON(t *testing.T) {
	a, b := identity(t), identity(t)
	server := httptest.NewTLSServer(http.StripPrefix("/bob", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		auth, err := VerifyRequest(r, b.InstanceID(), a.PublicKey(), body, time.Now())
		if err != nil {
			t.Error(err)
			w.WriteHeader(401)
			return
		}
		switch string(body) {
		case `"redirect"`:
			http.Redirect(w, r, "/bob"+messagesPath, http.StatusTemporaryRedirect)
			return
		case `"unsigned"`:
			return
		case `"too large"`:
			body = make([]byte, maxResponseBytes+1)
		case `"limit"`:
			body = make([]byte, maxResponseBytes)
		case `"proxy"`:
			w.Header().Set(HeaderAck, a.SignAck(200, auth.Nonce, body))
			w.Write(body)
			return
		case `"paused"`:
			http.Error(w, `{"detail":"link_paused"}`, 403)
			return
		case `"forbidden"`:
			http.Error(w, `{"detail":"link_inactive"}`, 403)
			return
		case `"busy"`:
			http.Error(w, "private error text", 429)
			return
		}
		w.Header().Set(HeaderAck, b.SignAck(200, auth.Nonce, body))
		w.Write(body)
	})))
	defer server.Close()
	peer := model.FederationPeer{InstanceID: b.InstanceID(), PublicKeyB64: b.PublicKeyBase64(), EndpointURL: server.URL + "/bob/"}
	makeClient := func() *Client {
		t.Helper()
		c, err := NewClient(a, peer)
		if err != nil {
			t.Fatal(err)
		}
		tr := c.http.Transport.(*http.Transport)
		tr.TLSClientConfig.RootCAs = x509.NewCertPool()
		tr.TLSClientConfig.RootCAs.AddCert(server.Certificate())
		if tr.Proxy != nil || tr.TLSHandshakeTimeout != 5*time.Second || c.http.Timeout != 15*time.Second {
			t.Fatal("incorrect transport settings")
		}
		t.Cleanup(c.http.CloseIdleConnections)
		return c
	}
	if _, _, err := makeClient().PostSignedJSON(t.Context(), messagesPath, []byte("{}")); !errors.Is(err, errBlocked) {
		t.Fatalf("expected dial-time denial, got %v", err)
	}
	peer.AllowPrivateEndpoint = true
	client := makeClient()
	for _, test := range []struct {
		body         string
		status, size int
		wantErr      error
	}{
		{`{}`, 200, 2, nil}, {`"limit"`, 200, maxResponseBytes, nil}, {`"too large"`, 200, 0, errResponseTooLarge},
		{`"unsigned"`, 200, 0, ErrAuthentication}, {`"proxy"`, 200, 0, ErrAuthentication},
	} {
		status, resp, err := client.PostSignedJSON(t.Context(), messagesPath, []byte(test.body))
		if status != test.status || len(resp) != test.size || !errors.Is(err, test.wantErr) {
			t.Errorf("%s: status %d, size %d, err %v", test.body, status, len(resp), err)
		}
	}
	if _, _, err := client.PostSignedJSON(t.Context(), messagesPath, []byte(`"redirect"`)); err == nil || !strings.Contains(err.Error(), "redirects forbidden") {
		t.Fatalf("unexpected redirect result: %v", err)
	}
	if status, resp, err := client.PostSignedJSON(t.Context(), messagesPath, []byte(`"busy"`)); err == nil || status != 429 || resp != nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsafe error response")
	}
	for _, body := range []string{`"paused"`, `"forbidden"`, `"busy"`, `"unsigned"`} {
		_, _, err := client.PostSignedJSON(t.Context(), messagesPath, []byte(body))
		want := body == `"paused"` || body == `"busy"`
		if err == nil || RetryableDelivery(err) != want || strings.Contains(err.Error(), "link_") {
			t.Fatalf("retry policy for %s: %v", body, err)
		}
	}
	if _, _, err := client.PostSignedJSON(t.Context(), messagesPath, make([]byte, MaxEnvelopeBytes+1)); err == nil {
		t.Fatal("oversized envelope")
	}
	peer.EndpointURL = strings.Replace(server.URL, "https:", "http:", 1)
	if _, err := NewClient(a, peer); err == nil {
		t.Fatal("private option allowed plaintext")
	}
	peer.EndpointURL = server.URL
	peer.InstanceID = a.InstanceID()
	if _, err := NewClient(a, peer); err == nil {
		t.Fatal("key and target mismatch")
	}
}

// Only tests can use plaintext, and only with an explicit private-endpoint
// grant on a local httptest listener. The normal dial guard still runs.
func loopbackHTTPClient(t *testing.T, server *httptest.Server, sender *Identity, peer model.FederationPeer) *Client {
	t.Helper()
	addr, ok := server.Listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() || !peer.AllowPrivateEndpoint {
		t.Fatal("local test listener and private endpoint opt-in required")
	}
	peer.EndpointURL = "https://" + addr.String()
	c, err := NewClient(sender, peer)
	if err != nil {
		t.Fatal(err)
	}
	c.endpoint = "http://" + addr.String()
	t.Cleanup(c.http.CloseIdleConnections)
	return c
}

func TestExplicitLoopbackHTTP(t *testing.T) {
	a, b := identity(t), identity(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderAck, b.SignAck(http.StatusNoContent, r.Header.Get(HeaderNonce), nil))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	c := loopbackHTTPClient(t, server, a, model.FederationPeer{InstanceID: b.InstanceID(), PublicKeyB64: b.PublicKeyBase64(), AllowPrivateEndpoint: true})
	if code, _, err := c.PostSignedJSON(t.Context(), "/api/federation/v1/ping", []byte("{}")); err != nil || code != http.StatusNoContent {
		t.Fatalf("loopback test client: %d %v", code, err)
	}
}

func TestFederationDeliveryRetryPolicy(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 409, 413, 429, 500, 502, 503} {
		if RetryableDelivery(&deliveryError{status: status}) != (status == 429 || status >= 500) {
			t.Errorf("incorrect retry for %d", status)
		}
	}
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, &net.OpError{Err: io.EOF}} {
		if !RetryableDelivery(err) {
			t.Errorf("missing retry for %v", err)
		}
	}
}
