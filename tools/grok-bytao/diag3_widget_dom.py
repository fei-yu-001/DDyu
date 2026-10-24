#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""诊断3：资料页 Turnstile widget 的父链/shadow root 结构与复选框定位。

在 getTurnstileToken 进入时 dump：
  - input[name=cf-turnstile-response] 向上 5 层父链（含每层 shadowRoot 有无）
  - 每层 shadow root 的 DP 视角子元素
  - input 与各层宿主的视口坐标（定位复选框用）
用法: python diag3_widget_dom.py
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

JS_PARENT_CHAIN = r"""
return (function(){
  const input = document.querySelector('input[name="cf-turnstile-response"]');
  if (!input) return {found: false};
  const chain = [];
  let el = input;
  for (let i = 0; i < 6 && el; i++) {
    chain.push({
      depth: i,
      tag: el.tagName,
      cls: String(el.className || '').slice(0, 70),
      id: el.id || '',
      hasShadow: !!el.shadowRoot,
      rect: (function(){ const r = el.getBoundingClientRect();
        return {x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height)}; })(),
      childIframe: el.querySelectorAll ? el.querySelectorAll('iframe').length : 0,
      htmlLen: el.innerHTML ? el.innerHTML.length : 0,
      outerStart: el.outerHTML ? el.outerHTML.slice(0, 150) : ''
    });
    el = el.parentElement;
  }
  return {found: true, chain: chain};
})();
"""


def dump_chain(tag):
    page = reg._get_page()
    if page is None:
        print("[Diag] page=None", flush=True)
        return
    try:
        info = page.run_js(JS_PARENT_CHAIN)
        print(f"\n[Diag3:{tag}]", flush=True)
        if not info.get("found"):
            print("  input 不存在", flush=True)
            return
        for c in info["chain"]:
            print(f"  [{c['depth']}] <{c['tag']}> cls={c['cls']!r} id={c['id']!r} "
                  f"shadow={c['hasShadow']} iframes={c['childIframe']} "
                  f"rect={c['rect']} htmlLen={c['htmlLen']}", flush=True)
            if c["depth"] <= 1:
                print(f"      outer: {c['outerStart'][:130]}", flush=True)
        # DP 视角：input 的 ele 与其 parent 的 shadow_root
        try:
            inp = page.ele("@name=cf-turnstile-response")
            print(f"  DP input: {inp}", flush=True)
            p = inp.parent()
            print(f"  DP parent: tag={p.tag} cls={p.attr('class')}", flush=True)
            try:
                sr = p.shadow_root
                print(f"  DP parent.shadow_root = {sr}", flush=True)
                if sr:
                    for el in sr.eles("tag:*"):
                        try:
                            print(f"    srchild: <{el.tag}> cls={el.attr('class')} "
                                  f"src={str(el.attr('src') or '')[:60]}", flush=True)
                        except Exception:
                            pass
            except Exception as e:
                print(f"  DP parent.shadow_root 访问失败: {e}", flush=True)
        except Exception as e:
            print(f"  DP 元素操作失败: {e}", flush=True)
        shot = os.path.join(SHOT_DIR, f"diag3_{tag}_{STAMP}.png")
        try:
            page.get_screenshot(path=SHOT_DIR, name=f"diag3_{tag}_{STAMP}.png", full_page=False)
            print(f"  截图: {shot}", flush=True)
        except Exception as e:
            print(f"  截图失败: {e}", flush=True)
    except Exception as e:
        print(f"[Diag3:{tag}] 失败: {e}", flush=True)


_orig = reg.getTurnstileToken
_n = {"v": 0}


def patched(log_callback=None, cancel_callback=None):
    _n["v"] += 1
    dump_chain(f"enter{_n['v']}")
    r = _orig(log_callback=log_callback, cancel_callback=cancel_callback)
    dump_chain(f"exit{_n['v']}")
    return r


reg.getTurnstileToken = patched

if __name__ == "__main__":
    sys.exit(register_cli.main())
