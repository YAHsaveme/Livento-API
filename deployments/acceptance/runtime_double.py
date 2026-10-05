"""LOCAL-ONLY Runtime composition for the P0-FB-022 harness.

The real Runtime app/lifespan/Postgres/execution/usage/terminal/failure code runs unchanged. Only the
external boundaries are controlled doubles: approved-script authoring source (in memory, several
tenants and products), LLM, TTS and the mock avatar render backend. Nothing here is Facebook,
LemonSlice, LiveKit, an LLM or a TTS provider. Usage: runtime_double.py <runtime services/product> <port>
Uses the Runtime's own unit-test helpers read-only (the Runtime checkout is never modified).
"""
import sys
import time
from pathlib import Path
from types import SimpleNamespace

import uvicorn

rt = Path(sys.argv[1])
svc = rt / "backend_service"
for service in ("backend", "llm", "tts", "avatar"):
    sys.path.insert(0, str(rt / f"{service}_service" / "src"))
sys.path.insert(0, str(svc / "tests"))
from approved_speech_helpers import Source  # noqa: E402
from avatar.engines.mock import MockRenderBackend  # noqa: E402
from backend.application.script_authoring.fingerprints import (  # noqa: E402
    ApprovalDependencies,
    approval_dependency_hash,
)
from backend.application.script_authoring.models import (  # noqa: E402
    Approval,
    ScriptItem,
    ScriptState,
    ScriptVersion,
    new_id,
)
from backend.application.script_authoring.runtime_handoff import ResolvedApprovedScript  # noqa: E402
from backend.bootstrap import app_factory  # noqa: E402
from backend.config import AppConfig  # noqa: E402
from unit.test_approved_speech_active import LLM, TTS  # noqa: E402

UNGROUNDED = "Sản phẩm này chữa khỏi mọi bệnh."
CLAIMS = ["Giao hàng trong ba ngày.", "Bảo hành mười hai tháng.", "Đổi trả trong bảy ngày."]


class MultiSource:
    """Approved script sets keyed by id: one per (tenant, business session), 1..3 products each."""

    def __init__(self):
        self.sets: dict[str, Source] = {}
        self.items: dict[tuple[str, str], tuple] = {}

    def register(self, tenant_id: str, business_session_id: str, products: int) -> dict:
        base = Source()
        s = base.set
        s.brief.tenant_id, s.brief.business_session_id = tenant_id, business_session_id
        s.product_ids, s.brief.product_facts, texts = [], {}, []
        for n in range(products):
            pid = f"product-{n + 1}"
            claim = CLAIMS[n]
            text = f"Thông tin sản phẩm {n + 1} đã được duyệt.\n{claim}"
            texts.append(text)
            s.product_ids.append(pid)
            s.brief.product_facts[pid] = {"product_name": f"Sản phẩm {n + 1}", "prices": [f"{(n + 1) * 100000} VND"],
                                          "allowed_claims": [claim]}
            item = ScriptItem(id=new_id("script_item"), script_set_id=s.id, product_id=pid, state=ScriptState.APPROVED)
            ver = ScriptVersion(id=new_id("script_version"), script_item_id=item.id, version=1, spoken_text=text)
            item.approved_version_id = item.current_version_id = ver.id
            app = Approval(id=new_id("approval"), script_item_id=item.id, script_version_id=ver.id, actor="trusted-human",
                           gate_run_id=new_id("gate_run"),
                           approval_hash=approval_dependency_hash(ApprovalDependencies(
                               spoken_text=text, product_facts_version="facts-v1", rule_set="rules-v1")))
            self.items[(s.id, pid)] = (item, ver, app)
        self.sets[s.id] = base
        return {"script_set_id": s.id, "products": s.product_ids, "claims": CLAIMS[:products], "approved_texts": texts}

    async def get_binding_script_set(self, set_id, **_):
        return self.sets[set_id].set

    get_script_set = get_binding_script_set

    async def get_script_item(self, set_id, product_id, **_):
        return self.items[(set_id, product_id)][0]

    async def get_script_version(self, set_id, product_id, **_):
        return self.items[(set_id, product_id)][1]

    async def get_approval(self, set_id, product_id, **_):
        return self.items[(set_id, product_id)][2]

    async def get_recorded_dependencies(self, **_):
        return {"rule_set_version": "rules-v1", "product_facts_version": "facts-v1"}

    def current_dependencies(self):
        return next(iter(self.sets.values())).deps

    async def get_approved_version(self, script_set_id, product_id, **_):
        _, ver, _ = self.items[(script_set_id, product_id)]
        return ResolvedApprovedScript(product_id, ver.id, ver.spoken_text)


class FLLM(LLM):
    """Controlled LLM: emits the first allowed claim found in the request, optionally faulting."""

    fault = False
    mode = "grounded"  # or "ungrounded": emits a claim that is in no approved script

    def stream_chunks(self, request, **kwargs):
        if self.fault:
            raise RuntimeError("local LLM failure (injected)")
        blob = repr(request)
        self.output = next((c for c in reversed(CLAIMS) if c in blob), CLAIMS[0])
        if self.mode == "ungrounded":
            self.output = UNGROUNDED
        yield from super().stream_chunks(request, **kwargs)


class FTTS(TTS):
    fault = False
    delay = 0.0  # seconds per utterance: stretches the program so a comment can arrive mid-stage

    def stream_audio(self, chunk, **kwargs):
        spoken.append({"session_id": chunk.session_id, "text": chunk.text})
        if self.delay:
            time.sleep(self.delay)
        if self.fault:
            raise RuntimeError("local TTS failure (injected)")
        yield from super().stream_audio(chunk, **kwargs)


source = MultiSource()
events: dict[str, list] = {}
spoken: list = []  # every text handed to the TTS double (what would have been voiced)
suppressed: dict[str, int] = {}
dropped_turns: set = set()
flat: list = []  # TTS double asserts a validated-content event exists before it is asked to voice a chunk
llm, tts, backend = FLLM(), FTTS(flat), MockRenderBackend()
# Only external boundaries are doubles; the production lifespan and PG builder stay intact.
app_factory.v1_engine_manager = lambda _: SimpleNamespace(llm=llm, tts=tts)
app_factory._build_script_authoring = lambda *_: source
AppConfig.build_render_backend = lambda _: backend
app = app_factory.create_app(config=AppConfig.from_env())
d = app.state.container


async def emit(sid, event):
    try:
        await _emit(sid, event)
    except Exception:  # never let the fixture break the Runtime path, but never hide it either
        import traceback
        traceback.print_exc()


async def _emit(sid, event):
    flat.append(event)
    # The Director re-issues a rejected `close` decision in a tight loop once all stages are done (no approved
    # closing exists at P0). Keep the first few and count the rest so evidence stays bounded and the loop visible.
    turn = event.get("turn_id")
    if event.get("type") == "director.decision" and event.get("action") == "close":
        suppressed[f"{sid}:close_decisions"] = n = suppressed.get(f"{sid}:close_decisions", 0) + 1
        if n > 3:
            dropped_turns.add(turn)
            return
    elif event.get("type") == "speech.content_rejected" and turn in dropped_turns:
        suppressed[f"{sid}:close_rejections"] = suppressed.get(f"{sid}:close_rejections", 0) + 1
        return
    events.setdefault(sid, []).append(dict(event, session_id=sid, observed_at=time.time()))


d.hub.emit = emit
d.coordinator._hub = d.hub


@app.get("/fixture")
async def state(sid: str = ""):
    return {"local_only": True, "events": events.get(sid, [])[-4000:] if sid else [],
            "tts_texts": [x["text"] for x in spoken if x["session_id"] == sid], "tts_total": len(spoken),
            "tts_sids": sorted({x["session_id"] for x in spoken})[:5], "suppressed": {
                k: v for k, v in suppressed.items() if k.startswith(sid)} if sid else {}, "terminal_enabled": d.terminal_outcomes is not None,
            "usage_enabled": d.usage_evidence is not None, "r1_enabled": d.runtime_failures is not None}


@app.post("/fixture/register")
async def register(data: dict):
    return {"local_only": True, **source.register(data["tenant_id"], data["business_session_id"], int(data.get("products", 1)))}


@app.post("/fixture/arm")
async def arm(data: dict):
    llm.fault, tts.fault, tts.delay = bool(data.get("llm_fault")), bool(data.get("tts_fault")), float(data.get("tts_delay", 0))
    llm.mode = data.get("llm_mode", "grounded")
    return {"local_only": True, "llm_fault": llm.fault, "tts_fault": tts.fault, "tts_delay": tts.delay, "llm_mode": llm.mode}


if __name__ == "__main__":
    uvicorn.run(app, host="127.0.0.1", port=int(sys.argv[2]), log_level="warning")
