"""Set providerBuild.streamIdleTimeout through the admin settings API (hot-reloaded).
Usage: DDYU_ADMIN_USER=.. DDYU_ADMIN_PASS=.. python scripts/set_build_idle.py 10m"""
import os
import sys

sys.path.insert(0, os.path.dirname(__file__))
import probe_pool  # noqa: E402

value = sys.argv[1]
client = probe_pool.Client("http://127.0.0.1:8000", os.environ["DDYU_ADMIN_USER"], os.environ["DDYU_ADMIN_PASS"])
status, current = client.request("GET", "/api/admin/v1/settings")
data = current["data"]
config = data["config"]
config["providerBuild"]["streamIdleTimeout"] = value
status, result = client.request("PUT", "/api/admin/v1/settings", {"revision": data["revision"], "config": config})
if status != 200:
    print("update failed", status, str(result)[:300])
    sys.exit(1)
print("providerBuild.streamIdleTimeout =", result["data"]["config"]["providerBuild"]["streamIdleTimeout"],
      "restartRequired =", result["data"].get("restartRequired"))
