# -*- coding: utf-8 -*-
"""
probe_pool.py —— 号池降智全量探针（DDyu 网关）

用「金标准逻辑题」对每个 Build 账号做定向质量探针（走网关的
egress-quality-guard/nodes/:id/test 账号定向探测，Resin 模板节点可用）。

结果三分类：
  healthy   探针成功且回答含标准答案（如「38」）—— 可用
  degraded  探针成功但答案错误 —— 降智账号（可自动禁用）
  unknown   探针请求本身失败（上游断流/网络）—— 无法判定，不计降智

用法（凭据走环境变量）：
  set DDYU_ADMIN_USER=DDyu
  set DDYU_ADMIN_PASS=xxxx
  python scripts/probe_pool.py [--profile p-2] [--concurrency 8] [--retries 1]
                               [--disable] [--only id1,id2] [--report data/pool-probe-report.json]
默认 dry-run（只输出名单）；--disable 才实际禁用降智账号。
"""

import argparse
import concurrent.futures
import http.client
import json
import os
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

BASE = "http://127.0.0.1:8000"
REPORT = Path(__file__).resolve().parent.parent / "data" / "pool-probe-report.json"


class Client:
    """http.client 直连（Mihomo 系统代理会截胡 urllib，见开发文档 2026-09-19 晚 2）。"""

    def __init__(self, base, user, password):
        parsed = urllib.parse.urlsplit(base)
        self.host = parsed.hostname or "127.0.0.1"
        self.port = parsed.port or 80
        self.user = user
        self.password = password
        self.token = ""
        self._login()

    def _login(self):
        body = json.dumps({"username": self.user, "password": self.password}).encode()
        conn = http.client.HTTPConnection(self.host, self.port, timeout=15)
        try:
            conn.request("POST", "/api/admin/v1/auth/login", body=body,
                         headers={"Content-Type": "application/json"})
            resp = conn.getresponse()
            payload = json.loads(resp.read())
        finally:
            conn.close()
        if resp.status != 200:
            raise RuntimeError(f"登录失败 HTTP {resp.status}")
        self.token = payload["data"]["tokens"]["accessToken"]

    def request(self, method, path, body=None, timeout=240, _retried=False):
        conn = http.client.HTTPConnection(self.host, self.port, timeout=timeout)
        headers = {"Content-Type": "application/json",
                   "Authorization": f"Bearer {self.token}"}
        payload = json.dumps(body).encode() if body is not None else None
        try:
            conn.request(method, path, body=payload, headers=headers)
            resp = conn.getresponse()
            raw = resp.read()
            try:
                decoded = json.loads(raw) if raw else {}
            except Exception:
                decoded = {}
            # 管理员会话是有 TTL 的。一次 200 账号的扫描要跑一个多小时，
            # 令牌中途过期会让后面所有账号静默变成「未判定」——必须重新登录
            # 并重试一次，否则整轮扫描的结果不可信。
            if resp.status == 401 and not _retried:
                self._login()
                return self.request(method, path, body, timeout, _retried=True)
            return resp.status, decoded
        finally:
            conn.close()


def now_str():
    return datetime.now(timezone.utc).astimezone().strftime("%Y-%m-%d %H:%M:%S")


def probe_account(client, node_id, profile_id, account_id, mode="text", model="", timeout=420):
    body = {"profileId": profile_id, "accountId": str(account_id), "mode": mode}
    if model:
        body["model"] = model
    # Never let a client-side socket timeout abort the whole sweep: a timeout on
    # one account is an "unknown" verdict, not a run failure. grok-4.7 thinks
    # silently for 80-200s on the IQ question, so the default budget must exceed
    # the gateway's 5-minute first-output grace.
    try:
        st, r = client.request("POST", f"/api/admin/v1/egress-quality-guard/nodes/{node_id}/test",
                               body, timeout=timeout)
    except Exception as exc:  # socket.timeout, ConnectionReset, ...
        return {"state": "unknown", "detail": f"{type(exc).__name__}: {exc}"}
    if st != 200:
        return {"state": "unknown", "detail": f"HTTP {st}: {str(r)[:120]}"}
    d = r.get("data") or {}
    if mode == "tool":
        # 工具模式：必须真的调 read_file 且路径正确；另外 0 思考也算降智
        # （Grok CLI 降智号的典型表现：不思考、直接用文字瞎答，不调工具）。
        info = {"tps": d.get("outputTokensPerSecond", 0), "thinking": d.get("reasoningTokens"),
                "tool": d.get("toolName") or "-", "duration": d.get("durationMs")}
        if d.get("toolArgsMatched") and (d.get("reasoningTokens") or 0) > 0:
            return {"state": "healthy", **info}
        return {"state": "degraded", "visible": d.get("visibleTokens"), **info}
    if d.get("expectedMatched"):
        return {"state": "healthy", "tps": d.get("outputTokensPerSecond", 0),
                "thinking": d.get("reasoningTokens"), "duration": d.get("durationMs")}
    # answerTail is the model's last visible line: a wrong answer and a
    # right-答案-on-another-line are very different failures, and the SHA alone
    # cannot tell them apart.
    return {"state": "degraded", "tps": d.get("outputTokensPerSecond", 0),
            "thinking": d.get("reasoningTokens"), "visible": d.get("visibleTokens"),
            "duration": d.get("durationMs"), "tail": d.get("answerTail")}


def main():
    parser = argparse.ArgumentParser(description="号池降智全量探针")
    parser.add_argument("--base", default=os.environ.get("DDYU_BASE", BASE))
    parser.add_argument("--profile", default="p-2", help="探针档案 ID（金标准逻辑题）")
    parser.add_argument("--node", default="26", help="定向探针节点（Resin 模板节点）")
    parser.add_argument("--concurrency", type=int, default=8)
    parser.add_argument("--retries", type=int, default=1, help="unknown 结果的重试次数")
    parser.add_argument("--disable", action="store_true", help="实际禁用降智账号（默认只输出名单）")
    parser.add_argument("--only", default="", help="只探指定账号 ID（逗号分隔）")
    parser.add_argument("--report", default=str(REPORT))
    parser.add_argument("--mode", choices=["text", "tool", "iq"], default="text",
                        help="text=单次逻辑题；tool=工具调用探针（Grok CLI 场景）；"
                             "iq=智商题门槛：先答 1 次，错了再补 2 次，3 次中答对不足 2 次判降智")
    parser.add_argument("--model", default="", help="覆盖探针模型，如 grok-4.5（CLI 默认模型）")
    parser.add_argument("--no-auto-node", dest="auto_node", action="store_false",
                        help="不按账号绑定自动选节点（默认：绑到共享代理节点的号走该节点，其余走 --node）")
    parser.add_argument("--shared-nodes", default="2", help="共享代理节点 ID（逗号分隔），默认 2=本机 7897")
    parser.add_argument("--timeout", type=int, default=420,
                        help="单次探测的 HTTP 超时秒数（IQ 题需 80-200s，低于网关 5 分钟首字宽限会误判）")
    args = parser.parse_args()
    args.shared_nodes = {x.strip() for x in args.shared_nodes.split(",") if x.strip()}

    user = os.environ.get("DDYU_ADMIN_USER", "")
    password = os.environ.get("DDYU_ADMIN_PASS", "")
    if not user or not password:
        print("缺少 DDYU_ADMIN_USER / DDYU_ADMIN_PASS 环境变量", file=sys.stderr)
        sys.exit(1)

    client = Client(args.base, user, password)
    st, accounts = client.request("GET", "/api/admin/v1/accounts?pageSize=1000")
    items = (accounts.get("data") or {}).get("items") or []
    build = [a for a in items if a.get("provider") == "grok_build" and a.get("enabled") and a.get("authStatus") == "active"]
    if args.only:
        only = {x.strip() for x in args.only.split(",")}
        build = [a for a in build if str(a["id"]) in only]
    print(f"[{now_str()}] 待探 Build 账号 {len(build)} 个（mode={args.mode} model={args.model or "默认"} profile={args.profile} node={args.node} 并发={args.concurrency}）")

    results = {}

    def node_for(a):
        # Shared-proxy nodes (e.g. 2 = local 7897) only accept accounts bound to
        # them; everything else goes through the Resin template node.
        bound = str(a.get("egressNodeId") or "")
        return bound if args.auto_node and bound in args.shared_nodes else args.node

    def probe_once(a, mode):
        rid = str(a["id"])
        outcome = {"state": "unknown", "detail": "no attempt"}
        for attempt in range(args.retries + 1):
            outcome = probe_account(client, node_for(a), args.profile, rid, mode, args.model, args.timeout)
            if outcome["state"] != "unknown":
                return outcome
            if attempt < args.retries:
                time.sleep(5)
        return outcome

    def run_one(a):
        rid = str(a["id"])
        if args.mode != "iq":
            return rid, a["name"], probe_once(a, args.mode)
        # A healthy grok-4.7 account answers the candy question right ~95% of
        # the time (19/20 baseline, 2026-09-30), so one miss is noise: re-ask
        # twice and require 2/3. False-positive rate on a healthy account ≈ 1%.
        attempts = [probe_once(a, "text")]
        if attempts[0]["state"] == "healthy":
            state = "healthy"
        else:
            attempts += [probe_once(a, "text"), probe_once(a, "text")]
            passed = sum(o["state"] == "healthy" for o in attempts)
            failed = sum(o["state"] == "degraded" for o in attempts)
            state = "healthy" if passed >= 2 else "degraded" if failed >= 2 else "unknown"
        passed = sum(o["state"] == "healthy" for o in attempts)
        failed = sum(o["state"] == "degraded" for o in attempts)
        return rid, a["name"], {"state": state, "passed": passed, "failed": failed,
                                "thinking": [o.get("thinking") for o in attempts],
                                "tails": [o.get("tail") for o in attempts if o.get("tail")],
                                "detail": [o.get("detail") for o in attempts if o.get("detail")][:1]}

    def write_report():
        healthy = [rid for rid, r in results.items() if r["state"] == "healthy"]
        degraded = [rid for rid, r in results.items() if r["state"] == "degraded"]
        unknown = [rid for rid, r in results.items() if r["state"] == "unknown"]
        report = {"at": now_str(), "mode": args.mode, "model": args.model, "profile": args.profile,
                  "total": len(build), "scanned": len(results),
                  "healthy": healthy, "degraded": degraded, "unknown": unknown, "results": results}
        Path(args.report).write_text(json.dumps(report, ensure_ascii=False, indent=1), encoding="utf-8")
        return healthy, degraded, unknown

    done = 0
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.concurrency) as ex:
        for rid, name, outcome in ex.map(run_one, build):
            done += 1
            results[rid] = {"name": name, **outcome}
            if done % 10 == 0 or outcome["state"] != "healthy":
                tag = {"healthy": "OK ", "degraded": "降智", "unknown": "未判"}[outcome["state"]]
                print(f"[{now_str()}] {tag} {done}/{len(build)} #{rid} {name[:24]} {outcome}", flush=True)
            if done % 20 == 0:
                # Checkpoint: a 200-account IQ sweep runs for hours, and an
                # interrupted run must not throw away everything it learned.
                write_report()

    healthy, degraded, unknown = write_report()
    print(f"\n[{now_str()}] 完成：健康 {len(healthy)} / 降智 {len(degraded)} / 未判定 {len(unknown)}")
    if degraded:
        print("降智名单：", ", ".join(f"{rid}({results[rid]['name']})" for rid in degraded))

    if degraded and args.disable:
        for rid in degraded:
            st, _ = client.request("PATCH", f"/api/admin/v1/accounts/{rid}", {"enabled": False})
            print(f"禁用 {rid}: HTTP {st}")

    print(f"报告已写入 {args.report}")


if __name__ == "__main__":
    main()
