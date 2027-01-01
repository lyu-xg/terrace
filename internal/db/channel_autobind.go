package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const autoBindRunningModeVersion = 45
const autoBindTopicModeVersion = 51

func migrateAutoBind(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE channel_autobind_policies (
 adapter_id TEXT PRIMARY KEY, template_project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 name TEXT NOT NULL, owner_ids TEXT NOT NULL, tenant_keys TEXT NOT NULL,
 hourly_limit INTEGER NOT NULL CHECK(hourly_limit>0), reset_session INTEGER NOT NULL, revision TEXT NOT NULL);
 CREATE TABLE channel_autobind_audit(adapter_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
 project_id TEXT NOT NULL, binding_id TEXT PRIMARY KEY, created_project INTEGER NOT NULL,
 reset_session INTEGER NOT NULL, bound_at_ns INTEGER NOT NULL);
 CREATE INDEX channel_autobind_hour ON channel_autobind_audit(adapter_id,bound_at_ns) WHERE created_project=1;
 CREATE TABLE channel_autobind_disabled(adapter_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
 PRIMARY KEY(adapter_id,conversation_id));
 INSERT OR IGNORE INTO channel_autobind_disabled SELECT adapter_id,conversation_id FROM channel_bindings WHERE disabled_at!='';
 CREATE TRIGGER channel_autobind_on_disable AFTER UPDATE OF disabled_at ON channel_bindings WHEN NEW.disabled_at!=''
 BEGIN INSERT OR IGNORE INTO channel_autobind_disabled VALUES(NEW.adapter_id,NEW.conversation_id); END;`)
	return err
}

const autoBindPolicyVersion = 58

func migrateAutoBindPolicy(tx *sql.Tx) error {
	if err := addColumn(tx, "channel_autobind_policies", "outbound_mode", "TEXT NOT NULL DEFAULT '' CHECK(outbound_mode IN ('','default','explicit'))"); err != nil {
		return err
	}
	return addColumn(tx, "channel_autobind_policies", "exec_policy_json", "TEXT NOT NULL DEFAULT ''")
}

func (d *Database) AutoBindPolicy(adapter string) (*model.AutoBindPolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return autoBindPolicy(d.conn, adapter)
}

func autoBindPolicy(q queryer, adapter string) (*model.AutoBindPolicy, error) {
	var p model.AutoBindPolicy
	var tenants, owners, policy string
	err := q.QueryRow(`SELECT template_project,name,owner_ids,tenant_keys,hourly_limit,reset_session,running_mode,topic_mode,outbound_mode,exec_policy_json
 FROM channel_autobind_policies WHERE adapter_id=?`, adapter).Scan(
		&p.TemplateProject, &p.Name, &owners, &tenants, &p.HourlyLimit, &p.ResetSession, &p.RunningMode, &p.TopicMode, &p.OutboundMode, &policy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(owners), &p.OwnerIDs); err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(tenants), &p.TenantKeys); err != nil {
		return nil, err
	}
	if p.ExecPolicy, err = decodeExecPolicy(policy); err != nil {
		return nil, err
	}
	p.RunningMode = defaultString(p.RunningMode, "queue")
	return &p, nil
}

func (d *Database) SetAutoBindPolicy(adapter string, p *model.AutoBindPolicy) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.TrimSpace(adapter) == "" {
		return model.ErrChannelInput
	}
	if p == nil {
		_, err := d.conn.Exec("DELETE FROM channel_autobind_policies WHERE adapter_id=?", adapter)
		return err
	}
	switch p.OutboundMode {
	case "", "default", "explicit":
	default:
		return fmt.Errorf("%w: outbound_mode must be default or explicit", model.ErrChannelInput)
	}
	policy, _, err := encodeExecPolicy(p.ExecPolicy)
	if err != nil {
		return fmt.Errorf("%w: %v", model.ErrChannelInput, err)
	}
	topicMode := defaultString(p.TopicMode, "shared")
	if topicMode != "shared" && !routesTopics(topicMode) {
		return fmt.Errorf("%w: topic_mode must be shared, per_topic or on_reply", model.ErrChannelInput)
	}
	runningMode := defaultString(p.RunningMode, "queue")
	if runningMode != "queue" && runningMode != "steer" {
		return fmt.Errorf("%w: running_mode must be queue or steer", model.ErrChannelInput)
	}
	const placeholder = "{conversation_id}"
	prefix, suffix, found := strings.Cut(p.Name, placeholder)
	if !found || strings.ContainsAny(prefix+suffix, "{}") || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 ||
		strings.TrimSpace(p.Name) != p.Name || utf8.RuneCountInString(p.Name) > 120 || len(p.TenantKeys) == 0 || p.HourlyLimit < 1 {
		return fmt.Errorf("%w: expected a name with {conversation_id}, tenant keys and a positive hourly limit", model.ErrChannelInput)
	}
	for _, ids := range [][]string{p.OwnerIDs, p.TenantKeys} {
		for _, id := range ids {
			if id == "" || strings.TrimSpace(id) != id {
				return model.ErrChannelInput
			}
		}
	}
	project, err := getProject(d.conn, p.TemplateProject)
	if err != nil {
		return err
	}
	if project == nil {
		return fmt.Errorf("%w: unknown template project", model.ErrChannelInput)
	}
	owners, _ := json.Marshal(nonNil(p.OwnerIDs))
	tenants, _ := json.Marshal(p.TenantKeys)
	_, err = d.conn.Exec(`INSERT INTO channel_autobind_policies(adapter_id,template_project,name,owner_ids,tenant_keys,hourly_limit,reset_session,revision,running_mode,topic_mode,outbound_mode,exec_policy_json)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(adapter_id) DO UPDATE SET
 template_project=excluded.template_project,name=excluded.name,owner_ids=excluded.owner_ids,
 tenant_keys=excluded.tenant_keys,hourly_limit=excluded.hourly_limit,reset_session=excluded.reset_session,
 revision=excluded.revision,running_mode=excluded.running_mode,topic_mode=excluded.topic_mode,
 outbound_mode=excluded.outbound_mode,exec_policy_json=excluded.exec_policy_json`,
		adapter, p.TemplateProject, p.Name, string(owners), string(tenants), p.HourlyLimit, p.ResetSession, newID("policy"), runningMode, topicMode, p.OutboundMode, policy)
	return err
}

func (d *Database) ResolveChannelConversation(adapter string, chat model.ChannelConversation, sender model.ChannelSender, ready model.ChannelAdmissionCheck) (model.ChannelResolution, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.ChannelResolution, error) {
		return resolveChannelConversation(tx, adapter, chat, sender, ready)
	})
}

func resolveChannelConversation(tx *sql.Tx, adapter string, chat model.ChannelConversation, sender model.ChannelSender, ready model.ChannelAdmissionCheck) (model.ChannelResolution, error) {
	var result model.ChannelResolution
	b, err := activeBinding(tx, adapter, chat.ID)
	if err != nil || b != nil {
		return model.ChannelResolution{Binding: b}, err
	}
	if chat.Kind != "direct" || sender.Tenant != "internal" || sender.TenantKey == "" {
		return result, nil
	}
	p, err := autoBindPolicy(tx, adapter)
	if err != nil || p == nil || !slices.Contains(p.TenantKeys, sender.TenantKey) {
		return result, err
	}
	var disabled bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM channel_autobind_disabled WHERE adapter_id=? AND conversation_id=?)", adapter, chat.ID).Scan(&disabled); err != nil || disabled {
		return result, err
	}
	name := strings.Replace(p.Name, "{conversation_id}", chat.ID, 1)
	if strings.TrimSpace(chat.ID) != chat.ID || chat.ID == "" || strings.IndexFunc(chat.ID, unicode.IsControl) >= 0 || len(chat.ID) > 1024 {
		return result, model.ErrChannelInput
	}
	project, err := projectNamed(tx, name)
	if err != nil {
		return result, err
	}
	var coord *model.Thread
	admittedAt := time.Now()
	if project == nil {
		if utf8.RuneCountInString(name) > 120 {
			result.AwaitingBinding = true
			return result, recordChannelDiscovery(tx, adapter, chat)
		}
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM channel_autobind_audit WHERE adapter_id=? AND created_project=1 AND bound_at_ns>?", adapter, admittedAt.Add(-time.Hour).UnixNano()).Scan(&count); err != nil {
			return result, err
		}
		if count >= p.HourlyLimit {
			return result, model.ErrAutoBindLimit
		}
		template, err := getProject(tx, p.TemplateProject)
		if err != nil {
			return result, err
		}
		source, err := defaultCoordinator(tx, p.TemplateProject)
		if err != nil {
			return result, err
		}
		if template == nil || source == nil {
			return result, fmt.Errorf("%w: missing template Coordinator", model.ErrChannelInput)
		}
		// Coordinator turns synchronize cwd with the project workspace at launch.
		workdir := defaultString(source.Workdir, template.WorkspacePath)
		project, coord, err = insertProject(tx, model.Project{
			ExecPolicy: template.ExecPolicy,
			Name:       name, WorkspacePath: workdir, CustomInstructions: template.CustomInstructions, ApprovalMode: template.ApprovalMode,
			CoordinatorDriver: source.Driver, CoordinatorModel: source.Model, CoordinatorEffort: source.Effort,
			CoordinatorRunningMode: template.CoordinatorRunningMode,
			CoordinatorFallback:    template.CoordinatorFallback, WorkerFallback: template.WorkerFallback,
			WorkerDriver: template.WorkerDriver, WorkerModel: template.WorkerModel, WorkerEffort: template.WorkerEffort,
		}, source.WorkspaceMode, workdir)
		if err != nil {
			return result, err
		}
		result.NewProject = project
	} else {
		coord, err = defaultCoordinator(tx, project.ID)
		if err != nil {
			return result, err
		}
		if coord == nil {
			return result, model.ErrChannelConflict
		}
	}
	if ready != nil {
		if err := ready(project.ID, coord.ID, true); err != nil {
			return result, err
		}
	}
	outbound := p.OutboundMode
	if outbound == "default" {
		outbound = "legacy" // Schema 57 binding spelling for automatic delivery.
	}
	b, reset, err := createChannelBinding(tx, model.ChannelBinding{
		OutboundMode: outbound, ExecPolicy: p.ExecPolicy,
		ProjectID: project.ID, ThreadID: coord.ID, AdapterID: adapter, ConversationID: chat.ID,
		ConversationKind: "direct", OwnerIDs: p.OwnerIDs, TopicMode: p.TopicMode, RunningMode: p.RunningMode,
	}, p.ResetSession)
	if err != nil {
		return result, err
	}
	_, err = tx.Exec("INSERT INTO channel_autobind_audit VALUES(?,?,?,?,?,?,?)", adapter, chat.ID, project.ID, b.ID, result.NewProject != nil, reset, admittedAt.UnixNano())
	result.Binding = b
	result.Bound = true
	return result, err
}

func (d *Database) AdapterDiscoveries(adapter string) ([]model.AdapterDiscovery, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.AdapterDiscovery, error) {
		var item model.AdapterDiscovery
		err := s.Scan(&item.ID, &item.Kind, &item.Title, &item.LastSeen)
		return item, err
	}, `SELECT conversation_id,kind,title,last_seen FROM channel_discoveries
 WHERE adapter_id=? AND last_seen>? ORDER BY last_seen DESC,conversation_id`, adapter, discoveryCutoff())
}
