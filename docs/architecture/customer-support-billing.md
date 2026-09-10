# Customer support and billing boundary

## Decision

LIVENTO uses one `customer-service` deployment for the MVP. The service owns public service plans, customer inquiries, support conversations, payment orders and customer subscriptions. Keeping these cohesive flows in one binary reduces minimum compute cost while preserving internal package boundaries.

The frontend never calls an AI model or payment provider directly. It calls `customer-service`; that service supplies approved plan context to the support assistant and creates MoMo checkout sessions with server-held credentials.

## Trust boundaries

- Public inquiry and chat routes are body-limited and rate-limited.
- Guest support access uses a random 256-bit token; only its SHA-256 hash is stored.
- Checkout requires an authenticated user and a fresh database membership check for the requested tenant.
- Price, billing period and plan availability come from `service_plans`, never from browser input.
- A unique tenant idempotency key prevents duplicate payment orders.
- MoMo IPN signatures are compared in constant time. The callback amount and provider order ID must match the locked database order.
- Return-page query parameters are display/navigation hints only. Subscription activation occurs in the same database transaction that records a verified, deduplicated IPN.
- Failed callbacks cannot downgrade an order that is already paid.
- The support assistant receives only the customer's question, recent support messages and active plan data. Missing AI credentials produce an explicit human handoff, not a fabricated answer.

## Data ownership

PostgreSQL remains the source of truth for support and commercial state. No commercial plan or price is seeded by migration because LIVENTO has not supplied approved prices. An empty public plan response is a valid state and the frontend offers consultation instead of invented pricing.

## Scale path

The service is stateless and can scale horizontally. PostgreSQL unique constraints provide cross-instance idempotency. Before high payment volume, add a transactional outbox for notification delivery and move email sending to a worker. Before multi-provider recurring billing, split provider adapters behind the existing `PaymentProvider` interface without changing frontend contracts.
