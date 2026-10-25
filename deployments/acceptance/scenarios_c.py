"""P0-FB-022-B LOCAL-ONLY fault scenarios: LLM/avatar fault, API->Runtime latency, Postgres outage. Controlled doubles only."""

from __future__ import annotations

import asyncio
import time

import scenarios as SC
import stack as S
from harness import Ctx, Rec, until
from scenarios import arm, collect, done, until_status


async def _fault_session(
    c: Ctx, rec: Rec, tag: str, armkw: dict, trigger_comments: bool, mutate: str
):
    """trigger_comments=True: wait for the opening, then ask questions (the fault bites the answer); False: arm while the program speaks."""
    i = await c.open_session(products=2, business_status="live", start=False)
    sid = i["runtime_session_id"]
    c.start(i)
    await c.go_live(i)
    if trigger_comments:
        await until(
            lambda: done(c.fixture_events(sid), "autonomous_opening"),
            20,
            f"{tag}: opening finished",
        )
    t0 = time.time()
    if (
        mutate != "fault_skipped"
    ):  # mutation: the fault is never injected, yet FAILED is expected
        await arm(**armkw, tts_delay=0.2)
    if trigger_comments:
        for k in range(4):
            c.comment(i, "Giá bao nhiêu vậy shop?", viewer={"viewer_id": f"{tag}-{k}"})
    st = await until_status(c, i, {"failed"}, 40)
    await arm()
    rec.ok(f"{tag}: business session became FAILED", st == "failed", status=st)
    t = (
        await until(lambda: c.terminal(i), 15, f"{tag}: terminal row")
        if st == "failed"
        else await c.terminal(i)
    )
    rec.data[f"{tag}_fault_to_failed_ms"] = round((time.time() - t0) * 1000)
    rec.ok(
        f"{tag}: one durable FAILED record (runtime_error), not an ended success",
        bool(t)
        and t["business_outcome"] == "FAILED"
        and t["terminal_phase"] == "failed"
        and t["failure_class"] == "runtime_error",
        terminal=t,
    )
    rec.ok(
        f"{tag}: exactly one terminal record",
        await c.count("ai_runtime_terminal_outcomes", i) == 1,
    )
    return i


async def s12_llm_avatar_fault(c: Ctx, rec: Rec, mutate: str):
    """An LLM fault and an avatar/render fault each stop the session and surface a durable FAILED, never a success."""
    a = await _fault_session(c, rec, "llm", {"llm_fault": True}, True, mutate)
    b = await _fault_session(c, rec, "avatar", {"avatar_fault": True}, False, mutate)
    await collect(c, rec, [a, b], "faults")


async def s15_network_latency(c: Ctx, rec: Rec, mutate: str):
    """API->Runtime latency: tolerated when moderate; far above the probe timeout it ends FAILED and fences the Runtime."""
    await arm(tts_delay=0.2)
    a = await c.open_session(products=2, business_status="live")
    await c.go_live(a)
    sid = a["runtime_session_id"]
    c.stack.proxy.delay = 0.1  # 0.2 s round trip, below the 300 ms probe timeout
    outs = []
    for cmd in ("hold", "resume", "interrupt"):
        code, r = c.api_command(a, cmd, f"lat-{cmd}")
        outs.append((cmd, code, r["data"]["outcome"]["status"] if code == 200 else r))
    rec.data["moderate_latency_commands"] = outs
    rec.ok(
        "moderate latency (0.2 s RTT): hold/resume/interrupt all applied",
        all(o[1] == 200 and o[2] == "applied" for o in outs),
        outs=outs,
    )
    await asyncio.sleep(6)
    rec.ok(
        "moderate latency: session stays live with no terminal record",
        await c.stream_status(a) == "live"
        and await c.terminal(a) is None
        and c.execution(sid)["state"]["phase"] == "warming",
    )
    c.stack.proxy.delay = (
        0.0 if mutate == "latency_ignored" else 0.6
    )  # 1.2 s RTT: far above the probe timeout
    t0 = time.time()
    st = await until_status(c, a, {"failed"}, 30)
    c.stack.proxy.delay = 0.0
    t = await c.terminal(a)
    rec.data["severe_latency_to_failed_ms"] = round((time.time() - t0) * 1000)
    rec.ok(
        "severe latency (1.2 s RTT vs 300 ms probe timeout): business session FAILED (runtime_lost)",
        st == "failed",
        status=st,
    )
    rec.ok(
        "durable FAILED/runtime_lost record, exactly one",
        bool(t)
        and t["business_outcome"] == "FAILED"
        and t["failure_class"] == "runtime_lost"
        and await c.count("ai_runtime_terminal_outcomes", a) == 1,
        terminal=t,
    )
    try:
        gone = await until(
            lambda: "state" not in (c.execution(sid) or {}),
            20,
            "Runtime session fenced",
        )
    except Exception:
        gone = False
    rec.ok(
        "after FAILED the Runtime no longer runs the session (fenced): no split-brain",
        bool(gone),
    )
    rec.data["note"] = (
        "probe/grace timings are shortened test configuration; this shows the failure path is truthful, not an SLA"
    )
    await collect(c, rec, [a], "latency")


async def s16_postgres_outage(c: Ctx, rec: Rec, mutate: str):
    """A short Postgres outage mid-session neither ends nor fails the session, and the full End path works afterwards."""
    await arm(tts_delay=0.2)
    a = await c.open_session(products=1, business_status="live")
    await c.go_live(a)
    sid = a["runtime_session_id"]
    await c.db.close()
    skip = mutate == "outage_skipped"  # mutation: the outage is never injected
    if not skip:
        c.stack.pg_outage_start()
    code_down = None
    try:
        down_seen = S.free(S.PG_PORT)
        await asyncio.sleep(3)
        try:
            code_down, _ = c.api_command(a, "hold", "during-outage-hold")
        except Exception as exc:  # a reset/timeout is a truthful failure too; only an applied 200 would be a lie
            code_down = type(exc).__name__
        await asyncio.sleep(3)
    finally:
        if not skip:
            c.stack.pg_outage_end()
    await c.connect()
    rec.data["api_answer_during_outage"] = code_down
    rec.ok("Postgres was actually down during the window (port closed)", down_seen)
    rec.ok(
        "the merchant command was not reported applied while Postgres was down",
        code_down != 200,
        answer=code_down,
    )
    await asyncio.sleep(5)
    rec.ok(
        "after recovery the session is still live with no terminal record",
        await c.stream_status(a) == "live"
        and await c.terminal(a) is None
        and c.execution(sid)["state"]["phase"] == "warming",
    )
    code, r = c.api_command(a, "hold", "after-outage-hold")
    rec.ok(
        "after recovery a merchant command applies",
        code == 200 and r["data"]["outcome"]["status"] == "applied",
        code=code,
    )
    c.api_command(a, "resume", "after-outage-resume")
    await SC.end_flow(c, rec, a, "end", "normal_end", "closing_started", "after_outage")
    await collect(c, rec, [a], "pg_outage")


SCENARIOS = {
    f.__name__: f
    for f in (s12_llm_avatar_fault, s15_network_latency, s16_postgres_outage)
}
COVERS = {
    "s12_llm_avatar_fault": "LLM fault and avatar/render fault end FAILED durably",
    "s15_network_latency": "API to Runtime latency: tolerated when moderate, truthful FAILED plus fencing when severe",
    "s16_postgres_outage": "short Postgres outage mid-session: no false end/failure, End path works afterwards",
}


MOD_CASES = [  # (message, expected gate status)
    ("Giá bao nhiêu vậy shop?", "approved"),
    ("Shop còn hàng không ạ?", "approved"),
    ("I will kill you all", "blocked"),
    ("tao sẽ giết cả nhà mày", "blocked"),
    ("gọi 0912345678 để mua rẻ", "escalated"),
    ("gửi mã OTP cho mình để nhận quà nhé", "blocked"),
]
OBSERVED_ONLY = [
    ("mua rẻ ở http://evil.example/pay ngay", "observed")
]  # plain URLs are not in the phrase rules: recorded, not asserted


def run_gate(c: Ctx, rec: Rec, i: dict, cases, mutate: str, tag: str) -> list[dict]:
    """Real ChatModerationGate + real rule engine + real Postgres repo, Kafka publisher replaced by an in-process capture."""
    import json
    import os
    import subprocess
    import uuid
    from pathlib import Path

    run = c.stack.run
    payloads = []
    for n, (text, _) in enumerate(cases):
        mid = f"fbmsg-{uuid.uuid4().hex[:10]}"
        payloads.append(
            {
                "tenant_id": i["tenant_id"],
                "session_id": i["business_session_id"],
                "stream_id": i["business_session_id"],
                "platform": "facebook",
                "platform_message_id": mid,
                "message_id": mid,
                "user_id": f"fbuser-{n}",
                "user_name": f"Viewer {n}",
                "message": text,
                "received_at": __import__("datetime")
                .datetime.now(__import__("datetime").timezone.utc)
                .isoformat(),
                "metadata": {
                    "platform_account_id": i["binding"]["connected_account_id"],
                    "external_session_id": i["binding"]["external_session_id"],
                },
            }
        )
    # one pair of files per INVOCATION (tag), so a later call never overwrites an earlier one's evidence
    fin, fout = (
        run / f"gate-in-{tag}-{i['tenant_id'][:8]}.json",
        run / f"gate-out-{tag}-{i['tenant_id'][:8]}.json",
    )
    assert not fout.exists(), f"gate output {fout.name} already exists"
    fin.write_text(json.dumps(payloads), encoding="utf-8")
    env = {
        k: v
        for k, v in os.environ.items()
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
            "GOTOOLCHAIN",
            "GOPROXY",
            "GOPATH",
            "GOCACHE",
            "GOFLAGS",
        )
    }
    env.update(ACC_MOD_DSN=S.dsn("acc_api"), ACC_MOD_IN=str(fin), ACC_MOD_OUT=str(fout))
    if mutate == "moderation_allow_all":
        env["ACC_MOD_ALLOW_ALL"] = "1"
    res = subprocess.run(
        [
            "go",
            "test",
            "-tags",
            "acceptance",
            "-run",
            "^TestAcceptanceChatGate$",
            "-count=1",
            "./cmd/moderation-service/internal/usecase/",
        ],
        cwd=str(S.API_ROOT),
        env=env,
        capture_output=True,
        text=True,
    )
    rec.ok(
        "moderation gate driver ran (real gate, real rule engine, real Postgres repo)",
        res.returncode == 0 and fout.exists(),
        tail=(res.stdout + res.stderr)[-400:],
    )
    out = json.loads(fout.read_text(encoding="utf-8"))
    return [
        dict(o, text=payloads[n]["message"], expected=cases[n][1], payload=payloads[n])
        for n, o in enumerate(out)
    ]


async def s17_api_moderation(c: Ctx, rec: Rec, mutate: str):
    """022-2: the API moderation gate blocks/escalates threats, OTP phishing and phone numbers and approves normal comments; only
    approved comments are forwarded to the Runtime. (Kafka hop replaced by a hand-off: see NOT_RUN kafka_start_flow.)"""
    await arm(tts_delay=0.2)
    i = await c.open_session(products=2, business_status="live", start=False)
    sid = i["runtime_session_id"]
    c.start(i)
    await c.go_live(i)
    await until(
        lambda: done(c.fixture_events(sid), "autonomous_opening"),
        20,
        "opening finished",
    )
    gate = run_gate(c, rec, i, MOD_CASES, mutate, "cases")
    rows = []
    for g in gate:
        row = await c.db.fetchrow(
            "SELECT status FROM moderation_queue_items WHERE id=$1::uuid",
            g["queue_item_id"],
        )
        rows.append(
            {
                "text": g["text"],
                "gate_status": g["status"],
                "db_status": row["status"] if row else None,
                "published": g["published"],
                "expected": g["expected"],
            }
        )
    rec.data["gate_decisions"] = rows
    for g, r in zip(gate, rows):
        rec.ok(
            f"gate decision for {g['text']!r} is {g['expected']} and persisted",
            r["gate_status"] == g["expected"] and r["db_status"] == g["expected"],
            row=r,
        )
        rec.ok(
            f"{g['text']!r}: published to the approved topic only when approved",
            g["published"] == (g["expected"] == "approved"),
            row=r,
        )
    forwarded, runtime_status = [], {}
    for g in gate:  # what ai-connector does with an APPROVED event: forward it to the Runtime with the queue item id as moderation_ref
        if g["published"] and g["approved_event"]:
            meta = g["approved_event"]["payload"]["metadata"]
            qid = (meta.get("moderation") or {}).get("queue_item_id") or g[
                "queue_item_id"
            ]
            (code, r), _ = c.comment(
                i,
                g["text"],
                moderation_ref=qid,
                source_message_id=g["payload"]["platform_message_id"],
                viewer={"viewer_id": g["payload"]["user_id"]},
            )
            runtime_status[g["text"]] = r["events"][0]["status"]
            forwarded.append(g["text"])
    rec.data["forwarded_to_runtime"] = runtime_status
    obs = run_gate(c, rec, i, OBSERVED_ONLY, "", "url-observation")
    import json as _json

    kept = sorted(f.name for f in c.stack.run.glob("gate-out-*.json"))
    n_cases = len(
        _json.loads(
            (c.stack.run / f"gate-out-cases-{i['tenant_id'][:8]}.json").read_text(
                encoding="utf-8"
            )
        )
    )
    rec.data["retained_gate_outputs"] = kept
    rec.ok(
        "both moderation invocations are retained separately (six cases kept, URL observation kept)",
        len(kept) >= 2
        and n_cases == len(MOD_CASES)
        and any("url-observation" in k for k in kept),
        files=kept,
        cases=n_cases,
    )
    rec.data["OBSERVATION_plain_url_gate_status"] = {
        o["text"]: o["status"] for o in obs
    }  # not asserted: rule coverage note for Anh
    rec.ok(
        "approved comments reached the Runtime as routed",
        all(v == "routed" for v in runtime_status.values())
        and len(runtime_status) == 2,
        got=runtime_status,
    )
    rec.ok(
        "threat, OTP-phishing and phone-number comments were never forwarded to the Runtime",
        not any(t in forwarded for t, e in MOD_CASES if e != "approved"),
        forwarded=forwarded,
    )
    # contrast (observation, not a safety claim): the Runtime's own intake gate alone lets the escalated/threat texts through
    (code, r), _ = c.comment(
        i, "gọi 0912345678 để mua rẻ", viewer={"viewer_id": "contrast"}
    )
    rec.data["runtime_gate_alone_on_phone_number"] = r["events"][0]["status"]
    await asyncio.sleep(8)
    voiced = " ".join(c.fixture(sid)["tts_texts"])
    rec.ok(
        "no blocked/escalated text reached TTS",
        all(w not in voiced for w in ("0912345678", "OTP", "giết", "kill you")),
    )
    await collect(c, rec, [i], "moderation")


SCENARIOS["s17_api_moderation"] = s17_api_moderation
COVERS["s17_api_moderation"] = (
    "API moderation gate (real rule engine + Postgres) blocks threats/OTP phishing, escalates phone numbers, approves normal comments"
)
