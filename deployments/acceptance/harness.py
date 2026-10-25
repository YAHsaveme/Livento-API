"""P0-FB-022 LOCAL-ONLY acceptance harness: client helpers, seeding and evidence capture."""

from __future__ import annotations

import asyncio
import base64
import hashlib
import hmac
import json
import sys
import time
import http.client as httpc
import urllib.parse
import uuid
from datetime import datetime, timezone
from pathlib import Path

import asyncpg

import stack as S

# Read-only use of the Runtime checkout's start-command identity (same length-prefixed hash the API uses).
sys.path.insert(0, str(S.CACHE / "runtime-src/services/product/backend_service/src"))

LABEL = "LOCAL-ONLY: controlled doubles; not Facebook, LemonSlice, LiveKit, LLM or TTS evidence"


class Fail(AssertionError):
    pass


def check(cond: object, what: str, **detail) -> None:
    if not cond:
        raise Fail(f"{what} {json.dumps(detail, default=str)[:600]}")


TRANSPORT_RETRIES: list[
    dict
] = []  # reported in summary.json: connection resets retried on idempotent calls


def http(
    method: str,
    base: str,
    path: str,
    body=None,
    token=None,
    internal=None,
    timeout=8,
    retry=True,
):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    if internal:
        headers["X-Livento-Internal-Secret"] = internal
    data = None if body is None else json.dumps(body).encode()
    host = urllib.parse.urlsplit(base).netloc

    def once():
        # http.client (keep-alive semantics): urllib forces `Connection: close`, which on Windows makes a Go server that
        # rejects early (403) without reading the body reset the connection and drop the response.
        conn = httpc.HTTPConnection(host, timeout=timeout)
        try:
            conn.request(method, path, body=data, headers=headers)
            r = conn.getresponse()
            raw = r.read()
            try:
                return r.status, (json.loads(raw) if raw else None)
            except ValueError:
                return r.status, {"raw": raw[:200].decode(errors="replace")}
        finally:
            conn.close()

    try:
        return once()
    except (ConnectionError, httpc.RemoteDisconnected):
        if not retry:
            raise
        TRANSPORT_RETRIES.append({"method": method, "path": path.split("?")[0][-60:]})
        return once()


async def until(fn, seconds=20, what="condition"):
    end = time.time() + seconds
    last = None
    while time.time() < end:
        last = fn()
        if asyncio.iscoroutine(last) or asyncio.isfuture(last):
            last = await last
        if last:
            return last
        await asyncio.sleep(0.15)
    raise Fail(f"timeout waiting for {what}")


class Ctx:
    """One run: stack handle, DB pool, evidence recorder."""

    def __init__(self, stack: S.Stack):
        self.stack = stack
        self.sec = stack.secrets
        self.db: asyncpg.Connection | None = None
        self.sessions: list[dict] = []

    async def connect(self):
        self.db = await asyncpg.connect(S.dsn("acc_api"))

    # ---- Runtime ----------------------------------------------------------------------------
    def rt(self, method, path, body=None, admin=False):
        tok = self.sec["ADMIN_API_TOKEN" if admin else "BACKEND_API_TOKEN"]
        return http(method, S.url("runtime"), path, body, token=tok)

    def fixture(self, sid):
        return http("GET", S.url("runtime"), f"/fixture?sid={sid}")[1]

    def fixture_events(self, sid):
        return self.fixture(sid)["events"]

    def execution(self, sid):
        _, r = self.rt("GET", f"/api/v1/sessions/{sid}/execution")
        return r

    def command(self, ident, command, command_id, **extra):
        body = dict(
            tenant_id=ident["tenant_id"],
            business_session_id=ident["business_session_id"],
            runtime_session_id=ident["runtime_session_id"],
            generation=ident["generation"],
            command=command,
            command_id=command_id,
            actor_id="local022-owner",
            requested_at=datetime.now(timezone.utc).isoformat(),
            **extra,
        )
        return self.rt(
            "POST",
            f"/api/v1/sessions/{ident['runtime_session_id']}/execution/commands",
            body,
            admin=True,
        )

    # ---- session bring-up (real 007 flow over HTTP; API rows seeded by SQL like FIND-1/X) -----
    async def open_session(
        self,
        *,
        products=1,
        grant_ms: int | None = 600_000,
        start=True,
        ready=True,
        business_status="preparing",
        same_workspace_as: dict | None = None,
        title: str = "022 local-only",
    ) -> dict:
        tenant, owner, host, config, stream, gen, conn = (
            str(uuid.uuid4()) for _ in range(7)
        )
        if same_workspace_as:  # a second session of an existing workspace (same tenant, owner, host, config and connection)
            tenant, owner, host, config, conn = (
                same_workspace_as[k]
                for k in ("tenant_id", "owner", "host", "config", "conn")
            )
        ident = {"tenant_id": tenant, "business_session_id": stream, "generation": gen}
        _, reg = http(
            "POST",
            S.url("runtime"),
            "/fixture/register",
            dict(ident, products=products),
        )
        st, r = http(
            "POST",
            S.url("runtime"),
            "/api/v1/sessions",
            dict(ident, execution_contract="p0.execution.v1", rescue_commands=True),
            token=self.sec["BACKEND_API_TOKEN"],
            retry=False,
        )  # not idempotent: never retried
        check(st == 200, "runtime create session", status=st, body=r)
        ident["runtime_session_id"] = sid = r["session_id"]
        ident.update(
            script_set_id=reg["script_set_id"],
            products=reg["products"],
            claims=reg["claims"],
            approved_texts=reg["approved_texts"],
            marker=reg["marker"],
            claims_by_product=reg["claims_by_product"],
        )
        db = self.db
        if not same_workspace_as:
            await db.execute(
                "INSERT INTO users (id,email,password_hash) VALUES ($1,$2,'test')",
                uuid.UUID(owner),
                owner + "@022.local",
            )
            await db.execute(
                "INSERT INTO tenants (id,name,slug,created_by) VALUES ($1,'022 local-only',$2,$3)",
                uuid.UUID(tenant),
                "t-" + tenant,
                uuid.UUID(owner),
            )
            await db.execute(
                "INSERT INTO ai_hosts (id,tenant_id,name) VALUES ($1,$2,'local double host')",
                uuid.UUID(host),
                uuid.UUID(tenant),
            )
            await db.execute(
                "INSERT INTO ai_host_configs (id,ai_host_id,tenant_id,version,status) VALUES ($1,$2,$3,1,'active')",
                uuid.UUID(config),
                uuid.UUID(host),
                uuid.UUID(tenant),
            )
            await db.execute(
                "INSERT INTO platform_connections (id,tenant_id,platform,external_account_id,status,token_expires_at) "
                "VALUES ($1,$2,'facebook','local-platform','active',now()+interval '1 hour')",
                uuid.UUID(conn),
                uuid.UUID(tenant),
            )
        await db.execute(
            "INSERT INTO stream_sessions (id,tenant_id,ai_host_id,ai_host_config_id,title,platform_account_id,platform_connection_id,"
            "platform,status,scheduled_start_at,scheduled_end_at,catalog_preparation_mode) VALUES ($1,$2,$3,$4,$7,"
            "'local-platform',$5,'facebook',$6,now(),now()+interval '2 hours','merchant_preparation_required')",
            uuid.UUID(stream),
            uuid.UUID(tenant),
            uuid.UUID(host),
            uuid.UUID(config),
            uuid.UUID(conn),
            business_status,
            title,
        )
        ident["owner"] = owner
        ident["host"], ident["config"], ident["conn"] = host, config, conn
        if grant_ms and not same_workspace_as:
            st, _ = http(
                "POST",
                S.url("usage"),
                "/internal/v1/live-credits/grants",
                {
                    "tenant_id": tenant,
                    "amount_ms": grant_ms,
                    "actor_id": "local022-harness",
                    "reason": "local-only test entitlement",
                    "grant_key": "g-" + tenant,
                },
                internal=self.sec["LIVE_CREDIT_INTERNAL_SECRET"],
            )
            check(st in (200, 201), "grant local credits", status=st)
        meta = {
            "execution_contract": "p0.execution.v1",
            "execution_generation": gen,
            "execution_rescue": True,
        }
        await db.execute(
            "INSERT INTO ai_runtime_sessions (id,tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,"
            "idempotency_key,request_hash,status,metadata) VALUES ($8,$1,$2,$3,$4,$5,$6,repeat('a',64),'active',$7::jsonb)",
            uuid.UUID(tenant),
            uuid.UUID(stream),
            uuid.UUID(host),
            uuid.UUID(config),
            sid,
            "k-" + stream,
            json.dumps(meta),
            uuid.UUID(gen),
        )
        scope = {"tenant_id": tenant, "business_session_id": stream}
        binding = dict(
            contract_version="p0.v1",
            platform="facebook",
            connected_account_id="local-platform",
            external_session_id="local-live-" + stream[:8],
            **scope,
        )
        ident["binding"] = binding
        st, r = self.rt(
            "PUT",
            f"/api/v1/sessions/{sid}/script-set",
            dict(script_set_id=reg["script_set_id"], **scope),
        )
        check(st == 200, "bind approved script set", status=st, body=r)
        st, r = self.rt(
            "POST",
            f"/api/v1/sessions/{sid}/attach",
            {"products": [], "platform_event_binding": binding},
        )
        check(
            st == 200 and r["products"] == reg["products"],
            "attach approved catalog only",
            status=st,
            body=r,
        )
        if ready:
            st, r = self.rt(
                "POST",
                f"/api/v1/sessions/{sid}/execution/evidence",
                dict(
                    tenant_id=tenant,
                    business_session_id=stream,
                    runtime_session_id=sid,
                    generation=gen,
                    kind="runtime_ready",
                    phase="ready",
                    sequence=1,
                    occurred_at=datetime.now(timezone.utc).isoformat(),
                    media_readiness=dict(
                        readiness_id="local-ready-1",
                        destination_id="local-destination",
                        source_id="local-source",
                        media_ready=True,
                        platform_ready=True,
                    ),
                ),
                admin=True,
            )
            check(st == 200, "runtime_ready evidence", status=st, body=r)
        if start:
            self.start(ident)
        self.sessions.append(ident)
        return ident

    def api_command(
        self, ident, command, command_id, requested_at=None, as_tenant=None
    ):
        """Merchant-path command through the real ai-connector facade (JWT owner -> API -> Runtime)."""
        t = as_tenant or ident["tenant_id"]
        body = dict(
            tenant_id=ident["tenant_id"],
            business_session_id=ident["business_session_id"],
            runtime_session_id=ident["runtime_session_id"],
            generation=ident["generation"],
            command=command,
            command_id=command_id,
            expected_generation=ident["generation"],
            requested_at=requested_at or datetime.now(timezone.utc).isoformat(),
        )
        return http(
            "POST",
            S.url("ai"),
            f"/api/v1/workspaces/{t}/ai-runtime/sessions/{ident['business_session_id']}/execution/commands",
            body,
            token=self.jwt(ident),
        )

    def start(self, ident, command_id=None):
        from backend.application.execution_contract import (
            ExecutionIdentity,
            start_command_id,
        )

        cid = command_id or start_command_id(
            ExecutionIdentity(
                tenant_id=ident["tenant_id"],
                business_session_id=ident["business_session_id"],
                runtime_session_id=ident["runtime_session_id"],
                generation=ident["generation"],
            )
        )
        st, r = self.command(ident, "start", cid)
        check(
            st == 200 and r["outcome"]["status"] == "applied",
            "start applied",
            status=st,
            body=r,
        )
        return r

    def comment(self, ident, text, event_id=None, **over):
        """Canonical p0.v1 viewer comment straight to the Runtime ingress.

        LOCAL-ONLY: the moderation_ref is a harness label, because API moderation/platform-connector
        are not in this loop; this exercises Runtime reducer/Director/grounding, not moderation.
        """
        b = ident["binding"]
        ev = dict(
            event_id=event_id or "ev-" + uuid.uuid4().hex[:12],
            platform="facebook",
            contract_version="p0.v1",
            source_stream_id=b["business_session_id"],
            tenant_id=b["tenant_id"],
            business_session_id=b["business_session_id"],
            connected_account_id=b["connected_account_id"],
            external_session_id=b["external_session_id"],
            source_message_id="msg-" + uuid.uuid4().hex[:10],
            moderation_ref="local022-moderated",
            occurred_at=time.time(),
            type="viewer.comment",
            viewer={"viewer_id": "local-viewer-1", "display_name": "Local Viewer"},
            payload={"text": text},
        )
        ev.update(over)
        return self.rt(
            "POST",
            f"/api/v1/sessions/{ident['runtime_session_id']}/events",
            {"events": [ev], "delivery_outcomes_v1": True},
        ), ev["event_id"]

    async def go_live(self, ident):
        """Stand-in for the API media receipt (media join is OFF locally): correlated first_ai_broadcast evidence.

        LOCAL-ONLY: the media evidence id is a harness literal; no media, egress or viewer exists.
        """
        sid = ident["runtime_session_id"]
        rec = await until(
            lambda: next(
                (
                    e
                    for e in self.fixture_events(sid)
                    if e.get("type") == "execution.opening_media"
                ),
                None,
            ),
            15,
            "opening media receipt",
        )
        ex = self.execution(sid)["state"]
        st, r = self.rt(
            "POST",
            f"/api/v1/sessions/{sid}/execution/evidence",
            dict(
                tenant_id=ident["tenant_id"],
                business_session_id=ident["business_session_id"],
                runtime_session_id=sid,
                generation=ident["generation"],
                kind="first_ai_broadcast",
                phase="warming",
                sequence=ex["sequence"] + 1,
                occurred_at=datetime.now(timezone.utc).isoformat(),
                opening_turn_id=rec["opening_turn_id"],
                media_utterance_id=rec["media_utterance_id"],
                media_evidence_id="local022-media-evidence",
                media_readiness=ex["media_readiness"],
            ),
            admin=True,
        )
        check(st == 200, "first_ai_broadcast evidence", status=st, body=r)
        return r["state"]

    def finish(self, ident, reason="normal_end"):
        """Stand-in for media teardown (media join is OFF locally): terminal evidence ending -> ended.

        LOCAL-ONLY: proves Runtime terminal record + API terminal/business convergence, not egress cleanup.
        """
        sid = ident["runtime_session_id"]
        ex = self.execution(sid)["state"]
        return self.rt(
            "POST",
            f"/api/v1/sessions/{sid}/execution/evidence",
            dict(
                tenant_id=ident["tenant_id"],
                business_session_id=ident["business_session_id"],
                runtime_session_id=sid,
                generation=ident["generation"],
                kind="terminal",
                phase="ended",
                reason_code=reason,
                sequence=ex["sequence"] + 1,
                occurred_at=datetime.now(timezone.utc).isoformat(),
            ),
            admin=True,
        )

    def api_stop_runtime(self, ident):
        """Real API cleanup call: ai-connector facade stop -> Runtime session cleanup -> terminal record outbox."""
        return http(
            "POST",
            S.url("ai"),
            f"/api/v1/workspaces/{ident['tenant_id']}/ai-runtime/sessions/{ident['business_session_id']}/stop",
            None,
            token=self.jwt(ident),
        )  # no body: the handler ignores it and an early reply races an unread body (Windows RST)

    def lease(self, ident, key, final=False):
        return http(
            "POST",
            S.url("usage"),
            "/internal/v1/live-credits/leases",
            dict(
                tenant_id=ident["tenant_id"],
                business_session_id=ident["business_session_id"],
                runtime_session_id=ident["runtime_session_id"],
                generation=ident["generation"],
                request_key=key,
                final=final,
            ),
            internal=self.sec["LIVE_CREDIT_INTERNAL_SECRET"],
        )

    def web_jwt(self, user_id: str, tenants: list[str]) -> str:
        """Browser access token: one owner across several workspaces (same claims as jwt(); per-run secret)."""
        enc = lambda v: (
            base64.urlsafe_b64encode(json.dumps(v).encode()).rstrip(b"=").decode()
        )
        unsigned = (
            enc({"alg": "HS256", "typ": "JWT"})
            + "."
            + enc(
                {
                    "iss": "livento-auth",
                    "aud": "livento-api",
                    "token_type": "access",
                    "email_verified": True,
                    "legal_version": "2026-10-21",
                    "user_id": user_id,
                    "tenant_ids": tenants,
                    "tenant_roles": {t: "owner" for t in tenants},
                    "exp": int(time.time()) + 3600,
                }
            )
        )
        sig = hmac.new(
            self.sec["JWT_SECRET"].encode(), unsigned.encode(), hashlib.sha256
        ).digest()
        return unsigned + "." + base64.urlsafe_b64encode(sig).rstrip(b"=").decode()

    def jwt(self, ident) -> str:
        """HS256 owner access token (same claims the FIND-1 suite mints); secret is generated per run."""
        enc = lambda v: (
            base64.urlsafe_b64encode(json.dumps(v).encode()).rstrip(b"=").decode()
        )
        t = ident["tenant_id"]
        unsigned = (
            enc({"alg": "HS256", "typ": "JWT"})
            + "."
            + enc(
                {
                    "iss": "livento-auth",
                    "aud": "livento-api",
                    "token_type": "access",
                    "email_verified": True,
                    "legal_version": "2026-10-21",
                    "user_id": ident["owner"],
                    "tenant_ids": [t],
                    "tenant_roles": {t: "owner"},
                    "exp": int(time.time()) + 3600,
                }
            )
        )
        sig = hmac.new(
            self.sec["JWT_SECRET"].encode(), unsigned.encode(), hashlib.sha256
        ).digest()
        return unsigned + "." + base64.urlsafe_b64encode(sig).rstrip(b"=").decode()

    def owner(self, ident, method, action, body=None, as_tenant=None):
        """Owner API call on stream-service: /api/v1/workspaces/{tenant}/streams/{session}/{action}."""
        t = as_tenant or ident["tenant_id"]
        return http(
            method,
            S.url("stream"),
            f"/api/v1/workspaces/{t}/streams/{ident['business_session_id']}/{action}".rstrip(
                "/"
            ),
            body if body is not None else ({} if method == "POST" else None),
            token=self.jwt(ident),
        )

    def spoken(self, sid, action):
        return [
            e
            for e in self.fixture_events(sid)
            if e.get("type") == "coordinator.speak_finished"
            and e.get("action") == action
        ]

    # ---- DB reads -------------------------------------------------------------------------------
    async def terminal(self, ident):
        row = await self.db.fetchrow(
            "SELECT terminal_phase,reason_code,failure_class,business_outcome,source,record_hash FROM ai_runtime_terminal_outcomes "
            "WHERE stream_session_id=$1::uuid",
            ident["business_session_id"],
        )
        return dict(row) if row else None

    async def stream_status(self, ident):
        return await self.db.fetchval(
            "SELECT status FROM stream_sessions WHERE id=$1::uuid",
            ident["business_session_id"],
        )

    async def count(self, table, ident, col="stream_session_id"):
        return await self.db.fetchval(
            f"SELECT count(*) FROM {table} WHERE {col}=$1::uuid",
            ident["business_session_id"],
        )

    def credit_balance(self, ident):
        for path in (
            "/internal/v1/live-credits/balance?tenant_id=",
            "/internal/v1/live-credits/balances/",
        ):
            st, r = http(
                "GET",
                S.url("usage"),
                path + ident["tenant_id"],
                internal=self.sec["LIVE_CREDIT_INTERNAL_SECRET"],
            )
            if st == 200:
                return r
        return None


class Browser:
    """Python side of browser_driver.cjs (Playwright over a JSON-lines pipe). LOCAL-ONLY: only the local Studio dev server is visited."""

    def __init__(self, stack: S.Stack, studio_dir: Path):
        import subprocess

        env = {
            k: v
            for k, v in __import__("os").environ.items()
            if k.upper()
            in (
                "PATH",
                "SYSTEMROOT",
                "WINDIR",
                "TEMP",
                "TMP",
                "USERPROFILE",
                "LOCALAPPDATA",
                "APPDATA",
                "HOME",
            )
        }
        env["ACC_STUDIO_DIR"] = str(studio_dir)
        flags = subprocess.CREATE_NO_WINDOW if __import__("os").name == "nt" else 0
        self.stack = stack
        self.p = subprocess.Popen(
            ["node", str(Path(__file__).parent / "browser_driver.cjs")],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=(stack.logs / "browser.stderr.log").open("ab"),
            env=env,
            text=True,
            encoding="utf-8",
            creationflags=flags,
        )
        stack.children["browser"] = self.p
        stack.record()
        self.n = 0

    def call(self, op: str, **kw):
        self.n += 1
        self.p.stdin.write(json.dumps(dict(kw, id=self.n, op=op)) + "\n")
        self.p.stdin.flush()
        reply = json.loads(self.p.stdout.readline())
        if not reply["ok"]:
            raise Fail(f"browser {op} {json.dumps(kw)[:200]}: {reply['error']}")
        return reply["value"]

    def close(self):
        try:
            self.call("quit")
        except Exception:
            pass


class Rec:
    """Scenario recorder: every assertion is kept (pass or fail) so evidence shows what was actually checked."""

    def __init__(self, name: str, covers: str):
        self.name, self.covers = name, covers
        self.checks: list[dict] = []
        self.data: dict = {}
        self.t0 = time.time()

    def ok(self, what: str, cond: object, **detail) -> bool:
        self.checks.append(
            {
                "check": what,
                "ok": bool(cond),
                "detail": json.loads(json.dumps(detail, default=str)),
            }
        )
        return bool(cond)

    @property
    def passed(self) -> bool:
        return bool(self.checks) and all(c["ok"] for c in self.checks)


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()
