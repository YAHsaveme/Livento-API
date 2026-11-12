-- First workspace name typed at sign-up, kept so e-mail verification can finish in another browser.
ALTER TABLE users ADD COLUMN IF NOT EXISTS pending_workspace_name VARCHAR(255);
