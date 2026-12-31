-- Stable system_key identifiers on categories (decoupling Debt Management from English names)
-- and preferred starter-category locale on access requests.

ALTER TABLE categories
    ADD COLUMN IF NOT EXISTS system_key TEXT;

CREATE INDEX IF NOT EXISTS idx_categories_user_system_key
    ON categories (user_id, system_key)
    WHERE system_key IS NOT NULL;

-- Backfill existing financing cost categories across supported starter names.
UPDATE categories
SET system_key = 'financing_costs'
WHERE system_key IS NULL
  AND type = 'expense'
  AND parent_id IS NULL
  AND LOWER(TRIM(name)) IN ('financing costs', 'costos financieros', 'costi di finanziamento');

UPDATE categories
SET system_key = 'loan_interest'
WHERE system_key IS NULL
  AND type = 'expense'
  AND parent_id IS NOT NULL
  AND LOWER(TRIM(name)) IN ('loan interest', 'intereses de préstamos', 'intereses de prestamos', 'interessi sui prestiti');

UPDATE categories
SET system_key = 'debt_insurance'
WHERE system_key IS NULL
  AND type = 'expense'
  AND parent_id IS NOT NULL
  AND LOWER(TRIM(name)) IN ('debt insurance', 'seguro de desgravamen', 'assicurazione sul debito');

ALTER TABLE access_requests
    ADD COLUMN IF NOT EXISTS locale TEXT NOT NULL DEFAULT 'en';
