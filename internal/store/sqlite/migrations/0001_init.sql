-- +goose Up
-- The engine's single DB (0013): registry + config + index + cursors + ingestion
-- watermark + run history + job queue. Latest-only, no revisions (0015).

CREATE TABLE project (
    id          TEXT PRIMARY KEY,             -- vault id
    location    TEXT NOT NULL,                -- filesystem path to the vault
    config_json TEXT NOT NULL DEFAULT '',     -- the ProjectConfig, serialized
    created_at  TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE cursor (
    project    TEXT NOT NULL,
    source_key TEXT NOT NULL,
    token      TEXT NOT NULL,                 -- opaque; ONLY change-token connectors write here
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (project, source_key)
);

CREATE TABLE raw_artifact (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    project       TEXT NOT NULL,
    source_key    TEXT NOT NULL,
    source_type   TEXT NOT NULL,
    source_id     TEXT NOT NULL,              -- source-native item id
    seq           INTEGER NOT NULL,           -- monotonic write sequence; bumped on each update (0011/0015)
    fetched_at    TIMESTAMP NOT NULL,
    occurred_at   TIMESTAMP,
    mime          TEXT NOT NULL DEFAULT '',
    content_hash  TEXT NOT NULL,              -- hash of the SOURCE (pre-transform) bytes (0007)
    payload_path  TEXT NOT NULL,
    title         TEXT NOT NULL DEFAULT '',   -- optional human label (ArtifactRef.Title)
    metadata_json TEXT NOT NULL DEFAULT '',
    UNIQUE (project, source_key, source_id)   -- latest-only: one row per item (0015)
);

CREATE TABLE source_cache (
    raw_artifact_id INTEGER NOT NULL REFERENCES raw_artifact(id) ON DELETE CASCADE,
    transformer     TEXT NOT NULL,
    path            TEXT NOT NULL,            -- engine-side path to the pre-transform bytes
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE ingest_watermark (
    project    TEXT PRIMARY KEY,
    seq        INTEGER NOT NULL,              -- last-ingested seq; advanced on ACK (0011)
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE run (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    project     TEXT NOT NULL,
    trigger     TEXT NOT NULL DEFAULT '',
    started_at  TIMESTAMP NOT NULL,
    finished_at TIMESTAMP,
    status      TEXT NOT NULL DEFAULT '',
    report_json TEXT NOT NULL DEFAULT ''
);

CREATE TABLE job (
    id          TEXT PRIMARY KEY,
    project     TEXT NOT NULL,
    source_key  TEXT,
    event_id    TEXT UNIQUE,                  -- webhook idempotency (§9)
    status      TEXT NOT NULL,
    enqueued_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    claimed_at  TIMESTAMP,
    attempts    INTEGER NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE job;
DROP TABLE run;
DROP TABLE ingest_watermark;
DROP TABLE source_cache;
DROP TABLE raw_artifact;
DROP TABLE cursor;
DROP TABLE project;
