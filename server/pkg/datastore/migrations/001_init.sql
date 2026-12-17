CREATE TABLE IF NOT EXISTS tags (
    name       TEXT NOT NULL,
    version    TEXT NOT NULL,
    root_hash  TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (name, version)
);

CREATE INDEX IF NOT EXISTS idx_tags_name ON tags (name);