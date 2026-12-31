ALTER TABLE users
    ADD COLUMN IF NOT EXISTS token_version INTEGER NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS monthly_closings (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    year SMALLINT NOT NULL,
    month SMALLINT NOT NULL CHECK (month BETWEEN 1 AND 12),
    base_currency TEXT NOT NULL,
    total_saved_from_budget NUMERIC(24,8) NOT NULL DEFAULT 0,
    total_rolled_over NUMERIC(24,8) NOT NULL DEFAULT 0,
    total_drawn_from_savings NUMERIC(24,8) NOT NULL DEFAULT 0,
    net_result NUMERIC(24,8) NOT NULL DEFAULT 0,
    items_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    savings_transaction_id UUID REFERENCES transactions(id) ON DELETE SET NULL,
    note TEXT NOT NULL DEFAULT '',
    closed_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    deleted_at TIMESTAMPTZ,
    server_updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_monthly_closings_user_server_updated
    ON monthly_closings(user_id, server_updated_at);

CREATE INDEX IF NOT EXISTS idx_monthly_closings_user_period
    ON monthly_closings(user_id, year, month) WHERE deleted_at IS NULL;
