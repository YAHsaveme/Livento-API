-- LOCAL load-test seed (fake data only). :tenants / :sessions / :products are psql variables.
-- Deterministic ids: md5('<kind>-<i>')::uuid, so k6 can derive them without a lookup.
-- Services connect as the table OWNER (like a normal deployment): owners bypass non-FORCEd RLS, FORCEd tables still apply.
DO $$ DECLARE r record; BEGIN
  FOR r IN SELECT tablename FROM pg_tables WHERE schemaname='public' LOOP EXECUTE format('ALTER TABLE public.%I OWNER TO app', r.tablename); END LOOP;
  FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname='public' LOOP EXECUTE format('ALTER SEQUENCE public.%I OWNER TO app', r.sequencename); END LOOP;
END $$;
INSERT INTO users (id,email,password_hash)
  SELECT md5('u-'||i)::uuid, 'u'||i||'@lt.local', 'x' FROM generate_series(1,:tenants) i;
INSERT INTO tenants (id,name,slug,created_by)
  SELECT md5('t-'||i)::uuid, 'lt tenant '||i, 'lt-'||i, md5('u-'||i)::uuid FROM generate_series(1,:tenants) i;
INSERT INTO ai_hosts (id,tenant_id,name)
  SELECT md5('h-'||i)::uuid, md5('t-'||i)::uuid, 'fake host '||i FROM generate_series(1,:tenants) i;
INSERT INTO ai_host_configs (id,ai_host_id,tenant_id,version,status)
  SELECT md5('c-'||i)::uuid, md5('h-'||i)::uuid, md5('t-'||i)::uuid, 1, 'active' FROM generate_series(1,:tenants) i;
INSERT INTO platform_connections (id,tenant_id,platform,external_account_id,status,token_expires_at)
  SELECT md5('p-'||i)::uuid, md5('t-'||i)::uuid, 'facebook', 'fake-page-'||i, 'active', now()+interval '30 days' FROM generate_series(1,:tenants) i;
-- Historic sessions: mix of ended / failed / canceled spread over 30 days.
INSERT INTO stream_sessions (id,tenant_id,ai_host_id,ai_host_config_id,title,platform_account_id,platform_connection_id,platform,status,
                             scheduled_start_at,scheduled_end_at,actual_start_at,actual_end_at,catalog_preparation_mode)
  SELECT md5('s-'||i||'-'||j)::uuid, md5('t-'||i)::uuid, md5('h-'||i)::uuid, md5('c-'||i)::uuid, 'hist '||j, 'fake-page-'||i, md5('p-'||i)::uuid, 'facebook',
         (ARRAY['ended','ended','failed','canceled'])[1+j%4],
         now()-(j||' hours')::interval*7, now()-(j||' hours')::interval*7+interval '1 hour',
         CASE WHEN j%4 IN (0,1,2) THEN now()-(j||' hours')::interval*7 END,
         CASE WHEN j%4 IN (0,1,2) THEN now()-(j||' hours')::interval*7+interval '30 minutes' END,
         'merchant_preparation_required'
  FROM generate_series(1,:tenants) i, generate_series(1,:sessions) j;
INSERT INTO product_catalog_items (id,tenant_id,name,sku,status,ai_summary,created_by)
  SELECT md5('pr-'||i||'-'||j)::uuid, md5('t-'||i)::uuid, 'Fake product '||j, 'SKU-'||i||'-'||j, 'active', 'fake summary '||j, md5('u-'||i)::uuid
  FROM generate_series(1,:tenants) i, generate_series(1,:products) j;
GRANT ALL ON ALL TABLES IN SCHEMA public TO app;
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO app;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA public TO app; -- deviation: prod uses narrower per-service roles
ANALYZE;
