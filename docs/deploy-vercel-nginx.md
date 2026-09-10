# Deploy Vercel Frontend With Nginx Backend

## Target shape

- Frontend: Vercel static site from `../Livento-Web/apps/studio`.
- Backend: Go services behind the Nginx gateway from `deployments/nginx`.
- Public API base URL: `https://stopwatch-heroics-contently.ngrok-free.dev`.

If the real API domain is different, update `vercel.json` and `../Livento-Web/apps/studio/vercel.json`.

## 1. Create or log in to Vercel

Open:

```text
https://vercel.com/signup
```

or:

```text
https://vercel.com/login
```

Install and log in with the CLI:

```powershell
npm i -g vercel
vercel login
vercel whoami
```

## 2. Link the Vercel project

```powershell
cd D:\Work\Programs\go\Livento\web\landing
vercel
```

Use these answers for a new project:

```text
Set up and deploy? yes
Which scope? choose your account or team
Link to existing project? no
Project name? livento-landing
In which directory is your code located? ./
Want to modify settings? no
```

After this, Vercel creates:

```text
../Livento-Web/apps/studio/.vercel/project.json
```

Read it:

```powershell
Get-Content .vercel\project.json
```

Copy:

- `orgId` to `VERCEL_ORG_ID`
- `projectId` to `VERCEL_PROJECT_ID`

## 3. Create a Vercel token

Open:

```text
https://vercel.com/account/settings/tokens
```

Create a token named `livento-deploy` and copy it once. Use it as:

```text
VERCEL_TOKEN
```

For a team account, create the token while the correct Vercel account is active.

## 4. Deploy frontend

Interactive deploy:

```powershell
cd D:\Work\Programs\go\Livento\web\landing
vercel deploy --prod
```

Token deploy:

```powershell
$env:VERCEL_TOKEN="paste-token-here"
cd D:\Work\Programs\go\Livento\web\landing
vercel deploy --prod --token $env:VERCEL_TOKEN
```

## 5. Run backend and Nginx gateway

On the backend host or VPS:

```powershell
cd D:\Work\Programs\go\Livento
docker compose --env-file .env --profile app up -d --build nginx
```

The gateway listens on host port `NGINX_PORT`, default `8080`.

Health check:

```powershell
curl http://YOUR_SERVER_IP:8080/healthz
```

Expected response:

```json
{"status":"ok"}
```

## 6. Point DNS to backend

In your DNS provider, create:

```text
Type: A
Name: api
Value: YOUR_SERVER_IP
```

Then terminate HTTPS for:

```text
https://stopwatch-heroics-contently.ngrok-free.dev
```

You can use Cloudflare proxy mode, a host-level TLS proxy, or a production
Nginx/Ingress in front of this Docker Compose gateway.

## 7. Verify frontend to backend

After Vercel and API DNS are both ready:

```powershell
curl https://stopwatch-heroics-contently.ngrok-free.dev/healthz
curl https://YOUR_VERCEL_DOMAIN/api/v1/auth/health
```

The second URL goes through Vercel's `/api/*` rewrite and then reaches the
Nginx gateway.
