-- Fresh databases only. Keep outside migrations/ until the offline rebuild
-- and recovery path are available.
CREATE TABLE schema_version (
    version INTEGER PRIMARY KEY,
    applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE commit_history (
    seq INTEGER PRIMARY KEY AUTOINCREMENT CHECK (seq > 0),
    commit_id TEXT NOT NULL UNIQUE CHECK (commit_id <> ''),
    user TEXT NOT NULL,
    timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    message TEXT,
    config_text TEXT NOT NULL,
    config_size_bytes INTEGER GENERATED ALWAYS AS (length(CAST(config_text AS BLOB))) STORED,
    is_rollback BOOLEAN NOT NULL DEFAULT 0,
    source_ip TEXT
);
CREATE INDEX idx_commit_history_timestamp ON commit_history(timestamp DESC);
CREATE INDEX idx_commit_history_user ON commit_history(user, seq DESC);

CREATE TABLE running_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    commit_id TEXT NOT NULL REFERENCES commit_history(commit_id) ON DELETE RESTRICT
);

CREATE TABLE pending_confirmation (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    commit_id TEXT NOT NULL REFERENCES commit_history(commit_id) ON DELETE RESTRICT,
    previous_id TEXT NOT NULL REFERENCES commit_history(commit_id) ON DELETE RESTRICT,
    deadline_ns INTEGER NOT NULL CHECK (typeof(deadline_ns) = 'integer' AND deadline_ns > 0),
    CHECK (commit_id <> previous_id)
);

CREATE TABLE candidate_configs (
    session_id TEXT PRIMARY KEY NOT NULL,
    config_text TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_candidate_configs_updated ON candidate_configs(updated_at DESC);

CREATE TABLE config_locks (
    target TEXT NOT NULL PRIMARY KEY CHECK (target IN ('candidate', 'running')),
    session_id TEXT NOT NULL,
    user TEXT NOT NULL,
    acquired_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    last_activity INTEGER NOT NULL
);
CREATE INDEX idx_config_locks_expires ON config_locks(expires_at);

CREATE TABLE audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    user TEXT NOT NULL,
    session_id TEXT,
    source_ip TEXT,
    correlation_id TEXT,
    action TEXT NOT NULL,
    result TEXT NOT NULL,
    error_code TEXT,
    details TEXT
);
CREATE INDEX idx_audit_log_timestamp ON audit_log(timestamp DESC);
CREATE INDEX idx_audit_log_user ON audit_log(user, timestamp DESC);
CREATE INDEX idx_audit_log_correlation ON audit_log(correlation_id);
CREATE INDEX idx_audit_log_action ON audit_log(action, timestamp DESC);

INSERT INTO schema_version(version) VALUES (3);
