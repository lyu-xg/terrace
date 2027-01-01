package db

import (
	"reflect"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeExecPolicyMigration(t *testing.T, d *Database) {
	t.Helper()
	removeOutboundModeMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE projects DROP COLUMN exec_policy_json;
 ALTER TABLE channel_bindings DROP COLUMN exec_policy_json;
 DELETE FROM schema_migrations WHERE version=56`)
	check(t, err)
}

func TestExecPolicyUpgradeFrom55(t *testing.T) {
	d, b, _ := channelFixture(t)
	removeExecPolicyMigration(t, d)
	var v int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v))
	equal(t, v, 55)
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v))
	equal(t, v, autoBindPolicyVersion)
	p, err := d.GetProject(b.ProjectID)
	check(t, err)
	got, err := d.GetChannelBinding(b.ProjectID, b.ID)
	check(t, err)
	if p.ExecPolicy != nil || got.ExecPolicy != nil || got.ThreadID != b.ThreadID {
		t.Fatal("legacy rows changed")
	}
}

func TestExecPolicyBindingOrderAndTaskOwner(t *testing.T) {
	d, first, event := channelFixture(t)
	p := first.ProjectID
	peer, err := d.CreateThread(model.Thread{ProjectID: p, Role: "coordinator"})
	check(t, err)
	second, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p, ThreadID: peer.ID, ConversationID: "peer", AdapterID: "mock", ConversationKind: "group"}, false)
	check(t, err)
	if first.ID > second.ID {
		first, second = second, first
	}
	for _, b := range []*model.ChannelBinding{first, second} {
		policy := &model.ExecutionPolicy{EnvMode: "allowlist", RunnerBridge: "pool", SandboxMode: "bwrap", EnvAllowlist: []string{b.ID}, EnvSet: map[string]string{"SOURCE": b.ID}}
		check(t, d.ConfigureChannelBinding(p, b.ID, nil, nil, nil, false, policy))
	}
	for _, explicit := range []string{"", first.ID} {
		got, err := d.ChannelExecutionPolicy(p, second.ThreadID, explicit, first.ThreadID)
		check(t, err)
		want := second.ID
		if explicit != "" {
			want = explicit
		}
		if got == nil || got.EnvMode != "allowlist" || got.EnvAllowlist != nil || got.EnvSet["SOURCE"] != want {
			t.Fatal("binding order or intersection changed")
		}
	}
	repos, err := d.ListProjectRepos(p)
	check(t, err)
	task, err := d.CreateProjectTask(model.ProjectTask{ProjectID: p, OwnerThreadID: first.ThreadID, RepoID: repos[0].ID, Spec: []byte("{}")})
	check(t, err)
	writer, err := d.CreateThread(model.Thread{ProjectID: p})
	check(t, err)
	reviewer, err := d.CreateThread(model.Thread{ProjectID: p})
	check(t, err)
	_, err = d.conn.Exec("UPDATE project_tasks SET worker_thread_id=? WHERE id=?", writer.ID, task.ID)
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO project_task_attempts(id,task_id,generation,stage,round,state,thread_id,started_at)
 VALUES ('stage_review',?,1,'independent_review',0,'running',?,?)`, task.ID, reviewer.ID, now())
	check(t, err)
	event.Conversation.ID = first.ConversationID
	event.Topic = model.ChannelTopic{}
	delivery, err := d.AcceptChannelEvent(first.AdapterID, event, nil)
	check(t, err)
	if delivery.ThreadID != first.ThreadID {
		t.Fatal("expected delivery to the task owner")
	}
	check(t, d.ConfigureChannelBinding(p, first.ID, nil, nil, nil, true))
	for _, w := range []*model.Thread{writer, reviewer} {
		got, err := d.ChannelExecutionPolicy(p, w.ID, "")
		check(t, err)
		if got == nil || got.RunnerBridge != "pool" || got.SandboxMode != "bwrap" || got.EnvSet["SOURCE"] != first.ID {
			t.Fatal("unparented stage lost task owner binding")
		}
	}
}

func TestExecPolicyCRUD(t *testing.T) {
	d := openTestDB(t)
	policy := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"Z", "A", "Z"}, EnvSet: map[string]string{"X": "ok"}, Unrestricted: new(false)}
	want, err := policy.Normalize()
	check(t, err)
	p, c, err := d.CreateProject(model.Project{Name: "policy", WorkspacePath: t.TempDir(), ExecPolicy: policy})
	check(t, err)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, ConversationID: "test", AdapterID: "test", ConversationKind: "direct", ExecPolicy: policy}, false)
	check(t, err)
	assert := func(got *model.ExecutionPolicy) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatal("policy mismatch")
		}
	}
	assert(p.ExecPolicy)
	assert(b.ExecPolicy)
	_, err = d.UpdateProject(p.ID, model.ProjectPatch{Name: new("edited")})
	check(t, err)
	check(t, d.ConfigureChannelBinding(p.ID, b.ID, nil, new("steer"), nil, false))
	ps, err := d.ListProjects()
	check(t, err)
	assert(ps[0].ExecPolicy)
	bs, err := d.ListChannelBindings(p.ID, "")
	check(t, err)
	assert(bs[0].ExecPolicy)
	for _, args := range [][2]string{{c.ID, ""}, {"other", b.ID}} {
		got, err := d.ChannelExecutionPolicy(p.ID, args[0], args[1])
		check(t, err)
		assert(got)
	}
	bad := &model.ExecutionPolicy{EnvMode: "unknown"}
	if _, err = d.UpdateProject(p.ID, model.ProjectPatch{ExecPolicy: bad}); err == nil {
		t.Fatal("invalid project")
	}
	if d.ConfigureChannelBinding(p.ID, b.ID, nil, nil, nil, false, bad) == nil {
		t.Fatal("invalid binding")
	}
	for _, next := range []*model.ExecutionPolicy{{}, policy} {
		want, err = next.Normalize()
		check(t, err)
		updated, err := d.UpdateProject(p.ID, model.ProjectPatch{ExecPolicy: next})
		check(t, err)
		assert(updated.ExecPolicy)
		check(t, d.ConfigureChannelBinding(p.ID, b.ID, nil, nil, nil, false, next))
		got, err := d.GetChannelBinding(p.ID, b.ID)
		check(t, err)
		assert(got.ExecPolicy)
	}
	check(t, d.ConfigureChannelBinding(p.ID, b.ID, nil, nil, nil, true))
	got, err := d.ChannelExecutionPolicy(p.ID, c.ID, b.ID)
	check(t, err)
	assert(got)
	got, err = d.ChannelExecutionPolicy(p.ID, c.ID, "")
	check(t, err)
	if got != nil {
		t.Fatal("disabled binding applied without explicit delivery")
	}
}

func TestDisabledBindingIsolationWithoutInbound(t *testing.T) {
	d, b, _ := channelFixture(t)
	policy := &model.ExecutionPolicy{RunnerBridge: "isolated", SandboxMode: "bwrap"}
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, false, policy))
	sent, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "Opening", IdempotencyKey: "open", Send: &model.ChannelSendOptions{}}, nil)
	check(t, err)
	recorded, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "mirrored", BindingID: b.ID, Content: "Record", TopicID: "topic", PlatformMessageID: "record"}, nil)
	check(t, err)
	if !sent.Created || !recorded.Created || sent.ThreadID == recorded.ThreadID {
		t.Fatal("expected two topic threads")
	}
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_events").Scan(&n))
	equal(t, n, 0)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	assert := func(id string) {
		t.Helper()
		got, err := d.ChannelExecutionPolicy(b.ProjectID, id, "")
		check(t, err)
		if got == nil || got.RunnerBridge != policy.RunnerBridge || got.SandboxMode != policy.SandboxMode {
			t.Fatalf("thread %s lost isolation: %+v", id, got)
		}
	}
	assert(b.ThreadID)
	assert(sent.ThreadID)
	assert(recorded.ThreadID)
	// Exercise each surviving link independently, including a topic without an alias.
	_, err = d.conn.Exec("DELETE FROM channel_keys WHERE thread_id=?", sent.ThreadID)
	check(t, err)
	_, err = d.conn.Exec("DELETE FROM channel_outbound_keys WHERE thread_id=?", recorded.ThreadID)
	check(t, err)
	assert(sent.ThreadID)
	assert(recorded.ThreadID)
	// The retained foreign key must not prevent deleting a retired desk.
	desk, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Retired"})
	check(t, err)
	retired, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: b.ProjectID, ThreadID: desk.ID, AdapterID: "mock", ConversationID: "retired", ConversationKind: "direct", ExecPolicy: policy}, false)
	check(t, err)
	check(t, d.ConfigureChannelBinding(b.ProjectID, retired.ID, nil, nil, nil, true))
	assert(desk.ID)
	deleted, err := d.DeleteThread(desk.ID)
	check(t, err)
	equal(t, deleted, true)
}

func TestTurnIdentityPolicyStorage(t *testing.T) {
	d, b, _ := channelFixture(t)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	a := &model.ExecutionPolicy{TurnIdentityAudience: "project"}
	_, err := d.UpdateProject(b.ProjectID, model.ProjectPatch{ExecPolicy: a})
	check(t, err)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, false, &model.ExecutionPolicy{TurnIdentityAudience: "channel"}))
	p, err := d.GetProject(b.ProjectID)
	check(t, err)
	q, err := d.ChannelExecutionPolicy(b.ProjectID, b.ThreadID, b.ID)
	check(t, err)
	if p.ExecPolicy.TurnIdentityAudience != "project" || q.TurnIdentityAudience != "channel" || model.MergeExecutionPolicy(p.ExecPolicy, q).Validate() == nil {
		t.Fatal("lost audience conflict")
	}
}
