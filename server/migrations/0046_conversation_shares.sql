CREATE TABLE conversation_shares (
    id text PRIMARY KEY,
    owner_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    request_id text NOT NULL,
    title text NOT NULL,
    access_mode text NOT NULL,
    payload_sha256 text NOT NULL,
    artifact_count integer NOT NULL CHECK (artifact_count >= 0),
    code text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    rows_json json,
    integrity_json json,
    UNIQUE (owner_id, request_id),
    CHECK ((rows_json IS NULL) = (integrity_json IS NULL))
);
CREATE INDEX conversation_shares_expiration ON conversation_shares (expires_at);
