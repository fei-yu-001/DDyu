# -*- coding: utf-8 -*-
"""
quality_watchdog.py —— 降智巡检看门狗（DDyu 网关）

落地社区验证的处置策略（linux.do 2769461）：
  1. 账号首次降智命中：网关已自动冷却 12h（requestRetry / degrade 机制），本脚本只记录观察。
  2. 24h 窗口内命中 >= 2 次（必然跨过一次冷却期）：自动禁用该账号（PATCH enabled=false）。
  3. 监控最近 1h 的上游断流率（504/502），超过阈值打印告警。

用法（凭据走环境变量，不要写进本文件或提交到仓库）：
  set DDYU_ADMIN_USER=DDyu
  set DDYU_ADMIN_PASS=xxxx
  python scripts/quality_watchdog.py [--base http://127.0.0.1:8000] [--interval 600] [--dry-run]

状态文件：data/quality-watchdog-state.json（已处置账号记录，防重复处置）
"""

import argparse
import http.client
import json
import os
import sys
import time
import urllib.parse
from datetime import datetime, timezone
from pathlib import Path

BASE = "http://127.0.0.1:8000"
STATE_PATH = Path(__file__).resolve().parent.parent / "data" / "quality-watchdog-state.json"
DEGRADE_DISABLE_THRESHOLD = 2   # 24h 内命中次数达到该值即禁用
IDLE_RATE_ALERT = 0.30          # 1h 断流率告警阈值


class Client:
    """用 http.client 直连本机网关。不要用 urllib —— Mihomo 系统代理（注册表层）
    会截胡 urllib 的请求并破坏请求行（网关收到空 path 的 404）。"""

    def __init__(self, base, user, password):
        parsed = urllib.parse.urlsplit(base)
        self.host = parsed.hostname or "127.0.0.1"
        self.port = parsed.port or 80
        self.user = user
        self.password = password
        self.token = ""
        self.token_at = 0.0

    def _request(self, method, path, body=None, timeout=30):
        conn = http.client.HTTPConnection(self.host, self.port, timeout=timeout)
        headers = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        payload = json.dumps(body).encode() if body is not None else None
        try:
            conn.request(method, path, body=payload, headers=headers)
            resp = conn.getresponse()
            raw = resp.read()
            try:
                return resp.status, json.loads(raw) if raw else {}
            except Exception:
                return resp.status, {}
        finally:
            conn.close()

    def _login(self):
        st, r = self._request("POST", "/api/admin/v1/auth/login",
                              {"username": self.user, "password": self.password}, timeout=15)
        if st != 200 or not r.get("data"):
            raise RuntimeError(f"管理员登录失败: HTTP {st}")
        self.token = r["data"]["tokens"]["accessToken"]
        self.token_at = time.time()

    def call(self, method, path, body=None, timeout=30):
        if not self.token or time.time() - self.token_at > 12 * 60:
            self._login()
        st, r = self._request(method, path, body, timeout)
        if st == 401:
            self._login()
            return self._request(method, path, body, timeout)
        return st, r

    def degrade_accounts(self):
        st, r = self.call("GET", "/api/admin/v1/request-audits/degrade-accounts?period=24h")
        return (r.get("data") or {}) if st == 200 else {}

    def recent_stream_health(self):
        """最近 1h 的请求与断流计数（504/502）。审计端点不支持 status 过滤，拉列表自行统计。"""
        st, r = self.call("GET", "/api/admin/v1/request-audits?period=1h&pageSize=500")
        if st != 200:
            return None
        items = (r.get("data") or {}).get("items") or []
        total = len(items)
        idle = sum(1 for x in items if x.get("status_code") in (502, 504))
        return {"total": total, "idle": idle}

    def disable_account(self, account_id, dry_run):
        if dry_run:
            return "dry-run"
        st, _ = self.call("PATCH", f"/api/admin/v1/accounts/{account_id}", {"enabled": False})
        return st


def load_state():
    if STATE_PATH.exists():
        try:
            return json.loads(STATE_PATH.read_text(encoding="utf-8"))
        except Exception:
            pass
    return {"disabled": {}, "observed": {}}


def save_state(state):
    STATE_PATH.parent.mkdir(parents=True, exist_ok=True)
    STATE_PATH.write_text(json.dumps(state, ensure_ascii=False, indent=1), encoding="utf-8")


def now_str():
    return datetime.now(timezone.utc).astimezone().strftime("%Y-%m-%d %H:%M:%S")


def main():
    parser = argparse.ArgumentParser(description="DDyu 降智巡检看门狗")
    parser.add_argument("--base", default=os.environ.get("DDYU_BASE", BASE))
    parser.add_argument("--interval", type=int, default=600, help="巡检间隔秒数，默认 600")
    parser.add_argument("--once", action="store_true", help="只巡检一轮后退出")
    parser.add_argument("--dry-run", action="store_true", help="只报告不实际禁用")
    args = parser.parse_args()

    user = os.environ.get("DDYU_ADMIN_USER", "")
    password = os.environ.get("DDYU_ADMIN_PASS", "")
    if not user or not password:
        print("缺少 DDYU_ADMIN_USER / DDYU_ADMIN_PASS 环境变量", file=sys.stderr)
        sys.exit(1)

    client = Client(args.base, user, password)
    state = load_state()
    print(f"[{now_str()}] watchdog 启动 base={args.base} interval={args.interval}s dry_run={args.dry_run}")

    while True:
        try:
            degrade = client.degrade_accounts()
            totals = degrade.get("totals") or {}
            accounts = degrade.get("accounts") or []
            print(f"[{now_str()}] 24h 降智命中 {totals.get('hits')} 次 / {len(accounts)} 账号 "
                  f"(hard={totals.get('hard')} soft={totals.get('soft')} burst={totals.get('burst')})")

            for item in accounts:
                aid = str(item.get("id"))
                name = item.get("name", "")
                hits = item.get("hits", 0)
                if not item.get("found") or not item.get("enabled"):
                    continue
                if hits >= DEGRADE_DISABLE_THRESHOLD:
                    if state["disabled"].get(aid):
                        continue
                    result = client.disable_account(aid, args.dry_run)
                    print(f"[{now_str()}] >>> {'[dry-run] ' if args.dry_run else ''}禁用降智账号 {aid} {name} hits={hits} maxTPS={item.get('maxTPS')} result={result}")
                    if not args.dry_run:
                        state["disabled"][aid] = {"name": name, "hits": hits, "maxTPS": item.get("maxTPS"),
                                                  "at": now_str(), "result": str(result)}
                else:
                    seen = state["observed"].get(aid)
                    state["observed"][aid] = {"name": name, "hits": hits, "last": item.get("last"), "at": now_str()}
                    if not seen:
                        print(f"[{now_str()}] 观察中：{aid} {name} 首次命中（网关已冷却 12h），再次命中将自动禁用")

            health = client.recent_stream_health()
            if health and health["total"] > 0:
                rate = health["idle"] / health["total"]
                mark = "!!" if rate > IDLE_RATE_ALERT else "--"
                print(f"[{now_str()}] {mark} 最近1h请求 {health['total']}，断流(504/502) {health['idle']}，比率 {rate:.0%}")
                if rate > IDLE_RATE_ALERT:
                    print(f"[{now_str()}] !! 断流率超 {IDLE_RATE_ALERT:.0%}：出口 IP 质量在恶化，考虑重启 Resin / 换出口池")

            save_state(state)
        except Exception as exc:  # 巡检循环永不退出
            print(f"[{now_str()}] 巡检异常: {exc}", file=sys.stderr)

        if args.once:
            break
        time.sleep(args.interval)


if __name__ == "__main__":
    main()
