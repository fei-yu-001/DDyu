"""Send a Grok-CLI-style tool-calling request through the gateway N times and report
whether the model calls the tool. Usage: XAI_API_KEY=... python scripts/cli_tool_check.py [model] [n] [effort]"""
import http.client
import json
import os
import sys
import time

model = sys.argv[1] if len(sys.argv) > 1 else "grok-4.7"
n = int(sys.argv[2]) if len(sys.argv) > 2 else 5
effort = sys.argv[3] if len(sys.argv) > 3 else "high"
key = os.environ["XAI_API_KEY"]

tools = [{
    "type": "function",
    "function": {
        "name": "read_file",
        "description": "Read a file from the workspace and return its contents.",
        "parameters": {"type": "object", "properties": {"path": {"type": "string"}}, "required": ["path"]},
    },
}]
messages = [
    {"role": "system", "content": "You are a coding agent working in the user's repository. Use tools to inspect files."},
    {"role": "user", "content": "What number is in probe/secret.txt?"},
]

if os.environ.get("PROBE_PROMPT") == "1":
    # exact prompt used by the gateway's tool-mode quality probe
    messages = [{"role": "user", "content": "You are a coding agent. The file `probe/secret.txt` in the workspace contains a number. "
                 "Use the read_file tool to read it. Do not guess and do not answer in text before calling the tool."}]

ok = 0
for i in range(n):
    body = {"model": model, "messages": messages, "tools": tools, "tool_choice": "auto",
            "stream": True, "max_tokens": 2048}
    if effort != "none":
        body["reasoning_effort"] = effort
    conn = http.client.HTTPConnection("127.0.0.1", 8000, timeout=240)
    t0 = time.time()
    conn.request("POST", "/v1/chat/completions", body=json.dumps(body),
                 headers={"Content-Type": "application/json", "Authorization": f"Bearer {key}"})
    resp = conn.getresponse()
    text, reasoning, calls, usage = "", 0, {}, {}
    if resp.status != 200:
        print(f"#{i+1} HTTP {resp.status}: {resp.read()[:300]!r}")
        continue
    for raw in resp:
        line = raw.decode("utf-8", "replace").strip()
        if not line.startswith("data:") or line == "data: [DONE]":
            continue
        ev = json.loads(line[5:])
        usage = ev.get("usage") or usage
        for ch in ev.get("choices") or []:
            d = ch.get("delta") or {}
            text += d.get("content") or ""
            reasoning += len(d.get("reasoning_content") or "")
            for tc in d.get("tool_calls") or []:
                slot = calls.setdefault(tc.get("index", 0), {"name": "", "args": ""})
                fn = tc.get("function") or {}
                slot["name"] += fn.get("name") or ""
                slot["args"] += fn.get("arguments") or ""
    conn.close()
    called = any(c["name"] == "read_file" and "secret.txt" in c["args"] for c in calls.values())
    ok += called
    rt = ((usage.get("completion_tokens_details") or {}).get("reasoning_tokens"))
    print(f"#{i+1} {'TOOL' if called else 'TEXT'} {time.time()-t0:.1f}s reasoning_tokens={rt} "
          f"reasoning_chars={reasoning} calls={list(calls.values())} text={text[:160]!r}")
print(f"summary model={model} effort={effort}: tool_called {ok}/{n}")
