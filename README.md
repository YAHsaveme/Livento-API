# Livento API

Livento helps merchants prepare and operate AI-assisted shopping livestreams. A merchant can assemble a catalog and a show in Studio, preview the host and layout, then monitor the session as it goes live. This Go workspace provides the backend for that workflow. It owns account and workspace access, merchant records, broadcast state, and the rules that govern what the web apps and AI runtime can do.

Facebook Live is the initial integration focus. The platform connector maps provider-specific interactions into session events so the rest of the system can work with a common contract. A broadcast or comment feed requires an authorized destination, the applicable platform permissions, and the corresponding environment configuration.

## Backend responsibilities

| Area | What the backend handles |
| --- | --- |
| Identity and workspaces | Sign-in, account verification, membership, and tenant-scoped access to merchant resources. Platform operations have a separate authorization boundary. |
| Customer and billing | Customer support and checkout records, plus usage accounting and budget policy through the customer and usage services. Payment and credit behavior depend on environment configuration. |
| Show and media | Show projects, host profiles, session lifecycle, assets, and LiveKit room and egress coordination. A publisher agent bridges generated media into the live session. |
| Platforms and AI | OAuth, webhooks, broadcast destinations, and comment ingestion live in the platform connector. The AI connector maps tenant and session context to the separate runtime and provides restricted access to global runtime operations. |
| Live operations and reporting | Moderation gates comment delivery to AI. The realtime gateway delivers session events to Studio. Analytics projects event data for reporting, and audit records preserve an operational trail. |

## A session through the system

1. Studio sends an authenticated request through the gateway. The backend checks workspace access and resolves show resources against the tenant before the stream service changes session state.
2. The stream service publishes lifecycle events. The AI connector prepares the corresponding runtime session with catalog context and handles runtime callbacks. The Python runtime owns generation and inference, including the speech and rendering pipeline.
3. Platform comments are resolved to the Livento session. The configured moderation path gates delivery to the runtime, while realtime and analytics consumers use the event stream to update Studio and build reporting views.
4. Studio joins the LiveKit room with a session token issued by the backend. LiveKit carries audio and video and handles configured egress. The backend retains control of the business session and keeps provider credentials server-side.

PostgreSQL stores business state, Redis supports short-lived coordination and caching, and Kafka carries lifecycle and interaction events. ClickHouse holds analytics projections. Assets and recordings use S3-compatible storage, with MinIO in the local stack. This separation lets API state, event processing, and live media follow their own lifecycles.

## Local development

Use the Go version in [go.work](go.work), Docker Compose v2, and the [golang-migrate CLI](https://github.com/golang-migrate/migrate). From the repository root in PowerShell, create a development-only environment file and configure local values using [.env.example](.env.example). Keep `.env` out of Git.

```powershell
Copy-Item .env.example .env
# Configure local values in .env before starting Compose.
docker compose --env-file .env config --quiet
docker compose --env-file .env up -d postgres redis kafka clickhouse minio createbuckets livekit
```

Once PostgreSQL is ready, set `$env:LIVENTO_LOCAL_MIGRATION_URL` to the connection URL for the local database as reached from your host. Apply the PostgreSQL migrations before starting the application services.

```powershell
migrate -path ./migrations -database "$env:LIVENTO_LOCAL_MIGRATION_URL" up
docker compose --env-file .env --profile app up -d --build nginx ai-publisher-agent livekit-egress
Invoke-RestMethod http://localhost:8080/healthz
```

The health URL uses the default gateway port. To include Studio, put Livento-Web at `../Livento-Web` or set `LIVENTO_WEB_ROOT` to its checkout, then run `docker compose --env-file .env --profile app up -d --build`. For AI-enabled flows, run the AI Runtime separately, point the API at it with `AI_RUNTIME_BASE_URL`, and configure the two services to use the same LiveKit deployment. Follow the [runtime integration guide](docs/runbooks/ai-runtime-integration.md) for credentials, compatibility, and media setup.

## Source and documentation

- [Service catalog](docs/architecture/service-catalog.md) maps the executables in [cmd/](cmd/) and shared infrastructure in [pkg/](pkg/).
- [OpenAPI contract](docs/openapi/livento-local.openapi.yaml) describes the HTTP interface used by clients. [Repository boundaries](docs/architecture/repository-boundaries.md) explain how the systems fit together.
- [Documentation index](docs/README.md) covers architecture decisions and operational guides. See [contributing](CONTRIBUTING.md) for development conventions and [security](SECURITY.md) for reporting.

## Livento repositories

| Repository | Responsibility |
| --- | --- |
| [Livento API](https://github.com/YAHsaveme/Livento-API) | Business APIs, workspace policy, and session orchestration |
| [Livento Web](https://github.com/YAHsaveme/Livento-Web) | Public site, merchant Studio, and internal Admin interface |
| [Livento AI Runtime](https://github.com/justHman/ai-livestream-commerce-vn) | Live show execution, speech generation, and avatar media |
| [Livento Product Specification](https://github.com/nhatanh-dev/livento-product-spec) | Product scope, business rules, and cross-repository decisions |
