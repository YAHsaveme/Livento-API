-- Development rollback only: drops the profile data and the audit trail. In production keep 000057 and roll the
-- application back (the tables are additive and unused by older code).
DROP TABLE IF EXISTS tenant_audit_events;
DROP FUNCTION IF EXISTS tenant_audit_events_append_only();
DROP TABLE IF EXISTS tenant_profiles;
