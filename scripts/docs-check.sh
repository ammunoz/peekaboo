#!/usr/bin/env python3
"""Check relative Markdown links and same-page anchors under docs/."""
import os
import re
import sys
import urllib.parse

root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
docs = os.path.join(root, "docs")
link_re = re.compile(r'\[[^\]]*\]\(([^)]+)\)')
heading_re = re.compile(r'^(#{1,6})\s+(.*?)\s*#*\s*$')
code_fence_re = re.compile(r'^\s*```')


def slug(text: str) -> str:
    text = text.strip().lower()
    text = re.sub(r'[`*_~]', '', text)
    text = re.sub(r'[^\w\s-]', '', text)
    return re.sub(r'\s+', '-', text).strip('-')


def anchors(path: str) -> set:
    result = set()
    in_code = False
    for line in open(path, encoding="utf-8"):
        if code_fence_re.match(line):
            in_code = not in_code
            continue
        if in_code:
            continue
        m = heading_re.match(line)
        if m:
            base = slug(m.group(2))
            candidate = base
            n = 1
            while candidate in result:
                candidate = f"{base}-{n}"
                n += 1
            result.add(candidate)
    return result


cache = {}


def get_anchors(path: str) -> set:
    if path not in cache:
        cache[path] = anchors(path)
    return cache[path]


bad = []
for dirpath, _, files in os.walk(docs):
    for name in sorted(files):
        if not name.endswith(".md"):
            continue
        path = os.path.join(dirpath, name)
        text = open(path, encoding="utf-8").read()
        for m in link_re.finditer(text):
            target = m.group(1).strip()
            if target.startswith(("http://", "https://", "mailto:")):
                continue
            raw_target, _, anchor = target.partition("#")
            raw_target = urllib.parse.unquote(raw_target)
            resolved = os.path.normpath(os.path.join(dirpath, raw_target)) if raw_target else path
            rel = os.path.relpath(path, root)
            if not os.path.exists(resolved):
                bad.append(f"{rel}: broken link {target}")
                continue
            if anchor and resolved.endswith(".md") and anchor not in get_anchors(resolved):
                bad.append(f"{rel}: broken anchor {target}")

if bad:
    print("\n".join(bad))
    sys.exit(1)
print("docs-check: ok")
