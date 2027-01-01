-- Support directional annual plans (e.g., investment inflows/withdrawals vs outflows/contributions)
ALTER TABLE annual_plans
    ADD COLUMN IF NOT EXISTS flow_direction TEXT NOT NULL DEFAULT 'default'
    CHECK (flow_direction IN ('default', 'inflow', 'outflow'));

-- Preserve offline-first guarantee on monthly_closings by dropping cross-table FK
ALTER TABLE monthly_closings
    DROP CONSTRAINT IF EXISTS monthly_closings_savings_transaction_id_fkey;

-- Add V3 real-cashflow snapshot fields to monthly_closings
ALTER TABLE monthly_closings
    ADD COLUMN IF NOT EXISTS schema_version SMALLINT NOT NULL DEFAULT 2,
    ADD COLUMN IF NOT EXISTS opening_savings NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS income_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS expense_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS debt_inflow_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS debt_outflow_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS investment_inflow_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS investment_outflow_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS adjustments_actual NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS closing_savings NUMERIC(24,8) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS reconciled_at_close BOOLEAN NOT NULL DEFAULT FALSE;
