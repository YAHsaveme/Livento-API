CREATE TABLE platform_authoring_policy (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 version integer NOT NULL CHECK (version > 0),
 target_seconds integer NOT NULL CHECK (target_seconds BETWEEN 60 AND 1200),
 full_runs integer NOT NULL CHECK (full_runs BETWEEN 1 AND 10),
 part_runs integer NOT NULL CHECK (part_runs BETWEEN 1 AND 100),
 updated_by text NOT NULL DEFAULT 'migration',
 updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO platform_authoring_policy(singleton,version,target_seconds,full_runs,part_runs) VALUES (true,1,360,3,10);
CREATE TABLE platform_authoring_policy_history (
 version integer PRIMARY KEY, target_seconds integer NOT NULL, full_runs integer NOT NULL,
 part_runs integer NOT NULL, updated_by text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO platform_authoring_policy_history VALUES (1,360,3,10,'migration',now());
REVOKE ALL ON platform_authoring_policy,platform_authoring_policy_history FROM PUBLIC;
ALTER TABLE platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check;
ALTER TABLE platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('dashboard','unknown','authoring-settings'));
DO $$
DECLARE settings_role text := 'platform_admin_settings_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=settings_role) THEN
  EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', settings_role);
 END IF;
 EXECUTE format('GRANT USAGE ON SCHEMA public TO %I',settings_role);
 EXECUTE format('GRANT SELECT,UPDATE ON platform_authoring_policy TO %I',settings_role);
 EXECUTE format('GRANT INSERT ON platform_authoring_policy_history TO %I',settings_role);
END $$;
