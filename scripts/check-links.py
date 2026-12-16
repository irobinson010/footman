#!/usr/bin/env python3
"""Check the relative links and anchors in the repo's Markdown files.

    python3 scripts/check-links.py        # from the repo root

Every link that is not http(s), mailto or a bare anchor-free URL must point
at a file or folder that exists, and a #fragment must match a heading in the
target Markdown file (GitHub's anchor rules). External links are not fetched.
Exits 1 and lists each broken link if any.
"""
import os
import re
import subprocess
import sys

LINK = re.compile(r'(?<!\!)\[(?:[^\[\]]|\[[^\]]*\])*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)|^\s*\[[^\]]+\]:\s*(\S+)', re.M)
IMAGE = re.compile(r'!\[[^\]]*\]\(\s*([^)\s]+)')
FENCE = re.compile(r'^(```|~~~)')


def strip_code(text):
    """Blank out fenced code blocks and inline code, keeping line count."""
    out, fenced = [], False
    for line in text.split('\n'):
        if FENCE.match(line.lstrip()):
            fenced = not fenced
            out.append('')
            continue
        out.append('' if fenced else re.sub(r'`[^`]*`', '', line))
    return '\n'.join(out)


def slug(heading):
    """GitHub's anchor for a heading."""
    h = re.sub(r'<[^>]+>', '', heading).strip().lower()
    h = re.sub(r'\[([^\]]*)\]\([^)]*\)', r'\1', h)  # [text](link) -> text
    h = h.replace('`', '')
    h = re.sub(r'[^\w\- ]', '', h)
    return h.replace(' ', '-')


_anchors = {}


def anchors(path):
    if path not in _anchors:
        seen, out = {}, set()
        with open(path, encoding='utf-8') as f:
            for line in strip_code(f.read()).split('\n'):
                m = re.match(r'^#{1,6}\s+(.*?)\s*#*\s*$', line)
                if not m:
                    continue
                s = slug(m.group(1))
                n = seen.get(s, 0)
                seen[s] = n + 1
                out.add(s if n == 0 else f'{s}-{n}')
        _anchors[path] = out
    return _anchors[path]


def main():
    files = subprocess.run(['git', 'ls-files', '--cached', '--others', '--exclude-standard', '*.md'], capture_output=True, text=True, check=True).stdout.split()
    bad = []
    for md in files:
        with open(md, encoding='utf-8') as f:
            text = strip_code(f.read())
        targets = [m.group(1) or m.group(2) for m in LINK.finditer(text)] + IMAGE.findall(text)
        for t in targets:
            if re.match(r'^[a-z][a-z0-9+.-]*:', t, re.I):  # http:, mailto:, ...
                continue
            path, _, frag = t.partition('#')
            target = os.path.normpath(os.path.join(os.path.dirname(md), path)) if path else md
            if path and not os.path.exists(target):
                bad.append(f'{md}: {t}: no such file')
            elif frag and target.endswith('.md') and os.path.isfile(target) and frag.lower() not in anchors(target):
                bad.append(f'{md}: {t}: no heading for #{frag}')
    for b in bad:
        print(b)
    print(f'{len(files)} files checked, {len(bad)} broken links', file=sys.stderr)
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
