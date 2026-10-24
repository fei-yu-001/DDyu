#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""完整注册流程诊断：走到资料页 Turnstile 环节时 dump 深度 DOM 状态 + 截图。

用法: python diag2_profile_page.py
零修改主文件，monkey-patch reg.getTurnstileToken。
"""
import os
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.argv = ["register_cli.py", "--extra", "1"]

import grok_register_ttk as reg  # noqa: E402
import register_cli  # noqa: E402

SHOT_DIR = os.path.join(HERE, "data", "diag_shots")
os.makedirs(SHOT_DIR, exist_ok=True)
STAMP = time.strftime("%H%M%S")

JS_DEEP_DUMP = r"""
return (function(){
  const out = {webdriver: navigator.webdriver, cfIframes: [], allIframes: [],
               hasInput: false, inputTokenLen: 0, hasTurnstileApi: false,
               openShadowHosts: [], closedSuspects: []};
  const input = document.querySelector('input[name="cf-turnstile-response"]');
  out.hasInput = !!input;
  out.inputTokenLen = (input && input.value ? input.value.length : 0);
  out.hasTurnstileApi = !!(window.turnstile && typeof window.turnstile.getResponse === 'function');
  document.querySelectorAll('iframe').forEach(f => {
    const src = (f.src || '').slice(0, 80);
    out.allIframes.push(src);
    if (src.includes('challenges.cloudflare') || src.includes('turnstile')) out.cfIframes.push(src);
  });
  // 遍历 open shadow root 找 iframe / turnstile 痕迹
  function walk(root, depth) {
    if (depth > 8) return;
    root.querySelectorAll('*').forEach(el => {
      if (el.shadowRoot) {
        out.openShadowHosts.push(el.tagName + '[' + String(el.className).slice(0, 40) + ']');
        walk(el.shadowRoot, depth + 1);
        el.shadowRoot.querySelectorAll('iframe').forEach(f => {
          const src = (f.src || '').slice(0, 80);
          out.allIframes.push('shadow:' + src);
          if (src.includes('challenges.cloudflare') || src.includes('turnstile')) out.cfIframes.push('shadow:' + src);
        });
      }
    });
  }
  walk(document, 0);
  // closed shadow host 无法枚举，找疑似宿主（cf-turnstile 容器类）
  document.querySelectorAll('[class*="cf-turnstile"],.cf-turnstile,[data-sitekey]').forEach(el => {
    out.closedSuspects.push(el.tagName + '.' + String(el.className).slice(0, 60) +
      ' html_len=' + (el.innerHTML ? el.innerHTML.length : 0));
  });
  return out;
})();
"""


def deep_dump(tag):
    page = reg._get_page()
    if page is None:
        print("[Diag] page=None", flush=True)
        return
    try:
        info = page.run_js(JS_DEEP_DUMP)
        print(f"\n[Diag:{tag}] 深度dump:", flush=True)
        for k, v in info.items():
            print(f"  {k} = {v}", flush=True)
        dp_iframes = []
        try:
            for f in page.eles("tag:iframe"):
                dp_iframes.append(str(f.attr("src") or "")[:80])
        except Exception as e:
            dp_iframes = [f"DP搜索异常: {e}"]
        print(f"  DP视角iframes = {dp_iframes}", flush=True)
        shot = os.path.join(SHOT_DIR, f"profile_{tag}_{STAMP}.png")
        try:
            page.get_screenshot(path=SHOT_DIR, name=f"profile_{tag}_{STAMP}.png", full_page=True)
            print(f"  截图: {shot}", flush=True)
        except Exception as e:
            print(f"  截图失败: {e}", flush=True)
    except Exception as e:
        print(f"[Diag:{tag}] dump失败: {e}", flush=True)


_orig_get_token = reg.getTurnstileToken
_dumped = {"n": 0}


def patched_get_token(log_callback=None, cancel_callback=None):
    _dumped["n"] += 1
    deep_dump(f"enter{_dumped['n']}")
    result = _orig_get_token(log_callback=log_callback, cancel_callback=cancel_callback)
    deep_dump(f"exit{_dumped['n']}")
    return result


reg.getTurnstileToken = patched_get_token

if __name__ == "__main__":
    code = register_cli.main()
    sys.exit(code)
