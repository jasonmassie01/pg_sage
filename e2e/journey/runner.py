"""Own one local PostgreSQL process and all browser state for a first-hour run."""
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]


def require_checks():
    path = 'e2e/journey/required.json'
    wanted = json.loads((ROOT / path).read_text())
    if sorted(wanted) != [f'J-{i:02}' for i in range(1, 23)]:
        raise SystemExit('All 22 first-hour checks must be required exactly once')
    if base := os.environ.get('JOURNEY_BASE'):
        old = subprocess.run(['git', 'show', f'{base}:{path}'], cwd=ROOT,
                             capture_output=True, text=True, check=False)
        if old.returncode == 0 and not set(json.loads(old.stdout)).issubset(wanted):
            raise SystemExit('required.json may only grow')


def start_postgres(env):
    name = env['JOURNEY_CONTAINER']
    run = ['docker', 'run', '-d', '--rm', '--name', name, '--label', f'pg-sage.journey={name}',
           '-e', 'POSTGRES_PASSWORD', '-e', 'JOURNEY_LOGIN', '-p', '127.0.0.1::5432',
           'postgres:17', '-c', 'shared_preload_libraries=pg_stat_statements']
    return subprocess.check_output(run, env=env, text=True).strip()


def prepare(env, cid):
    port = subprocess.check_output(['docker', 'port', cid, '5432/tcp'], text=True)
    if not port.startswith('127.0.0.1:'):
        raise SystemExit('Postgres needs a local-only port')
    env.setdefault('JOURNEY_PG_PORT', port.strip().split(':')[-1])
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        args = ['docker', 'exec', cid, 'pg_isready', '-h', '127.0.0.1', '-U', 'postgres']
        if subprocess.run(args, stdout=subprocess.DEVNULL, check=False).returncode == 0:
            break
        time.sleep(0.5)
    else:
        raise SystemExit('PostgreSQL did not start within 60 seconds')
    subprocess.run(['docker', 'exec', cid, 'createdb', '-U', 'postgres', 'shop_template'],
                   check=True)
    seed = "\\getenv monitor_password JOURNEY_LOGIN\n" + (HERE / 'seed.sql').read_text()
    subprocess.run(['docker', 'exec', '-i', cid, 'psql', '-Xq', '-v', 'ON_ERROR_STOP=1',
                    '-U', 'postgres', '-d', 'shop_template'], input=seed, text=True, check=True)


def wires(env):
    password = env['POSTGRES_PASSWORD']
    port = env['JOURNEY_PG_PORT']
    dsn = f'postgres://postgres:{password}@127.0.0.1:{port}/postgres?sslmode=disable'
    args = ['go', 'test', '-cover', '-count=1', '-v', '-tags=wired', '-timeout=10m', './wired']
    result = subprocess.run(args, cwd=ROOT / 'sidecar', env=dict(env, SAGE_TEST_DATABASE_URL=dsn),
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    log = result.stdout.replace(password, '[redacted]').replace(env['JOURNEY_LOGIN'], '[redacted]')
    print(log, flush=True)
    if result.returncode or any(k in log for k in ('SKIP', 'TODO', 'PENDING')):
        raise SystemExit('Wired tests failed or left checks pending')


def resolve_binary(value):
    path = Path(value) if value else None
    if path is not None and path.is_file():
        return str(path.resolve())
    resolved = shutil.which(value) if value else None
    if not resolved:
        raise SystemExit('Missing JOURNEY_BIN or WIRED_BIN executable')
    return str(Path(resolved).resolve())


def rounds(env):
    count = env.get('JOURNEY_RUNS', '1')
    if count not in ('1', '2'):
        raise SystemExit('JOURNEY_RUNS must be 1 or 2')
    return count


def main():
    require_checks()
    for key in ('WIRED_BIN', 'JOURNEY_BIN'):
        os.environ[key] = resolve_binary(os.environ.get(key))
    count = rounds(os.environ)
    subprocess.run([sys.executable, '-m', 'unittest', 'selftest', 'selftest_page', 'selftest_runner'],
                   cwd=HERE, check=True)
    with tempfile.TemporaryDirectory(prefix='shop-tests-') as work:
        env = dict(os.environ, JOURNEY_HOME=work, JOURNEY_LOGIN=secrets.token_hex(24),
                   POSTGRES_PASSWORD=secrets.token_hex(24),
                   JOURNEY_CONTAINER='pg-sage-journey-' + secrets.token_hex(6))
        cid = start_postgres(env)
        try:
            prepare(env, cid)
            if not sys.argv[1:]:
                wires(env)
            env.pop('POSTGRES_PASSWORD')
            args = [sys.executable, 'journey.py', '--runs', count, '--quick', *sys.argv[1:]]
            subprocess.run(args, cwd=HERE, env=env, check=True)
        finally:
            subprocess.run(['docker', 'rm', '-fv', cid], check=True)


if __name__ == '__main__':
    main()
