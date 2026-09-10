DROP POLICY IF EXISTS customer_subscriptions_tenant_isolation ON customer_subscriptions;
DROP POLICY IF EXISTS payment_orders_tenant_isolation ON payment_orders;
DROP TABLE IF EXISTS customer_subscriptions;
DROP TABLE IF EXISTS payment_webhook_events;
DROP TABLE IF EXISTS payment_orders;
DROP TABLE IF EXISTS support_messages;
DROP TABLE IF EXISTS support_conversations;
DROP TABLE IF EXISTS customer_inquiries;
DROP TABLE IF EXISTS service_plans;
