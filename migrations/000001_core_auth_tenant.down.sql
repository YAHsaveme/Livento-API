DROP POLICY IF EXISTS api_keys_tenant_isolation ON api_keys;
DROP TABLE IF EXISTS api_keys;

DROP POLICY IF EXISTS tenant_members_tenant_isolation ON tenant_members;
DROP TABLE IF EXISTS tenant_members;

DROP TRIGGER IF EXISTS trg_tenants_updated_at ON tenants;
DROP TABLE IF EXISTS tenants;

DROP TABLE IF EXISTS refresh_tokens;

DROP TRIGGER IF EXISTS trg_users_updated_at ON users;
DROP TABLE IF EXISTS users;

DROP FUNCTION IF EXISTS set_updated_at();
DROP EXTENSION IF EXISTS pgcrypto;
