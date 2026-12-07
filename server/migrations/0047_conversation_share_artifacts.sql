CREATE TABLE conversation_share_artifacts (
    share_id text NOT NULL REFERENCES conversation_shares(id) ON DELETE CASCADE,
    artifact_id text NOT NULL,
    descriptor json NOT NULL,
    content bytea NOT NULL CHECK (octet_length(content) <= 52428800),
    PRIMARY KEY (share_id, artifact_id)
);
