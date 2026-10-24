"""Transport-error recovery for a fixed proxy/Sticky session.

Only connectivity is re-tested here.  The configured proxy URL and Sticky
identity are never rewritten, and concurrent failures for one proxy share a
single probe (single-flight).
"""
from __future__ import annotations

import re
import threading
import time
from dataclasses import dataclass
from typing import Callable, Optional


MAX_WAIT_SECONDS = 5.0
FAILURE_COOLDOWN_SECONDS = 30.0
PROBE_TIMEOUT_SECONDS = 5.0


@dataclass
class _ProxyState:
    condition: threading.Condition
    probing: bool = False
    healthy: bool = True
    cooldown_until: float = 0.0
    exit_ip: str = ""


_lock = threading.Lock()
_states: dict[str, _ProxyState] = {}


def _state(proxy: str) -> _ProxyState:
    with _lock:
        item = _states.get(proxy)
        if item is None:
            item = _ProxyState(condition=threading.Condition(_lock))
            _states[proxy] = item
        return item


def is_transport_error(exc: BaseException) -> bool:
    text = f"{type(exc).__name__}: {exc}".lower()
    markers = (
        "eof", "connection reset", "connection aborted", "remote disconnected",
        "remote end closed", "broken pipe", "timed out", "timeout",
        "temporarily unavailable", "connection refused", "could not connect",
    )
    return any(marker in text for marker in markers)


def _default_probe(proxy: str) -> tuple[bool, str]:
    # Imported lazily to keep this module usable by lightweight tests.
    from curl_cffi import requests as curl_requests

    response = curl_requests.get(
        "https://www.cloudflare.com/cdn-cgi/trace",
        proxies={"http": proxy, "https": proxy},
        timeout=PROBE_TIMEOUT_SECONDS,
        impersonate="chrome",
    )
    if response.status_code < 200 or response.status_code >= 400:
        return False, "HTTP " + str(response.status_code)
    body = str(getattr(response, "text", "") or "")
    match = re.search(r"(?:^|\n)ip=([^\n]+)", body)
    return True, (match.group(1).strip() if match else "")


def recover_proxy(proxy: str, probe: Optional[Callable[[str], tuple[bool, str]]] = None) -> bool:
    """Probe one proxy with single-flight semantics and a five-second waiter cap."""
    proxy = str(proxy or "").strip()
    if not proxy:
        return True
    state = _state(proxy)
    deadline = time.monotonic() + MAX_WAIT_SECONDS
    with state.condition:
        if state.probing:
            while state.probing:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    return False
                state.condition.wait(timeout=remaining)
            return state.healthy and time.monotonic() >= state.cooldown_until
        if state.healthy and time.monotonic() < state.cooldown_until:
            return False
        state.probing = True

    try:
        ok, exit_ip = (probe or _default_probe)(proxy)
    except Exception:
        ok, exit_ip = False, ""
    with state.condition:
        state.probing = False
        state.healthy = bool(ok)
        state.exit_ip = str(exit_ip or "") if ok else state.exit_ip
        state.cooldown_until = 0.0 if ok else time.monotonic() + FAILURE_COOLDOWN_SECONDS
        state.condition.notify_all()
    return bool(ok)


def state_snapshot(proxy: str) -> dict[str, object]:
    """Return non-secret runtime metadata for diagnostics/UI."""
    item = _state(proxy)
    with item.condition:
        return {
            "healthy": item.healthy,
            "probing": item.probing,
            "cooldown_until": item.cooldown_until,
            "exit_ip": item.exit_ip,
        }
