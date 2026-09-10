# Platform Adapter Router Runbook

## Purpose

The platform adapter router receives livestream events from TikTok, Facebook, YouTube, simulator, API, or custom partner sources and normalizes them into one canonical schema before forwarding AI-routable events into Livento's existing chat ingestion pipeline.

The moderation gate receives the same `livestream.chat.message.received` event contract regardless of the upstream livestream platform. Only `livestream.chat.message.approved` is consumed by the AI connector.

## HTTP Routes

- `POST /livestream/{platform}/events`
- `POST /platforms/{platform}/livestream/events`
- `POST /api/v1/livestream/{platform}/events`
- `POST /api/v1/platforms/{platform}/livestream/events`

Supported `{platform}` values:

- `tiktok`
- `facebook`
- `youtube`
- `api`
- `simulator`
- `custom`

## Preferred Request Envelope

```json
{
  "tenant_id": "tenant-1",
  "session_id": "session-1",
  "platform": "tiktok",
  "event_id": "optional-upstream-event-id",
  "correlation_id": "optional-trace-id",
  "payload": {
    "event_type": "comment",
    "comment_id": "comment-1",
    "comment": "Gia bao nhieu?",
    "user": {
      "open_id": "platform-user-1",
      "nickname": "Mai"
    },
    "product_id": "prod-1"
  },
  "metadata": {
    "campaign_id": "summer-live"
  }
}
```

If `payload` is omitted, the router treats the whole JSON body as the raw platform payload. `tenant_id`, `session_id`, and `stream_id` can also be passed as query string values for simple webhook forwarding.

## Canonical Event Fields

The usecase adapter emits `CanonicalLivestreamEvent` with these core sections:

- Identity: `tenant_id`, `session_id`, `stream_id`, `platform`, `event_id`, `platform_event_id`, `idempotency_key`.
- Message: `message.id`, `message.text`, `message.normalized_text`, `message.language`.
- Viewer: `platform_user_id`, `username`, `display_name`, `avatar_url`, `is_vip`, `is_moderator`.
- Commerce: `product_refs`, `order_id`, `cart_id`.
- Engagement: `gift_id`, `gift_name`, `gift_value`, `like_count`, `share_count`, `follow_count`.
- Routing metadata: `platform_event_type`, `message_type`, `platform_adapter_version`.

## AI Safety Boundary

The router does not forward raw platform payloads to AI. Metadata is sanitized before it is attached to `NormalizedChatMessage`:

- Sensitive keys containing token, secret, password, credential, cookie, authorization, signature, raw, payload, access_key, refresh_key, or private_key are dropped.
- Complex nested metadata is dropped unless the router constructs it explicitly, such as `product_refs`.
- Platform access tokens and webhook signatures must stay inside platform connector boundaries.

## Event Type Mapping

Common upstream values are normalized to:

- `chat_message`
- `question`
- `product_interest`
- `purchase_intent`
- `gift`
- `like`
- `follow`
- `share`
- `stream_status`
- `moderation_flag`
- `unknown`

Events with useful text are routed to AI as chat messages. Gift, like, follow, share, product interest, purchase intent, question, and moderation events can also be routed with synthesized text when needed so AI has one stable input schema.

## Downstream Kafka Topic

Routed events are published through the existing ingestion pipeline to:

- `livestream.chat.message.received`

The ingestion layer owns durable canonical inbox persistence, tenant/session and
platform/account binding, deterministic external-message dedupe, event envelope
creation, bounded publish retries, and Kafka publishing. Delivery is
at-least-once: a crash after Kafka publish but before the inbox is marked
published can replay the same deterministic event ID.

## Dead-letter handling

All shared Kafka consumers use bounded retry configured by:

- `KAFKA_CONSUMER_MAX_ATTEMPTS`;
- `KAFKA_CONSUMER_INITIAL_BACKOFF`;
- `KAFKA_CONSUMER_MAX_BACKOFF`;
- `KAFKA_DLQ_ENABLED` and `KAFKA_DLQ_TOPIC_SUFFIX`.

A handler failure after the final attempt, or an invalid JSON envelope, is
published to `<source-topic>.dlq`. The source offset is committed only after the
DLQ publish succeeds. Each DLQ event has a deterministic ID derived from source
topic, partition, and offset; it carries the original event ID when available,
payload SHA-256, source coordinates, failure stage, and a base64 payload capped
at 256 KiB.

Operational rules:

1. Alert on every non-zero DLQ rate for moderation, AI lifecycle, and billing.
2. Inspect through an authenticated operator workflow; never paste raw viewer or
   provider payload into tickets.
3. Correct the root cause and validate tenant/session binding before replay.
4. Replay with the original idempotency/event ID; never mint a new business event
   ID merely to bypass dedupe.
5. For truncated DLQ payloads, recover the original from the durable provider
   inbox and verify its SHA-256 before replay.
