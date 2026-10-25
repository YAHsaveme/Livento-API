"""P0-FB-022-B LOCAL-ONLY browser gateway.

The Livento Studio web app talks to ONE API base URL; the real API is several services. This in-process gateway routes the
requests the merchant journey depends on to the REAL services started by the harness and answers the remaining "shell" reads
(workspace list, members, AI host rows, moderation queue, analytics, platform catalog, auth refresh) from harness-held seed data.

Real (forwarded):  /workspaces/{t}/ai-runtime/**  -> ai-connector-service   (facade to the real Runtime composition)
                   /workspaces/{t}/streams/**     -> stream-service
                   /workspaces/{t}/live-credits/**, /budget/** -> usage-service
Stub (labelled):   everything else. Every stubbed path is counted and written to the evidence (`gateway.json`).
Never stubbed: merchant outcomes, command outcomes, execution state, live credit summary.
"""

from __future__ import annotations

import http.client as httpc
import json
import re
import threading
import time
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Callable

import stack as S

FORWARD = (  # (regex on the path after /api/v1, service key)
    (re.compile(r"^/workspaces/[^/]+/ai-runtime(/|$)"), "ai"),
    (re.compile(r"^/workspaces/[^/]+/streams(/|$)"), "stream"),
    (re.compile(r"^/workspaces/[^/]+/(live-credits|budget)(/|$)"), "usage"),
)


class Gateway:
    def __init__(self, port: int, shell: Callable[[], dict], token: Callable[[], str]):
        self.port, self.shell, self.token = port, shell, token
        self.forwarded: Counter = Counter()
        self.stubbed: Counter = Counter()
        self.failed: Counter = Counter()
        self.log: list[dict] = []
        self.commands: dict[
            str, str
        ] = {}  # command_id -> command, seen on POST (even when the request is then dropped)
        self.fault: str | None = (
            None  # network fault on the next command POSTs: "drop_request" | "drop_response"
        )
        self.fault_left = 0  # how many POSTs it hits (2 = the browser's automatic retry of a reset connection is dropped too)
        self.lie = False  # MUTATION: answer command lookups for unknown commands as if they had been applied
        self.outage = False  # MUTATION: answer the outcomes read as unavailable
        gw = self

        class H(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):  # quiet
                pass

            def _cors(self):
                origin = self.headers.get("Origin", "*")
                self.send_header("Access-Control-Allow-Origin", origin)
                self.send_header("Access-Control-Allow-Credentials", "true")
                self.send_header(
                    "Access-Control-Allow-Headers",
                    self.headers.get("Access-Control-Request-Headers", "*"),
                )
                self.send_header(
                    "Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS"
                )
                self.send_header("Vary", "Origin")

            def _send(self, status: int, body: bytes, ctype="application/json"):
                self.send_response(status)
                self._cors()
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                try:
                    self.wfile.write(body)
                except OSError:  # the browser aborted the request (navigation/reload): nothing to deliver
                    self.close_connection = True

            def do_OPTIONS(self):
                self.send_response(204)
                self._cors()
                self.send_header("Content-Length", "0")
                self.end_headers()

            def _handle(self):
                n = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(n) if n else None
                path = self.path.split("?")[0]
                gw.log.append({"t": time.time(), "m": self.command, "p": path})
                if path == "/healthz":
                    return self._send(200, b'{"status":"ok"}')
                rel = path[len("/api/v1") :] if path.startswith("/api/v1") else path
                if (
                    self.command == "POST"
                    and rel.endswith("/execution/commands")
                    and body
                ):
                    try:
                        sent = json.loads(body)
                        gw.commands[sent["command_id"]] = sent["command"]
                    except (ValueError, KeyError):
                        pass
                    if gw.fault and gw.fault_left > 0:
                        fault = gw.fault
                        gw.fault_left -= 1
                        if gw.fault_left == 0:
                            gw.fault = None
                        if fault == "drop_response":
                            self._forward("ai", body, send=False)
                        gw.log.append({"t": time.time(), "fault": fault})
                        self.close_connection = True
                        try:
                            self.connection.shutdown(2)
                        except OSError:
                            pass
                        return
                if gw.outage and rel.endswith("/outcomes"):
                    return self._send(
                        503,
                        b'{"success":false,"error":{"code":"MERCHANT_OUTCOMES_UNAVAILABLE","message":"mutation"}}',
                    )
                for rx, svc in FORWARD:
                    if rx.match(rel):
                        return self._forward(svc, body)
                return self._stub(rel, body)

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = _handle

            def _forward(self, svc: str, body, send: bool = True):
                key = f"{self.command} {re.sub(r'[0-9a-f]{8}-[0-9a-f-]{27}', '{id}', self.path.split('?')[0])}"
                headers = {
                    k: v
                    for k, v in self.headers.items()
                    if k.lower()
                    in (
                        "authorization",
                        "content-type",
                        "x-livento-client",
                        "idempotency-key",
                        "accept",
                    )
                }
                try:
                    conn = httpc.HTTPConnection("127.0.0.1", S.PORTS[svc], timeout=15)
                    conn.request(self.command, self.path, body=body, headers=headers)
                    r = conn.getresponse()
                    raw = r.read()
                    conn.close()
                except Exception as exc:  # the real service is down: the browser sees a gateway error, never invented data
                    gw.failed[key] += 1
                    return self._send(
                        502,
                        json.dumps(
                            {
                                "success": False,
                                "error": {
                                    "code": "BAD_GATEWAY",
                                    "message": type(exc).__name__,
                                },
                            }
                        ).encode(),
                    )
                gw.forwarded[key] += 1
                if not send:
                    return None
                m = re.search(r"/execution/commands/([^/?]+)", self.path)
                if gw.lie and self.command == "GET" and m and r.status == 200:
                    doc = json.loads(raw)
                    if (
                        doc.get("data", {}).get("state") == "not_recorded"
                        and m[1] in gw.commands
                    ):
                        d = doc["data"]
                        d["state"], d["command"] = "recorded", gw.commands[m[1]]
                        d["outcome"] = {
                            "command_id": m[1],
                            "command": gw.commands[m[1]],
                            "status": "applied",
                            "reason_code": "applied_command",
                            "effect": None,
                            "held": None,
                            "sequence": 99,
                            "result_at": d["read_at"],
                        }
                        raw = json.dumps(doc).encode()
                return self._send(
                    r.status, raw, r.getheader("Content-Type") or "application/json"
                )

            def _stub(self, rel: str, body):
                key = f"{self.command} {re.sub(r'[0-9a-f]{8}-[0-9a-f-]{27}', '{id}', rel)}"
                gw.stubbed[key] += 1
                data = gw._stub_data(self.command, rel)
                if data is None:
                    return self._send(
                        404,
                        b'{"success":false,"error":{"code":"NOT_FOUND","message":"not provided by the local gateway"}}',
                    )
                return self._send(
                    200, json.dumps({"success": True, "data": data}).encode()
                )

        self.server = ThreadingHTTPServer(("127.0.0.1", port), H)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()

    # ---- shell stubs -------------------------------------------------------------------------
    def _stub_data(self, method: str, rel: str):
        sh = self.shell()
        user = sh["user"]
        tenants = sh["tenants"]
        if method == "POST" and rel == "/auth/refresh":
            return {
                "access_token": self.token(),
                "refresh_token": "local-only",
                "expires_in": 3600,
            }
        if rel.rstrip("/") == "/tenants/workspaces":
            return [
                {
                    "id": t["tenant_id"],
                    "name": t["name"],
                    "slug": "t-" + t["tenant_id"],
                    "created_by": user,
                    "created_at": "2026-10-06T00:00:00Z",
                }
                for t in tenants
            ]
        m = re.match(r"^/tenants/workspaces/([^/]+)/members/?$", rel)
        if m:
            return [
                {
                    "id": "m-" + m[1],
                    "tenant_id": m[1],
                    "user_id": user,
                    "role": "owner",
                    "email": "owner@022.local",
                    "is_active": True,
                }
            ]
        if re.match(r"^/tenants/workspaces/[^/]+/invitations/?$", rel):
            return []
        m = re.match(r"^/workspaces/([^/]+)/ai-hosts/?$", rel)
        if m:
            return [
                {"id": t["host"], "tenant_id": m[1], "name": "local double host"}
                for t in tenants
                if t["tenant_id"] == m[1]
            ]
        m = re.match(r"^/workspaces/([^/]+)/ai-hosts/([^/]+)/configs/?$", rel)
        if m:
            return [
                {
                    "id": t["config"],
                    "ai_host_id": m[2],
                    "tenant_id": m[1],
                    "version": 1,
                    "status": "active",
                    "media_profile": {
                        "style_preset": "local",
                        "resolution": "720p",
                        "frame_count": 25,
                        "voice_provider": "local-double",
                        "voice_id": "local",
                        "audio_settings": {
                            "background_music": False,
                            "volume_level": 1,
                        },
                    },
                    "prompt_config": {
                        "system_prompt": "local double",
                        "max_duration_sec": 600,
                    },
                }
                for t in tenants
                if t["tenant_id"] == m[1]
            ]
        if re.match(r"^/workspaces/[^/]+/moderation/queue/?$", rel):
            return {"items": [], "total": 0}
        if re.match(r"^/workspaces/[^/]+/platforms/catalog/?$", rel):
            return {"items": []}
        z = "2026-10-06T00:00:00Z"
        if rel.endswith("/analytics/overview"):
            return {
                "from": z,
                "to": z,
                **{
                    k: 0
                    for k in (
                        "streams_started",
                        "streams_completed",
                        "streams_failed",
                        "engagements",
                        "unique_viewers",
                        "ai_requests",
                        "ai_failures",
                        "input_tokens",
                        "output_tokens",
                        "gpu_seconds",
                        "moderation_flags",
                    )
                },
            }
        if rel.endswith("/analytics/timeseries"):
            return {"metric": "engagements", "interval": "day", "points": []}
        if rel.endswith("/analytics/usage") or rel.endswith("/analytics/platforms"):
            return []
        if rel.endswith(
            "/analytics/viewers"
        ):  # the API's empty aggregate: nothing measured (sample_count 0), so viewers must show as unknown
            return {
                "from": z,
                "to": z,
                "interval": "5m",
                "summary": {
                    "latest_viewers": 0,
                    "peak_viewers": 0,
                    "average_viewers": 0,
                    "sample_count": 0,
                },
                "points": [],
            }
        if rel.endswith("/analytics/latency"):
            return {
                "from": z,
                "to": z,
                "interval": "hour",
                "scope": "ai",
                "unit": "milliseconds",
                "points": [],
                "summary": {
                    k: 0
                    for k in (
                        "sample_count",
                        "average_ms",
                        "p50_ms",
                        "p90_ms",
                        "p95_ms",
                        "p99_ms",
                        "max_ms",
                    )
                },
            }
        if rel.endswith("/analytics/cost"):
            return {
                "from": z,
                "to": z,
                "interval": "day",
                "group_by": "provider",
                "points": [],
                "breakdown": [],
                "summary": {
                    "total_cost_usd": "0",
                    "average_cost_per_event_usd": "0",
                    "event_count": 0,
                    "currency": "USD",
                    "pricing_basis": "provider_reported",
                },
            }
        if (
            "/analytics/" in rel
            or "/platforms/" in rel
            or "/live-avatar" in rel
            or "/livekit" in rel
            or "/broadcast" in rel
        ):
            return None  # 404: no analytics/platform/media service in this local stack; the app must show its own unavailable state
        return None


def journey_shell(
    ctx_sessions: Callable[[], list[dict]], user_id: str
) -> Callable[[], dict]:
    def shell() -> dict:
        seen, tenants = set(), []
        for i in ctx_sessions():
            if i["tenant_id"] in seen or not i.get("host"):
                continue
            seen.add(i["tenant_id"])
            tenants.append(
                {
                    "tenant_id": i["tenant_id"],
                    "name": i.get("workspace_name", "022 local-only"),
                    "host": i["host"],
                    "config": i["config"],
                }
            )
        return {"user": user_id, "tenants": tenants}

    return shell
