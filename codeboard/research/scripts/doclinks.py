#!/usr/bin/env python3
"""Prototype of doc-history-links.md's two rules, rebuilt from the spec.

usage: doclinks.py REPO [--first-parent] [--simple-edit] [--json OUT]

--first-parent  treat each first-parent commit (a merged PR) as one unit
--simple-edit   edit rule: co >= 2 and Jaccard >= 0.3 only (no lift,
                commit floor, top 10 or confidence steps)
"""
import json, os, re, subprocess, sys
from collections import defaultdict

DOC_EXT = ('.md', '.markdown', '.rst', '.adoc', '.drawio', '.drawio.svg', '.mmd', '.puml')
IMG_EXT = ('.png', '.jpg', '.jpeg', '.gif', '.svg', '.ico', '.webp', '.bmp')
DATA_EXT = ('.jsonl', '.log', '.csv', '.tsv')
LOCKS = {'go.sum', 'package-lock.json', 'yarn.lock', 'pnpm-lock.yaml', 'Cargo.lock',
         'poetry.lock', 'Gemfile.lock', 'composer.lock', 'uv.lock', 'flake.lock',
         '.terraform.lock.hcl', 'Package.resolved', 'Pipfile.lock', 'bun.lockb'}
META = {'LICENSE', 'LICENSE.txt', 'LICENSE.md', 'NOTICE', 'CODEOWNERS', 'OWNERS',
        '.gitignore', '.dockerignore', '.gitattributes', '.helmignore', '.prettierignore',
        '.eslintignore', 'COPYING', 'AUTHORS', 'MAINTAINERS'}
CONVENTION = {'CHANGELOG.md', 'NEWS.md', 'CHANGES.md', 'HISTORY.md', 'RELEASE_NOTES.md',
              'CHANGELOG', 'NEWS'}
FIXTURE = re.compile(r'(^|/)(testdata|fixtures|__fixtures__|__snapshots__)(/|$)')


def is_doc(p):
    return p.lower().endswith(DOC_EXT)


def is_source_doc(p):
    return is_doc(p) and not FIXTURE.search(p) and os.path.basename(p) not in CONVENTION


def linkable(p):
    b = os.path.basename(p)
    lp = p.lower()
    if is_doc(p) or lp.endswith(IMG_EXT) or lp.endswith(DATA_EXT):
        return False
    if b in LOCKS or b in META or b.startswith('LICENSE') or '.github/ISSUE_TEMPLATE' in p:
        return False
    if FIXTURE.search(p):
        return False
    return True


def git(repo, *args):
    return subprocess.run(['git', '-C', repo, *args], capture_output=True, text=True,
                          check=True, errors='replace').stdout


def load(repo, limit=1000, first_parent=False):
    mode = ['--first-parent', '--diff-merges=first-parent'] if first_parent else ['--no-merges']
    out = git(repo, 'log', *mode, f'-n{limit}', '-M', '--name-status',
              '--format=%x01%H')
    commits = []  # newest first
    for block in out.split('\x01')[1:]:
        lines = block.strip('\n').split('\n')
        h, changes = lines[0], []
        for ln in lines[1:]:
            if not ln.strip():
                continue
            f = ln.split('\t')
            st = f[0][0]
            if st == 'R':
                changes.append(('R', f[1], f[2]))
            elif st == 'C':
                changes.append(('A', None, f[2]))
            else:
                changes.append((st, None, f[1]))
        commits.append((h, changes))
    commits.reverse()  # oldest first
    # follow renames: map every historical name to its final name
    alias = {}
    def final(p):
        seen = set()
        while p in alias and p not in seen:
            seen.add(p)
            p = alias[p]
        return p
    for _, ch in commits:
        for st, old, new in ch:
            if st == 'R':
                alias[old] = new
    head = set(git(repo, 'ls-files').split('\n'))
    norm = []
    for h, ch in commits:
        touched, added = set(), set()
        for st, old, new in ch:
            p = final(new)
            touched.add(p)
            if st == 'A':
                added.add(p)
        norm.append((h, touched, added))
    return norm, head


# STOP are words too common in file names to tie a file to a document by
# themselves (--stopwords).
STOP = set()
STOPWORDS = {'test', 'tests', 'spec', 'config', 'configs', 'user', 'users', 'main', 'index', 'util', 'utils',
             'helper', 'helpers', 'common', 'types', 'type', 'api', 'service', 'server', 'client', 'model',
             'models', 'handler', 'handlers', 'data', 'base', 'core', 'lib', 'app', 'src', 'internal',
             'default', 'options', 'setup', 'init', 'install', 'store', 'view', 'views', 'page', 'mod',
             'new', 'list', 'get', 'set', 'run', 'go', 'js', 'ts'}


def words(s):
    s = re.sub(r'([a-z0-9])([A-Z])', r'\1 \2', s)
    return [w.lower() for w in re.split(r'[^A-Za-z0-9]+', s) if len(w) > 1]


def stem(p):
    b = os.path.basename(p)
    for ext in sorted(DOC_EXT, key=len, reverse=True):
        if b.lower().endswith(ext):
            return b[:-len(ext)]
    s = b.split('.')[0] if not b.startswith('.') else b
    s = re.sub(r'^\d+_', '', s)  # 00025_code_layout -> code_layout
    return s


def score(text, textwords, p):
    b = os.path.basename(p)
    if b in text:
        return 3
    st = stem(p)
    if len(st) > 2 and re.search(r'(?<![A-Za-z0-9])' + re.escape(st) + r'(?![A-Za-z0-9])', text):
        return 2
    ws = words(st)
    if not ws or all(w in STOP for w in ws):
        return 0
    return sum(w in textwords for w in ws) / len(ws)


def named(text, p):
    return p in text or os.path.basename(p) in text


def run(repo, first_parent=False, simple_edit=False):
    commits, head = load(repo, first_parent=first_parent)
    texts = {}
    def text(d):
        if d not in texts:
            try:
                with open(os.path.join(repo, d), errors='replace') as fh:
                    texts[d] = fh.read()
            except OSError:
                texts[d] = ''
        return texts[d]

    docs = sorted(p for p in head if is_source_doc(p))
    docset = set(docs)
    links = {}  # (doc, file) -> (rule, conf)

    # --- created with the document
    for h, touched, added in commits:
        ndocs = [d for d in added if d in docset]
        if not ndocs:
            continue
        link_added = sorted(p for p in added if p in head and linkable(p))
        if len(touched) <= 50 and len(link_added) <= 12:
            for d in ndocs:
                for f in link_added:
                    links.setdefault((d, f), ('created', 80))
        else:
            cands = [d for d in touched if d in docset and '/' in d]
            for f in link_added:
                best, bs, tie = None, 0, False
                for d in cands:
                    t = text(d)
                    s = score(t, set(words(t)), f)
                    if s > bs:
                        best, bs, tie = d, s, False
                    elif s == bs and s > 0:
                        tie = True
                if best and bs >= 1 and not tie:
                    links.setdefault((best, f), ('bundled', 60))

    # --- edited with the document
    counted = [(h, t, a) for h, t, a in commits if len(t) <= 50]
    N = len(counted)
    n = defaultdict(int)
    for _, t, _ in counted:
        for p in t:
            n[p] += 1
    created_in = {}
    for h, t, a in commits:
        for p in a:
            created_in.setdefault(p, h)
    if len(commits) >= 100 or simple_edit:
        for d in docs:
            if '/' not in d:
                continue
            ddir = os.path.dirname(d) + '/'
            edits = [t for h, t, a in counted if d in t and created_in.get(d) != h]
            co = defaultdict(int)
            for t in edits:
                for p in t:
                    if p != d and p.startswith(ddir) and p in head and linkable(p):
                        co[p] += 1
            keep = []
            for f, c in co.items():
                if c < 2:
                    continue
                lift = c * N / (n[d] * n[f])
                jac = c / (n[d] + n[f] - c)
                if (jac >= 0.3) if simple_edit else (lift >= 3 and jac >= 0.1):
                    keep.append((jac, f))
            keep.sort(reverse=True)
            for jac, f in (keep if simple_edit else keep[:10]):
                conf = max(10, min(90, int(jac * 100) // 10 * 10))
                links.setdefault((d, f), ('edited', conf))

    res = []
    for (d, f), (rule, conf) in sorted(links.items()):
        res.append({'doc': d, 'file': f, 'rule': rule, 'conf': conf, 'named': named(text(d), f)})
    return {'repo': repo, 'commits': len(commits), 'docs': len(docs), 'links': res}


if __name__ == '__main__':
    import argparse
    ap = argparse.ArgumentParser()
    ap.add_argument('repo')
    ap.add_argument('--first-parent', action='store_true')
    ap.add_argument('--simple-edit', action='store_true')
    ap.add_argument('--stopwords', action='store_true')
    ap.add_argument('--json')
    a = ap.parse_args()
    if a.stopwords:
        STOP.update(STOPWORDS)
    r = run(a.repo, a.first_parent, a.simple_edit)
    if a.json:
        with open(a.json, 'w') as fh:
            json.dump(r, fh, indent=1)
    rules = defaultdict(lambda: [0, 0])
    for l in r['links']:
        rules[l['rule']][0] += 1
        rules[l['rule']][1] += l['named']
    linked = len({l['doc'] for l in r['links']})
    print(f"{os.path.basename(r['repo'])}: commits={r['commits']} docs={r['docs']} linked_docs={linked} links={len(r['links'])} "
          + ' '.join(f"{k}={v[0]}(named {v[1]})" for k, v in sorted(rules.items())))
