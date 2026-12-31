#!/usr/bin/env python3
"""Compare built standalone and C ABI entry points using a local mock only."""

import argparse
from contextlib import contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import queue
import socket
import subprocess
from tempfile import TemporaryDirectory
import threading
import time
import urllib.request

from verify_plugin import Plugin, archives, make_body, make_byte_body, raw_archives


@contextmanager
def running_proxy(binary, upstream, config=None):
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    base = f"http://127.0.0.1:{port}"
    command = [str(binary.resolve()), "-listen", f"127.0.0.1:{port}", "-upstream", upstream]
    if config is not None:
        command.extend(["-config", str(config.resolve())])
    process = subprocess.Popen(
        command,
        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    try:
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if process.poll() is not None:
                raise RuntimeError("standalone process exited before readiness")
            try:
                with urllib.request.urlopen(base + "/healthz", timeout=0.5) as response:
                    if response.status == 200:
                        break
            except OSError:
                time.sleep(0.05)
        else:
            raise RuntimeError("standalone process did not become locally ready")
        yield base
    finally:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=2)
        if process.returncode != 0:
            raise RuntimeError("standalone proxy did not shut down gracefully")


def verify(args):
    captured = queue.Queue()

    class Mock(BaseHTTPRequestHandler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            captured.put((self.path, body))
            payload = b'event: response.completed\ndata: {"type":"response.completed"}\n\n'
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def log_message(self, *_):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Mock)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    plugin = Plugin(args.plugin.resolve())
    checks = {}

    def compare(base, name, body, model="gpt-6.1-sol", should_fold=None):
        folded = plugin.intercept(body, model=model)
        if should_fold is not None:
            checks[name + "_trigger"] = (folded is not None) == should_fold
        expected = body if folded is None else folded
        request = urllib.request.Request(base + "/v1/responses", data=body, headers={"Content-Type": "application/json"})
        with urllib.request.urlopen(request, timeout=10) as response:
            if b'"type":"response.completed"' not in response.read():
                raise AssertionError("SSE completion missing")
        path, actual = captured.get(timeout=2)
        checks[name + "_same_bytes"] = actual == expected
        checks[name + "_correct_path"] = path == "/api/v1/responses"
        if not all(checks.values()):
            raise AssertionError("standalone and plugin output or trigger differ")
        return actual

    try:
        plugin.register("enabled: true\n")
        upstream = f"http://127.0.0.1:{server.server_port}/api/v1"
        with running_proxy(args.proxy, upstream) as base:
            cases = [(f"turns_{n}", make_body(n, include_old=True, include_orphan=True), "gpt-6.1-sol") for n in (20, 80, 85, 144, 145)]
            cases.append(("skip_model", make_body(85, model="codex-auto-review"), "codex-auto-review"))
            cases.append(("invalid_json", b'{"input":', "gpt-6.1-sol"))
            stateful = json.loads(make_body(85))
            stateful["previous_response_id"] = "synthetic-previous-response"
            cases.append(("stateful_history", json.dumps(stateful).encode(), "gpt-6.1-sol"))
            for name, body, model in cases:
                compare(base, name, body, model)

        with TemporaryDirectory(prefix="dual-mode-", dir=args.output.parent) as work:
            config = Path(work) / "proxy.yaml"
            threshold = len(make_byte_body(30))
            for chunk, byte_threshold in ((65, threshold), (8, 1), (3, 1)):
                plugin.reconfigure(f"trigger_bytes: {byte_threshold}\nchunk_turns: {chunk}\n")
                config.write_text(json.dumps({"fold": {"trigger_bytes": byte_threshold, "chunk_turns": chunk}}))
                step = min(15, max(1, chunk // 4))
                turns_to_check = (29, 30, 35, 44, 45, 79, 80, 145) if chunk == 65 else (2*step-1, 2*step, 2*step+1, 80)
                first_epoch = None
                with running_proxy(args.proxy, upstream, config) as base:
                    for turns in turns_to_check:
                        body = make_byte_body(turns)
                        should_fold = turns >= 80 or (turns >= 2*step and len(body) >= byte_threshold)
                        name = f"trigger_bytes_chunk_{chunk}_turns_{turns}"
                        actual = compare(base, name, body, should_fold=should_fold)
                        if not should_fold:
                            continue
                        effective_chunk = chunk if turns >= 80 else step
                        tail = 80-chunk if turns >= 80 else step
                        epochs = (turns-tail) // effective_chunk
                        found = archives(actual)
                        checks[name + "_epoch_ranges"] = len(found) == epochs and all(
                            text.startswith(f'<folded_session_history epoch="{epoch}" turns="{(epoch-1)*effective_chunk+1}-{epoch*effective_chunk}">')
                            for epoch, (_, text) in enumerate(found, 1)
                        )
                        if turns < 80:
                            raw = raw_archives(actual)[0]
                            if first_epoch is None:
                                first_epoch = raw
                            checks[name + "_frozen_prefix"] = raw == first_epoch
                        if not all(checks.values()):
                            raise AssertionError("trigger_bytes epoch boundaries or frozen prefix differ")
                    compare(base, f"trigger_bytes_chunk_{chunk}_skip_model", make_byte_body(45, model="codex-auto-review"),
                            model="codex-auto-review", should_fold=False)
        checks["graceful_shutdown"] = True
    finally:
        plugin.lib.CodexTurnFoldPluginShutdown()
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)
    return checks


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--proxy", type=Path, required=True)
    parser.add_argument("--plugin", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    report = {"pass": False, "scope": "built binaries; synthetic local HTTP upstream only"}
    try:
        report["checks"] = verify(args)
        report["proxy_sha256"] = hashlib.sha256(args.proxy.read_bytes()).hexdigest()
        report["plugin_sha256"] = hashlib.sha256(args.plugin.read_bytes()).hexdigest()
        report["pass"] = all(report["checks"].values())
    except (OSError, ValueError, RuntimeError, AssertionError, queue.Empty) as exc:
        report["error_type"] = type(exc).__name__
        report["error"] = str(exc)
    args.output.write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps({"pass": report["pass"], "checks": len(report.get("checks", {}))}))
    return 0 if report["pass"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
