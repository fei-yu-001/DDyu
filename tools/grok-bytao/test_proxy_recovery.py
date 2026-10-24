import threading
import time

import proxy_recovery


def test_singleflight_probe_and_exit_refresh():
    calls = []

    def probe(proxy):
        calls.append(proxy)
        time.sleep(0.05)
        return True, "198.51.100.10"

    threads = [
        threading.Thread(target=proxy_recovery.recover_proxy, args=("http://node:1", probe))
        for _ in range(5)
    ]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()

    assert len(calls) == 1
    assert proxy_recovery.state_snapshot("http://node:1")["exit_ip"] == "198.51.100.10"


def test_failed_probe_keeps_cooldown(monkeypatch):
    monkeypatch.setattr(proxy_recovery, "FAILURE_COOLDOWN_SECONDS", 30.0)
    assert not proxy_recovery.recover_proxy("http://bad-node:1", lambda _: (False, ""))
    assert not proxy_recovery.recover_proxy("http://bad-node:1", lambda _: (True, "203.0.113.5"))
