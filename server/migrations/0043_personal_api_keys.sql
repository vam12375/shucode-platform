ALTER TABLE personal_accounts ADD CONSTRAINT personal_accounts_user_team_unique UNIQUE (user_id, team_id);

CREATE TABLE personal_api_keys (
  id uuid PRIMARY KEY,
  user_id uuid NOT NULL,
  billing_account_id uuid NOT NULL,
  name text NOT NULL,
  token_hash text NOT NULL UNIQUE,
  token_hint text NOT NULL,
  created_at timestamptz NOT NULL,
  expires_at timestamptz,
  revoked_at timestamptz,
  last_used_at timestamptz,
  FOREIGN KEY (user_id, billing_account_id) REFERENCES personal_accounts (user_id, team_id) ON DELETE RESTRICT
);
CREATE INDEX personal_api_keys_user_idx ON personal_api_keys (user_id, created_at DESC, id DESC);

ALTER TABLE quota_reservations
  ADD COLUMN api_key_id uuid REFERENCES personal_api_keys(id) ON DELETE RESTRICT,
  ADD CONSTRAINT quota_reservations_api_key_exclusive CHECK (
    api_key_id IS NULL OR (postpaid AND billing_binding_id IS NULL AND billing_device_token_id IS NULL)
  );
DROP INDEX quota_reservations_team_request_unique;
CREATE UNIQUE INDEX quota_reservations_team_request_unique
  ON quota_reservations (team_id, request_id) WHERE api_key_id IS NULL;
CREATE UNIQUE INDEX quota_reservations_api_key_request_unique
  ON quota_reservations (api_key_id, request_id) WHERE api_key_id IS NOT NULL;

ALTER TABLE usage_records
  ADD COLUMN api_key_id uuid REFERENCES personal_api_keys(id) ON DELETE RESTRICT,
  ADD CONSTRAINT usage_records_api_key_exclusive CHECK (
    api_key_id IS NULL OR (billing_binding_id IS NULL AND device_token_id IS NULL)
  );
CREATE INDEX usage_records_api_key_created_idx
  ON usage_records (api_key_id, created_at DESC, id DESC) WHERE api_key_id IS NOT NULL;

ALTER TABLE pending_settlements
  ADD COLUMN api_key_id uuid REFERENCES personal_api_keys(id) ON DELETE RESTRICT,
  ADD CONSTRAINT pending_settlements_api_key_exclusive CHECK (
    api_key_id IS NULL OR (billing_binding_id IS NULL AND device_token_id IS NULL)
  );
