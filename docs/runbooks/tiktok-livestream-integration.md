# TikTok Integration Runbook

For the current TikTok Developer Portal fields, minimal first-review scope,
URL verification checklist, and demo-video script, use
`docs/tiktok-app-review-submission-kit.md`.

## What Livento Supports

The platform connector supports:

- TikTok Login Kit OAuth with signed state protection.
- Token exchange, refresh, revoke, and profile sync.
- TikTok webhook signature verification and idempotent processing.
- TikTok Minis payment/subscription helpers.
- TikTok Content Posting API direct video post helpers.
- TikTok LIVE embed URL generation for existing LIVE rooms.
- RTMP/RTMPS validation for LiveKit egress when TikTok or the creator provides an official stream URL and stream key.

## Important LIVE Limitation

TikTok public developer documentation exposes LIVE Embed, but not a generic public API for creating LIVE rooms or retrieving RTMP stream keys. Livento can push AI livestream video to TikTok through LiveKit RTMP egress only after an approved TikTok workflow provides an official RTMP ingest URL and stream key.

Do not treat OAuth success as LIVE broadcast readiness. Use:

```http
GET /workspaces/{tenantID}/platforms/tiktok/readiness
```

The response separates account connection, content posting, LIVE embed, and RTMP publishing readiness.

## Required Environment

```dotenv
TIKTOK_CLIENT_KEY=
TIKTOK_CLIENT_SECRET=
TIKTOK_BASE_URL=https://open.tiktokapis.com
TIKTOK_AUTHORIZATION_URL=https://www.tiktok.com/v2/auth/authorize/
TIKTOK_REDIRECT_URI=https://your-domain.com/tiktok/oauth/callback
TIKTOK_SCOPES=user.info.basic,user.info.profile,video.publish
TIKTOK_OAUTH_STATE_SECRET=
TIKTOK_LIVE_EMBED_DOMAIN=your-domain.com
TIKTOK_LIVE_EMBED_APPROVED=false
TIKTOK_LIVE_RTMP_ENABLED=false
```

## Connection Flow

1. Register the app in TikTok Developer Portal.
2. Add the exact HTTPS `TIKTOK_REDIRECT_URI` to Login Kit configuration. This should normally be a frontend route that captures `code` and `state`.
3. Request required scopes. `user.info.basic` is enough for basic account linking; `video.publish` is required for Content Posting API.
4. Generate an authorization URL:

```http
POST /workspaces/{tenantID}/platforms/tiktok/oauth/authorize
```

5. Redirect the operator/customer to the returned `authorization_url`.
6. After TikTok redirects the browser back to your frontend with `code` and `state`, the frontend calls:

```http
POST /workspaces/{tenantID}/platforms/tiktok/oauth/token
Content-Type: application/json

{
  "code": "CODE_FROM_TIKTOK",
  "state": "SIGNED_STATE_FROM_STEP_4"
}
```

## Content Posting Flow

1. Confirm readiness includes `content_posting.enabled_by_scope=true`.
2. Query creator limits:

```http
GET /workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}/creator-info
```

3. Initialize direct post:

```http
POST /workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}/posts/video/direct
```

4. Poll status:

```http
POST /workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}/posts/status
```

## LIVE Flow

1. Obtain official TikTok LIVE/RTMP access or stream credentials from TikTok/the creator.
2. Set `TIKTOK_LIVE_RTMP_ENABLED=true` only after the approved workflow exists.
3. Validate an RTMP target before passing it to stream-service:

```http
POST /workspaces/{tenantID}/platforms/tiktok/live/rtmp/validate
Content-Type: application/json

{
  "stream_url": "rtmps://...",
  "stream_key": "..."
}
```

4. Pass the validated `rtmp_url` to stream-service LiveKit egress:

```http
POST /workspaces/{tenantID}/streams/{sessionID}/livekit/egress
```

5. Use emergency stop in stream-service if policy/moderation requires ending the AI livestream.

When the stream uses the integrated AI runtime, prepare the Livento stream
first. `ai-connector-service` starts the AI session and stores the LiveKit room
mapping; stream-service then resolves that AI-created room automatically when
starting egress. See `docs/runbooks/ai-runtime-integration.md`.

## LIVE Embed Flow

1. Request TikTok LIVE Embed access and domain allowlisting.
2. Set `TIKTOK_LIVE_EMBED_DOMAIN` and `TIKTOK_LIVE_EMBED_APPROVED=true` after approval.
3. Build an embed URL:

```http
GET /workspaces/{tenantID}/platforms/tiktok/live/embed?username=@creator
```
