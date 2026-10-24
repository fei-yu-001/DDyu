#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""Turnstile 渲染诊断：对比 --disable-images 开/关时 widget 是否渲染。

用法: python diag_turnstile.py
输出: 每轮 dump webdriver 标志 / input / iframe 数(DP+JS双视角) / token 长度, 并截图。
"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import grok_register_ttk as reg  # noqa: E402
from DrissionPage import Chromium, ChromiumOptions  # noqa: E402

SIGNUP_URL = "https://accounts.x.ai/sign-up?redirect=grok-com"
SHOT_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "data", "diag_shots")
os.makedirs(SHOT_DIR, exist_ok=True)

JS_DUMP = """
return (function(){
  const input = document.querySelector('input[name="cf-turnstile-response"]');
  let token = '';
  if (input && input.value) token = input.value;
  else if (window.turnstile && typeof turnstile.getResponse === 'function') {
    try { token = String(turnstile.getResponse() || ''); } catch(e) {}
  }
  const iframes = Array.from(document.querySelectorAll('iframe'))
    .map(f => (f.src || '').slice(0, 60)).filter(s => s.includes('challenges.cloudflare') || s.includes('turnstile'));
  // widget 容器常见类名探测
  const containers = ['.cf-turnstile', '[class*="turnstile"]', '[class*="cf-"]']
    .map(sel => document.querySelectorAll(sel).length);
  return {
    webdriver: navigator.webdriver,
    hasInput: !!input,
    inputTokenLen: (input && input.value ? input.value.length : 0),
    getResponseLen: (window.turnstile && typeof turnstile.getResponse === 'function')
      ? (function(){ try { return String(turnstile.getResponse() || '').length; } catch(e){ return -1; } })()
      : -2,
    hasTurnstileApi: !!(window.turnstile && typeof window.turnstile.getResponse === 'function'),
    cfIframes_JS: iframes,
    allIframeCount: document.querySelectorAll('iframe').length,
    containers: containers,
    title: document.title
  };
})();
"""


def run_once(tag: str, disable_images: bool):
    reg.load_config()
    opts = reg.create_browser_options()
    if disable_images:
        pass  # 默认 flags 里已含 --disable-images
    else:
        # DrissionPage 没有移除单条 argument 的公开 API，重新构造一份不带该 flag 的配置
        opts = ChromiumOptions()
        opts.auto_port()
        opts.set_timeouts(base=1)
        for flag in reg.CHROMIUM_SLIM_FLAGS:
            if flag == "--disable-images":
                continue
            opts.set_argument(flag)
        if os.path.exists(reg.EXTENSION_PATH):
            opts.add_extension(reg.EXTENSION_PATH)
        proxy = reg.get_registration_proxy()
        if proxy:
            opts.set_argument(f"--proxy-server={proxy}")

    print(f"\n===== [{tag}] disable_images={disable_images} =====", flush=True)
    browser = Chromium(opts)
    try:
        tab = browser.latest_tab
        tab.get(SIGNUP_URL)
        time.sleep(8)
        # 关 cookie 弹窗（点"全部拒绝"）
        try:
            for txt in ("全部拒绝", "Reject all", "拒绝"):
                btn = tab.ele(f"text:{txt}", timeout=2)
                if btn:
                    btn.click()
                    print("  已关闭 cookie 弹窗:", txt, flush=True)
                    break
        except Exception:
            pass
        time.sleep(2)
        # 点"使用邮箱注册"进入表单页
        try:
            email_btn = tab.ele("text:使用邮箱注册", timeout=5) or tab.ele("text:Sign up with email", timeout=3)
            if email_btn:
                email_btn.click()
                print("  已点击「使用邮箱注册」", flush=True)
        except Exception as e:
            print("  点击邮箱注册失败:", e, flush=True)
        time.sleep(12)
        info = tab.run_js(JS_DUMP)
        print("页面:", info.get("title"), flush=True)
        for k, v in info.items():
            if k != "title":
                print(f"  {k} = {v}", flush=True)
        # DP 视角的 iframe 搜索（穿透 shadow DOM 能力）
        dp_iframe = 0
        try:
            for f in tab.eles("tag:iframe"):
                src = str(f.attr("src") or "")
                if "challenges.cloudflare" in src or "turnstile" in src:
                    dp_iframe += 1
        except Exception as e:
            print("  DP iframe 搜索异常:", e, flush=True)
        print(f"  cfIframes_DP = {dp_iframe}", flush=True)
        shot = os.path.join(SHOT_DIR, f"{tag}.png")
        try:
            tab.get_screenshot(path=SHOT_DIR, name=f"{tag}.png", full_page=True)
            print(f"  截图: {shot}", flush=True)
        except Exception as e:
            print("  截图失败:", e, flush=True)
        # 再等 15 秒看 token 是否最终出现（无感模式应该出了）
        time.sleep(15)
        info2 = tab.run_js(JS_DUMP)
        print(f"  [15s后] inputTokenLen={info2.get('inputTokenLen')} "
              f"getResponseLen={info2.get('getResponseLen')} "
              f"cfIframes_JS={len(info2.get('cfIframes_JS', []))}", flush=True)
    finally:
        try:
            browser.quit()
        except Exception:
            pass


if __name__ == "__main__":
    run_once("with_disable_images", True)
    run_once("no_disable_images", False)
    print("\n===== 诊断完成 =====")
