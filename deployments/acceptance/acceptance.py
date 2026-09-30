#!/usr/bin/env python3
"""P0-FB-022 LOCAL-ONLY cross-service acceptance scenarios and evidence collector.

Stdlib only. Driven by deployments/acceptance/run.sh, which exports ACC_COMPOSE,
ACC_EVIDENCE_DIR and the local-only.env values. Every artifact is labelled
LOCAL-ONLY: Runtime media/LLM/TTS are doubles and nothing here is Facebook proof.

  acceptance.py manifest              write manifest.json (SHAs, config, capabilities)
  acceptance.py run <scenario>...     run scenarios, then collect correlation evidence
  acceptance.py list                  implemented scenarios and TODO hooks per task
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import os
import re
import shlex
import subprocess
import sys
import time
import urllib.error
import urllib.request
import uuid
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
from pathlib import Path

LABEL = "LOCAL-ONLY: local doubles (Runtime RENDER_BACKEND=mock, LLM_ENGINE=none, TTS_ENGINE=tone, Runtime as host process); not Facebook or production evidence"
ENV = os.environ
EVIDENCE = Path(ENV.get("ACC_EVIDENCE_DIR", ".acceptance-runs/adhoc"))
STREAM_URL = ENV.get("ACC_STREAM_URL", "http://127.0.0.1:28004")
CONNECTOR_URL = ENV.get("ACC_CONNECTOR_URL", "http://127.0.0.1:28006")
RUNTIME_URL = ENV.get("ACC_RUNTIME_URL", "http://127.0.0.1:28800")
WAIT_SECONDS = float(ENV.get("ACC_WAIT_SECONDS", "60"))


def now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


def write(name: str, data) -> None:
    path = EVIDENCE / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"label": LABEL, **data}, indent=2, default=str) + "\n")


# --- local infrastructure -----------------------------------------------------

def psql(sql: str) -> str:
    cmd = shlex.split(ENV["ACC_COMPOSE"]) + [
        "exec", "-T", "postgres", "psql", "-v", "ON_ERROR_STOP=1", "-qAt",
        "-U", ENV["POSTGRES_USER"], "-d", ENV["POSTGRES_DB"], "-c", sql]
    return subprocess.run(cmd, check=True, capture_output=True, text=True).stdout.strip()


def rows(sql: str) -> list:
    """JSON rows, or an explanatory marker when a table is not on this main yet."""
    try:
        return json.loads(psql(f"SELECT coalesce(json_agg(t), '[]') FROM ({sql}) t") or "[]")
    except subprocess.CalledProcessError as exc:
        return [{"unavailable": exc.stderr.strip()[:300]}]


def http(method: str, url: str, token: str = "", body=None) -> tuple[int, dict]:
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            status, raw = resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        status, raw = exc.code, exc.read()
    except OSError as exc:
        return 0, {"error": str(exc)}
    try:
        return status, json.loads(raw or b"{}")
    except ValueError:
        return status, {"raw": raw[:300].decode(errors="replace")}


def jwt(claims: dict) -> str:
    """HS256 access token matching pkg/middleware claims (same as the FIND-1 suite)."""
    enc = lambda v: base64.urlsafe_b64encode(json.dumps(v).encode()).rstrip(b"=").decode()
    unsigned = enc({"alg": "HS256", "typ": "JWT"}) + "." + enc(claims)
    sig = hmac.new(ENV["JWT_SECRET"].encode(), unsigned.encode(), hashlib.sha256).digest()
    return unsigned + "." + base64.urlsafe_b64encode(sig).rstrip(b"=").decode()


def wait_for(check, seconds: float = WAIT_SECONDS):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(0.5)
    return None


# --- fixtures -------------------------------------------------------------------

def seed_tenant(label: str) -> dict:
    # ponytail: direct SQL seed of user/tenant/host rows, as the FIND-1 and
    # P0-FB-012 suites do. Replace with the merchant Web/API preparation flow
    # (P0-FB-004/012) once that is the acceptance entry point.
    t = {k: str(uuid.uuid4()) for k in ("user", "tenant", "host", "config")}
    psql(f"""
      INSERT INTO users (id, email, password_hash) VALUES ('{t["user"]}', '{t["user"]}@acceptance.local', 'local-only');
      INSERT INTO tenants (id, name, slug, created_by) VALUES ('{t["tenant"]}', 'ACC {label}', 'acc-{t["tenant"]}', '{t["user"]}');
      INSERT INTO ai_hosts (id, tenant_id, name) VALUES ('{t["host"]}', '{t["tenant"]}', 'acc-host-{label}');
      INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ('{t["config"]}', '{t["host"]}', '{t["tenant"]}', 1, 'active');
    """)
    t["label"] = label
    t["token"] = jwt({
        "iss": "livento-auth", "aud": "livento-api", "token_type": "access", "user_id": t["user"],
        "tenant_ids": [t["tenant"]], "tenant_roles": {t["tenant"]: "owner"},
        "exp": int(time.time()) + 3600,
    })
    return t


def streams(t: dict, tenant_id: str | None = None) -> str:
    return f"{STREAM_URL}/api/v1/workspaces/{tenant_id or t['tenant']}/streams"


# --- scenarios ------------------------------------------------------------------

def session_to_preparing(t: dict) -> dict:
    """Create a session through stream-service and follow it until the Runtime binds."""
    stages = {"create_sent": now()}
    start_at = datetime.now(timezone.utc) + timedelta(minutes=1)
    status, created = http("POST", streams(t) + "/", t["token"], {
        "ai_host_id": t["host"], "ai_host_config_id": t["config"], "title": f"P0-FB-022 {t['label']}",
        "platform_account_id": "local-only-account",
        "scheduled_start_at": start_at.isoformat(timespec="seconds"),
        "scheduled_end_at": (start_at + timedelta(hours=1)).isoformat(timespec="seconds"),
    })
    session = (created.get("data") or {}).get("id")
    stages["created"] = now()
    rec = {"tenant_id": t["tenant"], "session_id": session, "create_status": status, "stages": stages, "checks": {}}
    rec["checks"]["created_201"] = status == 201 and bool(session)
    if not session:
        rec["create_response"] = created
        return rec
    status, started = http("POST", f"{streams(t)}/{session}/start", t["token"], {})
    stages["start_accepted"] = now()
    rec["start_status"] = status
    rec["checks"]["start_202_preparing"] = status == 202 and (started.get("data") or {}).get("status") == "preparing"
    runtime = wait_for(lambda: rows(
        f"SELECT runtime_session_id, status FROM ai_runtime_sessions WHERE stream_session_id = '{session}' AND status = 'active'"))
    stages["runtime_bound_observed"] = now()
    rec["runtime_session_id"] = runtime[0]["runtime_session_id"] if runtime else None
    rec["checks"]["one_active_runtime"] = bool(runtime) and len(runtime) == 1
    rec["stream_status"] = psql(f"SELECT status FROM stream_sessions WHERE id = '{session}'")
    rec["checks"]["stream_preparing"] = rec["stream_status"] == "preparing"
    if rec["runtime_session_id"]:
        code, execution = http("GET", f"{RUNTIME_URL}/api/v1/sessions/{rec['runtime_session_id']}/execution",
                               ENV["AI_RUNTIME_VIEWER_TOKEN"])
        state = execution.get("state") or {}
        rec["runtime_execution"] = {"status": code, "state": state}
        rec["checks"]["runtime_identity_matches"] = (
            state.get("tenant_id") == t["tenant"] and state.get("business_session_id") == session)
    return rec


def scenario_smoke(ctx: dict) -> dict:
    t = ctx.setdefault("tenant_a", seed_tenant("A"))
    return {"sessions": [session_to_preparing(t)]}


def scenario_two_tenant(ctx: dict) -> dict:
    """Slot: tenant B must not read tenant A's session. Deepen with 011/012/015 binding cases."""
    a = ctx.setdefault("tenant_a", seed_tenant("A"))
    b = ctx.setdefault("tenant_b", seed_tenant("B"))
    rec = session_to_preparing(a)
    sid = rec["session_id"]
    cross_workspace, _ = http("GET", f"{streams(b, a['tenant'])}/{sid}", b["token"])
    own_workspace, _ = http("GET", f"{streams(b)}/{sid}", b["token"])
    rec["checks"]["b_cannot_read_a_via_a_workspace"] = cross_workspace in (401, 403, 404)
    rec["checks"]["b_cannot_read_a_via_b_workspace"] = own_workspace in (403, 404)
    rec["isolation"] = {"b_on_a_workspace": cross_workspace, "b_on_b_workspace": own_workspace}
    return {"sessions": [rec]}


def scenario_burst(ctx: dict) -> dict:
    """Slot: basic concurrent session burst; each session gets exactly one Runtime (VAL-LOAD-001 basic)."""
    t = ctx.setdefault("tenant_a", seed_tenant("A"))
    size = int(ENV.get("ACC_BURST", "5"))
    with ThreadPoolExecutor(max_workers=size) as pool:
        sessions = list(pool.map(lambda _: session_to_preparing(t), range(size)))
    return {"burst_size": size, "sessions": sessions}


SCENARIOS = {"smoke": scenario_smoke, "two-tenant": scenario_two_tenant, "burst": scenario_burst}

# TODO hooks: scenarios that need unmerged task code. Each becomes a SCENARIOS
# entry reusing session_to_preparing() + collect() once its task merges.
TODO_HOOKS = {
    "media-egress": ("P0-FB-010", "join Runtime media to destination; record first audio/video + egress ids in collect()['media']"),
    "facebook-comment-intake": ("P0-FB-011", "inject canonical comment via platform-connector fixture; assert source id/time kept"),
    "guided-session-creation": ("P0-FB-012", "replace seed_tenant() SQL with merchant Page-bound session creation; cross-tenant/expired connection negatives"),
    "truthful-delivery": ("P0-FB-013", "before/during attach, full queue, duplicate retry -> consumed/non-deliverable outcomes"),
    "grounded-qa": ("P0-FB-014", "multi-product approved catalog + comment -> one reducer decision; burst of comments"),
    "moderation-bypass": ("P0-FB-015", "raw/direct/say/manual paths rejected; automated allow/block/ambiguous (VAL-MOD-001)"),
    "rescue-commands": ("P0-FB-016", "Hold/Resume/Interrupt/End/Emergency; record command ids + outcomes in collect()['command']"),
    "usage-evidence": ("P0-FB-017", "signed runtime evidence; duplicate/replayed intervals"),
    "credits-entitlement": ("P0-FB-018", "zero entitlement stop, overlap no double charge; ledger rows in collect()['ledger'] (VAL-BILLING-001)"),
    "terminal-reconcile": ("P0-FB-019", "duplicate/stale/reordered stop reports; terminal rows in collect()['terminal']"),
    "fault-injection": ("P0-FB-020", "docker kill/pause runtime|kafka|postgres mid-session -> FAILED, cleanup, credit stop (VAL-RECOVERY-001)"),
    "merchant-outcomes": ("P0-FB-021", "Web browser assertions against this stack (Livento-Web apps/studio)"),
}


# --- evidence -------------------------------------------------------------------

def collect(session_ids: list[str], tenant_ids: list[str]) -> dict:
    s = ",".join(f"'{i}'" for i in session_ids) or "NULL"
    t = ",".join(f"'{i}'" for i in tenant_ids) or "NULL"
    runtime_rows = rows(f"SELECT * FROM ai_runtime_sessions WHERE stream_session_id IN ({s})")
    return {
        "session": rows(f"SELECT * FROM stream_sessions WHERE id IN ({s})"),
        "stage_timestamps": rows(f"SELECT * FROM stream_session_status_events WHERE session_id IN ({s}) ORDER BY occurred_at"),
        "content": {
            "session_products": rows(f"SELECT * FROM stream_session_products WHERE session_id IN ({s})"),
            "context_snapshots": rows(f"SELECT * FROM ai_context_snapshots WHERE session_id IN ({s})"),
        },
        "event": {
            "chat_events": rows(f"SELECT * FROM stream_chat_events WHERE session_id IN ({s})"),
            "comment_inbox": rows(f"SELECT * FROM platform_comment_inbox WHERE session_id IN ({s})"),
            "moderation_items": rows(f"SELECT * FROM moderation_queue_items WHERE session_id IN ({s})"),
        },
        "command": {"TODO": "P0-FB-016 command ledger", "runtime_execution": [
            {"runtime_session_id": r.get("runtime_session_id"),
             "execution": http("GET", f"{RUNTIME_URL}/api/v1/sessions/{r.get('runtime_session_id')}/execution",
                               ENV["AI_RUNTIME_VIEWER_TOKEN"])[1]}
            for r in runtime_rows if "runtime_session_id" in r]},
        "media": {
            "runtime_sessions": runtime_rows,
            "facebook_live_bindings": rows(f"SELECT * FROM facebook_live_bindings WHERE session_id IN ({s})"),
            "TODO": "P0-FB-010 egress/first-media observation",
        },
        "ledger": {
            "usage_events": rows(f"SELECT * FROM billing_usage_events WHERE session_id IN ({s})"),
            "ledger_entries": rows(f"SELECT * FROM billing_usage_ledger_entries WHERE tenant_id IN ({t})"),
        },
        "terminal": rows(f"SELECT id, status, failure_reason, updated_at FROM stream_sessions WHERE id IN ({s}) "
                         "AND status IN ('ended','failed','canceled','completed')"),
    }


def git_dir_args(root: str) -> list[str]:
    """A Windows-created worktree's .git file holds 'gitdir: D:/...'; map it to /mnt/d/... under WSL."""
    dot_git = Path(root) / ".git"
    if dot_git.is_file():
        target = dot_git.read_text().split("gitdir:", 1)[-1].strip()
        drive = re.match(r"^([A-Za-z]):[/\\](.*)$", target)
        if drive and not Path(target).exists():
            return ["--git-dir", f"/mnt/{drive[1].lower()}/{drive[2]}", "--work-tree", root]
    return []


def git_info(root: str) -> dict:
    run = lambda *a: subprocess.run(["git", "-c", "core.filemode=false", "-C", root, *git_dir_args(root), *a],
                                    capture_output=True, text=True).stdout.strip()
    return {"root": root, "sha": run("rev-parse", "HEAD"), "branch": run("rev-parse", "--abbrev-ref", "HEAD"),
            "dirty_files": len(run("status", "--porcelain").splitlines())}


def manifest() -> None:
    secret = re.compile(r"SECRET|TOKEN|PASSWORD|KEY", re.I)
    config = {k: ("<local-only-redacted>" if secret.search(k) else v)
              for k, v in sorted(ENV.items()) if k.startswith(("ACC_", "STREAM_", "AI_RUNTIME_", "APP_", "POSTGRES_DB", "LIVENTO_"))}
    write("manifest.json", {
        "task": "P0-FB-022", "created_at": now(),
        "repos": {"api": git_info(ENV.get("LIVENTO_API_ROOT", ".")),
                  "runtime": git_info(ENV.get("LIVENTO_RUNTIME_ROOT", "../ai-livestream-commerce-vn")),
                  "web": git_info(ENV.get("LIVENTO_WEB_ROOT", "../Livento-Web"))},
        "web_in_stack": False,
        "migration_version": psql("SELECT version FROM schema_migrations"),
        "local_doubles": {"runtime_render": "mock", "llm": "none (echo)", "tts": "tone",
                          "absent": ["LiveKit", "egress", "Facebook/Meta", "Web"]},
        "config": config,
        "capabilities": {
            "runtime_ready": http("GET", RUNTIME_URL + "/health/ready")[1],
            "stream_readyz": http("GET", STREAM_URL + "/readyz")[0],
            "connector_readyz": http("GET", CONNECTOR_URL + "/readyz")[0],
        },
    })


def run(names: list[str]) -> int:
    unknown = [n for n in names if n not in SCENARIOS]
    if unknown:
        todo = {n: TODO_HOOKS[n] for n in unknown if n in TODO_HOOKS}
        print(f"not implemented: {unknown}; TODO hooks: {todo}", file=sys.stderr)
        return 3
    ctx: dict = {}
    results = {}
    for name in names:
        started = now()
        result = SCENARIOS[name](ctx)
        passed = all(bool(r["checks"]) and all(r["checks"].values()) for r in result["sessions"])
        results[name] = {"passed": passed, "started_at": started, "finished_at": now(), **result}
        write(f"scenarios/{name}.json", results[name])
    sessions = [r["session_id"] for res in results.values() for r in res["sessions"] if r.get("session_id")]
    tenants = [t["tenant"] for k, t in ctx.items() if k.startswith("tenant_")]
    write("correlation.json", {"tenant_ids": tenants, "session_ids": sessions, **collect(sessions, tenants)})
    summary = {n: r["passed"] for n, r in results.items()}
    write("summary.json", {"passed": all(summary.values()), "scenarios": summary,
                           "pending_hooks": {k: v[0] for k, v in TODO_HOOKS.items()}})
    print(json.dumps(summary))
    return 0 if all(summary.values()) else 1


def main(argv: list[str]) -> int:
    if argv[:1] == ["manifest"]:
        manifest()
        return 0
    if argv[:1] == ["run"] and argv[1:]:
        return run(argv[1:])
    if argv[:1] == ["list"]:
        print("implemented:", ", ".join(SCENARIOS))
        for name, (task, what) in TODO_HOOKS.items():
            print(f"TODO {task} {name}: {what}")
        return 0
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
