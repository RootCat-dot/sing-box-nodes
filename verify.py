"""Validate rendered server configs and actual SS2022 forwarding on loopback.

Never runs the Linux installer, modifies services, or uses live credentials.
"""

import argparse
import contextlib
import http.server
import json
import os
import socket
import subprocess
import tempfile
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent
CREATE_NO_WINDOW = getattr(subprocess, "CREATE_NO_WINDOW", 0)


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def check(condition, message):
    """Explicit check that survives python -O (unlike assert)."""
    if not condition:
        raise RuntimeError(message)


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)


def run_checked(command, timeout, **kwargs):
    try:
        return subprocess.run(command, timeout=timeout, **kwargs)
    except subprocess.TimeoutExpired:
        raise RuntimeError(
            f"Command timed out after {timeout}s: {command[0]}"
        ) from None


def wait_port(proc, port):
    for _ in range(100):
        if proc.poll() is not None:
            raise AssertionError("Fixture core exited during startup")
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.1):
                return
        except OSError:
            time.sleep(0.05)
    raise AssertionError("Fixture core startup timed out")


def request_proxy(port, target):
    with socket.create_connection(("127.0.0.1", port), timeout=5) as sock:
        sock.settimeout(6)
        sock.sendall(
            f"GET http://127.0.0.1:{target}/fixture HTTP/1.1\r\nHost: 127.0.0.1:{target}\r\nConnection: close\r\n\r\n".encode()
        )
        data = b""
        while True:
            chunk = sock.recv(8192)
            if not chunk:
                return data
            data += chunk


class Target(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = b"SS2022-loopback-forwarding-ok"
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--go", required=True)
    parser.add_argument("--sing-box", type=Path, required=True)
    parser.add_argument("--mihomo", type=Path, required=True)
    parser.add_argument("--converter", type=Path, required=True)
    parser.add_argument(
        "--reality",
        action="store_true",
        help="Also exercise Reality using the fixture SNI's public TLS server",
    )
    args = parser.parse_args()
    with (
        tempfile.TemporaryDirectory(prefix="sing-box-nodes-qa-") as temp,
        contextlib.ExitStack() as stack,
    ):
        home = Path(temp)
        env = os.environ.copy()
        env["NODES_QA_DIR"] = str(home)
        run_checked(
            [args.go, "test", "-run", "TestExportFixtures", "-count=1", "."],
            timeout=300,
            cwd=ROOT,
            env=env,
            check=True,
            capture_output=True,
            text=True,
        )
        config = home / "server.json"
        checked = run_checked(
            [str(args.sing_box), "check", "-c", str(config)],
            timeout=30,
            capture_output=True,
            text=True,
            encoding="utf-8",
            check=False,
            creationflags=CREATE_NO_WINDOW,
        )
        if checked.returncode:
            raise AssertionError(
                "Official server core rejected rendered configuration: "
                + checked.stderr
            )
        print(
            "PASS: official sing-box accepts combined VLESS Reality + AES-128 SS2022 config."
        )
        reply = json.loads(
            run_checked(
                [str(args.converter)],
                timeout=30,
                input=json.dumps(
                    {"source": (home / "links.txt").read_text(encoding="utf-8")}
                ),
                capture_output=True,
                text=True,
                encoding="utf-8",
                check=True,
                creationflags=CREATE_NO_WINDOW,
            ).stdout
        )
        check(not reply.get("error"), f"Converter error: {reply.get('error')}")
        check(
            [n["kind"] for n in reply["nodes"]] == ["vless", "ss2022"],
            f"Converter node kinds unexpected: {reply['nodes']}",
        )
        print(
            "PASS: all generated links parse correctly in our released Mihomo configuration generator."
        )
        server_log = stack.enter_context(
            (home / "server.log").open("w", encoding="utf-8")
        )
        server = subprocess.Popen(
            [str(args.sing_box), "run", "-c", str(config)],
            stdout=server_log,
            stderr=server_log,
            creationflags=CREATE_NO_WINDOW,
        )
        stack.callback(stop, server)
        state = json.loads((home / "state.json").read_text(encoding="utf-8"))
        wait_port(server, state["nodes"][1]["port"])
        target = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Target)
        threading.Thread(target=target.serve_forever, daemon=True).start()
        stack.callback(target.server_close)
        stack.callback(target.shutdown)
        for node in state["nodes"] if args.reality else state["nodes"][1:]:
            port = free_port()
            proxy = {
                "name": "Node-Fixture",
                "type": "ss",
                "server": "127.0.0.1",
                "port": node["port"],
                "cipher": "2022-blake3-aes-128-gcm",
                "password": node.get("password"),
                "udp": True,
            }
            if node["protocol"] == "vless":
                proxy = {
                    "name": "Node-Fixture",
                    "type": "vless",
                    "server": "127.0.0.1",
                    "port": node["port"],
                    "uuid": node["uuid"],
                    "network": "tcp",
                    "tls": True,
                    "flow": "xtls-rprx-vision",
                    "servername": node["sni"],
                    "client-fingerprint": "chrome",
                    "udp": True,
                    "reality-opts": {
                        "public-key": node["public_key"],
                        "short-id": node["short_id"],
                    },
                }
            client_config = {
                "mixed-port": port,
                "mode": "rule",
                "log-level": "error",
                "proxies": [proxy],
                "rules": ["MATCH,Node-Fixture"],
            }
            client_path = home / "client.json"
            client_path.write_text(json.dumps(client_config), encoding="utf-8")
            with (home / "client.log").open("w", encoding="utf-8") as log:
                client = subprocess.Popen(
                    [str(args.mihomo), "-d", str(home), "-f", str(client_path)],
                    stdout=log,
                    stderr=log,
                    creationflags=CREATE_NO_WINDOW,
                )
                try:
                    wait_port(client, port)
                    response = request_proxy(port, target.server_address[1])
                    check(
                        b"SS2022-loopback-forwarding-ok" in response,
                        "Forwarded response did not contain the fixture body: "
                        + repr(response[:200]),
                    )
                    print(
                        "PASS: "
                        + (
                            "SS2022 AES-128"
                            if node["protocol"] == "ss2022"
                            else "VLESS Reality + Vision"
                        )
                        + " forwards real HTTP traffic via Mihomo -> sing-box -> local target."
                    )
                finally:
                    stop(client)
        print(
            "PASS: local integration complete; Linux systemd deployment still requires a real VPS."
        )


if __name__ == "__main__":
    main()
