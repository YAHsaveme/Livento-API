"""P0-FB-022-B LOCAL-ONLY Web merchant browser journey (021-1 / 022-3).

Real: the Livento-Web Studio dev server (Web main, VITE_P0_MERCHANT_OUTCOMES_ENABLED=true), a Chromium browser (Playwright), the real
ai-connector / stream / usage binaries and the real Runtime composition. Gateway-served shell stubs and every other double are listed in
webgw.py and recorded in the evidence. Nothing here is Facebook, LemonSlice, LiveKit, LLM or TTS evidence.
"""

from __future__ import annotations

import asyncio
import os
import re
import time
from pathlib import Path

import scenarios as SC
import stack as S
import webgw
from harness import Browser, Ctx, Rec, http, until
from scenarios import arm, collect, until_status

STUDIO = Path(
    os.environ.get("ACC_STUDIO_DIR")
    or Path(os.environ.get("LIVENTO_WEB_ROOT", S.API_ROOT.parent / "Livento-Web"))
    / "apps"
    / "studio"
)


def available() -> bool:
    return (STUDIO / "node_modules" / "vite" / "bin" / "vite.js").exists()


async def shown(br: Browser, pattern: str, timeout=20000) -> bool:
    try:
        br.call("waitText", pattern=pattern, timeout=timeout)
        return True
    except Exception:
        return False


def body(br: Browser) -> str:
    return br.call("text")


async def goto_session(br: Browser, workspace: str, session: str):
    br.call(
        "goto",
        url=f"http://127.0.0.1:{S.PORTS['web']}/studio?workspace={workspace}&project={session}",
    )
    await shown(br, "Quản lý nâng cao", 30000)
    br.call("clickText", text="Quản lý nâng cao")
    await asyncio.sleep(0.5)
    br.call("click", text="Trung tâm điều phối", role="button")
    await shown(br, "Điều khiển cứu hộ KOL AI", 30000)
    # the outcomes block (and with it the stored binding) exists only once the Runtime answered the execution read
    await shown(
        br,
        r"Chưa có bản ghi kết thúc cho phiên này|Mất kết nối|Thất bại|Đã kết thúc|Chưa cập nhật",
        30000,
    )


async def s18_web_merchant_journey(c: Ctx, rec: Rec, mutate: str):
    await arm(tts_delay=0.3)
    a1 = await c.open_session(products=2, business_status="live", title="A1 local-only")
    a2 = await c.open_session(
        products=1, business_status="live", same_workspace_as=a1, title="A2 local-only"
    )
    b = await c.open_session(products=1, business_status="live", title="B local-only")
    for i in (a1, a2, b):
        await c.go_live(i)
    A, B = a1["tenant_id"], b["tenant_id"]
    gw = webgw.Gateway(
        S.PORTS["gateway"],
        webgw.journey_shell(lambda: [a1, a2, b], a1["owner"]),
        lambda: c.web_jwt(a1["owner"], [A, B]),
    )
    br = None
    gw.lie = mutate == "web_applied_lie"
    try:
        c.stack.start_web(STUDIO)
        br = Browser(c.stack, STUDIO)
        br.call("launch")
        br.call("open")
        shot = lambda name: br.call(
            "screenshot", path=str(c.stack.run / f"web-{name}.png"), full=True
        )

        # ---- 1. live session: truthful starting state ---------------------------------------------------------------
        await goto_session(br, A, a1["business_session_id"])
        await shown(br, "Chưa có bản ghi kết thúc cho phiên này", 30000)
        t = body(br)
        shot("1-live")
        rec.ok(
            "Studio mounted against the real API: command center shows the live session",
            "Điều khiển cứu hộ KOL AI" in t and "TRỰC TIẾP" in t.upper(),
        )
        rec.ok(
            "internal first-broadcast is labelled internal, not viewer proof",
            "KOL AI đã phát (ghi nhận nội bộ). Chưa xác nhận người xem trên Facebook."
            in t,
        )
        rec.ok(
            "no terminal record is not shown as ended",
            "Chưa có bản ghi kết thúc cho phiên này (không có nghĩa là phiên đã kết thúc)."
            in t
            and "Đã kết thúc" not in t
            and "Thất bại" not in t,
        )
        rec.ok(
            "viewers/orders/revenue are unknown, not zero",
            "chưa có số liệu (không phải 0)" in t and "Chưa có số liệu người xem" in t,
        )
        rec.ok("hold is shown as not held", "AI không tạm giữ" in t)

        # ---- 2. applied command (hold / resume) --------------------------------------------------------------------
        br.call("click", text="^Tạm giữ AI$")
        ok = await shown(br, "Tạm giữ AI: đã áp dụng") and await shown(
            br, "AI đang tạm giữ"
        )
        hold = c.execution(a1["runtime_session_id"])["state"].get("hold") or {}
        rec.ok(
            "hold applied: UI says applied and the Runtime really holds",
            ok and hold.get("held") is True,
            hold=hold,
        )
        br.call("click", text="^Tiếp tục AI$")
        ok = await shown(br, "AI không tạm giữ")
        hold = c.execution(a1["runtime_session_id"])["state"].get("hold") or {}
        rec.ok(
            "resume applied: UI and Runtime agree",
            ok and hold.get("held") is False,
            hold=hold,
        )

        # ---- 3. pending -> applied recovery: the response is lost, the command was applied; no resend ----------------
        posts0 = sum(
            1
            for e in gw.log
            if e.get("m") == "POST" and e.get("p", "").endswith("/execution/commands")
        )
        ids0 = set(gw.commands)
        gw.fault, gw.fault_left = (
            "drop_response",
            20,
        )  # every attempt (the UI resends the same id a bounded number of times; Chrome retries too)
        seq0 = c.execution(a1["runtime_session_id"])["state"]["sequence"]
        br.call("click", text="^Ngắt lời$")
        recovered = await shown(br, "Ngắt lời: đã áp dụng", 60000)
        gw.fault, gw.fault_left = None, 0
        posts = (
            sum(
                1
                for e in gw.log
                if e.get("m") == "POST"
                and e.get("p", "").endswith("/execution/commands")
            )
            - posts0
        )
        seq1 = c.execution(a1["runtime_session_id"])["state"]["sequence"]
        cid = next((k for k, v in gw.commands.items() if v == "interrupt"), None)
        code, look = http(
            "GET",
            S.url("ai"),
            f"/api/v1/workspaces/{A}/ai-runtime/sessions/{a1['business_session_id']}/execution/commands/{cid}?expected_generation={a1['generation']}",
            token=c.jwt(a1),
        )
        rec.data["lost_response"] = {
            "command_id": cid,
            "browser_posts": posts,
            "runtime_sequence": [seq0, seq1],
            "lookup": look and look["data"]["state"],
        }
        rec.ok(
            "lost response: the UI recovered the true outcome (applied) by looking it up",
            recovered,
        )
        new_ids = set(gw.commands) - ids0
        rec.data["lost_response"]["distinct_command_ids"] = len(new_ids)
        rec.ok(
            "lost response: one command id only (no new command was minted), applied once by the Runtime",
            len(new_ids) == 1
            and seq1 == seq0 + 1
            and look["data"]["state"] == "recorded",
            posts=posts,
            ids=len(new_ids),
            seq=[seq0, seq1],
        )

        # ---- 4. request never delivered: the UI must not claim applied (mutation web_applied_lie makes the gateway lie) ---
        applied_before = body(br).count("Tạm giữ AI: đã áp dụng")
        gw.fault, gw.fault_left = "drop_request", 20
        br.call("click", text="^Tạm giữ AI$")
        await asyncio.sleep(12)
        gw.fault, gw.fault_left = None, 0
        t = body(br)
        shot("4-undelivered")
        hold = c.execution(a1["runtime_session_id"])["state"].get("hold") or {}
        rec.data["undelivered_text"] = [
            ln for ln in t.splitlines() if ln.startswith("Tạm giữ AI:")
        ]
        rec.ok(
            "command never reached the Runtime: the Runtime is still not held",
            hold.get("held") is False,
            hold=hold,
        )
        applied_after = t.count("Tạm giữ AI: đã áp dụng")
        rec.data["undelivered_applied_lines"] = [applied_before, applied_after]
        rec.ok(
            "command never delivered: the UI does not claim a new 'applied' for it",
            applied_after == applied_before,
            lines=rec.data["undelivered_text"],
        )
        gw.lie = False

        # ---- 5. session and workspace fencing while live: each session shows only its own hold state ----------------------
        code, r = c.api_command(a2, "hold", "a2-hold-before-switch")
        rec.ok(
            "setup: A2 held through the real API",
            code == 200 and r["data"]["outcome"]["status"] == "applied",
        )
        code, r = c.api_command(b, "hold", "b-hold-before-switch")
        rec.ok(
            "setup: B held through the real API",
            code == 200 and r["data"]["outcome"]["status"] == "applied",
        )
        br.call("click", text="Điều khiển trực tiếp", role="button")
        await asyncio.sleep(1.5)
        br.call("clickText", text="A2 local-only")
        await asyncio.sleep(1)
        br.call("click", text="Trung tâm điều phối", role="button")
        ok = await shown(br, "AI đang tạm giữ", 30000)
        rec.ok("in-app switch A1 -> A2 (live): A2's own hold is shown", ok)
        br.call("click", text="Điều khiển trực tiếp", role="button")
        await asyncio.sleep(1.5)
        br.call("clickText", text="A1 local-only")
        await asyncio.sleep(1)
        br.call("click", text="Trung tâm điều phối", role="button")
        ok = await shown(br, "AI không tạm giữ", 30000)
        rec.ok(
            "in-app switch back A2 -> A1: A1 is not held, A2's hold did not leak", ok
        )
        await goto_session(br, B, b["business_session_id"])
        ok = await shown(br, "AI đang tạm giữ", 30000)
        rec.ok("workspace B (live): B's own hold is shown, never A1's state", ok)
        rec.data["session_storage_keys_workspace_B"] = br.call(
            "eval", js="Object.keys(sessionStorage)"
        )

        # ---- 6. durable terminal, one session at a time (the stored binding follows the session on screen) --------------------
        async def reopen(
            ident,
        ):  # open the same session again (the Studio strips ?project= from the URL once it is handled)
            await goto_session(br, ident["tenant_id"], ident["business_session_id"])

        # B: normal end while on screen, then reload
        await SC.end_flow(c, rec, b, "end", "normal_end", "closing_started", "web_b")
        await reopen(b)
        ok = await shown(br, "Kết thúc bình thường theo yêu cầu của bạn", 30000)
        t = body(br)
        shot("6-b-ended")
        rec.ok(
            "B after End + reload (Runtime session gone): durable ENDED, normal reason, not failed",
            ok
            and "Đã kết thúc" in t
            and "Thất bại" not in t
            and "Mất kết nối" not in t,
            text=t[t.find("Điều khiển cứu hộ") :][:500],
        )
        # A2: same
        await goto_session(br, A, a2["business_session_id"])
        await SC.end_flow(c, rec, a2, "end", "normal_end", "closing_started", "web_a2")
        await reopen(a2)
        ok = await shown(br, "Kết thúc bình thường theo yêu cầu của bạn", 30000)
        t = body(br)
        shot("6-a2-ended")
        rec.ok(
            "A2 after End + reload: durable ENDED, never B's or A1's data",
            ok and "Thất bại" not in t and "Mất kết nối" not in t,
            shown=ok,
            text=t[t.find("Điều khiển cứu hộ") :][:500],
        )
        # A1: the Runtime process is killed
        await goto_session(br, A, a1["business_session_id"])
        rec.data["kill"] = c.stack.kill_child("runtime")
        st = await until_status(c, a1, {"failed"}, 45)
        t1 = await c.terminal(a1)
        rec.ok(
            "A1: API recorded durable FAILED/runtime_lost after the Runtime was killed",
            st == "failed" and bool(t1) and t1["failure_class"] == "runtime_lost",
            terminal=t1,
        )
        gw.outage = (
            mutate == "web_outcomes_outage"
        )  # MUTATION: the outcomes read is answered as unavailable
        await reopen(a1)
        ok = await shown(br, "Mất kết nối với bộ điều khiển AI", 30000)
        gw.outage = False
        t = body(br)
        shot("6-a1-failed")
        rec.ok(
            "A1 after reload with the Runtime DOWN: the durable terminal is still shown (failed, runtime lost)",
            ok and "Thất bại" in t,
            text=t[t.find("Điều khiển cứu hộ") :][:600],
        )
        rec.ok("A1: not presented as ended or normal", "Kết thúc bình thường" not in t)
        rec.ok(
            "A1: hold is not claimed after the Runtime is gone",
            "AI đang tạm giữ" not in t,
        )

        # ---- 7. outage and recovery on the session on screen: stop the real ai-connector, then bring it back ----------------
        c.stack.kill_child("ai")
        await reopen(a1)
        await asyncio.sleep(8)
        t = body(br)
        shot("7-outage")
        rec.data["outage_text"] = t[t.find("Điều khiển cứu hộ") :][:700]
        rec.ok(
            "API outage: an outage state is shown, not a fabricated or blank outcome",
            bool(re.search(r"Chưa cập nhật được|Chưa đọc được|Không đọc được", t)),
            text=rec.data["outage_text"],
        )
        rec.ok(
            "API outage: no outcome of another session and unknown figures stay unknown",
            "Kết thúc bình thường" not in t
            and (
                "chưa có số liệu (không phải 0)" in t
                or "Chưa có số liệu người xem" in t
            ),
        )
        c.stack.restart_service("ai")
        await reopen(a1)
        ok = await shown(br, "Mất kết nối với bộ điều khiển AI", 40000)
        rec.ok(
            "after the API is back the durable terminal (failed, runtime lost) is shown again",
            ok,
        )

        # ---- 8. recorded limitation (021-2 family): the stored binding follows the session on screen ---------------------------
        br.call("click", text="Điều khiển trực tiếp", role="button")
        await asyncio.sleep(1.5)
        br.call("clickText", text="A2 local-only")
        await asyncio.sleep(1)
        br.call("click", text="Trung tâm điều phối", role="button")
        await asyncio.sleep(6)
        t = body(br)
        shot("8-a2-after-switch-back")
        rec.data["OBSERVATION_switch_back_to_ended_session"] = {
            "shows_durable_terminal": "Kết thúc bình thường theo yêu cầu của bạn" in t,
            "shows_legacy_zero_viewers": "0 người xem" in t,
            "text": t[t.find("Điều khiển cứu hộ") :][:500],
            "note": "After leaving A2 and returning once the Runtime no longer knows the session, the merchant outcomes block can be absent: the durable "
            "ENDED/FAILED record is not shown and the hero falls back to the pre-021 viewer count.",
        }
        rec.ok(
            "returning to A2 never shows A1's failure (no cross-session leakage even when the slice is off)",
            "Mất kết nối với bộ điều khiển AI" not in t and "Thất bại" not in t,
        )
        # ---- 9. Live Credit block: an operator grant is reflected exactly (milliseconds), nothing invented -----------------------
        await goto_session(br, A, a1["business_session_id"])
        br.call("click", text="Chi phí & hạn mức", role="button")
        await shown(br, r"Đã cấp\s*0:10:00", 30000)
        t0 = body(br)
        st, g = http(
            "POST",
            S.url("usage"),
            "/internal/v1/live-credits/grants",
            {
                "tenant_id": A,
                "amount_ms": 600_000,
                "actor_id": "local022-harness",
                "reason": "support_credit",
                "grant_key": "web-adjust-" + A,
            },
            internal=c.sec["LIVE_CREDIT_INTERNAL_SECRET"],
        )
        rec.ok(
            "operator grant accepted by the real usage-service",
            st in (200, 201),
            status=st,
            body=g,
        )
        br.call(
            "click", text="Trung tâm điều phối", role="button"
        )  # the summary is re-read on entering the usage module
        await asyncio.sleep(1)
        br.call("click", text="Chi phí & hạn mức", role="button")
        ok = await shown(br, r"Đã cấp\s*0:20:00", 30000)
        t1 = body(br)
        shot("9-live-credit")
        rec.data["live_credit_block"] = {
            "before": t0[t0.find("Thời gian Live Credit") :][:400],
            "after": t1[t1.find("Thời gian Live Credit") :][:700],
        }
        rec.ok(
            "Live Credit block shows the grant exactly (0:10:00 -> 0:20:00 granted)",
            ok and re.search(r"Đã cấp\s*0:10:00", t0) is not None,
        )
        logs = br.call("logs")
        rec.data["browser_pageerrors"] = logs["pageerrors"]
        rec.ok(
            "no uncaught page errors during the whole journey",
            not logs["pageerrors"],
            errors=logs["pageerrors"][:3],
        )
        rec.data["gateway"] = {
            "forwarded_to_real_services": dict(gw.forwarded),
            "failed_forwards": dict(gw.failed),
            "STUBBED_by_gateway_not_real": dict(gw.stubbed),
            "web": "Livento-Web Studio dev server, VITE_P0_MERCHANT_OUTCOMES_ENABLED=true",
        }
        rec.data["screenshots"] = sorted(p.name for p in c.stack.run.glob("web-*.png"))
    finally:
        if br:
            br.close()
            for name in ("browser", "web"):
                try:
                    c.stack.kill_child(name)
                except Exception:
                    pass
        gw.close()
    c.stack.start_runtime()  # later scenarios need a Runtime; the harness restarts only the process it started
    await arm()
    await collect(c, rec, [a1, a2, b], "web", runtime=False)


SCENARIOS = {"s18_web_merchant_journey": s18_web_merchant_journey}
COVERS = {
    "s18_web_merchant_journey": "Web merchant journey in a real browser against the real API facade and Runtime: applied/lost-response/undelivered commands, "
    "durable terminal after Runtime kill + reload, session/workspace switch, API outage and recovery"
}
