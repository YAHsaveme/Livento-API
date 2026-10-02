# Livento BE server - Docker Compose bundle (DRAFT)

Single Linux VM (8 vCPU, 10 GB RAM, 60 GB SSD) running every Livento backend service needed by the
P0 Facebook flow, the two Livento-Web containers and the reverse proxy.
**Status: never started end-to-end by its author.** See [What is NOT verified](#what-is-not-verified).
Vietnamese one-pager for the operator: [README.vi.md](README.vi.md).

## Topology

```
                         Internet (only 80/tcp, 443/tcp+udp)
                                      |
 +------------------ THIS VM ---------v---------------------------------------------+
 |  caddy (auto-HTTPS)   STUDIO_DOMAIN  SITE_DOMAIN  API_DOMAIN                       |
 |     |   /api,/webhooks      |               |               |                      |
 |  [edge net]                 v               v               v                      |
 |     +--------------> studio:8080      site:4180        gateway:8080 (nginx;        |
 |                      (nginx SPA)       (Next.js)        alias "nginx" for studio)  |
 |                                                              |                      |
 |  [private net: egress allowed]    auth tenant ai-host stream platform-connector    |
 |                                   ai-connector realtime usage moderation           |
 |                                   (+ audit customer | analytics+clickhouse: opt.)  |
 |  [data net: internal, no egress]          redis        kafka (KRaft, 1 node)       |
 +--------+---------------------+--------------------+-------------------------------+
          | TLS, DATABASE_URL   | HTTPS, tokens      | HTTPS/WSS, API key       | HTTPS
          v                     v                    v                          v
   DB server (PostgreSQL)   AI-runtime server    LiveKit Cloud            Meta Graph API
   EXTERNAL                 Runtime + TTS GPU    EXTERNAL                 (+ LemonSlice, LLM
                            EXTERNAL                                       via the Runtime)
```

Services included (from `cmd/*`): `auth`, `tenant`, `ai-host`, `stream`, `platform-connector`,
`ai-connector`, `realtime-gateway`, `usage`, `moderation` (default) and `audit`, `customer`
(profile `extras`), `analytics` + ClickHouse (profile `analytics`). There is no separate "user" or
"workspace-type" service in `cmd/`: users/auth are `auth-service`, workspaces are `tenant-service`.
Not on the P0 Facebook path, hence optional: `audit-service` (read API for audit logs; every service
already writes its own HMAC-signed audit file), `customer-service` (billing/MoMo/support),
`analytics-service` + ClickHouse (dashboards; ~1.9 GB RAM). Left out entirely: `ai-publisher-agent`
(needs ffmpeg and a different runtime model; not part of the P0 flow), LiveKit server/egress (LiveKit
Cloud), PostgreSQL, MinIO (the free-preview bundle runs without it; S3 settings are not wired here, so anything needing object storage is untested), Kafka UI, Swagger UI.
Kafka stays: `stream-service` event publishing, `realtime-gateway`, `usage-service`, `moderation`
and the `ai-connector` Runtime bridge/lifecycle/chat consumers all use it.
Redis stays: auth refresh tokens, comment-relay grants, comment de-dup, rate limiting.

## Server layout (four servers from one provider) - UNVERIFIED, nothing tested

```
 Internet --80/443--> [S1 BE+FE: this bundle]
                         |        |
        HTTPS + secret   |        | 5432/TLS
                         v        v
                  [S2 AI Runtime] --5432/TLS (if used)--> [S3 PostgreSQL 16 + backups]
                         |                                        |
                         | TTS                                    | nightly pg_dump (S4 pulls)
                         v                                        v
                  [GPU box: VieNeu TTS]                    [S4 CI runner + monitoring]
                                                            scrapes :9100 on S1/S2/S3
 S4: no production secrets, no inbound from the Internet.
 S1/S2 outbound only: LiveKit Cloud, Meta Graph API, LLM, LemonSlice.
```

| Server | Role | Notes |
|---|---|---|
| S1 (8c/10G/60G) | This bundle: Caddy, Studio, Site, gateway, Go services, Redis, Kafka | the only host reachable from the Internet |
| S2 (8c/10G/60G) | AI Runtime | exposes only the Runtime base URL to S1; admin routes never public |
| GPU box | TTS (VieNeu, >= 12 GB VRAM) | next to S2, reachable from S2 only |
| S3 (6c/8G/50G) | PostgreSQL 16, TLS required, backups | reachable from S1 (and S2 if needed) only |
| S4 (6c/8G/50G) | self-hosted GitHub Actions runner + monitoring (later staging) | holds no production secrets |

### Firewall rules (default deny inbound everywhere; stateful, so replies are allowed)

| From | To | Port | Purpose |
|---|---|---|---|
| Internet | S1 | 80/tcp, 443/tcp+udp | Caddy (HTTP->HTTPS, HTTPS/HTTP3) |
| admin IPs / S4 | S1, S2, S3 | 22/tcp | SSH, key-only, admin IP list only |
| S1 | S3 | 5432/tcp (TLS, `hostssl`) | services + migrate job |
| S1 | S2 | 443/tcp (Runtime base URL) | HTTPS + shared bearer/internal secrets |
| S2 | S1 | 443/tcp | Runtime callbacks to `https://API_DOMAIN/webhooks/ai/events/` |
| S2 | S3 | 5432/tcp (TLS) | only if the Runtime uses the DB |
| S2 | GPU box | TTS service port | synthesis |
| S1, S2, S3 | S4 | none inbound on S4 | S4 pulls |
| S4 | S1, S2, S3 | 9100/tcp | node_exporter scrape (and 8080/9187 if exporters are added) |
| S4 | S3 | 22/tcp | fetch nightly dumps (pull, so S3 holds no S4 credentials) |
| S1, S2 | Internet | 443/tcp out | LiveKit Cloud, Meta, LLM, LemonSlice |
| S4 | Internet | 443/tcp out | GitHub (runner long-poll), package mirrors |

Nothing on S1 other than Caddy listens publicly: Redis, Kafka and every Go service stay on Docker networks.
Docker publishes ports by editing iptables and bypasses `ufw`; enforce S1 rules in the provider firewall/security group
as well as on the host.

### Network variants

- **(a) Provider private network / VPC (preferred).** Put S1-S4 and the GPU box in one private network. Use private IPs in
  `DATABASE_URL` and `AI_RUNTIME_BASE_URL` (the Runtime may then be plain HTTPS on a private name or an internal CA).
  Bind PostgreSQL (`listen_addresses`) and the Runtime to the private interface only, never `0.0.0.0` on the public NIC.
  Public Internet exposure is then just S1 80/443. Certificates must still match the hostname used (`verify-full`).
- **(b) Public Internet.** Every inter-server hop uses TLS plus provider-firewall IP allow-lists: S3:5432 allows only S1/S2
  public IPs, S2:443 allows only S1 (and the callback path S2->S1), the GPU box allows only S2. Keep `sslmode=verify-full`,
  strong shared secrets and `pg_hba.conf` `hostssl` rules per source IP. Higher risk and exposure; move to (a) when possible.

### S3 (PostgreSQL) sizing hints

- `shared_buffers` about 1-2 GB (8 GB host), `effective_cache_size` about 5 GB, `work_mem` modest (8-16 MB).
- `max_connections` >= sum of service pools: 9 services x `DB_MAX_OPEN_CONNS` (6) = 54, + up to 16 dedicated advisory-lock
  connections per stream-service replica after API PR #22, + migrations/admin; 150 is a reasonable starting value.
- `pg_hba.conf`: `hostssl livento livento_app <S1-ip>/32 scram-sha-256` (and S2 if needed), `livento_migrator` from S1 only;
  no `host` (non-TLS) lines; `ssl = on`, TLS 1.2+.
- Backups: nightly `pg_dump -Fc` (keep 7 daily + 4 weekly), copied by S4 (pull) or to object storage; a restore test monthly
  into a scratch database. Take a manual dump before every `migrate up`.

### S4 (CI runner + monitoring) - UNVERIFIED suggestions

Safe self-hosted GitHub Actions runner:
1. Dedicated non-root user (`ghrunner`), no sudo, not in the `docker` group if avoidable. Preferred: **rootless Docker**
   for that user. Alternative: a dedicated `docker` group; this is root-equivalent on the host, so only trusted
   repositories/branches may use the runner (never run fork pull requests on it) and the box must hold nothing valuable.
2. Register at repository/organisation level with labels such as `self-hosted,linux,livento-ci`; restrict the runner group to
   the Livento repositories; target it in workflows with `runs-on: [self-hosted, livento-ci]`.
3. Ephemeral where possible (`--ephemeral`, one job per runner process, re-registered by a supervisor) or clean the workspace
   after each job; schedule `docker system prune -af --volumes` (rootless daemon) and delete `_work` nightly.
4. **No production credentials on S4**: no `.env` of S1, no DB owner DSN, no LiveKit/Meta/Runtime secrets. CI uses
   throwaway test databases and test tokens only. Deployment to S1 stays a manual `git checkout` + `docker compose build` + `up`
   on S1 unless a deploy mechanism with a narrowly scoped key is agreed separately.
5. Resource cap: run the runner service under systemd with `MemoryMax=5G`, `CPUQuota=400%`, `TasksMax`, so monitoring keeps
   its share; no inbound ports; outbound 443 only.

Monitoring suggestion (small): `node_exporter` on S1/S2/S3 (9100, reachable from S4 only); on S4 either Prometheus + Grafana
(+ Alertmanager) or a lighter Uptime-Kuma for HTTP checks. Alerts: Redis `used_memory` > 70% of 320 MB (redis_exporter or a
cron `redis-cli info memory`), any disk > 80%, Kafka consumer-group lag (`kafka-consumer-groups.sh --describe` or kafka_exporter),
Postgres connections > 80% of `max_connections` (postgres_exporter), container restarts, and HTTPS probes of
`https://API_DOMAIN/healthz`, `https://STUDIO_DOMAIN/healthz`, certificate expiry < 14 days. Exporters add a little memory
to S1; none are in this compose file.

## Resource budget (limits are hard caps; `docker compose config` verified)

| Service | mem_limit | cpus | Go runtime / heap cap |
|---|---:|---:|---|
| kafka | 1280m | 1.50 | `-Xms512m -Xmx768m` |
| redis | 448m | 0.50 | `maxmemory 320mb`, `noeviction`, AOF |
| ai-connector-service | 448m | 0.75 | `GOMEMLIMIT=380MiB` |
| stream-service | 384m | 0.75 | `GOMEMLIMIT=320MiB` |
| platform-connector-service | 384m | 0.75 | `GOMEMLIMIT=320MiB` |
| site (Next.js) | 384m | 1.00 | `--max-old-space-size=224` |
| realtime-gateway | 320m | 0.50 | `GOMEMLIMIT=270MiB` |
| auth / tenant / ai-host / usage / moderation (5 x) | 256m each = 1280m | 0.50 each | `GOMEMLIMIT=210MiB` |
| caddy | 128m | 0.50 | - |
| gateway (nginx) | 96m | 0.50 | - |
| studio (nginx) | 64m | 0.25 | - |
| **Default set total** | **5216m (5.1 GiB)** | 9.5 (ceilings, not reservations) | |
| `extras`: audit + customer | +512m | +1.0 | `GOMEMLIMIT=210MiB` |
| `analytics`: analytics + clickhouse | +1920m | +1.5 | 320MiB / ClickHouse 1536m |
| `migrate` job (transient) | 128m | 0.5 | |
| **Everything incl. migrate** | **7776m (7.6 GiB)** | | under the 8.5 GB target |

Headroom for OS, page cache and Docker is >= 2.4 GiB even with every profile on. CPU limits sum
above 8 because they are burst ceilings; typical load is far below. `GOMEMLIMIT` is ~82% of each cap
so the Go GC works before the kernel OOM-kills. Verify under real load (`docker stats --no-stream`)
and adjust: that has not been measured.

Disk (60 GB): json-file logs are rotated (10-20 MB x 3 per container, ~0.8 GB worst case); Kafka keeps
48 h or 1 GiB per partition; images ~3-4 GB; Redis AOF < 1 GB. Also set the Docker daemon default
(`/etc/docker/daemon.json`: `{"log-driver":"json-file","log-opts":{"max-size":"10m","max-file":"3"}}`)
and run `docker image prune -f` after upgrades.

## Hardening that is in the bundle

- Only Caddy publishes ports (80, 443/tcp, 443/udp). Redis, Kafka, services have no `ports:`.
- Three networks: `edge` (caddy/gateway/studio/site), `private` (services + gateway, egress for
  Meta/LiveKit/Runtime/DB), `data` (Redis, Kafka: `internal: true`, no route out).
- Go services: image user uid 65532, `read_only`, `cap_drop: ALL`, `no-new-privileges`, tmpfs `/tmp`.
  Redis runs as uid 999, read-only rootfs, all caps dropped, password + `noeviction`.
  nginx (gateway, studio) read-only with tmpfs. Caddy runs as root inside the container but
  `cap_drop: ALL` + `NET_BIND_SERVICE` only. Kafka runs as uid 1001 (image default), caps dropped, not
  read-only (Bitnami writes config at start). The migrate job is uid 65532, read-only.
- Secrets: compose interpolates `.env` into per-service `environment:`; `.env` is NOT mounted or passed
  wholesale (no `env_file:`), so a service only receives what it needs. The owner DSN uses Docker
  secrets (`secrets/`). The Go services have no `*_FILE` support (verified in `pkg/config`), so Docker
  secrets cannot be used for their runtime secrets; keep `.env` at `chmod 600`, root-owned.
- Gateway: per-IP rate limits, 1 MB body (2 MB on the AI-runtime operations route), `X-Livento-*`
  internal-secret headers stripped, real client IP taken from Caddy's `X-Forwarded-For`.
- Caddy: studio gets the same CSP/HSTS/XFO/Permissions-Policy as `apps/studio/vercel.json` (the nginx
  Studio image sets none); site sets none (Next `proxy.ts` owns a per-request CSP nonce: do not add
  one); api adds HSTS only (gateway sets the rest). Body limit 1-2 MB.

## Bring-up order

0. **Prerequisites**: Docker Engine 24+ with Compose v2; DNS A/AAAA for the 3 names -> this VM;
   firewall: 80, 443 (tcp+udp), 22 from admin IPs only; DB server reachable from this VM on 5432;
   LiveKit Cloud project; Meta app; Runtime URL + tokens (can be placeholders at first).
1. **DB server** (owner: Anh / the team's DB-server owner, who runs [db/roles.sql.example](db/roles.sql.example)).
   Checklist: PostgreSQL **16**; TLS **required** (server certificate whose name matches the host in `DATABASE_URL`, so
   `sslmode=verify-full` works); `pg_hba.conf` accepts only this VM's IP via `hostssl ... scram-sha-256`;
   firewall on 5432 limited to this VM; roles `livento_migrator` (owner, CREATEROLE) and `livento_app`
   (NOSUPERUSER NOBYPASSRLS) created, database owned by the migrator; `max_connections` above services x `DB_MAX_OPEN_CONNS`
   (+16 per stream-service replica for advisory locks); backups scheduled (below). If the certificate is from a private CA,
   save the CA as `secrets/db-ca.pem` on this VM and run `scripts/render-db-ca-env.sh` (writes the single-line escaped
   `DATABASE_TLS_CA_PEM` into `.env`, idempotent, prints nothing; re-run after a CA change).
2. **This VM**: `cd deployments/be-server && cp .env.example .env && chmod 600 .env`, fill it in
   (generate each secret with `openssl rand -hex 32`). Create `secrets/migrate_database_url`
   (owner DSN) and `secrets/db-ca.pem` (see `secrets/README.md`).
3. `scripts/preflight.sh` until it reports 0 failures (it also prints the pinned `LIVENTO_API_REF` / `LIVENTO_WEB_REF` and compares them with the checkouts).
4. **Images (no registry; hosted CI is not used)**: everything is built from source on this VM (or the dev
   machine, then `docker save | docker load`). Check out the pinned refs first (see *Upgrade and rollback*),
   record them as `LIVENTO_API_REF` / `LIVENTO_WEB_REF` in `.env`, then `docker compose build`.
   - Go services: built from this repo's root `Dockerfile` as `livento/<svc>:${LIVENTO_TAG:-local}`.
   - Web: built from the sibling checkout `WEB_REPO_DIR` (default `../../../Livento-Web`) as `livento/studio` and `livento/site`.
     The site image bakes `LIVENTO_API_ORIGIN=https://API_DOMAIN` and `NEXT_PUBLIC_LIVENTO_VITE_ORIGIN=https://STUDIO_DOMAIN`
     at build time: **a domain change needs `docker compose build site`**.
   - A registry can be adopted later with no file edits: set `LIVENTO_IMAGE_REPOSITORY`, `LIVENTO_STUDIO_IMAGE`,
     `LIVENTO_SITE_IMAGE`, `LIVENTO_TAG` in `.env` and use `docker compose pull`.
   - Building 9+ Go images and two Node images on 8 vCPU / 10 GB is slow and competes with running services:
     build before the first `up`, or one service at a time (`docker compose build stream-service`).
5. **Migrations** (backup first, see below): `docker compose --profile migrate run --rm migrate version`,
   then `... run --rm migrate up`, then `version` again (expect the repo's latest number, clean).
   The job mounts `../../migrations` read-only, so run it from a checkout of the SAME tag you deploy.
6. `docker compose up -d redis kafka`, wait until healthy, then `docker compose up -d`.
   Compose orders the rest by health (`depends_on: service_healthy`): services -> gateway -> studio/site -> caddy.
7. Verify (next section). 8. Complete the first-run checklist.

## First-run checklist (Facebook P0, Meta app in Development mode)

1. `.env`: `FACEBOOK_APP_ID/SECRET`, `FACEBOOK_GRAPH_API_VERSION`, `FACEBOOK_WEBHOOK_VERIFY_TOKEN`,
   modes `development_test`, collector `true`, **inert allowlist entries as shipped** (empty allowlist =
   connector exits). `docker compose up -d platform-connector-service`.
2. Meta app > Facebook Login > Valid OAuth Redirect URIs: `https://<STUDIO_DOMAIN>/platforms/oauth/callback`.
   Webhook callback (if used): `https://<API_DOMAIN>/api/v1/webhooks/facebook` + the verify token.
3. Register an owner in Studio, create a workspace, **log in again** (workspace list lives in the JWT),
   create an AI host + approved/active config, connect the Facebook Page (needs a Page admin with an app role).
4. Read the workspace id, connection id and Page id; replace BOTH allowlists in `.env` with
   `[{"tenant_id":..,"connection_id":..,"page_id":..,"app_id":<FACEBOOK_APP_ID>,"environment":"production"}]`
   (`environment` must equal `APP_ENV`), then `docker compose up -d platform-connector-service`; logs must show
   the collector enabled and no allowlist error.
5. Only then create the stream session and follow `docs/runbooks/facebook-controlled-live-acceptance.md`.
6. Flags (all default OFF, change one at a time, never mid-session; read at session start):
   - `AI_RUNTIME_CONFIGURED=true` once Runtime URL/tokens are real and reachable.
   - `LIVENTO_P0_RESCUE_COMMANDS=true` (needs `AI_RUNTIME_ADMIN_TOKEN`; same value on the Runtime). In API main.
   - `P0_MEDIA_JOIN_ENABLED=true`: API PR #22 (P0-FB-010) is merged (API main a0f0580, migration 000046); the checked-out `LIVENTO_API_REF` must contain it;
     migration 000046 is applied (needs PostgreSQL 16 and a CREATEROLE/superuser migrator; the non-superuser
     `livento_app` needs the grants from that PR's `docs/runbooks/p0-media-join-database-roles.md`), and the
     Runtime (main 4d0f4d3 has `cloud_lemonslice`) runs the LemonSlice avatar on the same LiveKit project. Not yet verified on the real services.
   - `FACEBOOK_LIVE_RTMP_ENABLED=true` only with the Page owner's go-ahead for a real broadcast.

## Verify

```bash
docker compose ps                                  # everything (healthy)
curl -fsS https://$API_DOMAIN/healthz              # {"status":"ok","service":"livento-api-gateway"}
curl -fsS https://$STUDIO_DOMAIN/healthz           # {"status":"ok","service":"livento-frontend"}
curl -sI  https://$STUDIO_DOMAIN/ | grep -i -E 'content-security|strict-transport'
curl -sI  https://$SITE_DOMAIN/ | head -1
for s in auth-service:8001 stream-service:8004 platform-connector-service:8005 ai-connector-service:8006; do
  docker compose exec -T "${s%%:*}" curl -fsS "http://127.0.0.1:${s##*:}/readyz" >/dev/null && echo "$s ready"; done
docker compose exec -T redis redis-cli info memory | grep -E 'used_memory_human|maxmemory_human'
docker compose exec -T kafka kafka-topics.sh --bootstrap-server 127.0.0.1:9094 --list
# from ANOTHER machine: only 80 and 443 may answer (nmap -Pn -p 1-10000 <vm-ip>)
```

## Backup and restore (DB server)

Everything durable is in PostgreSQL; the VM can be rebuilt from `.env` + images. Back up:
- **PostgreSQL**: nightly `pg_dump -Fc -d livento -f livento-$(date +%F).dump` (as a read-capable role, over TLS)
  at 02:00, keep 7 daily + 4 weekly, copy off the DB host; add WAL archiving / PITR if the DB host supports it.
  Restore drill monthly: `createdb livento_restore && pg_restore -d livento_restore --no-owner --role=livento_migrator file.dump`.
  Take a manual dump immediately before every `migrate up`.
- **`.env` and `PLATFORM_TOKEN_ENCRYPTION_KEY`** in a password manager: without that key the encrypted
  platform tokens in the DB are unreadable (users must reconnect their Pages).
- Redis (`redis-data`) is optional: losing it logs users out and drops active comment-relay grants.
  Kafka (`kafka-data`) is transient (48 h) and not backed up.
- `caddy-data` holds the certificates (rebuildable; Let's Encrypt rate limits apply to repeated re-issue).

## Logs and disk

`docker compose logs --tail 200 <service>`; `docker system df`; `df -h /var/lib/docker`.
Alert at 70% disk, Redis `used_memory` > 70% of 320 MB, any container restart count rising
(`docker inspect -f '{{.RestartCount}}' <id>`). The audit file lives in tmpfs `/tmp` (lost on restart; ship it elsewhere if it must be retained). If Kafka disk grows, lower `KAFKA_CFG_LOG_RETENTION_HOURS/BYTES` in the compose file.

## Upgrade and rollback

Pinned release = a git tag or commit SHA in each repo, recorded in `.env`.
1. `git fetch && git checkout <new-ref>` in Livento-API and in Livento-Web. Set `LIVENTO_API_REF`, `LIVENTO_WEB_REF` and a
   unique `LIVENTO_TAG` (e.g. the short SHA) in `.env`; note the old values.
2. Dump the DB. Run `migrate up` (the job mounts the checkout's `../../migrations`, so it matches the new ref; forward-only).
3. `scripts/preflight.sh` (refs must match the checkouts), `docker compose build`, `docker compose up -d`
   (recreates only changed services).
4. **Rollback**: `git checkout` the previous refs in both repos, restore the previous `LIVENTO_*_REF` and `LIVENTO_TAG`
   in `.env`, `docker compose build`, `docker compose up -d`. Previous `LIVENTO_TAG` images still on disk
   (`docker image ls 'livento/*'`) make this instant. Schema: the previous code
   normally tolerates the new schema when the migration was additive; if a migration must be undone use its
   `.down.sql` only after reading it (some drop data) or restore the pre-upgrade dump. Keep the previous
   `LIVENTO_TAG` images on disk until the new release is accepted.

## Assumptions

- Gateway = the nginx from `deployments/free-preview/gateway.conf`, adapted; the Studio image's hard-coded
  `proxy_pass http://nginx:8080/api/` is satisfied by the network alias `nginx` on the `gateway` service
  (no Livento-Web change needed). Caddy sends `/api`, `/webhooks` straight to the gateway.
- No registry: images are built locally (`livento/<svc>:local` by default). Three subdomains: studio, www (site), api.
- The AI Runtime is reached over the public internet by default: HTTPS + the shared bearer/internal secrets + a firewall
  allow-list on the AI-runtime server limited to THIS VM's IP; Runtime admin routes must never be exposed publicly.
  A private link (WireGuard / VPC peering) is a later improvement: only `AI_RUNTIME_BASE_URL` changes.
- Optional services (customer, audit, analytics, ClickHouse) stay OFF: not needed for the Facebook demo.
- `STREAM_PREPARATION_TIMEOUT` stays 10m (accept-011's 2h was only because ai-connector was absent).
- `APP_ENV` and the allowlist `environment` are both `production` by default. If the Facebook connector rejects the
  dev-mode app/Page under production mode, change `APP_ENV` and both allowlist `environment` values TOGETHER to the value
  accept-011 used (`development`) and record the change; preflight warns when they differ.
- `APP_ENV=production` => DB `sslmode=verify-full` is enforced by `pkg/database`; set otherwise only for trials.
- The Runtime is reachable from this VM at `AI_RUNTIME_BASE_URL` and shares `AI_RUNTIME_MEDIA_SECRET`,
  `AI_WEBHOOK_SECRET`, viewer/operator tokens with ai-connector.
- Facebook webhook path `/api/v1/webhooks/facebook` and OAuth callback `/platforms/oauth/callback` are taken
  from the gateway routes and Studio source; not exercised.

## What is NOT verified

Nothing here was deployed, started, or pointed at a real DB, LiveKit, Meta or Runtime. Docker daemon was
not running when this was written: only `docker compose config` (parse/interpolation) was run, plus
`bash -n` on the script. Not done: `nginx -t` on `gateway.conf`, Caddy config validation, image pulls/builds,
healthchecks, `read_only` + tmpfs sufficiency per image, Kafka/Redis start under `cap_drop: ALL` and the
non-root users, `shellcheck` (not installed), memory figures under load, TLS issuance, DB role SQL
(`db/roles.sql.example` is a template for the DBA to review), Studio-side CSP with LiveKit Cloud WSS
(`connect-src https: wss:` is assumed to cover it), and everything on the Meta side.
