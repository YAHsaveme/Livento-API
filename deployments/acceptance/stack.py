"""P0-FB-022 LOCAL-ONLY stack: disposable PostgreSQL + real API binaries + real Runtime app with doubles.

Only PIDs started here are ever stopped (identity verified by command line first). Never port 5432.
Everything produced is labelled LOCAL-ONLY: no Facebook, LemonSlice, LiveKit, LLM or TTS provider is used.
"""

from __future__ import annotations

import json
import os
import secrets
import shutil
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
API_ROOT = HERE.parent.parent
CACHE = Path(os.environ.get("ACC_CACHE", API_ROOT / ".acceptance-cache"))
PG_PORT = int(os.environ.get("ACC_PG_PORT", "55470"))
PORTS = {
    "runtime": PG_PORT + 1,
    "ai": PG_PORT + 2,
    "stream": PG_PORT + 3,
    "usage": PG_PORT + 4,
    "rtproxy": PG_PORT + 5,
    "gateway": PG_PORT + 6,
    "web": PG_PORT + 7,
}
EXE = ".exe" if os.name == "nt" else ""
SERVICES = {
    "ai": "ai-connector-service",
    "stream": "stream-service",
    "usage": "usage-service",
}
SECRET_NAMES = [
    "BACKEND_API_TOKEN",
    "ADMIN_API_TOKEN",
    "STREAM_SERVICE_WEBHOOK_SECRET",
    "FAILURE_SUPERVISOR_SECRET",
    "LIVE_CREDIT_INTERNAL_SECRET",
    "AI_EXECUTION_TERMINAL_SECRET",
    "AI_WEBHOOK_SECRET",
    "AI_RUNTIME_OPERATOR_SECRET",
    "AI_CONNECTOR_INTERNAL_SECRET",
    "PLATFORM_CONNECTOR_INTERNAL_SECRET",
    "LIVEKIT_API_KEY",
    "LIVEKIT_API_SECRET",
    "AI_RUNTIME_VIEWER_TOKEN",
    "AI_RUNTIME_ADMIN_TOKEN",
    "TERMINAL_CALLBACK_SECRET",
    "USAGE_EVIDENCE_SECRET",
    "JWT_SECRET",
]


def url(name: str) -> str:
    return f"http://127.0.0.1:{PORTS[name]}"


def dsn(db: str) -> str:
    return f"postgresql://livento@127.0.0.1:{PG_PORT}/{db}?sslmode=disable"


def free(port: int) -> bool:
    with socket.socket() as s:
        return s.connect_ex(("127.0.0.1", port)) != 0


def cmdline(pid: int) -> str:
    """Command line of a PID (empty when gone); used to verify ownership before any kill."""
    if os.name == "nt":
        out = subprocess.run(
            [
                "powershell",
                "-NoProfile",
                "-Command",
                f"(Get-CimInstance Win32_Process -Filter 'ProcessId={pid}').CommandLine",
            ],
            capture_output=True,
            text=True,
        ).stdout
        return out.strip()
    try:
        return (
            Path(f"/proc/{pid}/cmdline")
            .read_bytes()
            .replace(b"\0", b" ")
            .decode()
            .strip()
        )
    except OSError:
        return ""


class LatencyProxy:
    """In-process TCP forwarder between the API services and the Runtime that can add one-way latency (a network double).

    Only the API's calls to the Runtime pass through it; the harness talks to the Runtime directly. delay=0 forwards unchanged.
    """

    def __init__(self, listen: int, target: int):
        self.listen, self.target, self.delay = listen, target, 0.0
        self.sock = socket.socket()
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind(("127.0.0.1", listen))
        self.sock.listen(64)
        self.closed = False
        self.forwarded = 0
        threading.Thread(target=self._accept, daemon=True).start()

    def _accept(self) -> None:
        while not self.closed:
            try:
                client, _ = self.sock.accept()
            except OSError:
                return
            threading.Thread(target=self._serve, args=(client,), daemon=True).start()

    def _serve(self, client: socket.socket) -> None:
        try:
            up = socket.create_connection(("127.0.0.1", self.target), timeout=5)
        except OSError:
            client.close()
            return
        for a, b in ((client, up), (up, client)):
            threading.Thread(target=self._pump, args=(a, b), daemon=True).start()

    def _pump(self, src: socket.socket, dst: socket.socket) -> None:
        try:
            while data := src.recv(65536):
                if self.delay:
                    time.sleep(self.delay)
                self.forwarded += len(data)
                dst.sendall(data)
        except OSError:
            pass
        finally:
            for x in (src, dst):
                try:
                    x.close()
                except OSError:
                    pass

    def close(self) -> None:
        self.closed = True
        self.sock.close()


class Stack:
    def __init__(self, run_dir: Path, mutate: str = ""):
        self.run = run_dir
        self.logs = run_dir / "logs"
        self.logs.mkdir(parents=True, exist_ok=True)
        self.state = CACHE / "state.json"
        self.mutate = mutate
        self.pgdata = CACHE / f"pgdata-{PG_PORT}"
        self.children: dict[str, subprocess.Popen] = {}
        self.owns_pg = False
        self._lock_fh = None
        self.token = secrets.token_hex(16)
        self.pg_pid = 0
        self.proxy: LatencyProxy | None = None
        self.wrote_state = False
        self.secrets = {n: secrets.token_hex(24) for n in SECRET_NAMES}
        # The API calls the Runtime with these tokens, so both sides must hold the same values.
        self.secrets["BACKEND_API_TOKEN"] = self.secrets["AI_RUNTIME_VIEWER_TOKEN"]
        self.secrets["ADMIN_API_TOKEN"] = self.secrets["AI_RUNTIME_ADMIN_TOKEN"]
        self.secrets["TERMINAL_CALLBACK_SECRET"] = self.secrets[
            "AI_EXECUTION_TERMINAL_SECRET"
        ]
        self.secrets["USAGE_EVIDENCE_SECRET"] = self.secrets["AI_WEBHOOK_SECRET"]
        self.runtime_src = (
            Path(os.environ.get("ACC_RUNTIME_SRC", CACHE / "runtime-src"))
            / "services/product"
        )

    # ---- environment -------------------------------------------------------------------------
    def env(self, db: str, port: int) -> dict[str, str]:
        keep = (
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
        env = {
            k: v for k, v in os.environ.items() if k.upper() in keep
        }  # never inherit provider keys
        env.update(self.secrets)
        s = self.secrets
        env.update(
            {
                "APP_ENV": "dev",
                "SESSION_STORE": "memory",
                "DIRECTOR_ENABLED": "1",
                "RENDER_BACKEND": "mock",
                "LIVEKIT_PUBLISH": "false",
                "TEXT_CHUNK_POLICY": "fixed",
                "TERMINAL_OUTCOMES_ENABLED": "1",
                "TERMINAL_CALLBACK_URL": url("ai")
                + "/internal/v1/execution-terminal/records",
                "USAGE_EVIDENCE_ENABLED": "1",
                "USAGE_EVIDENCE_URL": url("ai") + "/webhooks/ai/events",
                "LIVE_CREDIT_LEASE_ENFORCEMENT": "1",
                "RUNTIME_FAILURE_DETECTION_ENABLED": "1",
                "LIVENTO_P0_RESCUE_COMMANDS": "1",
                "AI_EXECUTION_TERMINAL_ENABLED": "1",
                "LIVE_CREDIT_ENFORCEMENT": "1",
                "LIVE_CREDIT_ENABLED": "1",
                "LIVENTO_FAILURE_SUPERVISOR_ENABLED": "0"
                if self.mutate.startswith("supervisor_off")
                else "1",
                "LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED": "0"
                if self.mutate == "convergence_off"
                else "1",
                "TERMINAL_CONVERGENCE_INTERVAL": "1s",
                "LIVENTO_MERCHANT_OUTCOMES_ENABLED": "1",
                "AI_RUNTIME_BASE_URL": url("rtproxy"),
                "STREAM_SERVICE_URL": url("stream"),
                "USAGE_SERVICE_URL": url("usage"),
                "AI_CONNECTOR_INTERNAL_URL": url("ai"),
                "AI_CONNECTOR_PUBLIC_URL": url("ai"),
                "AI_RUNTIME_MEDIA_SECRET": s["AI_CONNECTOR_INTERNAL_SECRET"],
                "PLATFORM_CONNECTOR_INTERNAL_URL": f"http://127.0.0.1:{PG_PORT + 9}",
                "LIVEKIT_HOST": f"http://127.0.0.1:{PG_PORT + 9}",
                "AI_CHAT_CONSUMER_ENABLED": "false",
                "AI_RUNTIME_LIFECYCLE_CONSUMER_ENABLED": "false",
                "AI_WEBHOOK_EVENT_PUBLISHING_ENABLED": "false",
                "USAGE_BILLING_CONSUMER_ENABLED": "false",
                "USAGE_BILLING_PUBLISH_RECORDED_EVENTS": "false",
                "STREAM_EVENT_PUBLISHING_ENABLED": "false",
                "STREAM_SCHEDULER_ENABLED": "false",
                "CHAT_SIMULATOR_ENABLED": "false",
                # Timing is test configuration for fast local runs, not a production SLA.
                "FAILURE_SUPERVISOR_FENCE_MAX_ATTEMPTS": "1",
                "FAILURE_SUPERVISOR_INTERVAL": "200ms",
                "FAILURE_SUPERVISOR_READ_TIMEOUT": "1s",
                "FAILURE_SUPERVISOR_RUNTIME_LOST_GRACE": "3s",
                "FAILURE_SUPERVISOR_RUNTIME_TERMINAL_GRACE": "3s",
                "FAILURE_SUPERVISOR_UNHEALTHY_GRACE": "3s",
                "AI_RUNTIME_PROBE_TIMEOUT": "300ms",
                "STREAM_EXECUTION_PROBE_TIMEOUT": "600ms",
                "STREAM_EXECUTION_UNREACHABLE_GRACE": "3s",
                "LIVE_CREDIT_RECOVER_INTERVAL": "1s",
                "LIVE_CREDIT_SERVICE_TIMEOUT": "1s",
                "P0_MEDIA_JOIN_ENABLED": "false",
                "OTEL_ENABLED": "false",
                "API_RATE_LIMIT_REQUESTS": "1000000",  # the harness bursts session creates/comments; limiter is not under test
                "DIRECTOR_EMBEDDER": "hash",  # explicit offline hash embedder (a double: not the semantic model)
                "PORT": str(port),
                "DATABASE_URL": dsn(db),
            }
        )
        for kv in filter(
            None, os.environ.get("ACC_EXTRA_ENV", "").split(",")
        ):  # scenario-level test configuration (K=V,K=V)
            k, _, v = kv.partition("=")
            assert k not in self.secrets, (
                "extra env must not override a generated secret"
            )
            env[k] = v
        return env

    # ---- postgres ----------------------------------------------------------------------------
    def _norm(self, text: str) -> str:
        return text.replace("\\", "/").replace('"', "").lower()

    def _postmaster_ok(self, pid: int) -> bool:
        """True only if `pid` is a postgres started with OUR data directory and OUR port."""
        c = self._norm(cmdline(pid))
        return (
            "postgres" in c
            and self._norm(str(self.pgdata)) in c
            and f"-p {PG_PORT}" in c
        )

    # Identity of the cluster this Stack created: a unique token file in the data dir (a recreated dir gets a new token), the
    # postmaster pid, and an OS-level exclusive lock on a per-port lock file held by this process for its whole lifetime.
    # The OS drops the lock when the process dies, so there is no stale state, no takeover and no lock-file deletion.
    @property
    def lock(self) -> Path:
        return CACHE / f"pgdata-{PG_PORT}.lock"

    def _lock_acquire(self) -> None:
        CACHE.mkdir(parents=True, exist_ok=True)
        fh = open(self.lock, "a+b")
        try:
            if os.name == "nt":
                import msvcrt

                msvcrt.locking(fh.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl

                fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            fh.close()
            raise AssertionError(
                f"{self.lock.name} is locked by another live harness: refusing, nothing touched"
            ) from None
        self._lock_fh = fh

    def _lock_release(self) -> None:
        if (
            self._lock_fh
        ):  # closing the handle releases the OS lock; the file itself is never unlinked
            self._lock_fh.close()
            self._lock_fh = None

    def _token_ours(self) -> bool:
        try:
            return (self.pgdata / ".acc-token").read_text() == self.token
        except OSError:
            return False

    def pg_up(self) -> None:
        # Preflight first: a refusal here must leave whatever is on the port, or in the data dir, untouched.
        assert PG_PORT != 5432, "never 5432"
        self._lock_acquire()  # first: nothing is touched unless this process holds the exclusive lock
        if not free(PG_PORT):
            self._lock_release()
            raise AssertionError(
                f"port {PG_PORT} is in use: refusing (another Postgres owns it)"
            )
        pidfile = self.pgdata / "postmaster.pid"
        if pidfile.exists():
            try:
                live = bool(cmdline(int(pidfile.read_text().splitlines()[0])))
            except (ValueError, IndexError, OSError):
                live = False
            if live:
                self._lock_release()
                raise AssertionError(
                    f"{self.pgdata} belongs to a live postmaster: refusing"
                )
        if self.pgdata.exists():  # stale directory of a dead run (no live postmaster, port free, lock held by us)
            shutil.rmtree(self.pgdata)
        subprocess.run(
            [
                "initdb",
                "-D",
                str(self.pgdata),
                "-U",
                "livento",
                "--auth=trust",
                "-E",
                "UTF8",
            ],
            check=True,
            capture_output=True,
        )
        (self.pgdata / ".acc-token").write_text(self.token)
        self.owns_pg = (
            True  # from here on this process created the cluster and may stop/delete it
        )
        subprocess.run(
            [
                "pg_ctl",
                "-D",
                str(self.pgdata),
                "-o",
                f"-p {PG_PORT} -c listen_addresses=127.0.0.1 -c fsync=off",
                "-l",
                str(self.logs / "postgres.log"),
                "-w",
                "start",
            ],
            check=True,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )  # no inherited pipes
        self.pg_pid = int((self.pgdata / "postmaster.pid").read_text().splitlines()[0])
        for db in ("acc_api", "acc_runtime"):
            subprocess.run(
                [
                    "createdb",
                    "-h",
                    "127.0.0.1",
                    "-p",
                    str(PG_PORT),
                    "-U",
                    "livento",
                    db,
                ],
                check=True,
            )
        subprocess.run(
            [
                os.environ.get("MIGRATE", "migrate"),
                "-path",
                "migrations",
                "-database",
                dsn("acc_api"),
                "up",
            ],
            check=True,
            stdout=subprocess.DEVNULL,
            cwd=str(API_ROOT),
        )

    def pg_outage_start(self) -> None:
        """Stop OUR postgres (verified token/pid/command line) to simulate a Postgres outage; pg_outage_end() brings it back."""
        assert (
            self.owns_pg and self._token_ours() and self._postmaster_ok(self.pg_pid)
        ), "refusing: postgres is not ours"
        subprocess.run(
            ["pg_ctl", "-D", str(self.pgdata), "stop", "-m", "fast"],
            check=True,
            capture_output=True,
        )

    def pg_outage_end(self) -> None:
        assert self.owns_pg and self._token_ours() and free(PG_PORT), (
            "refusing: port is not free or data dir is not ours"
        )
        subprocess.run(
            [
                "pg_ctl",
                "-D",
                str(self.pgdata),
                "-o",
                f"-p {PG_PORT} -c listen_addresses=127.0.0.1 -c fsync=off",
                "-l",
                str(self.logs / "postgres.log"),
                "-w",
                "start",
            ],
            check=True,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        self.pg_pid = int((self.pgdata / "postmaster.pid").read_text().splitlines()[0])

    def reap_orphan(self) -> bool:
        """Stop and delete the cluster left behind by a dead harness, only while holding the lock and only if its postmaster
        command line is verifiably this port's data directory. Returns False (touching nothing) if the lock is held."""
        try:
            self._lock_acquire()
        except AssertionError:
            return False
        try:
            pidfile = self.pgdata / "postmaster.pid"
            if pidfile.exists():
                pid = int(pidfile.read_text().splitlines()[0])
                if cmdline(pid):
                    if not self._postmaster_ok(pid):
                        return False
                    subprocess.run(
                        ["pg_ctl", "-D", str(self.pgdata), "stop", "-m", "immediate"],
                        capture_output=True,
                    )
            shutil.rmtree(self.pgdata, ignore_errors=True)
            return True
        finally:
            self._lock_release()

    def pg_down(self) -> None:
        """Stop and delete the cluster only if it is verifiably the one THIS Stack created (token + pid + command line)."""
        try:
            if not self.owns_pg:
                return
            if not self.pgdata.exists() or not self._token_ours():
                print(
                    "teardown postgres: data dir is gone or was recreated by another run; leaving it alone",
                    file=sys.stderr,
                )
                self.owns_pg = False
                return
            pidfile = self.pgdata / "postmaster.pid"
            if pidfile.exists():
                pid = int(pidfile.read_text().splitlines()[0])
                if self.pg_pid and pid != self.pg_pid:
                    print(
                        f"teardown postgres: postmaster pid {pid} is not ours ({self.pg_pid}); leaving it alone",
                        file=sys.stderr,
                    )
                    return
                if cmdline(pid):
                    if not self._postmaster_ok(pid):
                        print(
                            f"teardown postgres: pid {pid} is not our postmaster; leaving data dir in place",
                            file=sys.stderr,
                        )
                        return
                    subprocess.run(
                        ["pg_ctl", "-D", str(self.pgdata), "stop", "-m", "immediate"],
                        capture_output=True,
                    )
            shutil.rmtree(self.pgdata, ignore_errors=True)
            self.owns_pg = False
        finally:
            self._lock_release()

    # ---- processes ---------------------------------------------------------------------------
    def spawn(
        self, name: str, argv: list[str], env: dict[str, str], cwd: Path | None = None
    ) -> subprocess.Popen:
        out = (self.logs / f"{name}.stdout.log").open("ab")
        err = (self.logs / f"{name}.stderr.log").open("ab")
        flags = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0
        p = subprocess.Popen(
            argv,
            env=env,
            cwd=str(cwd or self.run),
            stdout=out,
            stderr=err,
            creationflags=flags,
        )
        self.children[name] = p
        self.record()
        return p

    def record(self) -> None:
        self.wrote_state = True
        self.state.parent.mkdir(parents=True, exist_ok=True)
        self.state.write_text(
            json.dumps(
                {
                    "pg_data": str(self.pgdata),
                    "children": {
                        n: {"pid": p.pid, "cmd": cmdline(p.pid)}
                        for n, p in self.children.items()
                    },
                },
                indent=1,
            )
        )

    def start_runtime(self) -> None:
        assert free(PORTS["runtime"]), "runtime port busy"
        argv = [
            sys.executable,
            str(HERE / "runtime_double.py"),
            str(self.runtime_src),
            str(PORTS["runtime"]),
        ]
        self.spawn("runtime", argv, self.env("acc_runtime", PORTS["runtime"]))
        self.wait_http(url("runtime") + "/fixture", 60)

    def start_api(self) -> None:
        for key, svc in SERVICES.items():
            assert free(PORTS[key]), f"{key} port busy"
            self.spawn(
                key, [str(CACHE / "bin" / (svc + EXE))], self.env("acc_api", PORTS[key])
            )
        for key in SERVICES:
            self.wait_http(url(key) + "/health", 60, any_status=True)

    def restart_service(self, key: str) -> None:
        """Start ONE API service again after the harness killed it (the same binary, port and environment)."""
        assert free(PORTS[key]), f"{key} port busy"
        self.spawn(
            key,
            [str(CACHE / "bin" / (SERVICES[key] + EXE))],
            self.env("acc_api", PORTS[key]),
        )
        self.wait_http(url(key) + "/health", 60, any_status=True)

    def start_web(self, studio_dir: Path) -> None:
        """Livento-Web Studio dev server (Vite) with the merchant-outcomes flag ON, talking to the local gateway only."""
        assert free(PORTS["web"]), "web port busy"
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
            )
        }
        env.update(
            VITE_LIVENTO_API_BASE_URL=f"http://127.0.0.1:{PORTS['gateway']}/api/v1",
            VITE_P0_MERCHANT_OUTCOMES_ENABLED="true",
            VITE_LIVENTO_ENABLE_DEMO_AUTH="false",
            VITE_LIVENTO_ENABLE_DEMO_DATA="false",
            BROWSER="none",
        )
        vite = studio_dir / "node_modules" / "vite" / "bin" / "vite.js"
        self.spawn(
            "web",
            [
                "node",
                str(vite),
                "--port",
                str(PORTS["web"]),
                "--host",
                "127.0.0.1",
                "--strictPort",
            ],
            env,
            cwd=studio_dir,
        )
        self.wait_http(f"http://127.0.0.1:{PORTS['web']}/", 90)

    def kill_child(self, name: str) -> dict:
        """Kill one owned child (and its process tree), after verifying its command line."""
        p = self.children[name]
        if p.poll() is not None:
            return {"name": name, "pid": p.pid, "already_exited": p.returncode}
        before = cmdline(p.pid)
        ours = (
            str(CACHE) in before
            or "runtime_double.py" in before
            or (name == "web" and "vite.js" in before and str(PORTS["web"]) in before)
            or (name == "browser" and "browser_driver.cjs" in before)
        )
        if not before or not ours:
            raise RuntimeError(
                f"refusing to kill pid {p.pid}: command line not ours: {before!r}"
            )
        if os.name == "nt":
            subprocess.run(
                ["taskkill", "/PID", str(p.pid), "/T", "/F"], capture_output=True
            )
        else:
            p.kill()
        p.wait(10)
        return {
            "name": name,
            "pid": p.pid,
            "verified_cmdline": before.replace(str(CACHE), "<cache>"),
        }

    def wait_http(self, u: str, seconds: int, any_status: bool = False) -> None:
        end = time.time() + seconds
        while time.time() < end:
            try:
                urllib.request.urlopen(u, timeout=2).read()
                return
            except urllib.error.HTTPError:
                if any_status:
                    return
            except Exception:
                pass
            time.sleep(0.3)
        raise RuntimeError(f"timeout waiting for {u}")

    def up(self) -> None:
        self.pg_up()
        self.proxy = LatencyProxy(PORTS["rtproxy"], PORTS["runtime"])
        self.start_api()
        self.start_runtime()

    def down(self) -> None:
        if self.proxy:
            self.proxy.close()
            self.proxy = None
        for name, p in list(self.children.items()):
            try:
                self.kill_child(name)
            except (
                Exception
            ) as exc:  # already dead or not ours: never escalate to a blanket kill
                print(f"teardown {name}: {exc}", file=sys.stderr)
        self.children.clear()
        self.pg_down()
        if self.wrote_state:
            self.state.unlink(missing_ok=True)
