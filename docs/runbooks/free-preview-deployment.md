# Livento free-preview deployment runbook

This runbook deploys the Livento web frontend on Vercel, PostgreSQL on Neon
Free, and the Livento backend stack on one Oracle Cloud Always Free Ubuntu VM.
It is suitable for a secured preview and integration testing. It is not a
production SLA: a single VM is still a single point of failure, and free plans
may be suspended, reclaimed, throttled, or changed by their providers.

## Architecture and security boundary

```text
Browser
  -> https://livento.vercel.app
  -> https://api.livento.me (Caddy TLS -> NGINX gateway -> 12 Go services)
  -> wss://live.livento.me (Caddy TLS -> LiveKit)

Backend private Docker network
  -> Neon PostgreSQL over TLS
  -> Redis, Kafka, ClickHouse, LiveKit

Public VM ports
  TCP 22, 80, 443, 7881
  UDP 443, 7882
```

PostgreSQL, Redis, Kafka, ClickHouse, and every application service port remain
private. Provider tokens are encrypted with AES-256-GCM before database
storage. Runtime secrets live only in `runtime.env` on the VM with permission
`600`; this file must never enter Git, chat, a screenshot, or a support ticket.

## Owner actions required before Codex can finish deployment

Account login, acceptance of provider terms, CAPTCHA, payment-card identity
verification, and retrieval of secret values must be completed by the account
owner. Do not paste any secret into Codex chat.

### 1. Create the Neon database

1. Sign in at <https://console.neon.tech/>.
2. Create a project named `livento-production`.
3. Select the region closest to the Oracle VM and Livento customers.
4. Create/use database `livento`.
5. Open **Connect** and copy both PostgreSQL URLs. Each must include
   `sslmode=require`:
   - **Direct connection** (hostname does not contain `-pooler`) for migrations.
   - **Pooled connection** (hostname contains `-pooler`) for backend runtime.
6. Save the direct URL as one line in a local file outside the repository, for
   example `C:\Users\ASUS\livento-neon-direct-url.secret`. Store the pooled URL
   in your password manager for the server configuration step. Do not add
   quotes or another line, and never commit either URL.
7. In Neon, create a branch named
   `pre-livento-000027-YYYYMMDD-HHMM` immediately before migration.
8. From the repository root, run:

   ```powershell
   pwsh .\scripts\free-preview\Invoke-LiventoNeonMigrations.ps1 `
     -DatabaseUrlFile C:\Users\ASUS\livento-neon-direct-url.secret `
     -BackupConfirmed
   ```

The command refuses pooled or non-TLS URLs, dirty migration state, versions
newer than the code, and any final version other than `27`.

### 2. Create the Oracle Always Free VM

1. Sign in at <https://cloud.oracle.com/>.
2. Create an Ubuntu 24.04 LTS VM using an **Always Free eligible**
   `VM.Standard.A1.Flex` shape.
3. Allocate no more than the account's current Always Free CPU/RAM quota. A
   practical starting point is 2 OCPUs and 12 GB RAM.
4. Use a 50 GB boot volume and assign a reserved public IPv4 address.
5. Add your SSH public key. Keep the private key only on your computer.
6. In the VM subnet Network Security Group or Security List, allow:

   - TCP 22 from your current public IP only.
   - TCP 80 and 443 from the internet.
   - UDP 443 from the internet for HTTP/3.
   - TCP 7881 and UDP 7882 from the internet for LiveKit media.

7. Do not open ports 5432, 6379, 9094, 8123, 9000, 8001-8012, or 8080.

If Oracle reports that the A1 shape has no capacity, retry in another
availability domain or later. Do not silently select a paid shape.

### 3. Configure DNS before starting TLS

Create these DNS `A` records pointing at the reserved Oracle public IPv4:

```text
api.livento.me   -> ORACLE_PUBLIC_IP
live.livento.me  -> ORACLE_PUBLIC_IP
```

If Cloudflare manages the zone, start both records as **DNS only** while Caddy
obtains certificates. LiveKit media ports are not proxied by the normal
Cloudflare orange-cloud proxy.

### 4. Upload and harden the host

From Windows PowerShell:

```powershell
pwsh .\scripts\free-preview\Copy-LiventoDeploymentBundle.ps1 `
  -Server ORACLE_PUBLIC_IP `
  -User ubuntu `
  -SshKeyPath C:\secure\livento-oracle.key
```

Then connect and bootstrap:

```bash
ssh -i C:\secure\livento-oracle.key ubuntu@ORACLE_PUBLIC_IP
cd ~/livento-deployment/free-preview
chmod +x ./*.sh
sudo ./bootstrap-ubuntu.sh
```

Log out and reconnect after bootstrap so the `ubuntu` user receives Docker
group membership. Then install the bundle:

```bash
sudo rsync -a --delete ~/livento-deployment/free-preview/ /opt/livento/
sudo chown -R ubuntu:ubuntu /opt/livento
cd /opt/livento
```

The `--delete` target is the explicit `/opt/livento` deployment directory only.
It must never be replaced with `/`, `/opt`, a home directory, or a variable
whose resolved value has not been checked.

### 5. Generate server secrets

Run:

```bash
cd /opt/livento
chmod +x ./*.sh
./configure-secrets.sh
```

Enter the Neon **pooled** connection URL when prompted. Input is hidden. If the
AI runtime has not been deployed, leave its URL blank. The script then uses the
reserved `.invalid` domain and disables AI Kafka consumers, so AI requests fail
closed while the rest of the backend can run.

Only enter a TikTok Client Secret after rotating the leaked secret in the
TikTok Developer Portal. The script also accepts credentials issued by TikTok
Shop, Google/YouTube, Meta/Facebook, Twitch and partner platforms. Every
platform is optional during bootstrap; leaving a credential pair blank safely
keeps that connector unavailable. Leave the RTMP allowlist blank until exact
official ingest hosts are available from approved provider accounts.

Audit what remains without printing any secret value:

```bash
cd /opt/livento
./set-external-credential.sh --list
./check-platform-config.sh
```

When a provider issues a credential later, update only that value with
`./set-external-credential.sh CREDENTIAL_NAME`. The input is hidden and the
script atomically preserves the rest of `runtime.env`; it does not rotate JWT,
OAuth-state or token-encryption keys.

Back up `/opt/livento/runtime.env` in an approved encrypted password manager.
Never rerun `configure-secrets.sh --force` casually: it rotates JWT, token
encryption, webhook, LiveKit, and internal service keys.

### 6. Create a read-only GHCR credential

Because the repository container packages are private:

1. In GitHub, create a classic personal access token for the deployment owner.
2. Grant only `read:packages` plus the minimum repository read access GitHub
   requires for this private package.
3. Set an expiry and store the token in a password manager.
4. Do not put it in `runtime.env`.

The deployment script reads the token with hidden terminal input, pulls the
images, and logs out of GHCR immediately afterwards.

### 7. Deploy and verify

Use an immutable short commit SHA tag published by the CD workflow:

```bash
cd /opt/livento
./deploy.sh --tag SHORT_COMMIT_SHA
./health.sh
```

`deploy.sh` validates Compose, waits up to ten minutes for every liveness
health check, verifies the public HTTPS gateway, records release history, and
does not print secrets. When AI is configured, it additionally requires the AI
connector readiness check to pass.

Expected public checks:

```bash
curl --fail https://api.livento.me/healthz
curl --fail https://api.livento.me/
```

Expected private ports from another internet host: connection refused or
timeout for 5432, 6379, 9094, 8123, 8001-8012, and 8080.

### 8. Connect Vercel

In the Vercel `livento` project, add this environment variable to Production
and Preview:

```text
VITE_LIVENTO_API_BASE_URL=https://api.livento.me/api/v1
```

Redeploy the frontend and verify login, workspace selection, Studio loading,
SSE connection, platform readiness, and logout. The browser Network panel must
show only HTTPS requests to `api.livento.me`; no provider token or internal
secret may appear in browser storage, JavaScript bundles, URLs, or logs.

## Rollback

Application rollback is immutable and does not automatically reverse database
migrations:

```bash
cd /opt/livento
./rollback.sh
./health.sh
```

For a schema incident, stop writes, preserve logs, and use the Neon backup
branch created immediately before migration. Do not run destructive `down`
migrations against production data without a reviewed recovery plan.

## Remaining gates for real livestream production

- Rotate the exposed TikTok Client Secret and update `runtime.env`.
- Obtain approved TikTok/Facebook/YouTube credentials and partner permissions.
- Add only exact official RTMP ingest host suffixes and keep platform live
  flags disabled until approvals are documented.
- Configure the real AI runtime HTTPS URL plus viewer/admin credentials; set
  `AI_RUNTIME_CONFIGURED=true`; restart `ai-connector-service`; require
  `/readyz` to pass.
- Add LiveKit Egress on a separately capacity-tested host before enabling RTMP
  broadcasting. Browser preview alone does not publish a composed stream.
- Add off-host backups, monitoring/alerting, vulnerability scanning, capacity
  tests, a second application node, and a documented disaster-recovery test
  before treating the system as production.
