-- Per-user permission flag for AI-assisted features (e.g., Natural Language Quick-Add).

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS ai_enabled BOOLEAN NOT NULL DEFAULT FALSE;
