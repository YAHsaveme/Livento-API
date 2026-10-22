-- Reapplying after evidence-preserving down is supported.
-- Existing accounts are NOT silently marked verified or consenting.
ALTER TABLE users ADD COLUMN IF NOT EXISTS email_verified_at timestamptz,
 ADD COLUMN IF NOT EXISTS legal_version text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS account_legal_consents (
 user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 version text NOT NULL CHECK (length(version) BETWEEN 1 AND 64),
 accepted_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(user_id,version)
);
CREATE TABLE IF NOT EXISTS account_email_verifications (
 user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 email text NOT NULL,
 token_hash text NOT NULL,
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 5),
 sent_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 expires_at timestamptz NOT NULL
);
