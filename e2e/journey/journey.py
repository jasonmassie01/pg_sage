"""The first hour with pg_sage, as a person lives it. Python 3.12+, Playwright, Docker.

  python -B journey.py                 every part twice; writes results.json and BASELINE.md
  python -B journey.py --runs 1 --quick   one pass, without the 11-minute analysis cycle
  python -B journey.py door build      only these parts; prints the table, writes no files
  python -B journey.py --clean         remove what an interrupted run left behind
  python -B journey.py door --update   run it again and replace it in both files
  python -B journey.py --report        write BASELINE.md again from results.json

Each part gets its own fresh install and shares nothing with the others, so any part can run
alone. Exit code: 0 when every check is PASS in every run, else 1. kit.py lists the settings.
"""
import argparse
import hashlib
import json
import platform
import socket
import subprocess
import sys
import time
import traceback

import parts_change
import parts_first
import parts_start
import parts_trouble
import report
from checks import NOT_RUN, PASS, Notebook
from kit import BIN, HERE, HOME, TRY_ENV, PlaywrightError, Stuck, clean_up, psql

ONE_AT_A_TIME = 49177  # a port of our own, held while a journey runs
# name: (function, checks, the real interval it must sit through)
PARTS = {
    'door': (parts_first.door, 'J-01 J-02 J-03 J-04 J-05', ''),
    'ask': (parts_first.ask, 'J-06 J-07', 'one analysis cycle, 600 s (60 s with --quick)'),
    'privilege': (parts_change.privilege, 'J-08', '45 s for the pages to offer more'),
    'change': (parts_change.change, 'J-09 J-12 J-13 J-14',
               '60 s for a button, 60 s for First look to notice'),
    'build': (parts_change.build, 'J-10 J-11',
              '60 s for a button, 40 s open transaction'),
    'idle': (parts_trouble.idle, 'J-15 J-16', '60 s lock check, then the investigation'),
    'migration': (parts_trouble.migration, 'J-17', '60 s lock check, then the investigation'),
    'stop': (parts_trouble.stop, 'J-18', '30 s until the page gives up'),
    'outage': (parts_trouble.outage, 'J-19 J-20', '60 s without the database'),
    'restart': (parts_start.restart, 'J-21', ''),
    'alerting': (parts_start.alerting, 'J-22', ''),
}


def run_part(name, run, quick):
    work, ids, _ = PARTS[name]
    note, start, broke = Notebook(), time.time(), ''
    print(f'{name}, run {run}', flush=True)
    try:
        work(note, quick)
    except (Stuck, PlaywrightError, subprocess.SubprocessError, OSError) as e:
        broke = f'{type(e).__name__}: {str(e)[:300]}'
        print(traceback.format_exc()[-1200:], file=sys.stderr)
    for id_ in ids.split():
        if id_ not in note.results:
            note.record(id_, NOT_RUN, broke or 'an earlier step did not finish')
    return {'part': name, 'run': run, 'seconds': round(time.time() - start),
            'broke': broke, 'checks': note.results}


def build_under_test():
    """What was tested and where; role memberships are shared by the whole server."""
    version = subprocess.run([str(BIN), '--version'], capture_output=True, text=True, timeout=30)
    member = psql('postgres', "select string_agg(roleid::regrole::text, ', ') from "
                  "pg_auth_members where member = 'sage_agent'::regrole")
    return {'system': platform.platform(), 'postgres': psql('postgres', 'show server_version'),
            'role': f'sage_agent is a member of {member}',
            'binary': BIN.name, 'sha256': hashlib.sha256(BIN.read_bytes()).hexdigest(),
            'version': (version.stdout or version.stderr).strip().splitlines()[:3]}


def main():
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('parts', nargs='*', help=', '.join(PARTS))
    ap.add_argument('--runs', type=int, default=2)
    ap.add_argument('--quick', action='store_true')
    ap.add_argument('--clean', action='store_true')
    ap.add_argument('--report', action='store_true')
    ap.add_argument('--update', action='store_true')
    a = ap.parse_args()
    import os
    for key in ('JOURNEY_BIN', 'JOURNEY_CONTAINER', 'JOURNEY_HOME', 'JOURNEY_PG_PORT',
                'JOURNEY_LOGIN'):
        if not os.environ.get(key):
            ap.error(f'Missing {key}. Use run.sh')
    if a.runs < 1:
        ap.error('At least one complete run is required')
    if unknown := set(a.parts) - set(PARTS):
        ap.error(f'unknown part: {", ".join(sorted(unknown))}')
    if TRY_ENV and (a.update or not a.parts):
        ap.error('a baseline runs with default settings: unset JOURNEY_ENV or name parts')
    if a.report:
        write_baseline(json.loads((HOME / 'results.json').read_text(encoding='utf8')))
        return 0
    try:
        only_one = socket.create_server(('127.0.0.1', ONE_AT_A_TIME))
    except OSError:
        ap.error('another journey is running; cleaning up now would break it')
    with only_one:
        if a.clean:
            print('removed:', clean_up() or 'nothing')
            return 0
        return run_all(a)


def merged(new, parts):
    """The stored result with these parts replaced; both must test the same binary."""
    old = json.loads((HOME / 'results.json').read_text(encoding='utf8'))
    if old['build']['sha256'] != new['build']['sha256']:
        raise SystemExit('results.json is about another binary: run every part')
    runs = [r for r in old['runs'] if r['part'] not in parts] + new['runs']
    names = list(PARTS)
    old['notes'] = {p: n for p, n in old.get('notes', {}).items() if p not in parts}
    old['runs'] = sorted(runs, key=lambda r: (names.index(r['part']), r['run']))
    return old | {'finished': new['finished']}


def write_baseline(result):
    rows = report.merge(result['runs'])
    (HOME / 'BASELINE.md').write_text(report.markdown(result, rows, PARTS), encoding='utf8',
                                      newline='\n')


def run_all(a):
    HOME.mkdir(parents=True, exist_ok=True)
    result = {'started': time.strftime('%Y-%m-%d %H:%M %z'), 'quick': a.quick,
              'build': build_under_test(), 'runs': []}
    try:
        for name in a.parts or PARTS:
            for run in range(1, a.runs + 1):
                result['runs'].append(run_part(name, run, a.quick))
    finally:
        clean_up()
    result['finished'] = time.strftime('%Y-%m-%d %H:%M %z')
    rows = report.merge(result['runs'])
    print(report.table(rows))
    if not a.parts:
        required = json.loads((HERE / 'required.json').read_text())
        for run in range(1, a.runs + 1):
            observed = {id_: item for part in result['runs'] if part['run'] == run
                        for id_, item in part['checks'].items()}
            missing = set(required) - set(observed)
            if missing:
                raise Stuck(f'Missing required checks: {sorted(missing)}')
            for key, item in observed.items():
                if key in ('J-09', 'J-10', 'J-11', 'J-14') and item['bypass']:
                    raise Stuck(f'{key} needs a working button, saw {item["bypass"]}')
    if a.update:
        result = merged(result, a.parts)
    if a.parts and not a.update:
        print(report.evidence(rows))
    else:
        (HOME / 'results.json').write_text(json.dumps(result, indent=1), encoding='utf8')
        write_baseline(result)
    return 0 if all(r['status'] == PASS for r in rows) else 1


if __name__ == '__main__':
    sys.exit(main())
