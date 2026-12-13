#!/usr/bin/env python3
"""Talk MCP over stdio to a delegate server, the way Claude Desktop does.

  mcp_probe.py handshake -- <command that starts delegate...>
  mcp_probe.py worker <project_dir> -- <command that starts delegate...>

handshake: initialize, tools/list, list_workers; checks the seven tools are there.
worker:    start_worker, send_task, wait until done, get_result, stop_worker; checks
           the worker read a file from the project folder.
Exit code 0 on success. Uses only the standard library.
"""
import json
import subprocess
import sys
import time

TOOLS = {"list_workers", "start_worker", "send_task", "wait", "get_result", "respond", "stop_worker"}


class Client:
    def __init__(self, argv):
        self.p = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
        self.next_id = 0

    def send(self, msg):
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()

    def request(self, method, params=None):
        self.next_id += 1
        self.send({"jsonrpc": "2.0", "id": self.next_id, "method": method, "params": params or {}})
        while True:
            line = self.p.stdout.readline()
            if not line:
                raise SystemExit(f"server closed stdout during {method}")
            msg = json.loads(line)
            if msg.get("id") == self.next_id:
                if "error" in msg:
                    raise SystemExit(f"{method}: {msg['error']}")
                return msg["result"]

    def call(self, tool, **args):
        r = self.request("tools/call", {"name": tool, "arguments": args})
        data = r.get("structuredContent")
        if data is None:
            text = "".join(c.get("text", "") for c in r.get("content", []))
            try:
                data = json.loads(text)
            except ValueError:
                data = {"text": text}
        if r.get("isError"):
            raise SystemExit(f"{tool} failed: {json.dumps(data)[:1500]}")
        return data

    def close(self):
        self.p.stdin.close()
        try:
            self.p.wait(10)
        except subprocess.TimeoutExpired:
            self.p.kill()


def handshake(c):
    init = c.request("initialize", {
        "protocolVersion": "2025-11-25",
        "capabilities": {},
        "clientInfo": {"name": "claude-ai", "version": "0.1.0"},
    })
    c.send({"jsonrpc": "2.0", "method": "notifications/initialized"})
    info = init.get("serverInfo", {})
    print(f"  server {info.get('name')} {info.get('version')}, protocol {init.get('protocolVersion')}, "
          f"instructions {len(init.get('instructions', ''))} chars")
    names = {t["name"] for t in c.request("tools/list")["tools"]}
    print(f"  tools: {', '.join(sorted(names))}")
    if names != TOOLS:
        raise SystemExit(f"tool set differs: missing {TOOLS - names}, extra {names - TOOLS}")
    print(f"  list_workers: {c.call('list_workers')}")


def worker(c, project_dir):
    w = c.call("start_worker", project_dir=project_dir, name="vm-test")
    name = w["worker"]
    print(f"  start_worker: {name}, code_mode {w.get('code_mode')}")
    try:
        t = c.call("send_task", worker=name, prompt=(
            "Read README.txt in this folder and reply with its exact contents and nothing else."))
        print(f"  send_task: {t.get('task_id')}")
        deadline = time.time() + 600
        while True:
            r = c.call("wait", worker=name, timeout_s=45)
            status = r.get("status")
            print(f"  wait: {status}")
            if status == "done":
                break
            if status != "timeout" or time.time() > deadline:
                raise SystemExit(f"worker ended as {status}: {json.dumps(r)[:1500]}")
        res = c.call("get_result", worker=name)
        print(f"  get_result: code_mode_used={res.get('code_mode_used')} repl_calls={res.get('repl_calls')} "
              f"tool_calls={res.get('tool_calls')} duration_ms={res.get('duration_ms')}")
        print(f"  answer: {res.get('answer', '')[:200]!r}")
        if "hello from the VM" not in res.get("answer", ""):
            raise SystemExit("the answer does not contain the file's text")
    finally:
        c.call("stop_worker", worker=name)
        print("  stop_worker: ok")


def main():
    if "--" not in sys.argv:
        raise SystemExit(__doc__)
    i = sys.argv.index("--")
    mode, rest, argv = sys.argv[1], sys.argv[2:i], sys.argv[i + 1:]
    c = Client(argv)
    try:
        handshake(c)
        if mode == "worker":
            worker(c, rest[0])
    finally:
        c.close()


if __name__ == "__main__":
    main()
