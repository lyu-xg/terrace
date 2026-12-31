CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    workspace_path TEXT NOT NULL,
    extra_dirs_json TEXT NOT NULL DEFAULT '[]',
    custom_instructions TEXT NOT NULL DEFAULT '',
    coordinator_driver TEXT NOT NULL DEFAULT 'claude',
    coordinator_model TEXT NOT NULL DEFAULT '',
    worker_driver TEXT NOT NULL DEFAULT 'claude',
    worker_model TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    approval_mode TEXT NOT NULL DEFAULT 'standard',
    theme_color TEXT NOT NULL DEFAULT '',
    coordinator_running_mode TEXT NOT NULL DEFAULT 'steer',
    coordinator_effort TEXT NOT NULL DEFAULT '',
    worker_effort TEXT NOT NULL DEFAULT '',
    exec_policy_json TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS threads (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    parent_thread_id TEXT,
    role TEXT NOT NULL DEFAULT 'worker',
    title TEXT NOT NULL,
    brief TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'idle',
    driver TEXT NOT NULL DEFAULT 'claude',
    model TEXT NOT NULL DEFAULT '',
    workspace_mode TEXT NOT NULL DEFAULT 'shared',
    workdir TEXT NOT NULL,
    branch_name TEXT NOT NULL DEFAULT '',
    base_branch TEXT NOT NULL DEFAULT '',
    remote_session_id TEXT NOT NULL DEFAULT '',
    unread_count INTEGER NOT NULL DEFAULT 0,
    total_input_tokens INTEGER NOT NULL DEFAULT 0,
    total_output_tokens INTEGER NOT NULL DEFAULT 0,
    last_summary TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_threads_project ON threads(project_id, role, updated_at DESC);

CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    author_label TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL DEFAULT '',
    tool_calls_json TEXT NOT NULL DEFAULT '[]',
    usage_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'done',
    created_at TEXT NOT NULL,
    reply_to_json TEXT NOT NULL DEFAULT '',
    work_trace_json TEXT NOT NULL DEFAULT '[]',
    worked_ms INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages(thread_id, created_at ASC);

CREATE TABLE IF NOT EXISTS memory_items (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    category TEXT NOT NULL DEFAULT 'notes',
    key TEXT NOT NULL,
    content TEXT NOT NULL,
    author_thread_id TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    UNIQUE(project_id, category, key)
);

CREATE INDEX IF NOT EXISTS idx_memory_project ON memory_items(project_id, category, updated_at DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
    item_id UNINDEXED,
    project_id UNINDEXED,
    category,
    key,
    content
);

CREATE TABLE IF NOT EXISTS library_items (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    filename TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'note',
    mime_type TEXT NOT NULL DEFAULT 'text/markdown',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    file_path TEXT NOT NULL DEFAULT '',
    content_text TEXT NOT NULL DEFAULT '',
    author_thread_id TEXT NOT NULL DEFAULT '',
    tags_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_library_project ON library_items(project_id, updated_at DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS library_fts USING fts5(
    item_id UNINDEXED,
    project_id UNINDEXED,
    title,
    filename,
    tags,
    content_text
);

CREATE TABLE IF NOT EXISTS attachments (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    thread_id TEXT NOT NULL DEFAULT '',
    filename TEXT NOT NULL,
    mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    file_path TEXT NOT NULL,
    is_image INTEGER NOT NULL DEFAULT 0,
    extracted_text TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_attachments_project ON attachments(project_id, created_at DESC);

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

-- Schema 57. Delivery IDs are the binding-scoped causal IDs of inbound turns.
CREATE TABLE IF NOT EXISTS channel_delivery_state (
    binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
    delivery_id TEXT NOT NULL,
    nudge_sent_at TEXT NOT NULL DEFAULT '',
    send_called_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (binding_id, delivery_id)
);

CREATE TABLE IF NOT EXISTS channel_ops_alerts (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
    thread_id TEXT NOT NULL,
    delivery_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    summary TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    acked_at TEXT NOT NULL DEFAULT '',
    UNIQUE (binding_id, message_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_channel_ops_project ON channel_ops_alerts(project_id, created_at, id);
CREATE INDEX IF NOT EXISTS idx_channel_ops_unacked ON channel_ops_alerts(project_id, created_at, id) WHERE acked_at='';
