-- The admin revenue queries filter paid orders by paid_at across all tenants; without this the planner
-- scans the whole payment_orders table for every window.
CREATE INDEX IF NOT EXISTS payment_orders_paid_at_idx ON payment_orders (paid_at) WHERE status = 'paid' AND paid_at IS NOT NULL;
-- The recent-orders list filters and sorts all tenants by creation time, newest first.
CREATE INDEX IF NOT EXISTS payment_orders_created_at_idx ON payment_orders (created_at DESC, id DESC);
