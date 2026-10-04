# -*- coding: utf-8 -*-
"""probe_raw.py —— 打一次探针并原样打印响应字段（验证 answerTail 等诊断字段是否下发）。
用法：DDYU_ADMIN_USER=.. DDYU_ADMIN_PASS=.. python scripts/probe_raw.py <accountId> [node] [mode] [model]
只读，不改任何账号状态。令牌不落盘、不打印。"""

import json
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from probe_pool import Client  # noqa: E402


def main():
    account = sys.argv[1]
    node = sys.argv[2] if len(sys.argv) > 2 else "26"
    mode = sys.argv[3] if len(sys.argv) > 3 else "text"
    model = sys.argv[4] if len(sys.argv) > 4 else "grok-4.7"
    client = Client("http://127.0.0.1:8000", os.environ["DDYU_ADMIN_USER"], os.environ["DDYU_ADMIN_PASS"])
    st, r = client.request("POST", f"/api/admin/v1/egress-quality-guard/nodes/{node}/test",
                           {"profileId": "p-2", "accountId": account, "mode": mode, "model": model},
                           timeout=420)
    print("HTTP", st)
    print(json.dumps(r, ensure_ascii=False, indent=1))


if __name__ == "__main__":
    main()
