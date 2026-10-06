"""P0-FB-022 LOCAL-ONLY acceptance harness runner. See docs/runbooks/local-acceptance-harness.md.

  run.py prepare                  build the API binaries and extract the Runtime source (read-only git archive)
  run.py run [scenario ...]       disposable stack -> scenarios -> retained evidence -> teardown
  run.py list                     scenarios, what each covers, and what is NOT run
  run.py mutation-check           prove the assertions FAIL when behaviour is wrong (injected faults)
  run.py selftest-ownership       a second harness on an occupied port must leave the first one intact

Run it with the Runtime's Python (it needs asyncpg, fastapi, uvicorn): ACC_PYTHON in the runbook.
"""
from __future__ import annotations

import asyncio
import json
import os
import platform
import shutil
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

import harness as H
import scenarios as SC
import stack as S


def put(path: Path, text: str) -> None:
    """Evidence is written byte-stable (LF, UTF-8) so SHA256SUMS verifies on any OS."""
    with open(path, "wb") as fh:
        fh.write(text.encode("utf-8"))


def git(root: Path, *args: str) -> str:
    return subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True).stdout.strip()


def prepare() -> None:
    S.CACHE.mkdir(parents=True, exist_ok=True)
    (S.CACHE / "bin").mkdir(exist_ok=True)
    cmds = [f"./cmd/{n}" for n in S.SERVICES.values()]
    subprocess.run(["go", "build", "-o", str(S.CACHE / "bin") + os.sep, *cmds], cwd=S.API_ROOT, check=True)
    root = Path(os.environ.get("LIVENTO_RUNTIME_ROOT", S.API_ROOT.parent / "ai-livestream-commerce-vn"))
    ref = os.environ.get("LIVENTO_RUNTIME_REF", "origin/main")
    sha = git(root, "rev-parse", ref)
    src = S.CACHE / "runtime-src"
    if (src / ".sha").exists() and (src / ".sha").read_text() == sha:
        print("runtime source already at", sha)
        return
    shutil.rmtree(src, ignore_errors=True)
    src.mkdir(parents=True)
    arc = subprocess.run(["git", "-C", str(root), "archive", sha, "services/product"], capture_output=True, check=True).stdout
    subprocess.run(["tar", "-x", "-C", str(src)], input=arc, check=True)
    (src / ".sha").write_text(sha)
    print("runtime source extracted at", sha)


def manifest(stack: S.Stack, mutate: str, selected: list[str]) -> dict:
    exes = {n: H.sha256(S.CACHE / "bin" / (n + S.EXE)) for n in S.SERVICES.values() if (S.CACHE / "bin" / (n + S.EXE)).exists()}
    flags = {k: v for k, v in stack.env("acc_api", 0).items()
             if k not in stack.secrets and any(w in k for w in ("ENABLED", "ENFORCEMENT", "EMBEDDER", "BACKEND", "BACKEND_", "RENDER", "ENGINE", "GRACE", "INTERVAL"))}
    return {
        "label": H.LABEL, "generated_utc": datetime.now(timezone.utc).isoformat(),
        "api": {"sha": git(S.API_ROOT, "rev-parse", "HEAD"), "branch": git(S.API_ROOT, "rev-parse", "--abbrev-ref", "HEAD"),
                "dirty_files": len(git(S.API_ROOT, "status", "--porcelain", "--", "deployments", "cmd", "pkg", "migrations").splitlines()),
                "binaries_sha256": exes},
        "runtime": {"sha": (S.CACHE / "runtime-src" / ".sha").read_text() if (S.CACHE / "runtime-src" / ".sha").exists() else "unknown",
                    "used_as": "read-only git archive of services/product; helper test modules are imported for the controlled doubles"},
        "tools": {"python": sys.version.split()[0], "os": platform.platform(),
                  "go": subprocess.run(["go", "version"], capture_output=True, text=True).stdout.strip(),
                  "postgres": subprocess.run(["postgres", "--version"], capture_output=True, text=True).stdout.strip()},
        "ports": {"postgres": S.PG_PORT, **S.PORTS},
        "config_non_secret": flags, "secret_names_generated_per_run": sorted(stack.secrets),
        "doubles": SC.DOUBLES, "scenarios_selected": selected, "mutation": mutate or None, "not_run": SC.NOT_RUN,
    }


def scan_secrets(run: Path, stack: S.Stack) -> dict:
    hits = []
    for f in run.rglob("*"):
        if f.is_file():
            data = f.read_bytes()
            hits += [{"file": str(f.relative_to(run)), "secret_name": n} for n, v in stack.secrets.items() if v.encode() in data]
    return {"files_scanned": sum(1 for f in run.rglob("*") if f.is_file()), "secret_values_found": hits}


async def run(selected: list[str], mutate: str, evidence: Path) -> tuple[dict, S.Stack]:
    stack = S.Stack(evidence, mutate)
    (evidence / "scenarios").mkdir(parents=True, exist_ok=True)
    summary: dict = {"label": H.LABEL, "mutation": mutate or None, "scenarios": {}}
    try:
        stack.up()
        ctx = H.Ctx(stack)
        await ctx.connect()
        put(evidence / "manifest.json", json.dumps(manifest(stack, mutate, selected), indent=2))
        for name in selected:
            rec = H.Rec(name, SC.COVERS[name])
            try:
                await SC.SCENARIOS[name](ctx, rec, mutate)
            except Exception as exc:  # a crash is a failure, never a skip
                import traceback
                rec.ok("scenario completed without error", False, error=f"{type(exc).__name__}: {exc}",
                       where=[f"{Path(f.filename).name}:{f.lineno} {f.name}: {f.line}" for f in traceback.extract_tb(exc.__traceback__)
                              if Path(f.filename).parent == Path(__file__).parent])
            body = {"label": H.LABEL, "scenario": name, "covers": rec.covers, "passed": rec.passed,
                    "duration_s": round(time.time() - rec.t0, 1), "checks": rec.checks, "evidence": rec.data}
            put(evidence / "scenarios" / f"{name}.json", json.dumps(body, indent=2, default=str))
            summary["scenarios"][name] = {"passed": rec.passed, "checks": len(rec.checks), "failed": [c["check"] for c in rec.checks if not c["ok"]]}
            print(("PASS " if rec.passed else "FAIL ") + name, flush=True)
            for c in rec.checks:
                if not c["ok"]:
                    print("   x", c["check"], json.dumps(c["detail"])[:300], flush=True)
        if ctx.db:
            await ctx.db.close()
    finally:
        stack.down()
    summary["secret_scan"] = scan_secrets(evidence, stack)
    summary["passed"] = all(s["passed"] for s in summary["scenarios"].values()) and not summary["secret_scan"]["secret_values_found"]
    summary["not_run"] = SC.NOT_RUN
    summary["transport_retries"] = H.TRANSPORT_RETRIES
    put(evidence / "summary.json", json.dumps(summary, indent=2))
    sums = [f"{H.sha256(f)}  {f.relative_to(evidence).as_posix()}" for f in sorted(evidence.rglob("*")) if f.is_file() and f.name != "SHA256SUMS"]
    put(evidence / "SHA256SUMS", "\n".join(sums) + "\n")
    return summary, stack


def selftest_ownership(base: Path) -> int:
    """Postgres ownership: (1) occupied port is refused and the first cluster survives, (2) a dead cluster's owner cannot
    stop or delete a successor's cluster on the same dir/port, (3) a failure after pg_up still cleans up."""
    res: dict = {"label": H.LABEL}
    isready = lambda: subprocess.run(["pg_isready", "-h", "127.0.0.1", "-p", str(S.PG_PORT)], capture_output=True).returncode == 0
    base.mkdir(parents=True, exist_ok=True)

    # (1) second harness on an occupied port
    a, b = S.Stack(base / "c1-owner"), S.Stack(base / "c1-intruder")
    try:
        a.pg_up()
        try:
            b.pg_up()
            res["c1_second_refused"] = False
        except AssertionError as exc:
            res["c1_second_refused"] = True
            res["c1_refusal"] = str(exc)
        b.down()  # no-op: it never owned anything
        res["c1_first_intact"] = a.pgdata.exists() and isready() and a._postmaster_ok(a.pg_pid)
    finally:
        a.down()
    res["c1_first_cleaned_up"] = not a.pgdata.exists() and S.free(S.PG_PORT) and not a.lock.exists()

    # (2) A's postmaster dies, B recreates the dir and starts on the same port; A's late teardown must leave B alone
    a, b = S.Stack(base / "c2-a"), S.Stack(base / "c2-b")
    try:
        a.pg_up()
        subprocess.run(["pg_ctl", "-D", str(a.pgdata), "stop", "-m", "immediate"], capture_output=True)  # A's cluster dies
        b.pg_up()  # stale lock and dead postmaster: B legitimately takes over the same dir and port
        res["c2_b_took_over"] = isready() and b.pg_pid != a.pg_pid
        a.down()
        res["c2_b_intact_after_a_teardown"] = b.pgdata.exists() and isready() and b._postmaster_ok(b.pg_pid) and b._token_ours() and b.lock.exists()
    finally:
        b.down()
        a.down()
    res["c2_cleaned_up"] = not b.pgdata.exists() and S.free(S.PG_PORT) and not b.lock.exists()

    # (3) failure after pg_up (migrate cannot run) must not leave Postgres running
    c = S.Stack(base / "c3-failure")
    old = os.environ.get("MIGRATE")
    os.environ["MIGRATE"] = str(base / "no-such-migrate-binary")
    try:
        try:
            c.pg_up()
            res["c3_failed_as_forced"] = False
        except Exception as exc:  # forced failure
            res["c3_failed_as_forced"] = True
            res["c3_error"] = type(exc).__name__
    finally:
        c.down()
        if old is None:
            os.environ.pop("MIGRATE", None)
        else:
            os.environ["MIGRATE"] = old
    res["c3_no_postgres_left"] = S.free(S.PG_PORT) and not c.pgdata.exists() and not c.lock.exists()

    keys = [k for k in res if k.startswith("c") and isinstance(res[k], bool)]
    res["passed"] = all(res[k] for k in keys)
    put(base / "ownership-selftest.json", json.dumps(res, indent=2))
    print("ownership selftest:", "PASS" if res["passed"] else "FAIL", {k: res[k] for k in keys})
    return 0 if res["passed"] else 1


# Each mutation injects wrong behaviour. It only counts as detected when (1) the same scenario PASSES unmutated in the same
# run, (2) it fails with NO harness error (crash/timeout), and (3) a named assertion for that behaviour is among the failures.
MUTATIONS = [
    ("skip_kill", "s09_runtime_kill", "business session FAILED after Runtime loss"),
    ("claim_success", "s09_runtime_kill", "business session FAILED after Runtime loss"),
    ("supervisor_off", "s09_runtime_kill", "durable FAILED/runtime_lost record"),
    ("convergence_off", "s06_end_normal_and_emergency", "business session converged to ended"),
    ("tenant_leak", "s08_two_tenants_products", "never"),
    ("wrong_answer", "s02_grounded_comment", "voiced the price claim"),
]
HARNESS_ERROR = "scenario completed without error"


def main(argv: list[str]) -> int:
    cmd = argv[1] if len(argv) > 1 else "run"
    if cmd == "list":
        for n, why in SC.COVERS.items():
            print(f"{n:34s} {why}")
        print("\nNOT RUN:")
        for k, v in SC.NOT_RUN.items():
            print(f"  {k}: {v}")
        return 0
    if cmd == "prepare":
        prepare()
        return 0
    base = Path(os.environ.get("ACC_EVIDENCE_DIR", S.API_ROOT / ".acceptance-runs" / datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")))
    if cmd == "run":
        names = argv[2:] or list(SC.SCENARIOS)
        bad = [n for n in names if n not in SC.SCENARIOS]
        if bad:
            print("unknown scenario:", bad)
            return 2
        mutate = os.environ.get("ACC_MUTATE", "")
        summary, _ = asyncio.run(run(names, mutate, base))
        print("evidence:", base, "(LOCAL-ONLY)")
        return 0 if summary["passed"] else 1
    if cmd == "selftest-ownership":
        return selftest_ownership(base)
    if cmd == "mutation-check":
        results, baselines = {}, {}
        for scen in sorted({m[1] for m in MUTATIONS}):  # unmutated baseline for every scenario, same run
            summary, _ = asyncio.run(run([scen], "", base / f"baseline-{scen}"))
            baselines[scen] = summary["scenarios"][scen]["passed"]
            print(f"baseline {scen}: {'PASS' if baselines[scen] else 'FAIL (mutation check invalid)'}")
        for m, scen, expect in MUTATIONS:
            summary, _ = asyncio.run(run([scen], m, base / f"mutation-{m}"))
            sc = summary["scenarios"][scen]
            err = [c for c in sc["failed"] if HARNESS_ERROR in c]
            hit = [c for c in sc["failed"] if expect in c]
            ok = baselines[scen] and not sc["passed"] and not err and bool(hit)
            results[m] = {"scenario": scen, "baseline_passed": baselines[scen], "scenario_failed": not sc["passed"],
                          "harness_error": bool(err), "expected_assertion": expect, "expected_assertion_failed": hit,
                          "failed_checks": sc["failed"], "detected": ok}
            print(f"mutation {m}: {'DETECTED' if ok else 'NOT DETECTED'} (baseline={baselines[scen]}, harness_error={bool(err)}, expected={bool(hit)})")
        put(base / "mutation-check.json", json.dumps({"label": H.LABEL, "baselines": baselines, "results": results}, indent=2))
        return 0 if all(r["detected"] for r in results.values()) else 1
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
