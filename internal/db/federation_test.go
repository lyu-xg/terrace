package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

func removeFederationMigration(t *testing.T, d *Database) {
	t.Helper()
	removeChoiceMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE federation_seen_nonces;
		DROP TABLE federation_exchanges;
		DROP TABLE federation_links;
		DROP TABLE federation_peers;
		DROP TABLE federation_invites;
		ALTER TABLE messages DROP COLUMN remote_peer_json;
		DELETE FROM schema_migrations WHERE version=42`)
	check(t, err)
}

func TestFederationUpgradeAndRemoteMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.db")
	d, err := Open(path, "")
	check(t, err)
	_, c := createProject(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version))
	equal(t, version, projectSchedulesVersion)
	removeFederationMigration(t, d)
	check(t, d.conn.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 41)
	_, err = d.conn.Exec(`INSERT INTO messages(id,thread_id,role,created_at,cause_json)
		VALUES ('old',?,'user',?,'{"root_cause_id":"cause_legacy","depth":0}')`, c.ID, now())
	check(t, err)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.conn.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version))
	equal(t, version, projectSchedulesVersion)
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name GLOB 'federation_*'").Scan(&count))
	equal(t, count, 5)
	legacy, err := d.GetThreadMessage(c.ID, "old")
	check(t, err)
	equal(t, legacy.RemotePeer, nil)
	equal(t, legacy.Cause.RootID, "cause_legacy")
	ref := &model.RemotePeerRef{PeerID: "peer_bob", PeerSlug: "bob", InstanceID: "inst_1234567890abcdef",
		LocalAlias: "alice", RemoteAlias: "research-collab", AccentColor: "teal", ExchangeID: "fex_1",
		Kind: "ask", State: "inbound_queued", Hop: 1, MaxHops: 3}
	cause := model.NewRoutingCause().WithExternalOrigin("federation:peer_bob/research-collab")
	m, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: model.RoleRemotePeerRequest, RemotePeer: ref, Cause: cause, Content: "hello"}, nil)
	check(t, err)
	for _, read := range []func(string, string) (*model.Message, error){d.GetThreadMessage, d.GetThreadMessageSummary} {
		got, err := read(c.ID, m.ID)
		check(t, err)
		equal(t, *got.RemotePeer, *ref)
		equal(t, got.Peer, nil)
		equal(t, got.Cause.SameCause(cause), true)
	}
	_, err = d.conn.Exec(`UPDATE messages SET remote_peer_json='{"peer_id":"peer_bob","hop":"broken"}' WHERE id=?`, m.ID)
	check(t, err)
	got, err := d.GetThreadMessage(c.ID, m.ID)
	check(t, err)
	equal(t, got.RemotePeer, nil)
	equal(t, got.Content, "hello")
	equal(t, got.Cause.IsExternal(), true)
}

func federationFixture(t *testing.T, d *Database, slug string) (*model.FederationPeer, *model.FederationLink) {
	t.Helper()
	p, c := createProject(t, d)
	return federationFixtureForProject(t, d, slug, p.ID, c.ID)
}
func federationFixtureForProject(t *testing.T, d *Database, slug, projectID, threadID string) (*model.FederationPeer, *model.FederationLink) {
	t.Helper()
	id, err := federation.LoadOrCreateIdentity(t.TempDir())
	check(t, err)
	peer, err := d.CreateFederationPeer(model.FederationPeer{Slug: slug, InstanceID: id.InstanceID(),
		PublicKeyB64: id.PublicKeyBase64(), EndpointURL: "https://host.example/" + slug + "/", State: "active"})
	check(t, err)
	link, err := d.CreateFederationLink(model.FederationLink{PeerID: peer.ID, ProjectID: projectID, ThreadID: threadID, LocalAlias: "alice", RemoteAlias: "research-collab"})
	check(t, err)
	return peer, link
}

func fedExchange(l *model.FederationLink, state string) model.FederationExchange {
	return model.FederationExchange{LinkID: l.ID, PeerID: l.PeerID, LocalThreadID: l.ThreadID, RootCorrelationID: "correlation",
		Kind: "ask", PayloadBody: "hello", State: state, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
}

func TestFederationAtomicClaims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.db")
	d, err := Open(path, "")
	check(t, err)
	defer d.Close()
	other, err := Open(path, "")
	check(t, err)
	defer other.Close()
	peer, link := federationFixture(t, d, "bob")
	identity, err := federation.LoadOrCreateIdentity(t.TempDir())
	check(t, err)
	expiry := time.Now().Add(time.Minute)
	bundle, hash, err := identity.SignInvite("inv_test", "Alice", "https://alice.example", expiry)
	check(t, err)
	b, err := federation.ParseInvite(bundle, time.Now())
	check(t, err)
	invite, err := d.CreateFederationInvite(model.FederationInvite{ID: b.InviteID, SecretHash: hash, ExpiresAt: b.ExpiresAt})
	check(t, err)
	raw, err := json.Marshal(invite)
	check(t, err)
	equal(t, strings.Contains(string(raw), hash), false)
	_, err = d.RedeemFederationInvite(invite.ID, "wrong", peer.InstanceID)
	equal(t, err, model.ErrFederationInviteInvalid)
	active, err := d.ListActiveFederationInvites()
	check(t, err)
	equal(t, len(active), 1)
	ex := fedExchange(link, "")
	ex.ID = "fex_same"
	var redeemed, claimed, fresh atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		conn := []*Database{d, other}[i%2]
		wg.Go(func() {
			if _, err := conn.RedeemFederationInvite(invite.ID, b.Secret, peer.InstanceID); err == nil {
				redeemed.Add(1)
			} else if !errors.Is(err, model.ErrFederationInviteInvalid) {
				t.Error(err)
			}
			if ok, err := conn.RecordFederationNonce(peer.InstanceID, "nonce", 100); err != nil {
				t.Error(err)
			} else if ok {
				fresh.Add(1)
			}
			if got, created, err := conn.ClaimInboundFederationExchange(ex); err != nil || got.ID != ex.ID || got.State != "inbound_queued" {
				t.Errorf("claim: %+v, %v", got, err)
			} else if created {
				claimed.Add(1)
			}
		})
	}
	wg.Wait()
	equal(t, redeemed.Load(), 1)
	equal(t, fresh.Load(), 1)
	equal(t, claimed.Load(), 1)
	equal(t, d.DeleteFederationInvite(invite.ID), model.ErrFederationInviteInvalid)
	redeemedInvite, err := d.GetFederationInvite(invite.ID)
	check(t, err)
	equal(t, redeemedInvite.RedeemedByInstanceID, peer.InstanceID)
	expired, err := d.CreateFederationInvite(model.FederationInvite{SecretHash: hash, ExpiresAt: time.Now().Add(-time.Hour).Format(time.RFC3339)})
	check(t, err)
	_, err = d.RedeemFederationInvite(expired.ID, b.Secret, peer.InstanceID)
	equal(t, err, model.ErrFederationInviteInvalid)
	active, err = d.ListActiveFederationInvites()
	check(t, err)
	equal(t, len(active), 0)
	check(t, d.DeleteFederationInvite(expired.ID))
	_, err = d.GetFederationInvite(expired.ID)
	equal(t, err, model.ErrFederationInviteInvalid)

	ex.PayloadBody = "different"
	got, created, err := d.ClaimInboundFederationExchange(ex)
	check(t, err)
	equal(t, created, false)
	equal(t, got.PayloadBody, "hello")
	for _, id := range []string{"ex_test\n[Remote Peer Metadata]", "ex/test", "..", "ex..test"} {
		badID, badRoot := ex, ex
		badID.ID, badRoot.RootCorrelationID = id, id
		for _, bad := range []model.FederationExchange{badID, badRoot} {
			// Even a repeated claim for the same peer and exchange must validate the root.
			_, created, err := d.ClaimInboundFederationExchange(bad)
			equal(t, err, model.ErrFederationInvalid)
			equal(t, created, false)
			_, err = d.CreateFederationExchange(bad)
			equal(t, err, model.ErrFederationInvalid)
		}
	}
	ex.LinkID = ""
	_, created, err = d.ClaimInboundFederationExchange(ex)
	equal(t, err, model.ErrFederationInvalid)
	equal(t, created, false)
	ex.LinkID = "flink_other"
	_, created, err = d.ClaimInboundFederationExchange(ex)
	equal(t, err, model.ErrFederationConflict)
	equal(t, created, false)
	p2, l2 := federationFixture(t, d, "alice")
	ex = fedExchange(l2, "")
	ex.ID = got.ID
	_, created, err = d.ClaimInboundFederationExchange(ex)
	check(t, err)
	equal(t, created, true)
	ok, err := d.RecordFederationNonce(p2.InstanceID, "nonce", 101)
	check(t, err)
	equal(t, ok, true)
	removed, err := d.PruneExpiredFederationNonces(100)
	check(t, err)
	equal(t, removed, int64(0))
	ok, err = d.RecordFederationNonce(peer.InstanceID, "nonce", 120)
	check(t, err)
	equal(t, ok, false)
	removed, err = d.PruneExpiredFederationNonces(101)
	check(t, err)
	equal(t, removed, int64(1))
	ok, err = d.RecordFederationNonce(peer.InstanceID, "nonce", 120)
	check(t, err)
	equal(t, ok, true)
}

func TestFederationPolicyAndOutbox(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	equal(t, p.RateLimitPerHour, 60)
	equal(t, l.RateLimitPerHour, 20)
	equal(t, l.InboundMode, "read_only")
	equal(t, l.ReplyPolicy, "require_approval")
	equal(t, p.EndpointURL, "https://host.example/bob")
	check(t, d.UpdateFederationPeerAccent(p.ID, "orchid"))
	check(t, d.UpdateFederationPeerAccent(p.ID, "#127AaC"))
	if d.UpdateFederationPeerAccent(p.ID, "purple") == nil || d.UpdateFederationPeerState(p.ID, "revoked") == nil {
		t.Fatal("invalid peer change accepted")
	}
	check(t, d.UpdateFederationPeerError(p.ID, "offline"))
	check(t, d.UpdateFederationPeerPing(p.ID, 42, 1))
	found, err := d.GetFederationPeerBySlug(p.Slug)
	check(t, err)
	equal(t, found.AccentColor, "#127AaC")
	equal(t, found.LastPingMS, 42)
	equal(t, found.LastError, "")
	byID, err := d.GetFederationPeerByInstanceID(p.InstanceID)
	check(t, err)
	equal(t, *byID, *found)
	peers, err := d.ListFederationPeers()
	check(t, err)
	equal(t, len(peers), 1)
	for _, filter := range [][2]string{{"", ""}, {p.ID, ""}, {"", l.ThreadID}} {
		links, err := d.ListFederationLinks(filter[0], filter[1])
		check(t, err)
		equal(t, len(links), 1)
		equal(t, links[0], *l)
	}
	worker, err := d.CreateThread(model.Thread{ProjectID: l.ProjectID, Role: "worker"})
	check(t, err)
	other, _ := createProject(t, d)
	bad := model.FederationLink{ProjectID: l.ProjectID, ThreadID: worker.ID, PeerID: p.ID, LocalAlias: "other", RemoteAlias: "other"}
	if _, err := d.CreateFederationLink(bad); err == nil {
		t.Fatal("linked a worker")
	}
	bad.ProjectID, bad.ThreadID = other.ID, l.ThreadID
	if _, err := d.CreateFederationLink(bad); err == nil {
		t.Fatal("linked across projects")
	}
	t.Setenv("TERRACE_SVP_THREAD", l.ThreadID)
	bad.ProjectID = l.ProjectID
	_, err = d.CreateFederationLink(bad)
	if !errors.Is(err, model.ErrSVPPeer) {
		t.Fatalf("expected SVP rejection, got %v", err)
	}
	t.Setenv("TERRACE_SVP_THREAD", "")

	ex := fedExchange(l, "queued_outbound")
	ex.VisitedInstances = []string{p.InstanceID}
	ex.PayloadSHA256 = "wrong"
	if _, err := d.CreateFederationExchange(ex); err == nil {
		t.Fatal("accepted mismatched payload digest")
	}
	ex.PayloadSHA256 = ""
	out, err := d.CreateFederationExchange(ex)
	check(t, err)
	hash := sha256.Sum256([]byte(ex.PayloadBody))
	equal(t, out.PayloadSHA256, hex.EncodeToString(hash[:]))
	equal(t, out.VisitedInstances[0], p.InstanceID)
	due := func(want int) {
		t.Helper()
		rows, err := d.ListDueFederationExchanges(time.Now(), 5)
		check(t, err)
		equal(t, len(rows), want)
	}
	due(1)
	check(t, d.UpdateFederationPeerState(p.ID, "paused"))
	due(0)
	_, err = d.CreateFederationExchange(ex)
	equal(t, err, model.ErrFederationInactive)
	check(t, d.UpdateFederationPeerState(p.ID, "active"))
	l.State = "paused"
	check(t, d.UpdateFederationLink(*l))
	due(0)
	l.State = "active"
	check(t, d.UpdateFederationLink(*l))
	due(1)
	check(t, d.UpdateFederationExchange(*out, "queued_outbound", 1, time.Now().Add(time.Minute), "offline"))
	due(0)
	equal(t, d.UpdateFederationExchange(*out, "failed", 2, time.Time{}, ""), model.ErrFederationConflict)
	out, err = d.GetFederationExchange(p.ID, out.ID)
	check(t, err)
	equal(t, out.LastError, "offline")
	equal(t, out.Attempts, 1)
	check(t, d.UpdateFederationExchange(*out, "sent_awaiting_reply", 2, time.Time{}, ""))
	n, err := d.CountOpenFederationExchanges(l.ID)
	check(t, err)
	equal(t, n, 1)
	n, err = d.CountRecentFederationLinkExchanges(l.ID, time.Now())
	check(t, err)
	equal(t, n, 1)
	n, err = d.CountRecentFederationPeerExchanges(p.ID, time.Now().Add(2*time.Hour))
	check(t, err)
	equal(t, n, 0)
}

func TestFederationRevoke(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	second, err := d.CreateFederationLink(model.FederationLink{ProjectID: l.ProjectID, ThreadID: l.ThreadID, PeerID: p.ID,
		LocalAlias: "other", RemoteAlias: "other"})
	check(t, err)
	addRule := func(id, project, target string) {
		t.Helper()
		_, err := d.conn.Exec(`INSERT INTO approval_rules
			(id,project_id,category,target_pattern,match_mode,max_risk,created_by,created_by_subject,created_at)
			VALUES (?,?,'external_message',?,'exact','low','Alice','sso:alice',?)`, id, project, target, now())
		check(t, err)
	}
	ruleActor := func(id string) string {
		t.Helper()
		var actor string
		check(t, d.conn.QueryRow("SELECT revoked_by_subject FROM approval_rules WHERE id=?", id).Scan(&actor))
		return actor
	}
	target, err := federation.ApprovalTarget(p.ID, l.RemoteAlias)
	check(t, err)
	otherProject, _ := createProject(t, d)
	addRule("link", l.ProjectID, target)
	addRule("other", l.ProjectID, "federation:"+p.ID+"/other")
	addRule("project", otherProject.ID, target)
	addRule("unrelated", l.ProjectID, "federation:"+p.ID+"z/other")
	addRule("email", l.ProjectID, "alice@alice.example")
	initial, err := d.CreateFederationExchange(fedExchange(l, "queued_outbound"))
	check(t, err)
	check(t, d.RevokeFederationLink(l.ID, "sso:alice"))
	equal(t, ruleActor("link"), "sso:alice")
	equal(t, ruleActor("other"), "")
	equal(t, ruleActor("project"), "")
	equal(t, d.UpdateFederationExchange(*initial, "completed", 1, time.Time{}, ""), model.ErrFederationConflict)
	got, err := d.GetFederationExchange(p.ID, initial.ID)
	check(t, err)
	equal(t, got.State, "cancelled")
	first, err := d.GetFederationLink(l.ID)
	check(t, err)
	equal(t, first.State, "revoked")
	if d.UpdateFederationLink(*l) == nil {
		t.Fatal("reactivated revoked link")
	}

	var pending []*model.FederationExchange
	for _, state := range []string{"awaiting_approval", "awaiting_reply_approval", "queued_outbound", "reply_queued_outbound"} {
		e, err := d.CreateFederationExchange(fedExchange(second, state))
		check(t, err)
		pending = append(pending, e)
	}
	done, err := d.CreateFederationExchange(fedExchange(second, "completed"))
	check(t, err)
	_, err = d.conn.Exec(`CREATE TRIGGER fail_revoke BEFORE UPDATE ON approval_rules BEGIN SELECT RAISE(ABORT,'fixture'); END`)
	check(t, err)
	if d.RevokeFederationPeer(p.ID, "remote", true) == nil {
		t.Fatal("ignored grant failure")
	}
	peer, err := d.GetFederationPeer(p.ID)
	check(t, err)
	equal(t, peer.State, "active")
	link, err := d.GetFederationLink(second.ID)
	check(t, err)
	equal(t, link.State, "active")
	got, err = d.GetFederationExchange(p.ID, pending[0].ID)
	check(t, err)
	equal(t, got.State, pending[0].State)
	_, err = d.conn.Exec("DROP TRIGGER fail_revoke")
	check(t, err)
	check(t, d.RevokeFederationPeer(p.ID, "remote", true))
	peer, err = d.GetFederationPeer(p.ID)
	check(t, err)
	equal(t, peer.State, "revoked_by_remote")
	link, err = d.GetFederationLink(second.ID)
	check(t, err)
	equal(t, link.State, "revoked_by_remote")
	for _, e := range pending {
		got, err := d.GetFederationExchange(p.ID, e.ID)
		check(t, err)
		equal(t, got.State, "cancelled")
	}
	got, err = d.GetFederationExchange(p.ID, done.ID)
	check(t, err)
	equal(t, got.State, "completed")
	equal(t, ruleActor("link"), "sso:alice")
	equal(t, ruleActor("other"), "remote")
	equal(t, ruleActor("project"), "remote")
	equal(t, ruleActor("unrelated"), "")
	equal(t, ruleActor("email"), "")
	if d.UpdateFederationPeerState(p.ID, "active") == nil {
		t.Fatal("reactivated revoked peer")
	}
	_, err = d.GetFederationPeerByInstanceID(p.InstanceID)
	equal(t, err, model.ErrFederationPeerNotFound)
	p.ID = ""
	repaired, err := d.CreateFederationPeer(*p)
	check(t, err)
	check(t, d.RevokeFederationPeer(repaired.ID, "sso:alice", false))
	revoked, err := d.GetFederationPeer(repaired.ID)
	check(t, err)
	equal(t, revoked.State, "revoked")
}

func TestFederationSchema50(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	d, err := Open(path, "")
	check(t, err)
	project, coord := createProject(t, d)
	removeAutoBindTopicModeMigration(t, d)
	_, err = d.conn.Exec("DROP TABLE federation_links; DELETE FROM schema_migrations WHERE version=50;" + federationLinks42)
	check(t, err)
	peer, link := federationFixtureForProject(t, d, "remote", project.ID, coord.ID)
	equal(t, link.InboundMode, "read_only")
	equal(t, link.ReplyPolicy, "require_approval")
	link.InboundMode, link.ReplyPolicy = "standard", "auto_allow_replies"
	check(t, d.UpdateFederationLink(*link))
	queueFederationInput(t, d, link, "incoming", "ask")
	_, err = d.CreateFederationExchange(fedExchange(link, "sent_awaiting_reply"))
	check(t, err)
	var n int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, 49)
	for _, assignment := range []string{"inbound_mode='trusted'", "reply_policy='auto_allow_all'"} {
		if _, err := d.conn.Exec("UPDATE federation_links SET " + assignment); err == nil {
			t.Fatal("schema 49 accepted", assignment)
		}
	}
	tables := []string{"federation_peers", "federation_links", "federation_exchanges"}
	for _, table := range tables {
		_, err := d.conn.Exec("CREATE TABLE before_" + table + " AS SELECT * FROM " + table)
		check(t, err)
	}
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, projectSchedulesVersion)
	for _, table := range tables {
		for _, pair := range [][2]string{{table, "before_" + table}, {"before_" + table, table}} {
			check(t, d.conn.QueryRow("SELECT count(*) FROM (SELECT * FROM "+pair[0]+" EXCEPT SELECT * FROM "+pair[1]+")").Scan(&n))
			equal(t, n, 0)
		}
	}
	check(t, d.conn.QueryRow("PRAGMA foreign_keys").Scan(&n))
	equal(t, n, 1)
	check(t, d.conn.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n))
	equal(t, n, 0)
	var result string
	check(t, d.conn.QueryRow("PRAGMA integrity_check").Scan(&result))
	equal(t, result, "ok")
	check(t, d.conn.QueryRow(`SELECT count(*) FROM pragma_index_list('federation_links') WHERE "unique"=1 AND
		((name IN ('idx_fed_links_inbound','idx_fed_links_outbound') AND partial=1) OR (name='idx_fed_links_scope' AND partial=0))`).Scan(&n))
	equal(t, n, 3)
	for _, assignment := range []string{"inbound_mode='invalid'", "reply_policy='invalid'"} {
		if _, err := d.conn.Exec("UPDATE federation_links SET " + assignment); err == nil {
			t.Fatal("schema 50 accepted", assignment)
		}
	}
	link.InboundMode, link.ReplyPolicy = "trusted", "auto_allow_all"
	check(t, d.UpdateFederationLink(*link))
	_, err = d.conn.Exec("DELETE FROM federation_links WHERE id=?", link.ID)
	check(t, err)
	check(t, d.conn.QueryRow("SELECT count(*) FROM federation_exchanges WHERE peer_id=?", peer.ID).Scan(&n))
	equal(t, n, 0)
}
