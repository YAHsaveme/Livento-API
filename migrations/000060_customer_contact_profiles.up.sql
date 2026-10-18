CREATE TABLE customer_contact_profiles (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    phone_e164 TEXT,
    phone_verified_at TIMESTAMPTZ,
    survey_email_consent TEXT NOT NULL DEFAULT 'unknown'
        CHECK (survey_email_consent IN ('unknown', 'opted_in', 'opted_out')),
    survey_phone_consent TEXT NOT NULL DEFAULT 'unknown'
        CHECK (survey_phone_consent IN ('unknown', 'opted_in', 'opted_out')),
    consent_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (phone_e164 IS NULL OR
        (left(phone_e164, 1) = '+' AND substring(phone_e164 FROM 2) ~ '^[1-9][0-9]{7,14}$')),
    CHECK (phone_verified_at IS NULL OR phone_e164 IS NOT NULL)
);

CREATE TRIGGER trg_customer_contact_profiles_updated_at
BEFORE UPDATE ON customer_contact_profiles
FOR EACH ROW EXECUTE FUNCTION set_updated_at();
