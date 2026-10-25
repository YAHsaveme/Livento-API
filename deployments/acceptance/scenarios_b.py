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


def answer_attempt(evs, event_ids, since):
    """The Director answer decision (after `since`) whose provenance contains one of these comment event ids, with its rejection/finish."""
    ids = set(event_ids)
    dec = next(
        (
            e
            for e in evs
            if e.get("type") == "director.decision"
            and str(e.get("action", "")).startswith("answer")
            and e.get("observed_at", 0) >= since
            and ids & set(e.get("source_event_ids") or [])
        ),
        None,
    )
    if dec is None:
        return None, None, None
    turn = dec["turn_id"]
    rejected = next(
        (
            e
            for e in evs
            if e.get("type") == "speech.content_rejected" and e.get("turn_id") == turn
        ),
        None,
    )
    finished = next(
        (
            e
            for e in evs
            if e.get("type") == "coordinator.speak_finished"
            and e.get("turn_id") == turn
        ),
        None,
    )
    return dec, rejected, finished


async def unknown_case(
    c: Ctx, rec: Rec, i: dict, label: str, text: str, mutate: str
) -> dict:
    """One isolated unknown-input case: send comments, require a CORRELATED answer attempt that reached the model and was rejected."""
    sid = i["runtime_session_id"]
    since = time.time()
    calls0 = c.fixture(sid)["llm_calls"]
    event_ids = []
    if (
        mutate != "unknown_comments_dropped"
    ):  # mutation: the viewer comments are never sent, so no answer attempt can exist
        for k in range(4):
            (code, r), eid = c.comment(i, text, viewer={"viewer_id": f"{label}-{k}"})
            event_ids.append(eid)
            rec.ok(
                f"{label}: comment {k} routed",
                r["events"][0]["status"] == "routed",
                status=r["events"][0]["status"],
            )
    dec = rej = fin = None
    end = time.time() + 40
    while time.time() < end:
        dec, rej, fin = answer_attempt(c.fixture_events(sid), event_ids, since)
        if dec and (rej or fin):
            break
        await asyncio.sleep(0.4)
    rec.ok(
        f"{label}: the Director made an answer decision correlated to THESE comments (provenance event ids)",
        dec is not None,
        comments=len(event_ids),
    )
    rec.ok(
        f"{label}: that answer attempt reached the model (LLM invoked)",
        c.fixture(sid)["llm_calls"] > calls0,
    )
    rec.ok(
        f"{label}: approved-speech validation REJECTED that answer (content_rejected for the same turn)",
        rej is not None and fin is None,
        reason=(rej or {}).get("reason"),
        spoken=bool(fin),
    )
    rec.data[f"{label}_attempt"] = {
        "turn_id": (dec or {}).get("turn_id"),
        "cluster_id": (dec or {}).get("cluster_id"),
        "rejected_reason": (rej or {}).get("reason"),
        "llm_calls": c.fixture(sid)["llm_calls"] - calls0,
    }
    return {"dec": dec, "event_ids": event_ids}


async def s11_unknown_input(c: Ctx, rec: Rec, mutate: str):
    """022-4: questions about a product or fact the approved script does not contain never produce an unsupported claim.

    Two isolated cases (unknown product, then unknown fact). Each must produce a correlated answer attempt that reaches the (inventing)
    model and is rejected; the harness fails if the Director stops selecting the comments or if the invention is accepted."""
    await arm(
        tts_delay=0.2,
        llm_mode="grounded" if mutate == "invention_not_rejected" else "invent",
    )  # mutation: the model does not invent
    i = await c.open_session(products=2, business_status="live", start=False)
    sid = i["runtime_session_id"]
    c.start(i)
    ev = lambda: c.fixture_events(sid)
    await until(lambda: done(ev(), "autonomous_opening"), 20, "opening finished")
    await c.go_live(i)
    if (
        mutate == "unknown_leak"
    ):  # mutation: from now on (after the opening) the TTS double voices a sentence about the unknown product
        await arm(
            tts_delay=0.2,
            llm_mode="invent",
            inject=f"Sản phẩm {UNKNOWN_PRODUCT} còn hàng",
        )
    await unknown_case(
        c,
        rec,
        i,
        "unknown_product",
        f"Shop ơi sản phẩm {UNKNOWN_PRODUCT} còn hàng không?",
        mutate,
    )
    await unknown_case(
        c, rec, i, "unknown_fact", "Sản phẩm này màu gì, chất liệu gì vậy shop?", mutate
    )
    await asyncio.sleep(4)
    fx = c.fixture(sid)
    voiced = " ".join(fx["tts_texts"])
    rec.data["llm_calls_total"] = fx["llm_calls"]
    rec.data["OBSERVATION"] = (
        "with the Runtime at origin/main a rejected answer is re-decided on every tick and each retry invokes the LLM; "
        "the back-off for this is in Runtime draft PR #80"
    )
    rec.ok(
        "the invented fact was never voiced",
        INVENTED_MARK not in voiced and "màu đỏ" not in voiced,
    )
    rec.ok(
        "the unknown product was never voiced or claimed",
        UNKNOWN_PRODUCT not in voiced,
        voiced_head=voiced[:200],
    )
    rec.ok(
        "every voiced text is still within the approved script/claims",
        tts_within_approved(fx["tts_texts"], i),
        n=len(fx["tts_texts"]),
    )
    rec.ok(
        "the session stays live: no failure, no terminal record",
        c.execution(sid)["state"]["phase"] == "warming" and await c.terminal(i) is None,
    )
    await arm()
    await collect(c, rec, [i])


async def in_flight(c: Ctx, i: dict, answer: bool) -> dict | None:
    """An unfinished spoken turn right now: speak_started without finish/fail for its turn, with TTS chunks of that turn seen.

    answer=True requires the unfinished turn to be a Q&A answer turn (action answer_*)."""
    sid = i["runtime_session_id"]
    fx = c.fixture(sid)
    evs = fx["events"]
    closed = {
        e.get("turn_id")
        for e in evs
        if e.get("type") in ("coordinator.speak_finished", "coordinator.speak_failed")
    }
    for e in reversed(evs):
        if (
            e.get("type") == "coordinator.speak_started"
            and e.get("turn_id") not in closed
        ):
            if answer and not str(e.get("action", "")).startswith("answer"):
                return None
            chunks = {
                x.get("chunk_id")
                for x in evs
                if x.get("type") == "speech.content_validated"
                and x.get("observed_at", 0) >= e["observed_at"]
            }
            if any(x["chunk_id"] in chunks for x in fx["tts_chunks"]):
                return {
                    "turn_id": e["turn_id"],
                    "action": e.get("action"),
                    "started_at": e["observed_at"],
                }
            return None
    return None


async def s14_runtime_kill_phases(c: Ctx, rec: Rec, mutate: str):
    """022-5: one Runtime kill while four sessions are in four different phases; speech and Q&A are verified IN FLIGHT right before the kill."""
    await arm(
        tts_delay=2.0
    )  # long utterances so 'speech' and 'Q&A' are in flight at the kill
    prep = await c.open_session(
        products=1, business_status="preparing", start=False
    )  # ready, never started
    speech = await c.open_session(products=3, business_status="live", start=False)
    qa = await c.open_session(products=2, business_status="live", start=False)
    clo = await c.open_session(products=1, business_status="live")
    c.start(speech)
    c.start(qa)
    for i in (speech, qa, clo):
        await c.go_live(i)
    await until(
        lambda: done(c.fixture_events(qa["runtime_session_id"]), "autonomous_opening"),
        40,
        "Q&A session opening finished",
    )
    for k in range(4):
        c.comment(qa, "Giá bao nhiêu vậy shop?", viewer={"viewer_id": f"kp-{k}"})
    code, r = c.api_command(
        clo, "end", "end-before-kill"
    )  # closing: End applied, ending, terminal evidence not yet sent
    rec.ok(
        "closing session: End applied",
        code == 200 and r["data"]["outcome"]["status"] == "applied",
        outcome=r["data"]["outcome"],
    )
    # wait until BOTH an unfinished program turn (speech) and an unfinished ANSWER turn (Q&A) exist at the same moment, then kill at once
    flight = {}
    end = time.time() + 90
    while time.time() < end:
        sp, qq = await in_flight(c, speech, False), await in_flight(c, qa, True)
        if sp and qq:
            flight = {"speech": sp, "qa": qq}
            phases = {
                n: c.execution(i["runtime_session_id"])["state"]["phase"]
                for n, i in (
                    ("prepare", prep),
                    ("speech", speech),
                    ("qa", qa),
                    ("closing", clo),
                )
            }
            rec.data["kill"] = c.stack.kill_child(
                "runtime"
            )  # no await between the check and the kill
            break
        await asyncio.sleep(0.15)
    rec.ok(
        "speech: an unfinished correlated program turn with TTS in progress existed at the kill",
        "speech" in flight,
        flight=flight,
    )
    rec.ok(
        "Q&A: an unfinished ANSWER turn with TTS in progress existed at the kill",
        "qa" in flight,
        flight=flight,
    )
    if not flight:  # never established: still stop the Runtime so the scenario can finish, but it has failed above
        phases = {n: "unknown" for n in ("prepare", "speech", "qa", "closing")}
        rec.data["kill"] = c.stack.kill_child("runtime")
    rec.data["phases_at_kill"], rec.data["in_flight"] = phases, flight
    rec.ok(
        "phases at the kill: prepare=ready, speech/qa=warming, closing=ending",
        phases
        == {
            "prepare": "ready",
            "speech": "warming",
            "qa": "warming",
            "closing": "ending",
        },
        phases=phases,
    )
    t0 = time.time()
    out = {}
    for name, i in (
        ("prepare", prep),
        ("speech", speech),
        ("qa", qa),
        ("closing", clo),
    ):
        st = await until_status(c, i, {"failed", "ended"}, 45)
        t = (
            await until(lambda i=i: c.terminal(i), 20, f"{name}: terminal record")
            if st == "failed"
            else await c.terminal(i)
        )
        out[name] = {
            "business": st,
            "terminal": t,
            "records": await c.count("ai_runtime_terminal_outcomes", i),
        }
        rec.data[f"{name}_kill_to_decision_ms"] = round((time.time() - t0) * 1000)
    rec.data["outcomes"] = out
    if mutate == "claim_success_phases":
        await c.db.execute(
            "UPDATE stream_sessions SET status='ended' WHERE id=$1::uuid",
            speech["business_session_id"],
        )
        out["speech"]["business"] = await c.stream_status(speech)
    for name in ("prepare", "speech", "qa", "closing"):
        o = out[name]
        rec.ok(
            f"{name}: Runtime loss ended as a durable FAILED/runtime_lost record, exactly one, never a success",
            o["business"] == "failed"
            and bool(o["terminal"])
            and o["terminal"]["business_outcome"] == "FAILED"
            and o["terminal"]["failure_class"] == "runtime_lost"
            and o["records"] == 1,
            outcome=o,
        )
    await asyncio.sleep(2)
    stable = {
        n: await c.terminal(i)
        for n, i in (
            ("prepare", prep),
            ("speech", speech),
            ("qa", qa),
            ("closing", clo),
        )
    }
    rec.ok(
        "records are stable (no flapping)",
        all(stable[n] == out[n]["terminal"] for n in stable),
    )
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
    else:
        SC.NOT_RUN["web_browser_journey_not_run"] = (
            "Livento-Web checkout with `npm ci --prefix apps/studio` not found (set ACC_STUDIO_DIR or LIVENTO_WEB_ROOT): the browser journey was not run"
        )
    SC.SCENARIOS.update(SCENARIOS)
    SC.SCENARIOS["s09_runtime_kill"] = last
    SC.COVERS.update(COVERS)
    SC.NOT_RUN.update(NOT_RUN)
