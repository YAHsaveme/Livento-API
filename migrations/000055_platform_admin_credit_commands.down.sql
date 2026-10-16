-- Development rollback only. Do NOT run this where credit commands exist: it discards the command
-- records and their audit events (which are the evidence of who granted what). In production roll the
-- application back and keep the tables. The dedicated NOLOGIN role is kept (a login may be a member).
ALTER TABLE platform_admin_audit DROP CONSTRAINT IF EXISTS platform_admin_audit_route_check;
-- NOT VALID: audit rows written for the new routes stay (the table is append-only).
ALTER TABLE platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check
 CHECK (route IN ('dashboard','unknown','authoring-settings')) NOT VALID;
DROP TRIGGER IF EXISTS platform_admin_credit_commands_guard ON platform_admin_credit_commands;
DROP FUNCTION IF EXISTS platform_admin_credit_commands_guard();
DROP TRIGGER IF EXISTS platform_admin_credit_events_no_truncate ON platform_admin_credit_command_events;
DROP TRIGGER IF EXISTS platform_admin_credit_events_no_edit ON platform_admin_credit_command_events;
DROP TABLE IF EXISTS platform_admin_credit_command_events;
DROP FUNCTION IF EXISTS platform_admin_credit_events_append_only();
DROP TABLE IF EXISTS platform_admin_credit_commands;
