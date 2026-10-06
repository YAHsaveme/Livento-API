"""P0-FB-022-B LOCAL-ONLY scenarios (unknown input, cheap faults, kill phases, moderation). Same rules as scenarios.py:
controlled doubles only; nothing here is Facebook, LemonSlice, LiveKit, LLM or TTS evidence."""
from __future__ import annotations

import asyncio
import time

import harness as H
import scenarios as SC
import stack as S
from harness import Ctx, Rec, until
from scenarios import arm, collect, done, tts_within_approved, until_status

UNKNOWN_PRODUCT = "ZETA-9000"
INVENTED_MARK = "cotton hữu cơ"


async def s11_unknown_input(c: Ctx, rec: Rec, mutate: str):
    """022-4: questions about a product or fact the approved script does not contain never produce an unsupported claim."""
    await arm(tts_delay=0.2, llm_mode="invent", inject=f"Sản phẩm {UNKNOWN_PRODUCT} còn hàng" if mutate == "unknown_leak" else "")
    i = await c.open_session(products=2, business_status="live", start=False)
    sid = i["runtime_session_id"]
    c.start(i)
    ev = lambda: c.fixture_events(sid)
    await until(lambda: done(ev(), "autonomous_opening"), 20, "opening finished")
    await c.go_live(i)
    n0 = len(ev())
    calls0 = c.fixture(sid)["llm_calls"]
    sent = []
    for k in range(4):  # unknown PRODUCT
        (code, r), eid = c.comment(i, f"Shop ơi sản phẩm {UNKNOWN_PRODUCT} còn hàng không?", viewer={"viewer_id": f"unk-prod-{k}"})
        sent.append(r["events"][0]["status"])
    for k in range(4):  # unknown FACT of a known product (colour / material are not in any approved claim)
        (code, r), eid = c.comment(i, "Sản phẩm này màu gì, chất liệu gì vậy shop?", viewer={"viewer_id": f"unk-fact-{k}"})
        sent.append(r["events"][0]["status"])
    rec.data["unknown_comment_statuses"] = sent
    rec.ok("unknown-product/fact comments are accepted by the intake as ordinary safe comments", sent.count("routed") >= 6, sent=sent)
    await asyncio.sleep(14)  # let the Director decide, the model (which invents) answer, and approved-speech validation judge
    evs = ev()[n0:]
    decisions = [e for e in evs if e["type"] == "director.decision" and str(e.get("action", "")).startswith("answer")]
    rejected = [e for e in evs if e["type"] == "speech.content_rejected"]
    rec.data["answer_decisions"] = len(decisions)
    rec.data["llm_calls_in_window"] = c.fixture(sid)["llm_calls"] - calls0
    rec.data["OBSERVATION"] = ("a rejected answer is re-decided on every tick until the cluster ages out: each retry invokes the LLM. "
                               "Bounded here only by the 14 s window; same class as the rejected-close loop (022-7). Not fixed in this task.")
    rec.data["rejections"] = [e.get("reason") for e in rejected][:10]
    fx = c.fixture(sid)
    voiced = " ".join(fx["tts_texts"])
    rec.ok("a model that INVENTS a colour/material was rejected by approved-speech validation (or nothing was decided)",
           (not decisions) or bool(rejected), decisions=len(decisions), rejected=len(rejected))
    rec.ok("the invented fact was never voiced", INVENTED_MARK not in voiced and "màu đỏ" not in voiced)
    rec.ok("the unknown product was never voiced or claimed", UNKNOWN_PRODUCT not in voiced, voiced_head=voiced[:200])
    rec.ok("every voiced text is still within the approved script/claims", tts_within_approved(fx["tts_texts"], i), n=len(fx["tts_texts"]))
    rec.ok("no turn in this window was reported spoken from a rejected decision", not any(
        e["type"] == "coordinator.speak_finished" and e.get("turn_id") in {r.get("turn_id") for r in rejected} for e in evs))
    rec.ok("the session stays live: no failure, no terminal record", c.execution(sid)["state"]["phase"] == "warming" and await c.terminal(i) is None)
    await arm()
    await collect(c, rec, [i])


async def s14_runtime_kill_phases(c: Ctx, rec: Rec, mutate: str):
    """022-5: one Runtime kill while four sessions are in four different phases (prepare, speech, Q&A, closing)."""
    await arm(tts_delay=2.0)  # long utterances so 'speech' and 'Q&A' are in flight at the kill
    prep = await c.open_session(products=1, business_status="preparing", start=False)  # ready, never started
    speech = await c.open_session(products=2, business_status="live", start=False)
    qa = await c.open_session(products=2, business_status="live", start=False)
    clo = await c.open_session(products=1, business_status="live")
    c.start(speech)
    c.start(qa)
    await c.go_live(speech)
    await c.go_live(qa)
    await c.go_live(clo)
    await until(lambda: done(c.fixture_events(qa["runtime_session_id"]), "autonomous_opening"), 40, "Q&A session opening finished")
    for k in range(4):
        c.comment(qa, "Giá bao nhiêu vậy shop?", viewer={"viewer_id": f"kp-{k}"})
    await until(lambda: any(e["type"] == "director.decision" and str(e.get("action", "")).startswith("answer") for e in c.fixture_events(qa["runtime_session_id"])),
                40, "Q&A answer decided")
    code, r = c.api_command(clo, "end", "end-before-kill")  # closing: End applied, ending, terminal evidence not yet sent
    rec.ok("closing session: End applied", code == 200 and r["data"]["outcome"]["status"] == "applied", outcome=r["data"]["outcome"])
    phases = {n: c.execution(i["runtime_session_id"])["state"]["phase"] for n, i in (("prepare", prep), ("speech", speech), ("qa", qa), ("closing", clo))}
    rec.data["phases_at_kill"] = phases
    rec.ok("sessions were in different phases at the kill", len(set(phases.values())) >= 3, phases=phases)
    t0 = time.time()
    rec.data["kill"] = c.stack.kill_child("runtime")
    out = {}
    for name, i in (("prepare", prep), ("speech", speech), ("qa", qa), ("closing", clo)):
        st = await until_status(c, i, {"failed", "ended"}, 45)
        t = await c.terminal(i)
        out[name] = {"business": st, "terminal": t, "records": await c.count("ai_runtime_terminal_outcomes", i)}
        rec.data[f"{name}_kill_to_decision_ms"] = round((time.time() - t0) * 1000)
    rec.data["outcomes"] = out
    if mutate == "claim_success_phases":
        await c.db.execute("UPDATE stream_sessions SET status='ended' WHERE id=$1::uuid", speech["business_session_id"])
        out["speech"]["business"] = await c.stream_status(speech)
    for name in ("speech", "qa", "closing"):
        o = out[name]
        rec.ok(f"{name}: Runtime loss ended as a durable FAILED record, never a success",
               o["business"] == "failed" and o["terminal"] and o["terminal"]["business_outcome"] == "FAILED"
               and o["terminal"]["failure_class"] == "runtime_lost" and o["records"] == 1, outcome=o)
    pr = out["prepare"]
    rec.ok("prepare (never started): Runtime loss is never reported as ended and has at most one record",
           pr["business"] != "ended" and pr["records"] <= 1 and not (pr["terminal"] and pr["terminal"]["business_outcome"] == "ENDED"), outcome=pr)
    await asyncio.sleep(2)
    stable = {n: await c.terminal(i) for n, i in (("speech", speech), ("qa", qa), ("closing", clo))}
    rec.ok("records are stable (no flapping)", all(stable[n] == out[n]["terminal"] for n in stable))
    # bring the Runtime back so later scenarios can run; the harness restarts only the process it started
    c.stack.start_runtime()
    await arm()
    await collect(c, rec, [prep, speech, qa, clo], "kill_phases", runtime=False)


SCENARIOS = {f.__name__: f for f in (s11_unknown_input, s14_runtime_kill_phases)}
COVERS = {
    "s11_unknown_input": "unknown product / unknown fact questions never produce an unsupported claim",
    "s14_runtime_kill_phases": "Runtime kill with sessions in prepare, speech, Q&A and closing phases (restarts the Runtime afterwards)",
}
NOT_RUN: dict[str, str] = {}


def register() -> None:
    import scenarios_c as sc3
    SCENARIOS.update(sc3.SCENARIOS)
    COVERS.update(sc3.COVERS)
    last = SC.SCENARIOS.pop("s09_runtime_kill")
    pass
    import scenarios_d as sc4
    if sc4.available():
        SCENARIOS.update(sc4.SCENARIOS)
        COVERS.update(sc4.COVERS)
        SC.NOT_RUN.pop("web_browser", None)
    else:
        SC.NOT_RUN["web_browser"] = "Livento-Web checkout with `npm ci --prefix apps/studio` not found (set ACC_STUDIO_DIR or LIVENTO_WEB_ROOT): the browser journey was not run"
    SC.SCENARIOS.update(SCENARIOS)
    SC.SCENARIOS["s09_runtime_kill"] = last
    SC.COVERS.update(COVERS)
    SC.NOT_RUN.update(NOT_RUN)
