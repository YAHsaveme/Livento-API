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
INVENTED = "Chất liệu là cotton hữu cơ một trăm phần trăm, có màu đỏ."
# Question phrases (never present in any claim text, so the request blob only matches the asked question).
KINDS = {
    "giá bao nhiêu": "price",
    "bảo hành bao lâu": "warranty",
    "đổi trả được không": "returns",
    "bao lâu giao": "delivery",
}


def claim_for(kind: str, marker: str, n: int) -> str:
    base = {
        "delivery": "Giao hàng trong ba ngày",
        "warranty": "Bảo hành mười hai tháng",
        "returns": "Đổi trả trong bảy ngày",
        "price": "Giá niêm yết một trăm nghìn đồng",
    }[kind]
    return f"{base} {marker}-P{n}."


class MultiSource:
    """Approved script sets keyed by id: one per (tenant, business session), 1..3 products each.

    Every tenant gets its own marker, product ids, names, facts, claims and script texts so that any cross-tenant
    speech is visible by content, not only by id.
    """

    def __init__(self):
        self.sets: dict[str, Source] = {}
        self.items: dict[tuple[str, str], tuple] = {}
        self.claims: dict[str, list[str]] = {
            k: [] for k in ("delivery", "warranty", "returns", "price")
        }

    def register(self, tenant_id: str, business_session_id: str, products: int) -> dict:
        base = Source()
        s = base.set
        marker = "M" + tenant_id.replace("-", "")[:5].upper()
        s.brief.tenant_id, s.brief.business_session_id = tenant_id, business_session_id
        s.product_ids, s.brief.product_facts, texts, per_product = [], {}, [], []
        for n in range(1, products + 1):
            pid = f"{marker.lower()}-p{n}"
            claims = {k: claim_for(k, marker, n) for k in self.claims}
            for k, v in claims.items():
                self.claims[k].append(v)
            text = f"Thông tin sản phẩm {n} {marker} đã được duyệt.\n" + "\n".join(
                claims.values()
            )
            texts.append(text)
            per_product.append(claims)
            s.product_ids.append(pid)
            s.brief.product_facts[pid] = {
                "product_name": f"Sản phẩm {n} {marker}",
                "prices": [f"{n * 100000 + len(marker)} VND"],
                "allowed_claims": list(claims.values()),
            }
            item = ScriptItem(
                id=new_id("script_item"),
                script_set_id=s.id,
                product_id=pid,
                state=ScriptState.APPROVED,
            )
            ver = ScriptVersion(
                id=new_id("script_version"),
                script_item_id=item.id,
                version=1,
                spoken_text=text,
            )
            item.approved_version_id = item.current_version_id = ver.id
            app = Approval(
                id=new_id("approval"),
                script_item_id=item.id,
                script_version_id=ver.id,
                actor="trusted-human",
                gate_run_id=new_id("gate_run"),
                approval_hash=approval_dependency_hash(
                    ApprovalDependencies(
                        spoken_text=text,
                        product_facts_version="facts-v1",
                        rule_set="rules-v1",
                    )
                ),
            )
            self.items[(s.id, pid)] = (item, ver, app)
        self.sets[s.id] = base
        return {
            "script_set_id": s.id,
            "products": s.product_ids,
            "marker": marker,
            "claims_by_product": per_product,
            "claims": [v for c in per_product for v in c.values()],
            "approved_texts": texts,
        }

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
        llm_calls.append(time.time())
        llm_log.append({"blob_head": blob[:1500]})
        asked = next((v for k, v in KINDS.items() if k in blob.lower()), "delivery")
        # the claim of the asked kind that the request itself carries (so the answer is for the asked product/tenant)
        self.output = next(
            (c for c in source.claims[asked] if c in blob), None
        ) or next(
            (c for k in source.claims for c in source.claims[k] if c in blob),
            "Giao hàng trong ba ngày.",
        )
        if (
            self.mode == "wrong"
        ):  # mutation: always answers with the delivery claim whatever was asked
            self.output = next(
                (c for c in source.claims["delivery"] if c in blob), self.output
            )
        if self.mode == "ungrounded":
            self.output = UNGROUNDED
        if (
            self.mode == "invent"
        ):  # a model that invents a fact the approved script does not contain
            self.output = INVENTED
        yield from super().stream_chunks(request, **kwargs)


class FTTS(TTS):
    fault = False
    leak = False
    inject = ""  # mutation: voice this extra text (assertion-strength check for "never voices unknown input")
    delay = 0.0  # seconds per utterance: stretches the program so a comment can arrive mid-stage

    def stream_audio(self, chunk, **kwargs):
        spoken.append(
            {
                "session_id": chunk.session_id,
                "text": chunk.text,
                "chunk_id": chunk.id,
                "utterance_id": kwargs.get("utterance_id"),
            }
        )
        if self.leak:  # mutation: voice another session's text here (assertion-strength check, not a Runtime behaviour)
            other = next(
                (x for x in reversed(spoken) if x["session_id"] != chunk.session_id),
                None,
            )
            if other:
                spoken.append(
                    {
                        "session_id": chunk.session_id,
                        "text": other["text"],
                        "chunk_id": "leaked",
                        "utterance_id": None,
                    }
                )
        if self.inject:
            spoken.append(
                {
                    "session_id": chunk.session_id,
                    "text": self.inject,
                    "chunk_id": "injected",
                    "utterance_id": None,
                }
            )
        if self.delay:
            time.sleep(self.delay)
        if self.fault:
            raise RuntimeError("local TTS failure (injected)")
        yield from super().stream_audio(chunk, **kwargs)


class FBackend(MockRenderBackend):
    """Mock avatar render backend that can be made to fail (controlled avatar/render fault)."""

    fault = False

    def stream_audio(self, session_id, audio_window):
        if self.fault:
            raise RuntimeError("local avatar render failure (injected)")
        yield from super().stream_audio(session_id, audio_window)


source = MultiSource()
llm_log: list = []
llm_calls: list = []  # timestamps of every LLM double invocation (retry-storm evidence)
events: dict[str, list] = {}
spoken: list = []  # every text handed to the TTS double (what would have been voiced)
suppressed: dict[str, int] = {}
dropped_turns: set = set()
flat: list = []  # TTS double asserts a validated-content event exists before it is asked to voice a chunk
llm, tts, backend = FLLM(), FTTS(flat), FBackend()
# Only external boundaries are doubles; the production lifespan and PG builder stay intact.
app_factory.v1_engine_manager = lambda _: SimpleNamespace(llm=llm, tts=tts)
app_factory._build_script_authoring = lambda *_: source
AppConfig.build_render_backend = lambda _: backend
app = app_factory.create_app(config=AppConfig.from_env())
d = app.state.container


async def emit(sid, event):
    try:
        await _emit(sid, event)
    except (
        Exception
    ):  # never let the fixture break the Runtime path, but never hide it either
        import traceback

        traceback.print_exc()


async def _emit(sid, event):
    flat.append(event)
    # The Director re-issues a rejected `close` decision in a tight loop once all stages are done (no approved
    # closing exists at P0). Keep the first few and count the rest so evidence stays bounded and the loop visible.
    turn = event.get("turn_id")
    if event.get("type") == "director.decision" and event.get("action") == "close":
        suppressed[f"{sid}:close_decisions"] = n = (
            suppressed.get(f"{sid}:close_decisions", 0) + 1
        )
        if n > 3:
            dropped_turns.add(turn)
            return
    elif event.get("type") == "speech.content_rejected" and turn in dropped_turns:
        suppressed[f"{sid}:close_rejections"] = (
            suppressed.get(f"{sid}:close_rejections", 0) + 1
        )
        return
    events.setdefault(sid, []).append(
        dict(event, session_id=sid, observed_at=time.time())
    )


d.hub.emit = emit
d.coordinator._hub = d.hub


@app.get("/fixture")
async def state(sid: str = ""):
    return {
        "local_only": True,
        "events": events.get(sid, [])[-4000:] if sid else [],
        "tts_texts": [x["text"] for x in spoken if x["session_id"] == sid],
        "tts_chunks": [x for x in spoken if x["session_id"] == sid],
        "tts_total": len(spoken),
        "llm_log": llm_log[-3:],
        "llm_calls": len(llm_calls),
        "tts_sids": sorted({x["session_id"] for x in spoken})[:5],
        "suppressed": {k: v for k, v in suppressed.items() if k.startswith(sid)}
        if sid
        else {},
        "terminal_enabled": d.terminal_outcomes is not None,
        "usage_enabled": d.usage_evidence is not None,
        "r1_enabled": d.runtime_failures is not None,
    }


@app.post("/fixture/register")
async def register(data: dict):
    return {
        "local_only": True,
        **source.register(
            data["tenant_id"], data["business_session_id"], int(data.get("products", 1))
        ),
    }


@app.post("/fixture/arm")
async def arm(data: dict):
    llm.fault, tts.fault, tts.delay = (
        bool(data.get("llm_fault")),
        bool(data.get("tts_fault")),
        float(data.get("tts_delay", 0)),
    )
    llm.mode = data.get("llm_mode", "grounded")
    backend.fault = bool(data.get("avatar_fault"))
    tts.leak = bool(data.get("leak"))
    tts.inject = str(data.get("inject", ""))
    return {
        "local_only": True,
        "llm_fault": llm.fault,
        "tts_fault": tts.fault,
        "tts_delay": tts.delay,
        "llm_mode": llm.mode,
        "avatar_fault": backend.fault,
    }


if __name__ == "__main__":
    uvicorn.run(app, host="127.0.0.1", port=int(sys.argv[2]), log_level="warning")
