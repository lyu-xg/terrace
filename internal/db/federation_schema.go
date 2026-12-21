package db

import (
	"database/sql"
	"fmt"
)

const federationVersion = 42

func migrateFederation(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE federation_invites (
    id TEXT PRIMARY KEY,
    slug_hint TEXT NOT NULL DEFAULT '',
    secret_hash TEXT NOT NULL,
    created_by TEXT NOT NULL,
    created_by_subject TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    redeemed_at TEXT NOT NULL DEFAULT '',
    redeemed_by_instance_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE federation_peers (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL,
    instance_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    endpoint_url TEXT NOT NULL,
    public_key_b64 TEXT NOT NULL,
    protocol_version INTEGER NOT NULL DEFAULT 1,
    state TEXT NOT NULL CHECK (state IN ('pairing','active','paused','revoked','revoked_by_remote')),
    allow_private_endpoint INTEGER NOT NULL DEFAULT 0,
    accent_color TEXT NOT NULL DEFAULT '',
    rate_limit_per_hour INTEGER NOT NULL DEFAULT 60,
    last_seen_at TEXT NOT NULL DEFAULT '',
    last_ping_ms INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL,
    created_by_subject TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX idx_fed_peers_slug ON federation_peers(slug) WHERE state NOT IN ('revoked','revoked_by_remote');
CREATE UNIQUE INDEX idx_fed_peers_instance ON federation_peers(instance_id) WHERE state NOT IN ('revoked','revoked_by_remote');

` + federationLinks42 + `
CREATE TABLE federation_exchanges (
    id TEXT NOT NULL,
    link_id TEXT NOT NULL,
    peer_id TEXT NOT NULL REFERENCES federation_peers(id) ON DELETE CASCADE,
    direction TEXT NOT NULL CHECK (direction IN ('outbound','inbound')),
    kind TEXT NOT NULL CHECK (kind IN ('ask','notify')),
    root_correlation_id TEXT NOT NULL,
    hop INTEGER NOT NULL DEFAULT 1,
    max_hops INTEGER NOT NULL DEFAULT 3,
    visited_instances_json TEXT NOT NULL DEFAULT '[]',
    local_thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
    request_message_id TEXT NOT NULL DEFAULT '',
    reply_message_id TEXT NOT NULL DEFAULT '',
    approval_request_id TEXT NOT NULL DEFAULT '',
    payload_body TEXT NOT NULL DEFAULT '',
    payload_sha256 TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL CHECK (state IN (
        'awaiting_approval','queued_outbound','sent_awaiting_reply',
        'inbound_queued','inbound_running','awaiting_reply_approval',
        'reply_queued_outbound','completed','denied','failed','expired','cancelled'
    )),
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (peer_id, id),
    FOREIGN KEY (link_id, peer_id, local_thread_id)
        REFERENCES federation_links(id, peer_id, thread_id) ON DELETE CASCADE
);
CREATE INDEX idx_fed_exchanges_outbox ON federation_exchanges(state, next_attempt_at)
    WHERE state IN ('queued_outbound','reply_queued_outbound');
CREATE INDEX idx_fed_exchanges_link ON federation_exchanges(link_id, created_at);
CREATE INDEX idx_fed_exchanges_peer ON federation_exchanges(peer_id, created_at);
CREATE INDEX idx_fed_exchanges_thread ON federation_exchanges(local_thread_id, state);
CREATE INDEX idx_fed_exchanges_approval ON federation_exchanges(approval_request_id)
    WHERE approval_request_id != '';

CREATE TABLE federation_seen_nonces (
    peer_instance_id TEXT NOT NULL,
    nonce TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    PRIMARY KEY (peer_instance_id, nonce)
);
CREATE INDEX idx_fed_nonces_exp ON federation_seen_nonces(expires_at);

ALTER TABLE messages ADD COLUMN remote_peer_json TEXT NOT NULL DEFAULT '';
`)
	return err
}

const federationPolicyVersion = 50

const federationLinksDDL = `CREATE TABLE federation_links (
    id TEXT PRIMARY KEY,
    peer_id TEXT NOT NULL REFERENCES federation_peers(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
    local_alias TEXT NOT NULL,
    remote_alias TEXT NOT NULL,
    direction TEXT NOT NULL DEFAULT 'bidirectional'
        CHECK (direction IN ('bidirectional','inbound_only','outbound_only')),
    reply_policy TEXT NOT NULL DEFAULT 'require_approval'
        CHECK (reply_policy IN (%s)),
    inbound_mode TEXT NOT NULL DEFAULT 'read_only'
        CHECK (inbound_mode IN (%s)),
    max_hops INTEGER NOT NULL DEFAULT 3 CHECK (max_hops BETWEEN 1 AND 4),
    rate_limit_per_hour INTEGER NOT NULL DEFAULT 20,
    state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active','paused','revoked','revoked_by_remote')),
    created_by TEXT NOT NULL,
    created_by_subject TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX idx_fed_links_inbound ON federation_links(peer_id, local_alias) WHERE state NOT IN ('revoked','revoked_by_remote');
CREATE UNIQUE INDEX idx_fed_links_outbound ON federation_links(thread_id, peer_id, remote_alias) WHERE state NOT IN ('revoked','revoked_by_remote');

CREATE UNIQUE INDEX idx_fed_links_scope ON federation_links(id, peer_id, thread_id);
`

var (
	federationLinks42 = fmt.Sprintf(federationLinksDDL, "'require_approval','auto_allow_replies'", "'read_only','standard'")
	federationLinks50 = fmt.Sprintf(federationLinksDDL, "'require_approval','auto_allow_replies','auto_allow_all'", "'read_only','standard','trusted'")
)

// SQLite cannot change PRAGMA foreign_keys inside the migration transaction.
// Keep enforcement on and save the child rows before DROP TABLE cascades.
// Restore them only after the composite unique index exists again.
func migrateFederationPolicies(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TEMP TABLE saved_fed_links AS SELECT * FROM federation_links;
CREATE TEMP TABLE saved_fed_exchanges AS SELECT * FROM federation_exchanges;
DROP TABLE federation_links;
` + federationLinks50 + `
INSERT INTO federation_links SELECT * FROM saved_fed_links;
INSERT INTO federation_exchanges SELECT * FROM saved_fed_exchanges;
DROP TABLE saved_fed_exchanges;
DROP TABLE saved_fed_links;
`)
	return err
}
