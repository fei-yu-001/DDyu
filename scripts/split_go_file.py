"""按顶层声明切分单个 Go 文件到同包多个文件（纯移动，不改逻辑）。

用法:
  python scripts/split_go_file.py <file.go> --list
  python scripts/split_go_file.py <file.go> --group groups.json [--write]

groups.json 形如:
  {"service_quota.go": ["RefreshQuota", "refreshQuota"], "service.go": []}

同名声明按出现顺序整体移动；未列出的声明留在原文件。
原文件保留 package/import 头，新文件复用同一份头，由 goimports 裁剪。
"""
import argparse
import json
import re
import sys

DECL = re.compile(r'^(func|type|const|var)\b')
NAME = re.compile(r'^(?:func\s+(?:\([^)]*\)\s*)?|type\s+|const\s+|var\s+)([A-Za-z_]\w*)')


def strip_strings(s: str) -> str:
    out, quote, esc = [], None, False
    for ch in s:
        if quote:
            if esc:
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == quote:
                quote = None
            out.append(' ')
        else:
            if ch in '"`\'':
                quote = ch
                out.append(' ')
            else:
                out.append(ch)
    return ''.join(out)


def parse_units(lines):
    """返回 (import 结束行下标, [(start, end, name)])，end 为开区间。"""
    imp_end = -1
    for i, line in enumerate(lines):
        if line.startswith('import ('):
            for j in range(i, len(lines)):
                if lines[j].strip() == ')':
                    imp_end = j
                    break
            break
        if line.startswith('import ') and '"' in line:
            imp_end = i
            break
    if imp_end < 0:
        raise SystemExit('未找到 import 块')

    starts = [i for i in range(imp_end + 1, len(lines)) if DECL.match(lines[i])]
    units = []
    for idx, s in enumerate(starts):
        limit = starts[idx + 1] if idx + 1 < len(starts) else len(lines)
        depth = 0
        paren = 0
        end = s
        for j in range(s, limit):
            clean = strip_strings(lines[j])
            depth += clean.count('{') - clean.count('}')
            paren += clean.count('(') - clean.count(')')
            end = j + 1
            if depth <= 0 and paren <= 0 and not clean.rstrip().endswith(','):
                break
        m = NAME.match(lines[s])
        units.append((s, end, m.group(1) if m else '?'))
    return imp_end, units


def spans(lines, imp_end, units):
    """扩展起点，连同前导注释与空行一起移动。"""
    out = []
    prev = imp_end + 1
    for s, e, name in units:
        out.append((prev, e, name, '\n'.join(lines[prev:e])))
        prev = e
    if prev < len(lines):
        out.append((prev, len(lines), None, '\n'.join(lines[prev:])))
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('source')
    ap.add_argument('--list', action='store_true')
    ap.add_argument('--group')
    ap.add_argument('--write', action='store_true')
    args = ap.parse_args()

    lines = open(args.source, encoding='utf-8').read().split('\n')
    imp_end, units = parse_units(lines)
    span_list = spans(lines, imp_end, units)
    top_names = {name for _, _, name, _ in span_list if name}
    if args.list:
        print(f'import 结束行={imp_end + 1}  声明={len(units)}  文件行数={len(lines)}')
        for s, e, name, _ in span_list:
            flag = '  <<< 未识别声明' if name == '?' else ''
            print(f'  {s + 1:5d}-{e:5d} ({e - s:4d} 行)  {name}{flag}')
        return

    if not args.group:
        raise SystemExit('需要 --group 或 --list')

    groups = json.load(open(args.group, encoding='utf-8'))
    owner = {}
    for target, names in groups.items():
        for n in names:
            if n in owner:
                raise SystemExit(f'声明 {n} 同时出现在 {owner[n]} 与 {target}')
            owner[n] = target

    seen = {n for _, _, n, _ in span_list if n}
    unknown = [n for n in owner if n not in seen]
    if unknown:
        raise SystemExit(f'这些声明在源文件中找不到: {unknown}')
    # 只允许移动「顶层声明本身」；块内的具名常量/字段不能单独抽走
    inner = [n for n in owner if n not in top_names]
    if inner:
        raise SystemExit(f'这些名字位于 const/var/type 块内部，不能单独移动: {inner}')

    buckets = {}
    for s, e, name, body in span_list:
        target = owner.get(name, '@leave')
        buckets.setdefault(target, []).append((s, e, body))

    header = '\n'.join(lines[:imp_end + 1])
    base = args.source.rsplit('/', 1)[0]

    print('分组预览（内容行，不含 import 头）:')
    for target, items in sorted(buckets.items(), key=lambda kv: -sum(e - s for s, e, _ in kv[1])):
        total = sum(e - s for s, e, _ in items)
        label = args.source if target == '@leave' else f'{base}/{target}'
        print(f'  {total:5d} 行 {len(items):3d} 个 -> {label}')

    if not args.write:
        return

    keep = [b for _, _, b in sorted(buckets.pop('@leave', []))]
    open(args.source, 'w', encoding='utf-8', newline='\n').write(
        header + '\n\n' + '\n'.join(keep).strip('\n') + '\n')

    for target, items in buckets.items():
        if not target.endswith('.go'):
            raise SystemExit(f'目标文件名必须以 .go 结尾: {target}')
        body = '\n'.join(b for _, _, b in sorted(items))
        open(f'{base}/{target}', 'w', encoding='utf-8', newline='\n').write(
            header + '\n\n' + body.strip('\n') + '\n')
        print(f'wrote {base}/{target}')


if __name__ == '__main__':
    main()
