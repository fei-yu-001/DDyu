"""Ask a fixed IQ question N times through the gateway and report the pass rate.
Reads the grok-cli key from ~/.grok/config.toml (ddyu-grok-4.7 entry); never prints it.
Usage: python scripts/iq_baseline.py [n] [effort] [concurrency]"""
import concurrent.futures
import http.client
import json
import os
import re
import sys
import time

N = int(sys.argv[1]) if len(sys.argv) > 1 else 20
EFFORT = sys.argv[2] if len(sys.argv) > 2 else "high"
CONC = int(sys.argv[3]) if len(sys.argv) > 3 else 4

QUESTION = (
    "不使用任何外部工具回答以下问题：在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状"
    "（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。"
    "参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？"
    "（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）\n\n"
    "        苹果味  桃子味  西瓜味\n圆形       7      9      8\n五角星形   7      6      4\n\n"
    "最后一行只输出：答案：<数字>"
)
EXPECTED = "29"


def load_key():
    text = open(os.path.expanduser("~/.grok/config.toml"), encoding="utf-8").read()
    block = text.split('[model."ddyu-grok-4.7"]', 1)[1]
    return re.search(r'api_key\s*=\s*"([^"]+)"', block).group(1)


KEY = load_key()


def ask(i):
    body = {"model": "grok-4.7", "messages": [{"role": "user", "content": QUESTION}],
            "stream": True, "stream_options": {"include_usage": True}, "max_tokens": 4096}
    if EFFORT != "none":
        body["reasoning_effort"] = EFFORT
    t0 = time.time()
    conn = http.client.HTTPConnection("127.0.0.1", 8000, timeout=300)
    try:
        conn.request("POST", "/v1/chat/completions", body=json.dumps(body),
                     headers={"Content-Type": "application/json", "Authorization": f"Bearer {KEY}"})
        resp = conn.getresponse()
        if resp.status != 200:
            return i, None, f"HTTP {resp.status}", 0, time.time() - t0
        text, usage = "", {}
        for raw in resp:
            line = raw.decode("utf-8", "replace").strip()
            if not line.startswith("data:") or line == "data: [DONE]":
                continue
            try:
                ev = json.loads(line[5:])
            except ValueError:
                continue
            usage = ev.get("usage") or usage
            for ch in ev.get("choices") or []:
                text += (ch.get("delta") or {}).get("content") or ""
    finally:
        conn.close()
    rt = (usage.get("completion_tokens_details") or {}).get("reasoning_tokens") or 0
    m = re.findall(r"答案[:：]\s*(\d+)", text)
    answer = m[-1] if m else None
    return i, answer, text.strip().splitlines()[-1][:60] if text.strip() else "", rt, time.time() - t0


results = []
with concurrent.futures.ThreadPoolExecutor(CONC) as pool:
    for i, answer, tail, rt, dt in pool.map(ask, range(N)):
        ok = answer == EXPECTED
        results.append((ok, rt))
        print(f"#{i+1:02d} {'PASS' if ok else 'FAIL'} answer={answer} reasoning={rt} {dt:.0f}s tail={tail!r}", flush=True)
passed = sum(ok for ok, _ in results)
print(f"summary effort={EFFORT}: pass {passed}/{N}  "
      f"pass-with-reasoning {sum(ok for ok, rt in results if rt > 0)}/{sum(rt > 0 for _, rt in results)}  "
      f"pass-without-reasoning {sum(ok for ok, rt in results if rt == 0)}/{sum(rt == 0 for _, rt in results)}")
