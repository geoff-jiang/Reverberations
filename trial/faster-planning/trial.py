#!/usr/bin/env python3
"""Measures the planning trial. Run it from the repository root; see README.md in this directory.

  trial.py time  <repo> <mode>      plan one never-seen edit: seconds, peak memory, tests picked
  trial.py saved <repo> <mode>      the 30 saved breakages of eval/results, against their recorded failing tests
  trial.py new   <repo> [first] [n] the new breakages of this directory: runs the real tests, compares full and rtas
  trial.py start <repo>             new breakages: what taking all tests behind a start-up reason would cost

<repo> is chi, restic or cli; <mode> is a PROTO value, "full" or "rtas". WORKERS plans run at once (default 2).
Clones and builds go to eval-work/trial, which Git ignores.
"""
import json, os, resource, shutil, statistics as st, subprocess as sp, sys, time
from concurrent.futures import ThreadPoolExecutor
from queue import Queue

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
WORK = os.path.join(ROOT, 'eval-work', 'trial')
TOOL = os.path.join(WORK, 'reverberations')
WORKERS = int(os.environ.get('WORKERS', '2'))
URL = {'chi': 'https://github.com/go-chi/chi.git', 'restic': 'https://github.com/restic/restic.git', 'cli': 'https://github.com/cli/cli.git'}
# One edit per project for "time": a file and the function that gets a new first statement.
EDIT = {'chi': ('mux.go', 'func (mx *Mux) routeHTTP('), 'restic': ('internal/restic/id.go', 'func (id *ID) Str('), 'cli': ('internal/ghrepo/repo.go', 'func FullName(')}


def git(d, *a):
    sp.run(['git', '-C', d, *a], check=True, stdout=sp.DEVNULL)


def saved(repo):
    return json.load(open(f'{ROOT}/eval/results/{repo}-seed1.json'))


def copies(repo, n):
    """n clean checkouts of the project at the commit of the saved results."""
    os.makedirs(WORK, exist_ok=True)
    sp.run(['go', 'build', '-o', TOOL, './cmd/reverberations'], cwd=ROOT, check=True)
    first = f'{WORK}/{repo}-0'
    if not os.path.isdir(first):
        sp.run(['git', 'clone', '-q', URL[repo], first], check=True)
        git(first, 'checkout', '-q', saved(repo)['commit'])
    q = Queue()
    for i in range(n):
        d = f'{WORK}/{repo}-{i}'
        if not os.path.isdir(d):
            shutil.copytree(first, d, symlinks=True)
        git(d, 'checkout', '-q', '.')
        q.put(d)
    sp.run(['go', 'mod', 'download'], cwd=first, check=True)
    return q


def plan(d, mode, **env):
    # Saved plans must be off: they do not know which PROTO made them.
    o = sp.run([TOOL, 'plan', '--json'], cwd=d, env={**os.environ, 'REVERBERATIONS_CACHE': 'off', 'PROTO': mode, **env}, capture_output=True, text=True)
    if not o.stdout:
        raise RuntimeError(o.stderr[-500:])
    return json.loads(o.stdout), o.stderr


def picked(j):
    return {(os.path.dirname(t['file']) or '.') + '::' + t['name'] for t in j['targeted']['tests']}


def broader(j, reason=''):
    return {p['argv'][-1].removeprefix('./') for p in j['broader']['packages'] if reason in (p.get('reason') or '')}


def each(repo, jobs, work):
    """Runs work(checkout, job) for every job, WORKERS at a time, and leaves the checkouts clean."""
    q = copies(repo, WORKERS)

    def one(job):
        d = q.get()
        try:
            return work(d, job)
        finally:
            git(d, 'checkout', '-q', '.')
            q.put(d)
    with ThreadPoolExecutor(WORKERS) as ex:
        return list(ex.map(one, jobs))


def cmd_time(repo, mode):
    d = copies(repo, 1).get()
    name, head = EDIT[repo]
    s = open(f'{d}/{name}').read()
    at = s.index('{\n', s.index(head)) + 2
    open(f'{d}/{name}', 'w').write(s[:at] + f'\tif {time.time_ns()} == 0 {{\n\t\tpanic("never")\n\t}}\n' + s[at:])
    try:
        t = time.time()
        j, err = plan(d, mode, LAP='1')
        t = time.time() - t
    finally:
        git(d, 'checkout', '-q', '.')
    # The peak of the largest child so far; "go build" above is smaller than any plan here except perhaps chi's.
    mb = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss // 1024
    print(f"{repo} {mode}: {t:.1f} s, peak {mb} MB, {len(j['targeted']['tests'])} tests\n{err}")


def cmd_saved(repo, mode):
    r = saved(repo)
    uni = {t['dir'] + '::' + t['name'] for t in r['baseline']['universe']}

    def work(d, b):
        p = f"{d}/{b['file']}"
        s = open(p, 'rb').read()
        open(p, 'wb').write(s[:b['start']] + b['new'].encode() + s[b['end']:])
        return picked(plan(d, mode)[0]) & uni
    rows = each(repo, r['breakages'], work)
    fail = miss = 0
    for b, sel in zip(r['breakages'], rows):
        # TestDownloadTimeout fails at random, also without a breakage.
        bad = [x for x in b['failing_tests'] if not x.endswith('::TestDownloadTimeout')]
        gone = [x for x in bad if x not in sel]
        fail, miss = fail + len(bad), miss + len(gone)
        if gone:
            print(f"  breakage {b['id']} ({b['category']}): missed {gone}")
    print(f'{repo} {mode}: missed {miss} of {fail}; median share {st.median(100 * len(s) / len(uni) for s in rows):.1f}%')


def diffs(repo):
    d = f'{HERE}/breakages/{repo}'
    return [f'{d}/{f}' for f in sorted(os.listdir(d))]


def cmd_new(repo, first='1', n='1000'):
    d = copies(repo, 1).get()
    mod = open(f'{d}/go.mod').read().split()[1]
    where = lambda p: p[len(mod):].lstrip('/') or '.'

    def suite():
        """Results by test, packages that failed, and packages where a crash may hide which tests fail."""
        o = sp.run(['go', 'test', '-json', '-vet=off', '-p', '4', '-timeout', '4m', './...'], cwd=d, capture_output=True, text=True, errors='replace')
        res, failed, crashed = {}, set(), set()
        for line in o.stdout.splitlines():
            try:
                e = json.loads(line)
            except ValueError:
                continue
            p, t, a = e.get('Package'), e.get('Test'), e.get('Action')
            if not p:
                continue
            if a in ('pass', 'fail', 'skip'):
                if t and '/' not in t:
                    res[where(p) + '::' + t] = a
                elif not t and a == 'fail':
                    failed.add(where(p))
            if a == 'output' and ('panic: ' in e['Output'] or 'test timed out' in e['Output']):
                crashed.add(where(p))
        return res, failed, crashed

    def alone(p, names):
        """The tests that fail when each one runs in its own process."""
        b = f'{d}/.one.test'
        sp.run(['go', 'test', '-c', '-vet=off', '-o', b, './' + p], cwd=d, capture_output=True)
        if not os.path.exists(b):
            return set()
        bad = set()
        for t in names:
            try:
                ok = sp.run([b, '-test.run', f'^{t}$', '-test.timeout', '60s'], cwd=f'{d}/{p}', capture_output=True, timeout=90).returncode == 0
            except sp.TimeoutExpired:
                ok = False
            if not ok:
                bad.add(p + '::' + t)
        os.remove(b)
        return bad
    uni = {k for k, v in suite()[0].items() if v == 'pass'}
    print(f'{repo}: {len(uni)} passing tests', flush=True)
    for f in diffs(repo)[int(first) - 1:][:int(n)]:
        git(d, 'apply', f)
        try:
            res, failed, crashed = suite()
            bad = {k for k, v in res.items() if v == 'fail'}
            for p in failed:
                names = [k.split('::')[1] for k in uni if k.split('::')[0] == p]
                if p in crashed or any(f'{p}::{x}' not in res for x in names):
                    bad = {k for k in bad if k.split('::')[0] != p} | alone(p, names)
            bad &= uni
            line = f'  {os.path.basename(f)[:2]} fails {len(bad):3}'
            for mode in ('full', 'rtas'):
                j, _ = plan(d, mode)
                sel = picked(j) & uni
                gone = bad - sel
                line += f' | {mode} picks {len(sel):4} misses {len(gone)}'
                if gone:
                    line += f" ({sum(x.split('::')[0] in broader(j) for x in gone)} of them in the broader tier)"
            print(line, flush=True)
        finally:
            git(d, 'checkout', '-q', '.')


def cmd_start(repo):
    uni = {t['dir'] + '::' + t['name'] for t in saved(repo)['baseline']['universe']}

    def work(d, f):
        git(d, 'apply', f)
        j, _ = plan(d, 'rtas')
        sel, ps = picked(j) & uni, broader(j, 'initializer that reach')
        return os.path.basename(f)[:2], len(sel), len(sel | {t for t in uni if t.split('::')[0] in ps})
    rows = each(repo, diffs(repo), work)
    more = [r for r in rows if r[2] > r[1]]
    print(f'{repo}: {sum(r[1] for r in rows)} tests picked, {sum(r[2] for r in rows)} with the start-up packages; grows in {len(more)} of {len(rows)}: {more}')


if __name__ == '__main__':
    cmds = {'time': cmd_time, 'saved': cmd_saved, 'new': cmd_new, 'start': cmd_start}
    if len(sys.argv) < 3 or sys.argv[1] not in cmds or sys.argv[2] not in URL:
        sys.exit(__doc__)
    cmds[sys.argv[1]](*sys.argv[2:])
