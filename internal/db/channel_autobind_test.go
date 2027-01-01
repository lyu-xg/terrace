package db

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func directFixture(t *testing.T) (*Database, *model.Project, model.AutoBindPolicy, model.ChannelEvent) {
	t.Helper()
	d := openTestDB(t)
	template, _, err := d.CreateProject(model.Project{Name: "Template", WorkspacePath: t.TempDir(), CoordinatorDriver: "codex", CoordinatorModel: "example", CoordinatorEffort: "high", CustomInstructions: "Example instructions", ApprovalMode: model.ApprovalModeAutoAll})
	check(t, err)
	policy := model.AutoBindPolicy{TemplateProject: template.ID, Name: "dm:{conversation_id}", TenantKeys: []string{"tenant"}, OwnerIDs: []string{"fixed-owner"}, HourlyLimit: 1}
	e := model.ChannelEvent{EventID: "first", MessageIDs: []string{"m"}, ReplyToID: "m", Text: "first message", Conversation: model.ChannelConversation{ID: "new", Kind: "direct"}, Sender: model.ChannelSender{ID: "sender", Tenant: "internal", TenantKey: "tenant"}}
	return d, template, policy, e
}

func removeAutoBindTopicModeMigration(t *testing.T, d *Database) {
	removeTaskMigration(t, d)
	t.Helper()
	_, err := d.conn.Exec("ALTER TABLE channel_autobind_policies DROP COLUMN topic_mode; DELETE FROM schema_migrations WHERE version>=51")
	check(t, err)
}

func TestAutoBindPolicyRunningMode(t *testing.T) {
	d, _, p, e := directFixture(t)
	var revision string
	for _, tc := range []struct{ mode, want string }{{"", "queue"}, {"steer", "steer"}, {"queue", "queue"}} {
		p.RunningMode = tc.mode
		check(t, d.SetAutoBindPolicy("adapter", &p))
		got, err := d.AutoBindPolicy("adapter")
		check(t, err)
		equal(t, got.RunningMode, tc.want)
		state, err := d.AdapterChannelState("adapter", e.Conversation.ID)
		check(t, err)
		if state.AutoBindRevision == "" || state.AutoBindRevision == revision {
			t.Fatalf("mode %q did not advance policy revision %q", tc.mode, revision)
		}
		revision = state.AutoBindRevision
	}
	p.RunningMode = "invalid"
	if err := d.SetAutoBindPolicy("adapter", &p); !errors.Is(err, model.ErrChannelInput) {
		t.Fatalf("invalid running mode: %v", err)
	}
	state, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	equal(t, state.AutoBindRevision, revision)

	_, err = d.conn.Exec("UPDATE channel_autobind_policies SET running_mode='' WHERE adapter_id='adapter'")
	check(t, err)
	got, err := d.AutoBindPolicy("adapter")
	check(t, err)
	equal(t, got.RunningMode, "queue")
}

func TestAutoBindSteerIndependentOfCoordinatorMode(t *testing.T) {
	d, template, p, e := directFixture(t)
	_, err := d.UpdateProject(template.ID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist"}, CoordinatorRunningMode: pointer(model.CoordinatorRunningModeQueue)})
	check(t, err)
	p.RunningMode = "steer"
	p.OutboundMode = "explicit"
	p.ExecPolicy = &model.ExecutionPolicy{RunnerBridge: "isolated"}
	check(t, d.SetAutoBindPolicy("adapter", &p))
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.Status, "accepted")
	equal(t, r.Resolution.Binding.RunningMode, "steer")
	equal(t, r.Resolution.Binding.OutboundMode, "explicit")
	equal(t, r.Resolution.Binding.ExecPolicy.RunnerBridge, "isolated")
	project, err := d.GetProject(r.Resolution.NewProject.ID)
	check(t, err)
	equal(t, project.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)
	if !project.ExecPolicy.ConfiguresEnv() {
		t.Fatal("lost template policy")
	}
	queued, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
	check(t, err)
	equal(t, queued.Mode, "steer")

	p.RunningMode = "queue"
	check(t, d.SetAutoBindPolicy("adapter", &p))
	resolved, err := d.ResolveChannelConversation("adapter", e.Conversation, e.Sender, nil)
	check(t, err)
	equal(t, resolved.Binding.RunningMode, "steer")
}

func TestAutoBindConcurrentFirstEvent(t *testing.T) {
	d, template, policy, e := directFixture(t)
	check(t, d.SetAutoBindPolicy("adapter", &policy))
	// The default thread's effective runtime can differ from the project defaults.
	_, err := d.conn.Exec("UPDATE threads SET model='selected',workdir='/example/cwd' WHERE project_id=?", template.ID)
	check(t, err)
	var wg sync.WaitGroup
	results := make(chan model.ChannelResult, 12)
	for range cap(results) {
		wg.Go(func() {
			r, err := d.AcceptChannelEvent("adapter", e, nil)
			if err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	accepted := 0
	for r := range results {
		switch r.Status {
		case "accepted":
			accepted++
		case "duplicate":
		default:
			t.Fatal(r)
		}
	}
	equal(t, accepted, 1)
	projects, err := d.ListProjects()
	check(t, err)
	equal(t, len(projects), 2)
	p := projects[1]
	equal(t, p.Name, "dm:new")
	equal(t, p.WorkspacePath, "/example/cwd")
	equal(t, p.CustomInstructions, template.CustomInstructions)
	equal(t, p.ApprovalMode, model.ApprovalModeAutoAll)
	c, err := d.GetCoordinatorThread(p.ID)
	check(t, err)
	equal(t, c.Model, "selected")
	equal(t, c.Workdir, "/example/cwd")
	equal(t, c.Effort, "high")
	equal(t, c.Driver, "codex")
	queue, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(queue), 1)
	equal(t, queue[0].Content, e.Text)
	equal(t, queue[0].ChannelOrigin.Source.Sender.Role, "member")
	bs, err := d.ListChannelBindings("", "adapter")
	check(t, err)
	equal(t, len(bs), 1)
	equal(t, bs[0].RunningMode, "queue")
	equal(t, bs[0].TopicMode, "shared")
	equal(t, bs[0].OwnerIDs[0], "fixed-owner")
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_autobind_audit WHERE created_project=1 AND reset_session=0").Scan(&count))
	equal(t, count, 1)
	e.Conversation.ID = "second"
	_, err = d.AcceptChannelEvent("adapter", e, nil)
	if !errors.Is(err, model.ErrAutoBindLimit) {
		t.Fatal(err)
	}
	_, err = d.conn.Exec("UPDATE channel_autobind_audit SET bound_at_ns=?", time.Now().Add(-61*time.Minute).UnixNano())
	check(t, err)
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.Status, "accepted")
}

func TestAutoBindReuseExecProject(t *testing.T) {
	d, _, p, e := directFixture(t)
	p.RunningMode = "steer"
	p.OutboundMode = "explicit"
	p.ExecPolicy = &model.ExecutionPolicy{RunnerBridge: "isolated"}
	execProject, thread, reused, err := d.CreateOrReuseProject(model.Project{Name: "dm:new", WorkspacePath: t.TempDir(), CoordinatorRunningMode: model.CoordinatorRunningModeQueue}, true)
	check(t, err)
	equal(t, reused, false)
	_, _, err = d.CreateProject(model.Project{Name: "dm:new", WorkspacePath: t.TempDir()})
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET remote_session_id='session' WHERE id=?", thread.ID)
	check(t, err)
	check(t, d.SetAutoBindPolicy("adapter", &p))
	_, err = d.AcceptChannelEvent("adapter", e, nil)
	if !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	p.ResetSession = true
	check(t, d.SetAutoBindPolicy("adapter", &p))
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.ThreadID, thread.ID)
	equal(t, r.Resolution.Binding.ProjectID, execProject.ID)
	equal(t, r.Resolution.Binding.RunningMode, "steer")
	stored, err := d.GetChannelBinding(execProject.ID, r.Resolution.Binding.ID)
	check(t, err)
	equal(t, stored.OutboundMode, "explicit")
	equal(t, stored.ExecPolicy.RunnerBridge, "isolated")
	reusedProject, err := d.GetProject(execProject.ID)
	check(t, err)
	equal(t, reusedProject.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)
	equal(t, reusedProject.ApprovalMode, model.ApprovalModeStandard)

	var created, reset bool
	check(t, d.conn.QueryRow("SELECT created_project,reset_session FROM channel_autobind_audit").Scan(&created, &reset))
	equal(t, created, false)
	equal(t, reset, true)
	projects, err := d.ListProjects()
	check(t, err)
	equal(t, len(projects), 3)
}

func TestAutoBindAdmissionGuards(t *testing.T) {
	d, _, p, e := directFixture(t)
	ignore := func(adapter string, e model.ChannelEvent) {
		t.Helper()
		r, err := d.AcceptChannelEvent(adapter, e, nil)
		check(t, err)
		equal(t, r.Reason, "unbound")
	}
	ignore("adapter", e)
	check(t, d.SetAutoBindPolicy("adapter", &p))
	ignore("unconfigured", e)
	for _, tc := range []struct{ kind, tenant, key string }{{"group", "internal", "tenant"}, {"direct", "external", "tenant"}, {"direct", "internal", "other"}, {"direct", "internal", ""}} {
		denied := e
		denied.Conversation.Kind = tc.kind
		denied.Sender.Tenant = tc.tenant
		denied.Sender.TenantKey = tc.key
		ignore("adapter", denied)
	}
	bs, err := d.ListChannelBindings("", "adapter")
	check(t, err)
	equal(t, len(bs), 0)
	bad := e
	bad.AttachmentIDs = []string{"missing"}
	_, err = d.AcceptChannelEvent("adapter", bad, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatal(err)
	}
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	b := r.Resolution.Binding
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	ignore("adapter", e)
	_, err = d.DeleteProject(b.ProjectID)
	check(t, err)
	ignore("adapter", e)
	check(t, d.SetAutoBindPolicy("adapter", nil))
	e.Conversation.ID = "other"
	ignore("adapter", e)
}

func removeAutoBindRunningModeMigration(t *testing.T, d *Database) {
	t.Helper()
	removeBoardMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE channel_autobind_policies DROP COLUMN running_mode;
		DELETE FROM schema_migrations WHERE version=45`)
	check(t, err)
}

func TestAutoBindUpgradeFrom44(t *testing.T) {
	d, b, _ := channelFixture(t)
	// Seed the existing message before rewinding. The current outbound
	// writer reads the thread's bridge assignment, absent from schema 44.
	in := model.ChannelOutboundInput{Mode: "mirrored", BindingID: b.ID, PlatformMessageID: "prior", Content: "Earlier message"}
	sent, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	seq, err := d.GetThreadMessageSequence(b.ThreadID, sent.MessageID)
	check(t, err)
	removeAutoBindRunningModeMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, channelOutboundVersion)
	_, err = d.conn.Exec(`INSERT INTO channel_autobind_policies
		(adapter_id,template_project,name,owner_ids,tenant_keys,hourly_limit,reset_session,revision)
		VALUES ('adapter',?,'dm:{conversation_id}','["fixed-owner"]','["tenant"]',1,1,'existing')`, b.ProjectID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET outbound_seen_seq=? WHERE id=?", seq, b.ThreadID)
	check(t, err)

	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	var storedMode string
	check(t, d.conn.QueryRow("SELECT running_mode FROM channel_autobind_policies WHERE adapter_id='adapter'").Scan(&storedMode))
	equal(t, storedMode, "queue")
	got, err := d.AutoBindPolicy("adapter")
	check(t, err)
	p := model.AutoBindPolicy{
		TemplateProject: b.ProjectID, Name: "dm:{conversation_id}", OwnerIDs: []string{"fixed-owner"},
		TenantKeys: []string{"tenant"}, HourlyLimit: 1, ResetSession: true, RunningMode: "queue", TopicMode: "shared",
	}
	if !reflect.DeepEqual(got, &p) {
		t.Fatalf("upgraded policy = %+v, want %+v", got, p)
	}
	state, err := d.AdapterChannelState("adapter", "new")
	check(t, err)
	equal(t, state.AutoBindRevision, "existing")

	var seen int64
	check(t, d.conn.QueryRow("SELECT outbound_seen_seq FROM threads WHERE id=?", b.ThreadID).Scan(&seen))
	equal(t, seen, seq)
	retry, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, retry.Status, "duplicate")
	equal(t, retry.MessageID, sent.MessageID)
}

func removeAutoBindMigration(t *testing.T, d *Database) {
	t.Helper()
	removeNotifyMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE threads DROP COLUMN charter; DELETE FROM schema_migrations WHERE version=36;
		DROP TRIGGER channel_autobind_on_disable; DROP TABLE channel_autobind_disabled; DROP TABLE channel_autobind_audit; DROP TABLE channel_autobind_policies; DELETE FROM schema_migrations WHERE version=35`)
	check(t, err)
}
func TestAutoBindUpgradeFrom34(t *testing.T) {
	d, b, _ := channelFixture(t)
	removeAutoBindMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 34)
	// Seed the old row directly. The current binding reader needs columns
	// that do not exist until migrations 56 and 57.
	_, err := d.conn.Exec("UPDATE channel_bindings SET thread_id=NULL,disabled_at=? WHERE id=?", now(), b.ID)
	check(t, err)
	check(t, d.migrate())
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_autobind_disabled WHERE adapter_id=? AND conversation_id=?", b.AdapterID, b.ConversationID).Scan(&n))
	equal(t, n, 1)
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	policy, err := d.AutoBindPolicy(b.AdapterID)
	check(t, err)
	equal(t, policy, nil)
}

func TestAutoBindRacesExecCreate(t *testing.T) {
	d, template, p, e := directFixture(t)
	check(t, d.SetAutoBindPolicy("adapter", &p))
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Go(func() {
		<-start
		_, _, _, err := d.CreateOrReuseProject(model.Project{Name: "dm:new", WorkspacePath: template.WorkspacePath}, true)
		if err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() {
		<-start
		_, err := d.AcceptChannelEvent("adapter", e, nil)
		if err != nil {
			t.Error(err)
		}
	})
	close(start)
	wg.Wait()
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM projects WHERE name='dm:new'").Scan(&count))
	equal(t, count, 1)
}

func TestAutoBindNameDiscoveryAndPolicyRevision(t *testing.T) {
	d, _, p, e := directFixture(t)
	p.Name = strings.Repeat("x", 95) + "{conversation_id}"
	e.Conversation.ID = strings.Repeat("z", 35)
	check(t, d.SetAutoBindPolicy("adapter", &p))
	before, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	if before.AutoBindRevision == "" || len(before.Bindings) != 0 {
		t.Fatal(before)
	}
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.Status, "awaiting_binding")
	ds, err := d.AdapterDiscoveries("adapter")
	check(t, err)
	equal(t, len(ds), 1)
	equal(t, ds[0].ID, e.Conversation.ID)
	p.Name = "dm:{conversation_id}"
	check(t, d.SetAutoBindPolicy("adapter", &p))
	r, err = d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.Status, "accepted")
	after, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	if after.AutoBindRevision == before.AutoBindRevision || len(after.Bindings) != 1 {
		t.Fatal(after)
	}
	check(t, d.SetAutoBindPolicy("adapter", nil))
	off, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	equal(t, off.AutoBindRevision, "")
	equal(t, len(off.Bindings), 1)
}

func TestAutoBindTopicModeUpgradeFrom50(t *testing.T) {
	d, _, p, e := directFixture(t)
	p.RunningMode = "steer"
	check(t, d.SetAutoBindPolicy("adapter", &p))
	before, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	removeAutoBindTopicModeMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 50)
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	got, err := d.AutoBindPolicy("adapter")
	check(t, err)
	p.TopicMode = "shared"
	if !reflect.DeepEqual(got, &p) {
		t.Fatal(got)
	}
	after, err := d.AdapterChannelState("adapter", e.Conversation.ID)
	check(t, err)
	equal(t, after.AutoBindRevision, before.AutoBindRevision)
	if _, err = d.conn.Exec("UPDATE channel_autobind_policies SET topic_mode='invalid'"); err == nil {
		t.Fatal("invalid mode stored")
	}
}

func TestAutoBindDirectChannelSend(t *testing.T) {
	for _, mode := range []string{"shared", "per_topic", "on_reply"} {
		t.Run(mode, func(t *testing.T) {
			d, _, p, e := directFixture(t)
			p.TopicMode = mode
			check(t, d.SetAutoBindPolicy("adapter", &p))
			resolved, err := d.ResolveChannelConversation("adapter", e.Conversation, e.Sender, nil)
			check(t, err)
			b := resolved.Binding
			equal(t, b.TopicMode, mode)
			in := model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "Start", Send: &model.ChannelSendOptions{}}
			opening, err := d.CreateChannelOutbound(in, nil)
			check(t, err)
			equal(t, opening.Created, mode != "shared")
			equal(t, opening.ThreadID == b.ThreadID, mode == "shared")
			items, _, err := d.ClaimChannelOutbox("adapter", 1)
			check(t, err)
			equal(t, len(items), 1)
			equal(t, items[0].TopicMode, mode)
			_, _, err = d.AckChannelOutbox("adapter", items[0].ID, model.ChannelAck{LeaseID: items[0].LeaseID, Status: "sent", PlatformMessageIDs: []string{"post"}, PlatformRootID: "post"})
			check(t, err)
			in.Send.ReplyToID = "post"
			reply, err := d.CreateChannelOutbound(in, nil)
			check(t, err)
			equal(t, reply.ThreadID, opening.ThreadID)
			e.Topic = model.ChannelTopic{RootID: "post", QuoteChain: true}
			follow, err := d.AcceptChannelEvent("adapter", e, nil)
			check(t, err)
			equal(t, follow.ThreadID, opening.ThreadID)
		})
	}
}

func TestAutoBindUpgradeFrom57(t *testing.T) {
	d, _, p, e := directFixture(t)
	check(t, d.SetAutoBindPolicy("adapter", &p))
	_, err := d.conn.Exec(`ALTER TABLE channel_autobind_policies DROP COLUMN outbound_mode;
 ALTER TABLE channel_autobind_policies DROP COLUMN exec_policy_json;
 DELETE FROM schema_migrations WHERE version=58`)
	check(t, err)
	check(t, d.migrate())
	got, err := d.AutoBindPolicy("adapter")
	check(t, err)
	equal(t, got.OutboundMode, "")
	equal(t, got.ExecPolicy == nil, true)
	p.OutboundMode = "default"
	p.ExecPolicy = &model.ExecutionPolicy{EnvAllowlist: []string{"B", "A", "B"}}
	check(t, d.SetAutoBindPolicy("adapter", &p))
	_, err = d.conn.Exec("DELETE FROM schema_migrations WHERE version=58")
	check(t, err)
	check(t, d.migrate())
	got, err = d.AutoBindPolicy("adapter")
	check(t, err)
	equal(t, got.OutboundMode, "default")
	equal(t, strings.Join(got.ExecPolicy.EnvAllowlist, ","), "A,B")
	r, err := d.AcceptChannelEvent("adapter", e, nil)
	check(t, err)
	equal(t, r.Resolution.Binding.OutboundMode, "legacy")
}
