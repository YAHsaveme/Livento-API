# Livento Backend-AI Integration SRS

- Version: v0.2 Consolidated
- Date: 2026-06-09
- Status: Working baseline for backend and AI teams
Source: Consolidates the original DEV Platform SRS, AI Runtime SRS, HLD/SDD/API/Event/Security documents, and the current Jira module plan.

> Implementation update (2026-07-23): Sections 5-6 preserve the original
> target/legacy contract. The current source-backed realtime contract is
> documented in `docs/architecture/ai-runtime-integration.md` and
> `docs/openapi/ai-runtime-integration.openapi.yaml`. In particular, the
> current AI runtime uses `/api/v1/sessions`, path-based `/chat`, `/ingest`,
> `/attach`, `/plan/create`, LiveKit media tokens and a control WebSocket.
> Upstream does not currently implement `/v1/generation/jobs` or
> `/v1/sessions/{id}/input`.

## 1. Purpose

Livento is a multi-tenant AI livestream platform. The backend platform owns tenant identity, workspace permissions, AI host configuration, livestream/session orchestration, third-party platform connectors, usage metering, audit logs and operator controls.

The AI Runtime is a provider service. It receives script/config/context from the backend, generates text/audio/image/frame/video outputs, uploads large artifacts to storage, and reports metadata, progress and usage back to the backend through signed API/webhook events.

The frontend must not call the AI Runtime directly. All customer input and all AI output must pass through the backend platform so tenant isolation, billing, audit, policy and moderation remain enforceable.

## 2. Architecture Position

![Backend AI context](diagrams/backend-ai-context.svg)

### 2.1 Backend Responsibilities

- Authenticate users and authorize workspace access.
- Store tenant, user, role, AI host, script, generation job, stream session, platform connection, usage and audit data.
- Validate customer script/config before sending work to AI.
- Generate signed upload URLs for AI media artifacts.
- Call AI Runtime using authenticated service-to-service API requests.
- Verify every AI webhook signature.
- Deduplicate AI webhook events by `event_id`.
- Persist artifact metadata and usage.
- Publish realtime progress to frontend through SSE.
- Decide whether an AI action suggestion is allowed.
- Execute third-party platform actions only from backend-controlled services.

### 2.2 AI Runtime Responsibilities

- Start, update and stop AI sessions/jobs.
- Receive script, chat, operator instruction and context input from backend.
- Generate text response, audio, image frames and video outputs according to requested capabilities.
- Upload large artifacts to backend-provided signed URLs or return storage URLs after controlled upload.
- Send signed webhook events to backend.
- Report raw usage metrics for every accepted request, including failed or partial jobs.
- Enforce safety and output policy supplied by backend.
- Keep session context isolated by `tenant_id`, `stream_id` or `generation_job_id`.

### 2.3 Explicit Non-Goals for AI Runtime

- No user registration or workspace management.
- No billing decision or quota enforcement at SaaS level.
- No storage of Facebook, TikTok, YouTube or other external platform tokens.
- No direct posting to external platforms.
- No dashboard or operator workflow.
- No unauthenticated production control endpoints.

## 3. Product Flow

### 3.1 Script-to-Media Generation

![Script to media sequence](diagrams/backend-ai-generation-sequence.svg)

1. Customer writes or uploads a livestream script in the frontend.
2. Frontend sends the script, persona, voice, avatar and output options to the backend.
3. Backend validates tenant permission, AI host configuration, budget and idempotency.
4. Backend creates a generation job and stores the submitted script/config.
5. Backend creates signed upload URLs for expected outputs: audio, frames, video, thumbnail and optional metadata.
6. Backend calls AI Runtime `POST /v1/generation/jobs` (legacy target contract;
   not implemented by the current realtime AI runtime).
7. AI Runtime returns `accepted` with `ai_job_id`.
8. AI Runtime generates outputs and uploads media artifacts to object storage.
9. AI Runtime sends signed webhook events such as `ai.artifact.ready`, `ai.frame.ready`, `ai.generation.completed` and `ai.usage.reported`.
10. Backend verifies signature, deduplicates event, persists metadata and publishes SSE progress.
11. Frontend receives progress/artifact URLs through SSE or polling.

### 3.2 Livestream Comment-to-Reply Flow

1. Platform connector receives comment webhook from Facebook, TikTok, YouTube or simulated test source.
2. Backend normalizes comment into a common `chat_message` schema.
3. Moderation blocks spam, unsafe content or policy violations before the AI call.
4. Backend resolves the Livento stream → runtime session mapping and sends
   approved input to `POST /api/v1/sessions/{runtime_session_id}/chat`.
5. AI Runtime returns HTTP 202 with `accepted`/`comment_id`; director and avatar
   progress arrives through the server-side control WebSocket bridge.
6. Backend decides if the suggested action may be executed.
7. If allowed, platform connector sends the reply using backend-held platform credentials.
8. Usage and audit records are created.

## 4. Module Roadmap

![Module roadmap](diagrams/module-roadmap.svg)

### Sprint 1

- Module 1: Infrastructure, Database and Shared Core.
- Module 2: Identity, Tenant and Workspace.
- Module 3: AI Host Profile and Configuration.

Sprint 1 establishes shared libraries, database migrations, auth, workspace RBAC and immutable AI host configuration. Module 3 must provide config versions because live sessions and AI jobs pin a specific `config_version_id`.

### Sprint 2

- Module 4: Live Session and Media Orchestration.
- Module 5: Platform Chat Ingestion.

Sprint 2 adds the live/session state machine and normalized input ingestion. These modules produce the data that Module 6 sends to AI.

### Sprint 3

- Module 6: AI Orchestrator and Webhook Handler.
- Module 7: Realtime SSE Feed.
- Module 9: Moderation Cockpit and Audit.

Sprint 3 connects backend to AI Runtime, receives AI events, exposes realtime progress and locks down audit/moderation controls.

### Sprint 4

- Module 8: Usage Metering, Budget and Analytics.

Sprint 4 converts AI/media usage into billing facts, budget state and analytics.

## 5. Backend-AI API Contract

This section is the original target contract. For implemented endpoints and
schemas, use `docs/openapi/ai-runtime-integration.openapi.yaml`. Livento's
public facade owns tenant/idempotency fields; the current upstream runtime does
not accept them directly.

All requests must include:

- `request_id`: unique backend request identifier.
- `idempotency_key`: required for mutation or input-processing requests.
- `tenant_id`: required for tenant isolation.
- `trace_id`: recommended for distributed tracing.
- `callback_url`: required for async events unless polling-only mode is explicitly used.

All AI Runtime responses must use structured JSON. Large binary media must not be embedded into JSON responses.

### 5.1 Start AI Session for Live Stream

Endpoint:

```http
POST /v1/sessions/start
```

Request:

```json
{
  "request_id": "req_start_001",
  "tenant_id": "tenant_001",
  "stream_id": "stream_001",
  "ai_host_id": "host_001",
  "config_version_id": "cfg_v12",
  "callback_url": "https://api.livento.com/webhooks/ai/events",
  "config": {
    "persona": "Ban la AI livestream ban hang.",
    "language": "vi",
    "voice_id": "female_south_vn_01",
    "reply_mode": "manual",
    "max_response_length": 300
  }
}
```

Response:

```json
{
  "request_id": "req_start_001",
  "ai_session_id": "ai_sess_001",
  "status": "started",
  "capabilities": {
    "text": true,
    "audio": true,
    "video": false,
    "streaming": true
  }
}
```

### 5.2 Submit Script Generation Job (legacy target; not implemented upstream)

Endpoint:

```http
POST /v1/generation/jobs
```

Request:

```json
{
  "request_id": "req_001",
  "idempotency_key": "tenant_001:script_123:v1",
  "tenant_id": "tenant_001",
  "project_id": "proj_001",
  "script_id": "script_123",
  "callback_url": "https://api.livento.com/webhooks/ai/events",
  "input": {
    "type": "script",
    "language": "vi",
    "script": "Xin chao moi nguoi, hom nay minh gioi thieu san pham...",
    "scene_breakdown": [
      {
        "scene_index": 1,
        "text": "Gioi thieu san pham",
        "duration_ms": 5000
      }
    ]
  },
  "generation_config": {
    "persona": "AI livestream ban hang than thien",
    "voice_id": "female_south_vn_01",
    "avatar_id": "avatar_001",
    "output": {
      "text": true,
      "audio": true,
      "images": true,
      "video": true,
      "frames": true
    },
    "frame_rate": 24,
    "resolution": "1280x720",
    "format": "mp4"
  },
  "upload_targets": {
    "audio": {
      "method": "PUT",
      "url": "https://storage.example.com/presigned/audio.wav",
      "content_type": "audio/wav"
    },
    "video": {
      "method": "PUT",
      "url": "https://storage.example.com/presigned/final.mp4",
      "content_type": "video/mp4"
    },
    "frames": {
      "method": "PUT",
      "url_template": "https://storage.example.com/presigned/frames/{frame_index}.png",
      "content_type": "image/png"
    }
  }
}
```

Response:

```json
{
  "request_id": "req_001",
  "status": "accepted",
  "ai_job_id": "ai_job_001"
}
```

### 5.3 Send Live Input to AI Session

Endpoint:

```http
POST /api/v1/sessions/{runtime_session_id}/chat
```

Request:

```json
{
  "text": "Sản phẩm này giá bao nhiêu?",
  "author": "viewer",
  "ts": 1780000000
}
```

Response:

```json
{
  "accepted": true,
  "comment_id": "comment_001",
  "queue_stats": {}
}
```

The browser calls the tenant-scoped Livento facade, not this upstream endpoint.
Livento performs workspace authorization, moderation, budget enforcement,
idempotency and runtime ID resolution first.

## 6. AI Webhook Contract

AI Runtime sends events to the backend `callback_url`.

Required headers:

```text
X-AI-Event-Id: evt_001
X-AI-Timestamp: 1780000000
X-AI-Signature: hmac_sha256(timestamp + "." + body, secret)
```

Backend must reject unsigned production webhooks and must deduplicate by `event_id`.

### 6.1 Artifact Ready Event

```json
{
  "event_id": "evt_001",
  "event_type": "ai.artifact.ready",
  "event_version": "1.0",
  "tenant_id": "tenant_001",
  "request_id": "req_001",
  "ai_job_id": "ai_job_001",
  "timestamp": "2026-06-09T10:00:00+07:00",
  "payload": {
    "artifact": {
      "type": "audio",
      "url": "https://cdn.livento.com/tenant_001/jobs/ai_job_001/audio.wav",
      "format": "wav",
      "duration_ms": 12000,
      "checksum_sha256": "optional_checksum"
    }
  }
}
```

### 6.2 Frame Ready Event

```json
{
  "event_id": "evt_frame_120",
  "event_type": "ai.frame.ready",
  "event_version": "1.0",
  "tenant_id": "tenant_001",
  "request_id": "req_001",
  "ai_job_id": "ai_job_001",
  "payload": {
    "frame": {
      "frame_index": 120,
      "timestamp_ms": 5000,
      "url": "https://cdn.livento.com/tenant_001/jobs/ai_job_001/frames/000120.png",
      "width": 1280,
      "height": 720,
      "format": "png"
    }
  }
}
```

### 6.3 Generation Completed Event

```json
{
  "event_id": "evt_done_001",
  "event_type": "ai.generation.completed",
  "event_version": "1.0",
  "tenant_id": "tenant_001",
  "request_id": "req_001",
  "ai_job_id": "ai_job_001",
  "payload": {
    "result": {
      "video_url": "https://cdn.livento.com/tenant_001/jobs/ai_job_001/final.mp4",
      "audio_url": "https://cdn.livento.com/tenant_001/jobs/ai_job_001/audio.wav",
      "thumbnail_url": "https://cdn.livento.com/tenant_001/jobs/ai_job_001/thumb.png",
      "duration_ms": 12000
    },
    "usage": {
      "input_tokens": 500,
      "output_tokens": 300,
      "tts_characters": 1200,
      "audio_duration_ms": 12000,
      "video_duration_ms": 12000,
      "gpu_seconds": 18,
      "latency_ms": 45000,
      "model": "llm-prod-v1"
    }
  }
}
```

### 6.4 AI Response Completed Event for Live Chat

```json
{
  "event_id": "evt_chat_done_001",
  "event_type": "ai.response.completed",
  "event_version": "1.0",
  "tenant_id": "tenant_001",
  "stream_id": "stream_001",
  "ai_session_id": "ai_sess_001",
  "request_id": "req_chat_001",
  "payload": {
    "text": "San pham nay hien co gia 299.000d ban nhe.",
    "action": {
      "type": "reply_comment",
      "target_platform": "facebook",
      "target_message_id": "msg_999",
      "text": "San pham nay hien co gia 299.000d ban nhe."
    },
    "usage": {
      "input_tokens": 120,
      "output_tokens": 80,
      "latency_ms": 650
    }
  }
}
```

## 7. Artifact Pipeline

![AI artifact pipeline](diagrams/artifact-pipeline.svg)

Rules:

- JSON APIs carry control data and metadata only.
- Large artifacts must be uploaded to object storage.
- AI may upload to backend-provided signed URLs.
- Backend stores canonical artifact metadata.
- Frontend reads artifacts through backend-authorized URLs or CDN URLs.
- Frame-level events are optional for preview/progress; final video is the canonical media artifact.
- Backend should support both generated-file mode and realtime media-room mode.

## 8. Data Model Requirements

The current repository has `users`, `refresh_tokens`, `tenants`, `tenant_members` and `api_keys`. The following tables are required for the BE-AI integration:

| Table | Purpose | Key fields |
| --- | --- | --- |
| `ai_hosts` | AI host profile | `id`, `tenant_id`, `display_name`, `status` |
| `ai_host_configs` | Immutable AI host config versions | `id`, `ai_host_id`, `version`, `persona`, `voice_id`, `avatar_id`, `policy`, `created_by` |
| `scripts` | Customer script source | `id`, `tenant_id`, `title`, `language`, `content`, `status` |
| `generation_jobs` | Script/media generation lifecycle | `id`, `tenant_id`, `script_id`, `config_version_id`, `ai_job_id`, `status`, `idempotency_key` |
| `generation_artifacts` | AI output metadata | `id`, `job_id`, `type`, `url`, `format`, `duration_ms`, `frame_index`, `checksum_sha256` |
| `stream_sessions` | Livestream lifecycle | `id`, `tenant_id`, `ai_host_id`, `config_version_id`, `status` |
| `platform_connections` | External platform connection | `id`, `tenant_id`, `platform`, `encrypted_token`, `status` |
| `chat_messages` | Normalized comments | `id`, `tenant_id`, `stream_id`, `platform`, `platform_message_id`, `message` |
| `ai_requests` | Requests sent to AI | `id`, `tenant_id`, `request_id`, `idempotency_key`, `ai_session_id`, `ai_job_id`, `payload_hash` |
| `ai_responses` | AI webhook/result payloads | `id`, `ai_request_id`, `event_id`, `event_type`, `payload` |
| `webhook_events` | Raw webhook dedupe/audit | `event_id`, `source`, `tenant_id`, `received_at`, `signature_valid`, `raw_payload` |
| `usage_records` | Billing and analytics base | `id`, `tenant_id`, `source`, `usage_type`, `quantity`, `unit`, `request_id` |
| `audit_logs` | Immutable operational/security audit | `id`, `tenant_id`, `actor_id`, `action`, `target_type`, `target_id`, `metadata` |

Tenant-scoped tables must include `tenant_id`, repository-level tenant filters and, where feasible, PostgreSQL RLS policies.

## 9. Event Model

### 9.1 Backend Kafka Topics

| Topic | Producer | Consumer | Purpose |
| --- | --- | --- | --- |
| `stream.session.started` | stream-service | ai-connector, realtime, usage, audit | Start live workflow |
| `livestream.chat.message.received` | platform-connector | moderation, realtime | Normalized comment/chat message |
| `livestream.script.received` | platform-connector | media workflow, audit | Normalized script input accepted |
| `ai.media.job.requested` | platform-connector/media workflow | ai-connector | Request AI media generation from normalized script |
| `platform.comment.moderated` | moderation | ai-connector, realtime | Approved/blocked input |
| `ai.input.requested` | stream/platform workflow | ai-connector | Send input to AI |
| `ai.response.received` | ai-connector webhook handler | action executor, realtime, usage | AI result arrived |
| `ai.artifact.ready` | ai-connector webhook handler | realtime, analytics | Media artifact ready |
| `ai.generation.completed` | ai-connector webhook handler | realtime, usage, audit | Script generation done |
| `ai.usage.reported` | ai-connector webhook handler | usage, billing, analytics | Raw usage metrics |
| `platform.reply.requested` | action executor | platform-connector | Execute approved reply |
| `platform.reply.sent` | platform-connector | realtime, usage, audit | Reply sent |
| `audit.logged` | audit-service | analytics/backoffice | Audit event |

### 9.2 Standard Event Envelope

```json
{
  "event_id": "evt_01HXYZ",
  "event_type": "ai.artifact.ready",
  "event_version": "1.0",
  "tenant_id": "tenant_001",
  "session_id": "stream_001",
  "correlation_id": "trace_abc",
  "occurred_at": "2026-06-09T10:00:00+07:00",
  "payload": {}
}
```

## 10. Security and Safety Requirements

- AI webhooks must be HMAC signed in every non-local environment.
- Backend must verify `X-AI-Timestamp` freshness to reduce replay risk.
- Backend must deduplicate by `X-AI-Event-Id` and persisted `event_id`.
- Backend must never send third-party platform access tokens to AI Runtime.
- AI Runtime must not use tenant data for training unless a tenant-specific agreement exists.
- Sensitive fields must be masked in logs.
- State-changing APIs must carry request IDs and create audit logs.
- Tenant data must not cross session boundaries.
- AI output must pass policy checks before external action execution.
- If product price, stock or promotion data is missing, AI must avoid fabricated claims.

## 11. Current Repository Gap Assessment

Implemented or partially implemented:

- Auth service with register, login, refresh and revoke.
- Tenant service with workspace and member RBAC.
- Shared config/database/eventbus/response/middleware packages.
- HMAC helper for webhook signatures.
- S3/MinIO client for signed uploads.
- Docker Compose infrastructure.

Major missing pieces:

- AI host profile and immutable config versioning.
- Script and generation job domain.
- Stream session lifecycle.
- Platform connector domain and normalized chat ingestion.
- AI connector HTTP client.
- AI webhook receiver with HMAC verification and dedupe.
- Artifact metadata persistence.
- Realtime SSE event stream.
- Usage, budget, analytics and audit implementation.
- Contract tests for OpenAPI/AsyncAPI and BE-AI payloads.

Known contract mismatch:

- Existing tenant service currently exposes `/workspaces`, while the API contract describes `/tenants`. The routing/API contract should be normalized before frontend integration.

## 12. Acceptance Criteria

- Customer can submit a script from frontend and receive a backend `generation_job_id`.
- Backend stores script and creates an idempotent generation job.
- Backend sends script/config/upload targets to AI Runtime.
- AI Runtime returns `accepted` without embedding large media in JSON.
- AI Runtime uploads audio/frames/video to signed URLs or controlled storage.
- AI Runtime sends signed artifact and completion webhooks.
- Backend verifies signature and deduplicates events.
- Backend persists artifact metadata and usage records.
- Frontend receives generation progress through SSE or polling.
- Backend never exposes platform credentials to AI Runtime.
- AI action suggestions are executed only by backend policy.
