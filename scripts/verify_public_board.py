#!/usr/bin/env python3
"""
End-to-end verification for the Gotify public read-only board feature.

Scenario (as requested by the duty-room task):
  * two applications are created (A publishes a public board, B stays private);
  * an anonymous visitor reads A's history/metadata/page over HTTP and a live
    WebSocket, while B's data and all sensitive extras stay out of the
    public responses;
  * permission boundaries are checked for anonymous callers, the board
    capability used as a Gotify token, and a different authenticated user;
  * cache headers on anonymous responses are assertes as non-cacheable;
  * before/after token rotation the old link and the old live stream must die
    immediately and the new address must work;
  * revocation invalidates the new link/stream and re-publication works.

The script builds the real Go binary (creating a minimal ui/build embed stub
if the frontend has not been built), boots it on a random local port with a
fresh SQLite database, and drives it with the Python standard library only
(including a minimal RFC 6455 WebSocket client).

Exit code 0 means every check passed.
"""

from __future__ import annotations

import base64
import json
import os
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ADMIN = ("admin", "pw")

failures: list[str] = []
checks_run = 0


def check(name: str, condition: bool, detail: str = "") -> None:
    global checks_run
    checks_run += 1
    if condition:
        print(f"  PASS  {name}")
    else:
        failures.append(f"{name} :: {detail}")
        print(f"  FAIL  {name}  {detail}")


def info(msg: str) -> None:
    print(f"\n== {msg} ==")


# ---------------------------------------------------------------------------
# Minimal HTTP client (stdlib)
# ---------------------------------------------------------------------------

def http_request(method: str, url: str, body=None, basic=None, headers=None,
                 timeout: int = 15):
    data = None
    hdrs = dict(headers or {})
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
    if basic is not None:
        token = base64.b64encode(f"{basic[0]}:{basic[1]}".encode()).decode()
        req.add_header("Authorization", "Basic " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, {k: v for k, v in resp.headers.items()}, resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as exc:
        return exc.code, {k: v for k, v in (exc.headers or {}).items()}, exc.read().decode("utf-8", "replace")


def free_port() -> int:
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]
    finally:
        sock.close()


# ---------------------------------------------------------------------------
# Minimal RFC 6455 WebSocket client (client frames are masked)
# ---------------------------------------------------------------------------

class WSClosed(Exception):
    pass


class WSHandshakeError(Exception):
    pass


class WSClient:
    def __init__(self, url: str, timeout: float = 10.0):
        assert url.startswith("ws://"), url
        host_port, path = url[5:].split("/", 1)
        host, port_s = host_port.split(":")
        self.sock = socket.create_connection((host, int(port_s)), timeout=timeout)
        key = base64.b64encode(os.urandom(16)).decode("ascii")
        handshake = (
            f"GET /{path} HTTP/1.1\r\n"
            f"Host: {host_port}\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            "Sec-WebSocket-Version: 13\r\n\r\n"
        )
        self.sock.sendall(handshake.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise WSHandshakeError("connection closed during handshake")
            buf += chunk
        head, _, rest = buf.partition(b"\r\n\r\n")
        status_line = head.split(b"\r\n", 1)[0].decode("utf-8", "replace")
        parts = status_line.split(" ", 2)
        status = int(parts[1]) if len(parts) > 1 and parts[1].isdigit() else 0
        if status != 101:
            raise WSHandshakeError(f"unexpected handshake status {status_line} body={rest[:200]!r}")
        self._buf = rest

    def _exact(self, n: int) -> bytes:
        while len(self._buf) < n:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise WSClosed("peer closed connection")
            self._buf += chunk
        out = self._buf[:n]
        self._buf = self._buf[n:]
        return out

    def recv_text(self, timeout: float = 5.0) -> str:
        self.sock.settimeout(timeout)
        while True:
            b0, b1 = self._exact(2)
            opcode = b0 & 0x0F
            length = b1 & 0x7F
            if length == 126:
                length = struct.unpack(">H", self._exact(2))[0]
            elif length == 127:
                length = struct.unpack(">Q", self._exact(8))[0]
            masked = bool(b1 & 0x80)
            mask = self._exact(4) if masked else b""
            payload = self._exact(length) if length else b""
            if masked:
                payload = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
            if opcode == 0x9:  # ping -> masked pong
                self._send_control(0xA, payload)
                continue
            if opcode == 0x8:  # close
                raise WSClosed("received close frame")
            if opcode in (0x1, 0x0):
                return payload.decode("utf-8", "replace")

    def _send_control(self, opcode: int, payload: bytes) -> None:
        mask = os.urandom(4)
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        self.sock.sendall(bytes([0x80 | opcode, 0x80 | len(payload)]) + mask + masked)

    def expect_closed(self, timeout: float = 5.0) -> bool:
        try:
            self.recv_text(timeout)
            return False
        except WSClosed:
            return True
        except (socket.timeout, TimeoutError, OSError):
            # A reset/EOF surfaces as OSError; a timeout means still alive.
            return False

    def close(self) -> None:
        try:
            self.sock.close()
        except OSError:
            pass


def dial_ws(base: str, token: str) -> WSClient:
    url = base.replace("http://", "ws://", 1) + f"/board/{token}/stream"
    return WSClient(url)


def dial_ws_expect_failure(base: str, token: str) -> bool:
    try:
        ws = dial_ws(base, token)
        ws.close()
        return False
    except (WSHandshakeError, OSError):
        return True


# ---------------------------------------------------------------------------
# Build + boot the real server
# ---------------------------------------------------------------------------

def ensure_ui_embed_stub() -> None:
    """The Go build embeds ui/build/*; create a minimal stub if the UI was
    not built (the public board page is served by Go itself)."""
    build_dir = ROOT / "ui" / "build"
    build_dir.mkdir(parents=True, exist_ok=True)
    index = build_dir / "index.html"
    if not index.exists():
        index.write_text(
            '<!doctype html><html><head><meta charset="utf-8"><title>Gotify</title></head>'
            "<body><div id=\"root\"></div><script>window.__CONFIG__=%CONFIG%;</script></body></html>\n",
            encoding="utf-8",
        )
    manifest = build_dir / "manifest.json"
    if not manifest.exists():
        manifest.write_text(json.dumps({"name": "gotify", "short_name": "gotify", "icons": []}), encoding="utf-8")
    default_img_src = ROOT / "ui" / "public" / "static" / "defaultapp.png"
    default_img_dst = build_dir / "static" / "defaultapp.png"
    if default_img_src.exists() and not default_img_dst.exists():
        default_img_dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(default_img_src, default_img_dst)


def build_binary(workdir: Path) -> Path:
    binary = workdir / "gotify-board-verify"
    env = {**os.environ, "CGO_ENABLED": "1"}
    proc = subprocess.run(
        ["go", "build", "-o", str(binary), "."],
        cwd=str(ROOT), env=env, capture_output=True, text=True, timeout=420,
    )
    if proc.returncode != 0:
        print(proc.stdout)
        print(proc.stderr, file=sys.stderr)
        raise SystemExit("go build failed")
    return binary


def start_server(binary: Path, workdir: Path, port: int):
    data_dir = workdir / "data"
    images_dir = workdir / "images"
    plugins_dir = workdir / "plugins"
    for d in (data_dir, images_dir, plugins_dir):
        d.mkdir(parents=True, exist_ok=True)
    log_path = workdir / "server.log"
    log_file = log_path.open("wb")
    env = {
        **os.environ,
        "GOTIFY_SERVER_LISTENADDR": "127.0.0.1",
        "GOTIFY_SERVER_PORT": str(port),
        "GOTIFY_DATABASE_DIALECT": "sqlite3",
        "GOTIFY_DATABASE_CONNECTION": str(data_dir / "gotify.db"),
        "GOTIFY_UPLOADEDIMAGESDIR": str(images_dir),
        "GOTIFY_PLUGINSDIR": str(plugins_dir),
        "GOTIFY_DEFAULTUSER_NAME": ADMIN[0],
        "GOTIFY_DEFAULTUSER_PASS": ADMIN[1],
        "GOTIFY_PASSSTRENGTH": "5",
        "GOTIFY_SERVER_STREAM_PINGPERIODSECONDS": "30",
        "GOTIFY_MCP_ENABLED": "false",
        "NOCOLOR": "1",
    }
    proc = subprocess.Popen(
        [str(binary), "serve"], cwd=str(workdir), env=env,
        stdout=log_file, stderr=subprocess.STDOUT, start_new_session=True,
    )
    base = f"http://127.0.0.1:{port}"
    deadline = time.time() + 45
    while time.time() < deadline:
        if proc.poll() is not None:
            print(log_path.read_text(errors="replace")[-4000:])
            raise SystemExit("server exited early")
        try:
            code, _, _ = http_request("GET", base + "/version", timeout=3)
            if code == 200:
                return proc, log_file, log_path, base
        except OSError:
            pass
        time.sleep(0.4)
    print(log_path.read_text(errors="replace")[-4000:])
    raise SystemExit("server did not become ready")


def stop_server(proc, log_file):
    try:
        os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
    except Exception:
        proc.terminate()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        except Exception:
            proc.kill()
    log_file.close()


# ---------------------------------------------------------------------------
# The scenario
# ---------------------------------------------------------------------------

def create_app(base: str, name: str) -> dict:
    code, _, raw = http_request("POST", base + "/application",
                                {"name": name, "description": f"desc of {name}"}, basic=ADMIN)
    assert code == 200, f"create app {name}: {code} {raw}"
    return json.loads(raw)


def post_message(base: str, app_token: str, payload: dict) -> dict:
    code, _, raw = http_request("POST", base + "/message", payload,
                                headers={"X-Gotify-Key": app_token})
    assert code == 200, f"post message: {code} {raw}"
    return json.loads(raw)


def board_admin(base: str, app_id: int, action: str, method: str = "POST"):
    url = f"{base}/application/{app_id}/board"
    if action:
        url += "/" + action
    body = {} if method == "POST" and action in ("publish", "rotate") else None
    return http_request(method, url, body=body, basic=ADMIN)


def main() -> int:
    workdir = Path(tempfile.mkdtemp(prefix="gotify-board-verify-"))
    print(f"workdir: {workdir}")
    ensure_ui_embed_stub()
    info("Building Gotify binary")
    binary = build_binary(workdir)
    port = free_port()
    proc, log_file, log_path, base = start_server(binary, workdir, port)
    print(f"server base: {base} (log: {log_path})")

    old_ws = new_ws = rep_ws = None
    try:
        info("1. Two applications: A publishes a board, B stays private")
        app_a = create_app(base, "Duty Room Alerts")
        app_b = create_app(base, "Private Backend")
        check("two applications created", bool(app_a.get("id")) and bool(app_b.get("id")),
              f"A={app_a.get('id')} B={app_b.get('id')}")

        post_message(base, app_a["token"], {
            "title": "disk pressure", "message": "data volume at **85%**", "priority": 3,
            "extras": {"secret::token": "ghp_SENSITIVE_TOKEN_123456",
                       "ops::detail": {"password": "hunter2", "host": "10.0.0.9"}},
        })
        post_message(base, app_a["token"], {
            "title": "all clear", "message": "backup finished", "priority": 0,
        })
        post_message(base, app_b["token"], {
            "title": "B internal outage", "message": "private B message body", "priority": 4,
            "extras": {"b::secret": "B_TOP_SECRET_VALUE"},
        })

        code, _, raw = board_admin(base, app_a["id"], "publish")
        check("owner publishes board for A -> 200", code == 200, f"{code} {raw}")
        board = json.loads(raw)
        old_token = board.get("token", "")
        check("board token is a random pb_ capability", old_token.startswith("pb_") and len(old_token) > 30,
              old_token)
        check("board URL is the published address", board.get("url") == f"/board/{old_token}", board.get("url", ""))

        code, _, raw2 = board_admin(base, app_a["id"], "publish")
        again = json.loads(raw2)
        check("re-publish is idempotent (same address)", code == 200 and again.get("token") == old_token)

        info("2. Anonymous visitor: history, metadata and page")
        code, headers, raw = http_request("GET", f"{base}/board/{old_token}/messages")
        check("anonymous history -> 200", code == 200, f"code={code}")
        check("history Cache-Control: no-store", headers.get("Cache-Control") == "no-store",
              headers.get("Cache-Control", ""))
        check("history has no extras field", '"extras"' not in raw and "extras" not in raw, raw[:300])
        check("sensitive app token extra absent", "SENSITIVE_TOKEN" not in raw)
        check("nested sensitive extra absent", "hunter2" not in raw)
        check("other app secret absent", "B_TOP_SECRET_VALUE" not in raw)
        check("other app message absent", "B internal outage" not in raw)
        page = json.loads(raw)
        titles = [m["title"] for m in page["messages"]]
        check("only A's two public messages, newest first", titles == ["all clear", "disk pressure"], str(titles))
        check("public DTO has no extras key per message",
              all("extras" not in m for m in page["messages"]))

        code, headers, info_raw = http_request("GET", f"{base}/board/{old_token}/info")
        check("anonymous info -> 200", code == 200, f"code={code}")
        check("info Cache-Control: no-store", headers.get("Cache-Control") == "no-store")
        info_obj = json.loads(info_raw)
        check("info shows A name", info_obj.get("name") == "Duty Room Alerts", info_raw)
        check("info does not echo token", old_token not in info_raw)

        code, headers, html = http_request("GET", f"{base}/board/{old_token}")
        check("board page -> 200 html", code == 200 and "text/html" in headers.get("Content-Type", ""),
              f"code={code} ct={headers.get('Content-Type')}")
        check("board page is the duty-room screen", "公开告警看板" in html)
        check("static page does not embed the capability token", old_token not in html)
        check("page Cache-Control: no-store", headers.get("Cache-Control") == "no-store")

        for path in ["/board/pb_does_not_exist/messages", "/board/pb_does_not_exist/info",
                     "/board/pb_does_not_exist", "/board/"]:
            code, _, _ = http_request("GET", base + path)
            check(f"unknown board {path} -> 404", code == 404, f"code={code}")

        info("3. Permission boundaries")
        code, _, _ = http_request("GET", base + "/application")
        check("anonymous GET /application -> 401", code == 401, f"code={code}")
        code, _, _ = http_request("GET", base + "/message")
        check("anonymous GET /message -> 401", code == 401, f"code={code}")
        code, _, _ = http_request("GET", f"{base}/application/{app_a['id']}/board")
        check("anonymous board status -> 401", code == 401, f"code={code}")
        code, _, raw = http_request("POST", f"{base}/application/{app_a['id']}/board/rotate", body={})
        check("anonymous rotate -> 401", code == 401, f"code={code}")
        code, _, _ = http_request("DELETE", f"{base}/application/{app_a['id']}/board")
        check("anonymous revoke -> 401", code == 401, f"code={code}")

        code, _, _ = http_request("GET", base + "/application", headers={"X-Gotify-Key": old_token})
        check("board token rejected as client/app token on /application", code == 401, f"code={code}")
        code, _, _ = http_request("POST", base + "/message",
                                  body={"appid": app_a["id"], "message": "forged"},
                                  headers={"X-Gotify-Key": old_token})
        check("board token rejected for sending messages", code == 401, f"code={code}")

        code, _, raw = http_request("POST", base + "/user",
                                    {"name": "other", "pass": "secret"}, basic=ADMIN)
        check("create second user", code == 200, f"{code} {raw}")
        other = ("other", "secret")
        code, _, _ = http_request("GET", f"{base}/application/{app_a['id']}/board", basic=other)
        check("foreign user cannot read A board -> 404", code == 404, f"code={code}")
        code, _, _ = http_request("POST", f"{base}/application/{app_a['id']}/board/rotate",
                                  body={}, basic=other)
        check("foreign user cannot rotate A board -> 404", code == 404, f"code={code}")
        code, _, _ = http_request("DELETE", f"{base}/application/{app_a['id']}/board", basic=other)
        check("foreign user cannot revoke A board -> 404", code == 404, f"code={code}")

        info("4. Live stream on the pre-rotation connection")
        old_ws = dial_ws(base, old_token)
        time.sleep(0.4)
        post_message(base, app_a["token"], {
            "title": "live alert before rotation", "message": "streaming over old link",
            "priority": 5, "extras": {"secret::live": "LIVE_SECRET_XYZ"},
        })
        frame = old_ws.recv_text(timeout=6)
        check("pre-rotation WS receives new public message", "live alert before rotation" in frame, frame[:200])
        check("WS frame is sanitized (no extras/secret)",
              "extras" not in frame and "LIVE_SECRET_XYZ" not in frame, frame[:300])
        live = json.loads(frame)
        check("WS payload is PublicMessage shape",
              live.get("title") == "live alert before rotation" and live.get("priority") == 5
              and "id" in live and "date" in live, frame[:200])

        post_message(base, app_b["token"], {"title": "B live", "message": "must not fan out"})
        try:
            leaked = old_ws.recv_text(timeout=1.2)
            check("private app message is not fanned to A board", False, leaked[:200])
        except (socket.timeout, TimeoutError):
            check("private app message is not fanned to A board", True)

        info("5. Rotation: old link and old stream fail immediately")
        code, _, raw = http_request("POST", f"{base}/application/{app_a['id']}/board/rotate",
                                    body={}, basic=ADMIN)
        check("owner rotate -> 200", code == 200, f"{code} {raw}")
        rotated = json.loads(raw)
        new_token = rotated.get("token", "")
        check("rotation issues a different token", bool(new_token) and new_token != old_token)

        closed = old_ws.expect_closed(timeout=6)
        check("already-connected old WS is closed by rotation", closed)
        old_ws.close()
        old_ws = None

        code, _, _ = http_request("GET", f"{base}/board/{old_token}/messages")
        check("old history link -> 404 after rotation", code == 404, f"code={code}")
        code, _, _ = http_request("GET", f"{base}/board/{old_token}/info")
        check("old info link -> 404 after rotation", code == 404, f"code={code}")
        code, _, old_html = http_request("GET", f"{base}/board/{old_token}")
        check("old page link -> 404 with unavailable screen",
              code == 404 and "看板不可用" in old_html, f"code={code}")
        check("old stream URL refuses new handshakes", dial_ws_expect_failure(base, old_token))

        code, _, raw = http_request("GET", f"{base}/board/{new_token}/messages")
        check("new history link -> 200", code == 200, f"code={code}")
        new_page = json.loads(raw)
        new_titles = [m["title"] for m in new_page["messages"]]
        check("new address serves accumulated A history (3 msgs)",
              new_titles == ["live alert before rotation", "all clear", "disk pressure"], str(new_titles))
        check("new history still no extras/secret",
              "extras" not in raw and "SENSITIVE_TOKEN" not in raw and "LIVE_SECRET" not in raw)
        code, headers, _ = http_request("GET", f"{base}/board/{new_token}/messages")
        check("new history Cache-Control: no-store", headers.get("Cache-Control") == "no-store")

        new_ws = dial_ws(base, new_token)
        time.sleep(0.4)
        post_message(base, app_a["token"], {
            "title": "live alert after rotation", "message": "new link works", "priority": 2,
        })
        frame = new_ws.recv_text(timeout=6)
        check("new WS on rotated address receives messages", "live alert after rotation" in frame, frame[:200])

        code, _, raw = http_request("GET", f"{base}/board/{new_token}/messages?limit=2")
        paged = json.loads(raw)
        check("board paging works with limit=2", len(paged["messages"]) == 2 and bool(paged["paging"]["next"]),
              raw[:200])
        check("paging next link stays under the board token path",
              f"/board/{new_token}/messages?limit=2&since=" in paged["paging"]["next"],
              paged["paging"].get("next", ""))

        info("6. Revocation: new link and stream fail; owner data untouched")
        code, _, raw = http_request("DELETE", f"{base}/application/{app_a['id']}/board", basic=ADMIN)
        check("owner revoke -> 200 published=false", code == 200 and json.loads(raw).get("published") is False,
              f"{code} {raw}")
        closed = new_ws.expect_closed(timeout=6)
        check("connected new WS is closed by revocation", closed)
        new_ws.close()
        new_ws = None

        code, _, _ = http_request("GET", f"{base}/board/{new_token}/messages")
        check("revoked history -> 404", code == 404, f"code={code}")
        code, _, _ = http_request("GET", f"{base}/board/{new_token}/info")
        check("revoked info -> 404", code == 404, f"code={code}")
        code, _, rev_html = http_request("GET", f"{base}/board/{new_token}")
        check("revoked page -> 404 unavailable", code == 404 and "看板不可用" in rev_html)
        check("revoked stream refuses handshakes", dial_ws_expect_failure(base, new_token))

        code, _, owner_raw = http_request("GET", f"{base}/application/{app_a['id']}/message", basic=ADMIN)
        check("owner private history still accessible after revoke", code == 200, f"code={code}")
        check("owner API still returns extras (revoke only removes public surface)",
              "SENSITIVE_TOKEN" in owner_raw)

        info("7. Re-publication issues a fresh board")
        code, _, raw = board_admin(base, app_a["id"], "publish")
        republished = json.loads(raw)
        rep_token = republished.get("token", "")
        check("re-publish -> 200 with a fresh token",
              code == 200 and republished.get("published") and rep_token not in (old_token, new_token), raw)
        rep_ws = dial_ws(base, rep_token)
        time.sleep(0.4)
        post_message(base, app_a["token"], {"title": "after republish", "message": "board live again", "priority": 1})
        frame = rep_ws.recv_text(timeout=6)
        check("republished board WS receives messages", "after republish" in frame, frame[:200])
        code, _, raw = http_request("GET", f"{base}/board/{rep_token}/messages")
        check("republished history serves latest message first",
              code == 200 and json.loads(raw)["messages"][0]["title"] == "after republish", raw[:200])

    except Exception as exc:  # noqa: BLE001 - report any harness error as failure
        failures.append(f"verifier harness error: {type(exc).__name__}: {exc}")
        print(f"  ERROR {type(exc).__name__}: {exc}")
        try:
            print(log_path.read_text(errors="replace")[-3000:])
        except OSError:
            pass
    finally:
        for ws in (old_ws, new_ws, rep_ws):
            if ws is not None:
                ws.close()
        stop_server(proc, log_file)

    info(f"Verification summary: {checks_run} checks, {len(failures)} failure(s)")
    for item in failures:
        print("  - " + item)
    print(f"server log preserved at: {log_path}")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
