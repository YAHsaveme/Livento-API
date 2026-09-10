DROP POLICY IF EXISTS budget_cost_events_tenant_isolation ON budget_cost_events;
DROP POLICY IF EXISTS budget_reservations_tenant_isolation ON budget_reservations;
DROP POLICY IF EXISTS budget_decisions_tenant_isolation ON budget_decisions;
DROP POLICY IF EXISTS budget_policies_tenant_isolation ON budget_policies;

DROP TRIGGER IF EXISTS trg_tenants_default_budget_policy ON tenants;
DROP FUNCTION IF EXISTS create_default_budget_policy();

DROP TABLE IF EXISTS budget_cost_events;
DROP TABLE IF EXISTS budget_reservations;
DROP TABLE IF EXISTS budget_decisions;
DROP TABLE IF EXISTS budget_policies;
