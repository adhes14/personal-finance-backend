-- Enhanced Debt Management: debt_profiles synced table and optional debt link columns on transactions.
-- Cross-table FKs between synced domain tables are intentionally omitted to preserve offline-first
-- batch sync ordering guarantees (matching 001_initial_schema.sql).

CREATE TABLE IF NOT EXISTS debt_profiles (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id UUID NOT NULL,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('planned', 'active', 'settled')),
    principal_amount NUMERIC(24,8) NOT NULL DEFAULT 0,
    annual_interest_rate NUMERIC(12,6) NOT NULL DEFAULT 0,
    term_months SMALLINT NOT NULL CHECK (term_months >= 1),
    schedule_type TEXT NOT NULL CHECK (schedule_type IN ('bullet', 'equal_installments', 'french', 'german', 'interest_only')),
    insurance_mode TEXT NOT NULL DEFAULT 'none' CHECK (insurance_mode IN ('none', 'fixed_monthly', 'percent_of_balance')),
    insurance_value NUMERIC(24,8) NOT NULL DEFAULT 0,
    prepayment_mode TEXT NOT NULL DEFAULT 'reduce_installment' CHECK (prepayment_mode IN ('reduce_installment', 'reduce_term')),
    disbursement_date TIMESTAMPTZ NOT NULL,
    first_payment_date TIMESTAMPTZ NOT NULL,
    disbursement_account_id UUID,
    principal_category_id UUID NOT NULL,
    interest_category_id UUID,
    insurance_category_id UUID,
    link_goal_on_payment BOOLEAN NOT NULL DEFAULT TRUE,
    auto_sync_plan BOOLEAN NOT NULL DEFAULT TRUE,
    settled_at TIMESTAMPTZ,
    note TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    deleted_at TIMESTAMPTZ,
    server_updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_debt_profiles_user_sync
    ON debt_profiles (user_id, server_updated_at);

ALTER TABLE transactions
    ADD COLUMN IF NOT EXISTS debt_profile_id UUID,
    ADD COLUMN IF NOT EXISTS debt_payment_group_id UUID,
    ADD COLUMN IF NOT EXISTS debt_component TEXT
        CHECK (debt_component IS NULL OR debt_component IN ('disbursement', 'principal', 'interest', 'insurance'));

CREATE INDEX IF NOT EXISTS idx_transactions_user_debt_profile
    ON transactions (user_id, debt_profile_id)
    WHERE debt_profile_id IS NOT NULL;
