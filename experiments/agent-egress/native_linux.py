"""Check native engine model connections inside the isolated Linux fixture."""
import concurrent.futures
import http.server
import os
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import urllib.parse
from pathlib import Path


class Receiver(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_CONNECT(self):
        # The only allowed tunnel leads back to the fixture itself. Some HTTP
        # clients tunnel even an unencrypted request through their HTTP proxy.
        if self.path != self.server.model_address:
            self.send_error(403)
            return
        self.send_response(200)
        self.end_headers()
        self.close_connection = False

    def do_POST(self):
        path = urllib.parse.urlsplit(self.path).path
        for name, marker in (("agy", "GenerateContent"), ("claude", "/messages"), ("codex", "/responses")):
            if marker.lower() in path.lower():
                self.server.seen.add(name)
        self.send_error(401, "Synthetic account")


class Server(http.server.ThreadingHTTPServer):
    def __init__(self, address):
        super().__init__(address, Receiver)
        self.accepts = 0
        self.seen = set()
        self.model_address = ""
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def get_request(self):
        accepted = super().get_request()
        self.accepts += 1
        return accepted


def try_engine(name, home, url, proxy):
    home.mkdir()
    env = {"HOME": str(home), "PATH": "/usr/bin:/bin", "LANG": "C.UTF-8"}
    for key in ("http_proxy", "https_proxy", "all_proxy"):
        env[key] = env[key.upper()] = proxy
    if name == "agy":
        config = home / ".gemini" / "antigravity-cli"
        config.mkdir(parents=True)
        (config / "settings.json").write_text('{"modelProvider":"gemini"}')
        env.update(GEMINI_API_KEY="fixture", GOOGLE_GEMINI_BASE_URL=url,
                   AGY_CLI_DISABLE_AUTO_UPDATE="true", AGY_CLI_FORCE_FILE_TOKEN_STORAGE="1")
        args = ["--print", "hello", "--print-timeout", "12s"]
    elif name == "claude":
        env.update(ANTHROPIC_API_KEY="fixture", ANTHROPIC_BASE_URL=url,
                   CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1")
        args = ["-p", "hello", "--model", "sonnet", "--no-session-persistence"]
    else:
        env.update(CODEX_HOME=str(home), FIXTURE_API_KEY="fixture")
        args = ["exec", "--ephemeral", "--skip-git-repo-check", "-c", 'model_provider="fixture"',
                "-c", 'model_providers.fixture.name="fixture"',
                "-c", f'model_providers.fixture.base_url="{url}/v1"',
                "-c", 'model_providers.fixture.wire_api="responses"',
                "-c", 'model_providers.fixture.env_key="FIXTURE_API_KEY"', "hello"]
    proc = subprocess.Popen([str(images / name), *args], env=env, cwd=home,
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                            stderr=subprocess.DEVNULL, start_new_session=True)
    try:
        return proc.wait(timeout=20)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        proc.wait()
        return "timeout"


def phase(root, url, proxy):
    with concurrent.futures.ThreadPoolExecutor() as pool:
        tasks = {name: pool.submit(try_engine, name, root / name, url, proxy)
                 for name in ("agy", "claude", "codex")}
        return {name: task.result() for name, task in tasks.items()}


if __name__ == "__main__":
    images = Path(sys.argv[1])
    host, port = sys.argv[2].rsplit(":", 1)
    if os.geteuid() == 0 or {name for _, name in socket.if_nameindex()} != {"lo"}:
        sys.exit("isolated network and ordinary user required")
    with Server(("198.51.100.20", 0)) as origin, tempfile.TemporaryDirectory() as tmp:
        # Verify that a normal tool in the same cgroup can actually reach the origin.
        with socket.create_connection(origin.server_address, timeout=2) as control:
            control.sendall(b"GET /control HTTP/1.0\r\n\r\n")
            control.recv(256)
        baseline = origin.accepts
        origin_address = "%s:%d" % origin.server_address
        proxy = f"http://{host}:{port}"
        url = "http://" + origin_address
        folder = Path(tmp)
        (folder / "online").mkdir()
        with Server((host, int(port))) as gateway:
            gateway.model_address = origin_address
            codes = phase(folder / "online", url, proxy)
            gateway.shutdown()
            seen = sorted(gateway.seen)
        print("native model paths received by account gateway:", seen, "client exits:", codes, flush=True)
        (folder / "outage").mkdir()
        codes = phase(folder / "outage", url, proxy)
        origin.shutdown()
        print("native clients with gateway down:", codes, "direct TCP accepts:", origin.accepts - baseline, flush=True)
        if seen != ["agy", "claude", "codex"] or origin.accepts != baseline or 0 in codes.values():
            sys.exit("native model-path or outage assertion failed")
