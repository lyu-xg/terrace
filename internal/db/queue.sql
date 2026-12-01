CREATE TABLE IF NOT EXISTS queued_turns (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
    sender_role TEXT NOT NULL DEFAULT 'user',
    author_label TEXT NOT NULL DEFAULT 'You',
    content TEXT NOT NULL DEFAULT '',
    attachment_ids_json TEXT NOT NULL DEFAULT '[]',
    driver TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    effort TEXT NOT NULL DEFAULT '',
    effort_set INTEGER NOT NULL DEFAULT 0,
    mode TEXT NOT NULL DEFAULT 'queue',
    notify_coordinator_on_done INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    reply_to_json TEXT NOT NULL DEFAULT ''
);

-- SQLite implicitly stores rowid as the last key of this index.
CREATE INDEX IF NOT EXISTS idx_queued_turns_thread ON queued_turns(thread_id);
