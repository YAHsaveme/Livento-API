# AI Product And Viewer Context

This document describes the backend-owned database and runtime contract used to
send product and viewer context to the AI Runtime.

## Goal

Livento must never let the AI Runtime invent product price, stock, promotion,
warranty, shipping, or user-specific claims. The backend is the source of truth:
it reads tenant-scoped product and viewer records, builds a compact context
payload, stores an audit snapshot, then sends that payload to the AI Runtime.

## Data Ownership

- `product_catalog_items`: tenant product master data and AI visibility.
- `product_variants`: variant-level SKU, price, compare-at price, inventory
  policy, and option values.
- `product_inventory_snapshots`: time-series inventory facts from commerce,
  ERP, manual import, or TikTok/TTS connectors.
- `product_claims`: approved product facts the AI is allowed to use.
- `product_media_assets`: product images, videos, manuals, certificates.
- `stream_session_products`: products selected for a live stream, including live
  price or promotion overrides.
- `viewer_profiles`: pseudonymous platform viewer profile by tenant/platform.
- `viewer_product_signals`: recent viewer-product behavior signals.
- `ai_context_snapshots`: immutable request context snapshots for audit/replay.
- `ai_context_snapshot_products`: product links for context analytics.

All tenant-owned tables have `tenant_id`, indexes for tenant filtering, and row
level security policies consistent with existing Livento migrations.

## Runtime Flow

1. `platform-connector-service` publishes a normalized chat event.
2. `ai-connector-service` normalizes and validates the event.
3. The AI context builder resolves product references from message metadata:
   `product_id`, `product_ids`, `product.sku`, `commerce.product_id`,
   `livento.product_ids`, and similar keys.
4. If product refs are missing, it falls back to `stream_session_products`.
5. It loads viewer context by `tenant_id + platform + platform_user_id`.
6. It omits viewer context when `ai_consent_status = opted_out`.
7. It stores `ai_context_snapshots` with a SHA-256 context hash.
8. It sends `LiveChatInputRequest.context` to the AI Runtime.

The idempotency semantic hash intentionally excludes the context snapshot
timestamp, while the full request payload still stores the context for audit.
This prevents duplicate/retry conflicts caused only by `generated_at`.

## Guardrails Sent To AI

The context payload includes explicit guardrails:

- Use `livento_backend_product_catalog` as the authoritative source.
- Do not claim price, stock, promotion, or policy details when missing.
- Treat unknown viewers as anonymous.
- Do not infer private attributes.
- Use only approved product claims.
- Exclude tokens, email, phone, address, payment, and platform credentials.

## Environment Flags

- `AI_CONTEXT_ENABLED=true`: enables the context builder.
- `AI_CONTEXT_ALLOW_AI_WITHOUT_CONTEXT=false`: fail safe when context building
  fails.
- `AI_CONTEXT_MAX_PRODUCTS=5`: max products in a runtime context.
- `AI_CONTEXT_CLAIMS_PER_PRODUCT=6`: approved claims per product.
- `AI_CONTEXT_VARIANTS_PER_PRODUCT=4`: variants per product.
- `AI_CONTEXT_VIEWER_SIGNAL_LIMIT=5`: recent viewer signals.
- `AI_CONTEXT_SNAPSHOT_TTL=720h`: snapshot expiration window.

## Release Checklist

- Run migration `000015_product_user_ai_context`.
- Seed or import active products with `ai_visibility != hidden`.
- Approve product claims before live usage.
- Attach products to a stream through `stream_session_products` or pass
  product refs in chat metadata.
- Keep `AI_CONTEXT_ALLOW_AI_WITHOUT_CONTEXT=false` in production.
- Monitor `context_build_failed` results in `ai-connector-service` logs.
