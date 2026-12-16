package server

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

const adminPrefix = "/api/federation/admin/"

type fedNode struct {
	*fixture
	fed    *Federation
	prefix string
	front  *httptest.Server
	badAck atomic.Bool
}

func fedSetup(t *testing.T, name, endpoint string) *fedNode {
	t.Helper()
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
		cfg.FederationEnabled = true
		cfg.FederationPublicURL = endpoint
		cfg.FederationDisplayName = name
		cfg.FederationAllowPrivateEndpoints = name == "Alice"
	}, "")
	u, err := url.Parse(f.s.federation.publicURL)
	must(t, err)
	return &fedNode{fixture: f, fed: f.s.federation, prefix: u.Path}
}

// Only translate the synthetic DNS authority and install the test CA. The
// actual HTTPS client, dial guard, signatures, callback and ack checks run.
func fedProxy(t *testing.T, nodes ...*fedNode) {
	t.Helper()
	mux := http.NewServeMux()
	for _, node := range nodes {
		target, err := url.Parse(node.web.URL)
		must(t, err)
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = func(res *http.Response) error {
			if node.badAck.Load() {
				res.Header.Del(federation.HeaderAck)
			}
			return nil
		}
		mux.Handle(node.prefix+"/", http.StripPrefix(node.prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del("X-Sso-User")
			r.Header.Del("X-Sso-Sub")
			if !strings.HasPrefix(r.URL.Path, federationPrefix) && r.Header.Get("Cookie") == "session=owner" {
				r.Header.Set("X-Sso-User", "Owner")
				r.Header.Set("X-Sso-Sub", "owner")
			}
			r.Header.Del("Cookie")
			proxy.ServeHTTP(w, r)
		})))
	}
	front := httptest.NewTLSServer(mux)
	t.Cleanup(front.Close)
	roots := x509.NewCertPool()
	roots.AddCert(front.Certificate())
	for _, n := range nodes {
		n.front = front
		n.fed.newClient = func(id *federation.Identity, p model.FederationPeer) (*federation.Client, error) {
			u, err := url.Parse(p.EndpointURL)
			if err != nil {
				return nil, err
			}
			if u.Scheme != "https" || u.Host != "host.example" && u.Host != "alice.example" && u.Host != "bob.example" && u.Host != "carol.example" {
				return nil, errors.New("unexpected endpoint")
			}
			p.EndpointURL = front.URL + u.Path
			return federation.NewClientWithRoots(id, p, roots)
		}
	}
}

func (n *fedNode) call(method, path string, body []byte, headers http.Header, status int) ([]byte, http.Header) {
	n.t.Helper()
	r, err := http.NewRequestWithContext(n.t.Context(), method, n.front.URL+n.prefix+path, bytes.NewReader(body))
	must(n.t, err)
	r.Header = headers.Clone()
	res, err := n.front.Client().Do(r)
	must(n.t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	must(n.t, err)
	if res.StatusCode != status {
		n.t.Fatalf("%s %s returned %d, want %d", method, path, res.StatusCode, status)
	}
	if status == 200 && strings.HasPrefix(path, federationPrefix) {
		eq(n.t, res.Header.Get("X-Content-Type-Options"), "nosniff")
		must(n.t, federation.VerifyAck(n.fed.identity.PublicKey(), status, headers.Get(federation.HeaderNonce), raw, res.Header.Get(federation.HeaderAck)))
	}
	return raw, res.Header
}

func (n *fedNode) admin(method, path string, v any, status int) []byte {
	n.t.Helper()
	var raw []byte
	if v != nil {
		raw = marshalFed(n.t, v)
	}
	data, h := n.call(method, adminPrefix+path, raw, http.Header{"Cookie": {"session=owner"}}, status)
	eq(n.t, h.Get("Cache-Control"), "no-store")
	return data
}

func marshalFed(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	return raw
}

func (n *fedNode) signed(sender *fedNode, path string, body []byte, at time.Time) http.Header {
	n.t.Helper()
	r := httptest.NewRequest("POST", federationPrefix+path, nil)
	must(n.t, sender.fed.identity.SignRequest(r, r.URL.Path, n.fed.identity.InstanceID(), body, at))
	return r.Header
}

func (n *fedNode) receive(sender *fedNode, path string, body []byte, status int) []byte {
	n.t.Helper()
	data, _ := n.call("POST", federationPrefix+path, body, n.signed(sender, path, body, time.Now()), status)
	return data
}

func fedPair(t *testing.T, a, b *fedNode) (*model.FederationPeer, *model.FederationPeer) {
	t.Helper()
	raw := a.admin("POST", "invites", response{"slug_hint": "bob"}, 200)
	inv := decodeResponse[struct {
		Invite string `json:"invite"`
	}](t, raw)
	if !strings.HasPrefix(inv.Invite, "terrace-pair-v1:") {
		t.Fatal("missing invite")
	}
	list := a.admin("GET", "invites", nil, 200)
	if bytes.Contains(list, []byte("secret")) || bytes.Contains(list, []byte(inv.Invite)) {
		t.Fatal("invite material in list")
	}
	b.admin("POST", "peers/accept", response{"invite": inv.Invite, "slug": "alice", "accent_color": "#123abc", "allow_private_endpoint": true}, 200)
	pa, err := a.store.GetFederationPeerBySlug("bob")
	must(t, err)
	pb, err := b.store.GetFederationPeerBySlug("alice")
	must(t, err)
	eq(t, pa.State, "active")
	eq(t, pb.State, "active")
	eq(t, pb.AccentColor, "#123abc")
	eq(t, pb.AllowPrivateEndpoint, true)
	eq(t, pa.AllowPrivateEndpoint, false)
	eq(t, pa.InstanceID, b.fed.identity.InstanceID())
	eq(t, pb.InstanceID, a.fed.identity.InstanceID())
	eq(t, pa.CreatedBySubject, "owner")
	eq(t, pb.CreatedBySubject, "owner")
	eq(t, len(decodeResponse[struct {
		Invites []model.FederationInvite `json:"invites"`
	}](t, a.admin("GET", "invites", nil, 200)).Invites), 0)
	eq(t, len(decodeResponse[struct {
		Links []model.FederationLink `json:"links"`
	}](t, b.admin("GET", "links", nil, 200)).Links), 0)
	return pa, pb
}

func TestFederationLifecycle(t *testing.T) {
	a := fedSetup(t, "Alice", "https://host.example/alice/")
	b := fedSetup(t, "Bob", "https://host.example/bob/")
	fedProxy(t, a, b)
	meta, _ := a.call("GET", "/api/meta", nil, http.Header{"Cookie": {"session=owner"}}, 200)
	eq(t, decodeResponse[response](t, meta)["federation_admin"], any(true))
	status := decodeResponse[response](t, a.admin("GET", "status", nil, 200))
	eq(t, status["public_url"], any("https://host.example/alice"))
	eq(t, status["public_key_fingerprint"], any(federation.Fingerprint(a.fed.identity.PublicKey())))
	invite := decodeResponse[response](t, a.admin("POST", "invites", nil, 200))
	a.admin("DELETE", "invites/"+invite["id"].(string), nil, 200)
	b.admin("POST", "peers/accept", response{"invite": invite["invite"], "slug": "alice", "allow_private_endpoint": true}, 502)
	aPeer, bPeer := fedPair(t, a, b)
	ap, bp := "peers/"+aPeer.ID, "peers/"+bPeer.ID
	a.admin("PATCH", ap, response{"accent_color": "#xyz"}, 400)
	a.admin("PATCH", ap, response{"display_name": "Bob", "accent_color": "orchid", "rate_limit_per_hour": 23}, 200)
	a.admin("POST", ap+"/ping", nil, 200)
	p, err := a.store.GetFederationPeer(aPeer.ID)
	must(t, err)
	if p.LastSeenAt == "" || p.LastPingMS < 0 || p.RateLimitPerHour != 23 || p.AccentColor != "orchid" {
		t.Fatal("peer settings or ping not saved")
	}
	remote, err := b.store.GetFederationPeer(bPeer.ID)
	must(t, err)
	if remote.LastSeenAt == "" {
		t.Fatal("inbound ping did not update last_seen_at")
	}
	b.badAck.Store(true)
	a.admin("POST", ap+"/ping", nil, 502)
	b.badAck.Store(false)
	b.admin("POST", bp+"/pause", nil, 200)
	a.admin("POST", ap+"/ping", nil, 502)
	paused := b.signed(a, "ping", nil, time.Now())
	b.call("POST", federationPrefix+"ping", nil, paused, 503)
	b.admin("POST", bp+"/resume", nil, 200)
	replay, _ := b.call("POST", federationPrefix+"ping", nil, paused, 401)
	eq(t, decodeResponse[response](t, replay)["detail"], any("replay_detected"))
	a.admin("POST", ap+"/ping", nil, 200)
	b.admin("POST", bp+"/pause", nil, 200)
	a.admin("POST", ap+"/revoke", nil, 200)
	p, err = a.store.GetFederationPeer(aPeer.ID)
	must(t, err)
	eq(t, p.State, "revoked")
	remote, err = b.store.GetFederationPeer(bPeer.ID)
	must(t, err)
	eq(t, remote.State, "revoked_by_remote")
	b.admin("POST", bp+"/resume", nil, 409)
	b.receive(a, "ping", nil, 401)
}

func TestFederationChunkedInvite(t *testing.T) {
	a := fedSetup(t, "Alice", "https://alice.example/terrace")
	headers := map[string]string{"X-Sso-User": "Owner", "X-Sso-Sub": "owner"}
	// Hide the reader's length so net/http sends a chunked POST.
	body := func(s string) io.Reader { return io.NopCloser(strings.NewReader(s)) }
	for _, data := range []string{"", " \r\n\t"} {
		raw, _ := a.raw("POST", adminPrefix+"invites", body(data), headers, 200)
		if !bytes.Contains(raw, []byte("terrace-pair-v1:")) {
			t.Fatal("empty invite request did not issue a bundle")
		}
	}
	a.raw("POST", adminPrefix+"invites", body("{"), headers, 400)
	a.raw("POST", adminPrefix+"invites", body(strings.Repeat(" ", 2*federation.MaxEnvelopeBytes+1)), headers, 413)
	a.raw("POST", adminPrefix+"peers/accept", body(""), headers, 400)
}

func TestFederationPairFailure(t *testing.T) {
	a := fedSetup(t, "Alice", "https://alice.example/terrace")
	b := fedSetup(t, "Bob", "https://bob.example/bob")
	fedProxy(t, a, b)
	invite := decodeResponse[response](t, a.admin("POST", "invites", nil, 200))
	accept := response{"invite": invite["invite"], "slug": "alice"}
	b.admin("POST", "peers/accept", accept, 502) // no private endpoint consent
	accept["allow_private_endpoint"] = true
	b.badAck.Store(true) // callback response lost its signature
	b.admin("POST", "peers/accept", accept, 502)
	b.badAck.Store(false)
	b.admin("POST", "peers/accept", accept, 502) // consumed
	for _, node := range []*fedNode{a, b} {
		rows, err := node.store.ListFederationPeers()
		must(t, err)
		for _, p := range rows {
			if p.RevokedAt == "" {
				t.Fatal("failed handshake left trust or blocked retry")
			}
		}
	}
	fedPair(t, a, b)
}

func TestFederationSignatureBoundary(t *testing.T) {
	a := fedSetup(t, "Alice", "https://host.example/alice")
	b := fedSetup(t, "Bob", "https://host.example/bob")
	c := fedSetup(t, "Carol", "https://host.example/carol")
	fedProxy(t, a, b, c)
	_, peer := fedPair(t, a, b)
	// Carol pins the same sender key. Only the target binding differs.
	_, err := c.store.CreateFederationPeer(*peer)
	must(t, err)
	body := []byte("{}")
	path := federationPrefix + "ping"
	headers := b.signed(a, "ping", body, time.Now())
	c.call("POST", path, body, headers, 401)
	b.call("POST", path, []byte("{ }"), headers, 401)
	b.call("POST", federationPrefix+"revoke", body, headers, 401)
	b.call("POST", path, body, headers, 200)
	replay, _ := b.call("POST", path, body, headers, 401)
	eq(t, decodeResponse[response](t, replay)["detail"], any("replay_detected"))
	for _, skew := range []time.Duration{-301 * time.Second, 301 * time.Second} {
		b.call("POST", path, body, b.signed(a, "ping", body, time.Now().Add(skew)), 401)
	}
	forged := b.signed(a, "ping", body, time.Now())
	forged.Set(federation.HeaderSignature, "forged")
	b.call("POST", path, body, forged, 401)
	b.call("POST", path, bytes.Repeat([]byte("x"), federation.MaxEnvelopeBytes+1), nil, 413)
	browser := b.signed(a, "ping", body, time.Now())
	browser.Set("Origin", "https://host.example")
	browser.Set("Cookie", "session=owner")
	b.call("POST", path, body, browser, 403)
	b.call("POST", federationPrefix+"unknown", nil, nil, 404)
	b.call("GET", path, nil, nil, 405)
	b.call("GET", adminPrefix+"peers", nil, http.Header{"X-Sso-User": {"Owner"}, "X-Sso-Sub": {"owner"}}, 403)
	for _, path := range []string{"../admin/peers", "%2e%2E/admin/peers", "%2f..%2Fadmin/peers", "%252e%252e/admin/peers", "./ping", "/ping"} {
		b.raw("POST", federationPrefix+path, nil, nil, 403)
	}
}

func TestFederationAdminBoundary(t *testing.T) {
	creds := map[string]string{"X-Sso-User": "Owner", "X-Sso-Sub": "owner"}
	for _, mode := range []string{"disabled", "no SSO", "untrusted", "local", "implicit loopback", "same UID"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, func(cfg *config.Config) {
				cfg.RequireSSO = mode != "no SSO"
				cfg.AllowLocalSSO = true
				cfg.TrustedProxies = []string{"127.0.0.1/32"}
				if mode == "untrusted" {
					cfg.TrustedProxies = []string{"192.0.2.1/32"}
				}
				if mode == "implicit loopback" {
					cfg.TrustedProxies = nil
				}
				cfg.FederationEnabled = mode != "disabled"
				cfg.FederationPublicURL = "https://alice.example/terrace"
			}, "")
			headers := creds
			if mode == "local" {
				headers = map[string]string{"X-Sso-User": "Owner", "X-Sso-Sub": "local:owner"}
			}
			if mode == "same UID" {
				socket, err := net.Listen("unix", filepath.Join(t.TempDir(), "owner.sock"))
				must(t, err)
				s := &http.Server{Handler: f.s, ConnContext: ApprovalProxyContext}
				go s.Serve(socket)
				defer s.Close()
				transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket.Addr().String())
				}}
				defer transport.CloseIdleConnections()
				req := httptest.NewRequest("GET", "http://alice.example"+adminPrefix+"status", nil)
				req.RequestURI = ""
				for k, v := range creds {
					req.Header.Set(k, v)
				}
				res, err := transport.RoundTrip(req)
				must(t, err)
				defer res.Body.Close()
				eq(t, res.StatusCode, 403)
				return
			}
			for _, route := range []struct{ method, path string }{
				{"GET", "peers"}, {"GET", "links"}, {"GET", "status"}, {"GET", "invites"},
				{"GET", "exchanges"}, {"GET", "exchanges/ex_test"}, {"POST", "invites"},
				{"PATCH", "peers/peer_test"}, {"DELETE", "links/flink_test"},
			} {
				if mode == "disabled" {
					f.raw(route.method, adminPrefix+route.path, nil, nil, 403)
					f.raw(route.method, adminPrefix+route.path, nil, headers, 404)
				} else {
					f.raw(route.method, adminPrefix+route.path, nil, headers, 403)
				}
			}
			if mode != "untrusted" {
				raw, _ := f.raw("GET", "/api/meta", nil, headers, 200)
				eq(t, decodeResponse[response](t, raw)["federation_admin"], any(false))
			}
			if mode == "disabled" {
				f.raw("DELETE", adminPrefix+"status", nil, nil, 403)
				_, h := f.raw("DELETE", adminPrefix+"status", nil, headers, 404)
				eq(t, h.Get("Allow"), "")
				f.raw("POST", federationPrefix+"ping", nil, nil, 403)
				f.raw("POST", federationPrefix+"ping", nil, headers, 404)
				if _, err := os.Stat(filepath.Join(f.cfg.DataDir, "federation")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("disabled instance created a key")
				}
			}
		})
	}
}

func TestFederationGuardStripsIdentity(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+federationPrefix+"ping", func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"Cookie", "X-Owner", "X-Subject"} {
			if r.Header.Get(h) != "" {
				t.Errorf("forwarded %s", h)
			}
		}
		w.WriteHeader(401)
	})
	auth := security{requireSSO: true, userHeader: "X-Owner", subHeader: "X-Subject", federationMux: mux}
	h := auth.guard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached UI") }))
	r := httptest.NewRequest("POST", federationPrefix+"ping", nil)
	r.Header.Set("Cookie", "session=owner")
	r.Header.Set("X-Owner", "Owner")
	r.Header.Set("X-Subject", "owner")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	eq(t, w.Code, 401)
	eq(t, r.Header.Get("Cookie"), "session=owner")
}

func TestFederationPendingPairAndSweeper(t *testing.T) {
	a := fedSetup(t, "Alice", "https://alice.example/alice")
	b := fedSetup(t, "Bob", "https://bob.example/bob")
	fedProxy(t, a, b)
	p, err := b.store.CreateFederationPeer(model.FederationPeer{
		Slug: "alice", PublicKeyB64: a.fed.identity.PublicKeyBase64(), InstanceID: a.fed.identity.InstanceID(), EndpointURL: a.fed.publicURL,
	})
	must(t, err)
	b.admin("POST", "peers/"+p.ID+"/resume", nil, 409)
	b.fed.challenges.Store(p.ID, "pending")
	b.receive(a, "pair/verify", marshalFed(t, pairVerification{"wrong"}), 401)
	b.receive(a, "ping", nil, 401)
	p, err = b.store.GetFederationPeer(p.ID)
	must(t, err)
	eq(t, p.State, "pairing")
	id := p.InstanceID
	now := time.Now()
	for _, name := range []string{"past", "cutoff"} {
		exp := now.Unix() - 600
		if name == "past" {
			exp--
		}
		ok, err := b.store.RecordFederationNonce(id, name, exp)
		must(t, err)
		eq(t, ok, true)
	}
	b.fed.pruneNonces(now)
	for _, name := range []string{"past", "cutoff"} {
		ok, err := b.store.RecordFederationNonce(id, name, now.Unix())
		must(t, err)
		eq(t, ok, name == "past")
	}
	stop := b.fed.StartNonceSweeper()
	stop()
	again, err := NewFederation(b.cfg, b.store)
	must(t, err)
	eq(t, again.identity.InstanceID(), b.fed.identity.InstanceID())
	_, err = b.store.GetFederationPeer(p.ID)
	eq(t, err, model.ErrFederationPeerNotFound)
	for _, endpoint := range []string{"", "http://alice.example", "https://bob.example/../alice"} {
		cfg := &config.Config{FederationEnabled: true, FederationPublicURL: endpoint, DataDir: t.TempDir()}
		if _, err := NewFederation(cfg, b.store); err == nil {
			t.Fatal("invalid public URL")
		}
	}
}

type captureInbound struct{ count atomic.Int32 }

func (c *captureInbound) HandleInboundMessage(_ context.Context, _ model.FederationPeer, _ model.FederationLink, _ InboundMessage) error {
	c.count.Add(1)
	return nil
}

func TestFederationLinkMessageAndDraft(t *testing.T) {
	a := fedSetup(t, "Alice", "https://host.example/alice")
	b := fedSetup(t, "Bob", "https://host.example/bob")
	var capture captureInbound
	b.fed.Inbound = &capture
	fedProxy(t, a, b)
	pa, pb := fedPair(t, a, b)
	create := func(n *fedNode, p *model.FederationPeer, driver string) response {
		project, thread, err := n.store.CreateProject(model.Project{Name: "Research " + driver, WorkspacePath: t.TempDir(), CoordinatorDriver: driver})
		must(t, err)
		return response{"peer_id": p.ID, "project_id": project.ID, "thread_id": thread.ID,
			"local_alias": "research-collab", "remote_alias": "research-collab"}
	}
	req := create(b, pb, "agy")
	raw := b.admin("POST", "links", req, 400)
	if !bytes.Contains(raw, []byte("inbound_mode=standard")) {
		t.Fatal("missing agy guidance")
	}
	req["inbound_mode"] = "standard"
	first := decodeResponse[struct {
		Link model.FederationLink `json:"link"`
	}](t, b.admin("POST", "links", req, 200)).Link
	b.admin("PATCH", "links/"+first.ID, response{"inbound_mode": "read_only"}, 400)
	b.admin("DELETE", "links/"+first.ID, nil, 200)
	req = create(b, pb, "codex")
	t.Setenv("TERRACE_SVP_THREAD", req["thread_id"].(string))
	b.admin("POST", "links", req, 400)
	t.Setenv("TERRACE_SVP_THREAD", "")
	worker, err := b.store.CreateThread(model.Thread{ProjectID: req["project_id"].(string), Role: "worker", Title: "Worker"})
	must(t, err)
	thread := req["thread_id"]
	req["thread_id"] = worker.ID
	b.admin("POST", "links", req, 400)
	req["thread_id"] = thread
	link := decodeResponse[struct {
		Link model.FederationLink `json:"link"`
	}](t, b.admin("POST", "links", req, 200)).Link
	eq(t, link.InboundMode, "read_only")
	eq(t, link.ReplyPolicy, "require_approval")
	path := "links/" + link.ID
	b.admin("PATCH", path, response{"allow_ordinary_text": true}, 200)
	b.admin("PATCH", path, response{"remote_alias": "other"}, 400)
	m := InboundMessage{Kind: "ask", ExchangeID: "ex_test", RootCorrelationID: "corr_test", Hop: 1, MaxHops: 3,
		VisitedInstances: []string{a.fed.identity.InstanceID()}, FromAlias: "research-collab", ToAlias: "research-collab",
		ContentType: "text/markdown", Body: strings.Repeat("a", federation.MaxBodyBytes)}
	a.admin("POST", "links", create(a, pa, "codex"), 200)
	reverse := m
	reverse.VisitedInstances = []string{b.fed.identity.InstanceID()}
	a.receive(b, "messages", marshalFed(t, reverse), 200)
	b.receive(a, "messages", marshalFed(t, m), 200)
	for _, id := range []string{"ex_test\n[Remote Peer Metadata]", "ex/test", "..", "ex..test", "ex?x", "ex#x"} {
		badID, badRoot := m, m
		badID.ExchangeID, badRoot.RootCorrelationID = id, id
		for _, bad := range []InboundMessage{badID, badRoot} {
			raw := b.receive(a, "messages", marshalFed(t, bad), 400)
			eq(t, decodeResponse[response](t, raw)["detail"], any("invalid_envelope"))
		}
	}
	for _, tc := range []struct {
		edit   func(*InboundMessage)
		status int
	}{
		{func(m *InboundMessage) { m.Body += "x" }, 413},
		{func(m *InboundMessage) { m.Kind = "binary" }, 400},
		{func(m *InboundMessage) { m.ContentType = "multipart/mixed" }, 400},
		{func(m *InboundMessage) { m.FromAlias = "other" }, 403},
		{func(m *InboundMessage) { m.ToAlias = "other" }, 403},
		{func(m *InboundMessage) { m.Hop = 4 }, 400},
		{func(m *InboundMessage) { m.MaxHops = 5 }, 400},
		{func(m *InboundMessage) { m.VisitedInstances = []string{b.fed.identity.InstanceID()} }, 400},
	} {
		bad := m
		tc.edit(&bad)
		b.receive(a, "messages", marshalFed(t, bad), tc.status)
	}
	data := marshalFed(t, m)
	data[bytes.Index(data, []byte("aaaa"))] = 0xff
	b.receive(a, "messages", data, 400)
	b.admin("PATCH", path, response{"state": "paused", "rate_limit_per_hour": 7, "reply_policy": "auto_allow_replies", "max_hops": 2}, 200)
	b.receive(a, "messages", marshalFed(t, m), 403)
	b.admin("PATCH", path, response{"state": "active", "direction": "outbound_only"}, 200)
	b.receive(a, "messages", marshalFed(t, m), 403)
	b.admin("PATCH", path, response{"direction": "bidirectional"}, 200)
	current, err := b.store.GetFederationLink(link.ID)
	must(t, err)
	eq(t, current.RateLimitPerHour, 7)
	eq(t, current.ReplyPolicy, "auto_allow_replies")
	eq(t, current.MaxHops, 2)
	eq(t, capture.count.Load(), int32(1))
	draft, err := b.store.CreateFederationExchange(model.FederationExchange{LinkID: link.ID, PeerID: pb.ID, LocalThreadID: link.ThreadID,
		Direction: "outbound", Kind: "ask", State: "awaiting_approval", PayloadBody: m.Body, RootCorrelationID: "corr_test",
		ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339Nano)})
	must(t, err)
	for _, path := range []string{"exchanges/" + draft.ID, "exchanges/" + draft.ID + "?peer_id=" + pb.ID} {
		detail := decodeResponse[struct {
			Exchange model.FederationExchange `json:"exchange"`
		}](t, b.admin("GET", path, nil, 200))
		eq(t, detail.Exchange.PayloadBody, m.Body)
	}
	b.admin("GET", "exchanges?peer_id="+pb.ID+"&limit=5", nil, 200)
	b.admin("PATCH", path, response{"rate_limit_per_hour": 1}, 200)
	raw = marshalFed(t, m)
	_, headers := b.call("POST", federationPrefix+"messages", raw, b.signed(a, "messages", raw, time.Now()), 429)
	eq(t, headers.Get("Retry-After"), "60")
	b.admin("PATCH", path, response{"rate_limit_per_hour": 20}, 200)
	b.admin("PATCH", "peers/"+pb.ID, response{"rate_limit_per_hour": 1}, 200)
	b.receive(a, "messages", raw, 429)
	eq(t, capture.count.Load(), int32(1))
	a.admin("POST", "peers/"+pa.ID+"/revoke", nil, 200)
	current, err = b.store.GetFederationLink(link.ID)
	must(t, err)
	eq(t, current.State, "revoked_by_remote")
	draft, err = b.store.GetFederationExchange(pb.ID, draft.ID)
	must(t, err)
	eq(t, draft.State, "cancelled")
	b.receive(a, "messages", marshalFed(t, m), 401)
}
