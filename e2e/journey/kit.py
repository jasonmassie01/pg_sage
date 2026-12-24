"""Starts a private pg_sage the way docs/quickstart.md does and drives it like a person.

One Instance = one copy of the "shop" database + one pg_sage process + one private folder.
Nothing here talks to anything but 127.0.0.1. Settings (environment, with today's defaults):
  JOURNEY_BIN        the pg_sage binary under test
  JOURNEY_CONTAINER  the throwaway PostgreSQL container
  JOURNEY_PG_PORT    its port on 127.0.0.1
  JOURNEY_TEMPLATE   template database made from seed.sql
  JOURNEY_HOME       private folder for data directories, logs and screenshots
  JOURNEY_ENV        NAME=value pairs for pg_sage, to try a setting; never for a baseline
"""
from contextlib import contextmanager
from http.client import HTTPConnection, HTTPException
from pathlib import Path
import os
import re
import secrets
import tempfile
import signal
import socket
import subprocess
import threading
import time

from playwright.sync_api import Error as PlaywrightError
from playwright.sync_api import sync_playwright

HERE = Path(__file__).resolve().parent
PG = HERE.parents[1]
BIN = Path(os.environ.get('JOURNEY_BIN', PG / 'sidecar' / 'pg_sage'))
CONTAINER = os.environ.get('JOURNEY_CONTAINER', '')
PG_PORT = int(os.environ.get('JOURNEY_PG_PORT', '0'))
TEMPLATE = os.environ.get('JOURNEY_TEMPLATE', 'shop_template')
HOME = Path(os.environ.get('JOURNEY_HOME', tempfile.gettempdir()))
APP_ROLE = 'jr_shop_app'  # what the shop signs in as; an ordinary role, no superuser
TRY_ENV = dict(x.split('=', 1) for x in os.environ.get('JOURNEY_ENV', '').split())
EMAIL = 'admin@pg-sage.local'
MY_PASSWORD = 'Shop-7!' + secrets.token_hex(16)
LOADING = re.compile(r'^\W*(loading|reading|connecting)\b.{0,60}(\.\.\.|…)\s*$', re.I | re.M)
SPINNER = '[role=status][aria-label=Loading]:visible, :not(button)[aria-busy=true]:visible'
SECRET_ENV = re.compile(r'^(SAGE_|OPENAI|GEMINI|GOOGLE|ANTHROPIC|AZURE|AWS)')


class Stuck(Exception):
    """The journey cannot go on; checks not recorded yet become NOT RUN."""


def psql(db, sql, app='psql', check=True):
    """Run SQL as the database administrator, like a person at a psql prompt."""
    dsn = f'postgresql:///{db}?application_name={app}&user=postgres'
    r = subprocess.run(['docker', 'exec', '-i', CONTAINER, 'psql', '-XAtq', '-v',
                        'ON_ERROR_STOP=1', dsn, '-f', '-'], input=sql, text=True,
                       capture_output=True, timeout=120, encoding='utf8')
    if check and r.returncode:
        raise Stuck(f'psql: {r.stderr.strip()[:300]}')
    return r.stdout.strip() if check else (r.returncode, r.stdout.strip(), r.stderr.strip())


def session(db, app, script):
    """The shop's own program holding a connection: script runs in the background."""
    dsn = f'postgresql:///{db}?application_name={app}&user={APP_ROLE}'
    p = subprocess.Popen(['docker', 'exec', '-i', CONTAINER, 'psql', '-XAtq', dsn],
                         stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL, text=True)
    p.stdin.write(script + '\n')
    p.stdin.flush()
    return p


def pid_of(db, app):
    return psql('postgres', "select pid from pg_stat_activity where datname="
                f"'{db}' and application_name='{app}' limit 1")


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def api_ready(port):
    """The listener serves a startup page before login or the schema is ready."""
    conn = HTTPConnection('127.0.0.1', port, timeout=1.5)
    try:
        conn.request('HEAD', '/ready')
        return conn.getresponse().status == 200
    except (OSError, HTTPException):
        return False
    finally:
        conn.close()


def startup_stage(log):
    """Report only known phases and SQLSTATE. Never echo arbitrary log lines."""
    stage = 'before sign-in'
    phases = [('cannot reach PostgreSQL', 'database connection'),
              ('cannot connect to PostgreSQL', 'database connection'),
              ('running prerequisite checks', 'schema setup'),
              ('bootstrap schema for', 'schema setup'),
              ('config controller:', 'settings'),
              ('admin bootstrap:', 'admin bootstrap'),
              ('INITIAL ADMIN PASSWORD:', 'generated admin'),
              ('standalone mode initialized', 'API startup')]
    for line in log.splitlines():
        for marker, label in phases:
            if marker in line:
                stage = label
    codes = re.findall(r'\bSQLSTATE ([A-Z0-9]{5})\b', log)
    return stage + (', SQLSTATE ' + codes[-1] if codes else '')


def wait_for(fn, seconds, every=1.0):
    """Return (value, seconds waited); value is falsy when time ran out."""
    start = time.time()
    while True:
        value = fn()
        waited = round(time.time() - start, 1)
        if value or waited >= seconds:
            return value, waited
        time.sleep(every)


class Cable:
    """A cable between pg_sage and PostgreSQL that can be pulled (connection refused)."""

    def __init__(self):
        self.port, self.open_, self.pairs = free_port(), False, []

    def plug_in(self):
        self.server = socket.create_server(('127.0.0.1', self.port))
        self.open_ = True
        threading.Thread(target=self._accept, args=(self.server,), daemon=True).start()

    def pull(self):
        self.open_ = False
        self.server.close()
        for s in self.pairs:
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass  # already closed by its other end
            s.close()
        self.pairs = []

    def _accept(self, server):
        while self.open_:
            try:
                a, _ = server.accept()
            except OSError:
                return  # the cable was pulled
            b = socket.create_connection(('127.0.0.1', PG_PORT))
            self.pairs += [a, b]
            for x, y in ((a, b), (b, a)):
                threading.Thread(target=self._pump, args=(x, y), daemon=True).start()

    @staticmethod
    def _pump(src, dst):
        try:
            while data := src.recv(65536):
                dst.sendall(data)
            dst.shutdown(socket.SHUT_WR)
        except OSError:
            pass  # either end closed; the other pump ends the same way


class Instance:
    def __init__(self, key, cable=None, data_dir=True):
        if not re.fullmatch('[a-z0-9_]+', key):
            raise ValueError('Invalid test name')
        self.key, self.db, self.cable, self.data_dir = key, f'jr_{key}', cable, data_dir
        self.dir = Path(tempfile.mkdtemp(prefix='jr_', dir=HOME))
        self.api, self.prom, self.proc = free_port(), free_port(), None
        self.base = f'http://127.0.0.1:{self.api}'
        self.starts = 0

    def create(self):
        require_sandbox()
        (self.dir / 'data').mkdir(parents=True)
        psql('postgres', f'DROP DATABASE IF EXISTS {self.db} WITH (FORCE)')
        psql('postgres', f'CREATE DATABASE {self.db} TEMPLATE {TEMPLATE}')
        psql('postgres', f"""do $$ begin create role {APP_ROLE} login;
            exception when duplicate_object then null; end $$""")
        self.sql(f'grant all on all tables in schema public to {APP_ROLE};'
                 f'grant all on all sequences in schema public to {APP_ROLE}')
        (self.dir / 'config.yaml').write_text(
            f'api:\n  listen_addr: "127.0.0.1:{self.api}"\n'
            f'prometheus:\n  listen_addr: "127.0.0.1:{self.prom}"\n', encoding='utf8')

    def start(self, seconds=40):
        """docs/quickstart.md step 2. With data_dir, as the Docker image sets it."""
        env = {k: v for k, v in os.environ.items() if not SECRET_ENV.match(k)}
        env.update(HOME=str(self.dir), USERPROFILE=str(self.dir), APPDATA=str(self.dir))
        env.pop('JOURNEY_LOGIN', None)
        env.update(TRY_ENV)
        if self.data_dir:
            env['SAGE_DATA_DIR'] = str(self.dir / 'data')
        port = self.cable.port if self.cable else PG_PORT
        env.update(SAGE_PG_HOST="127.0.0.1", SAGE_PG_PORT=str(port),
                   SAGE_PG_USER="sage_agent", SAGE_PG_DATABASE=self.db,
                   SAGE_PG_PASSWORD=os.environ["JOURNEY_LOGIN"], SAGE_PG_SSLMODE="disable")
        self.starts += 1
        self.log = self.dir / f'start{self.starts}.log'
        flags = getattr(subprocess, 'CREATE_NEW_PROCESS_GROUP', 0)
        with open(self.log, 'wb') as out:
            self.proc = subprocess.Popen([str(BIN)], cwd=self.dir, env=env,
                                         stdout=out, stderr=out, creationflags=flags)
        up, waited = wait_for(lambda: self.proc.poll() is not None or api_ready(self.api),
                              seconds, 0.3)
        return bool(up) and self.proc.poll() is None, waited

    def stop(self):
        """Ask it to stop, as `docker stop` does; kill it only if it does not."""
        if not self.proc or self.proc.poll() is not None:
            return
        self.proc.send_signal(getattr(signal, 'CTRL_BREAK_EVENT', signal.SIGTERM))
        try:
            self.proc.wait(15)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait(5)

    def drop(self):
        self.stop()
        require_sandbox()
        psql('postgres', f'DROP DATABASE IF EXISTS {self.db} WITH (FORCE)')

    def log_text(self):
        return self.log.read_text(encoding='utf8', errors='replace')

    def log_lines(self, pattern, n=3):
        text = self.log_text().replace(str(self.dir), '<install>')
        return [x[:260] for x in text.splitlines() if re.search(pattern, x)][:n]

    def first_password(self):
        m = re.search(r'INITIAL ADMIN PASSWORD: (\S+)', (self.dir / 'start1.log').read_text(
            encoding='utf8', errors='replace'))
        if not m:
            raise Stuck('no first password in the log during ' + startup_stage(self.log_text()))
        return m.group(1)

    def sql(self, text):
        return psql(self.db, text)


@contextmanager
def install(key, cable=None, data_dir=True):
    """A fresh install that is always removed again."""
    inst = Instance(key, cable, data_dir)
    try:
        if cable:
            cable.plug_in()
        inst.create()
        up, waited = inst.start()
        if not up:
            raise Stuck(f'{key} startup stopped during {startup_stage(inst.log_text())} '
                        f'after {waited} s, exit {inst.proc.poll()}')
        yield inst
    finally:
        inst.drop()
        if cable and cable.open_:
            cable.pull()


def clean_up():
    """Each instance owns its child process. The runner owns the disposable container."""
    return []


def require_sandbox():
    if not re.fullmatch(r'pg-sage-journey-[a-z0-9]+', CONTAINER):
        raise Stuck('Use run.sh with a disposable PostgreSQL instance')
    if TEMPLATE != 'shop_template' or not 1 <= PG_PORT <= 65535:
        raise Stuck('Invalid journey template or port')
    tag = subprocess.check_output(
        ['docker', 'inspect', '-f', '{{index .Config.Labels "pg-sage.journey"}}', CONTAINER],
        text=True, timeout=10).strip()
    if tag != CONTAINER:
        raise Stuck('Missing disposable database label')


class Person:
    """One browser. Pages are read as visible text; buttons are found by their words."""

    def __init__(self, inst, context):
        self.inst, self.context = inst, context
        self.page = self.new_tab()

    def new_tab(self):
        page = self.context.new_page()
        page.set_default_timeout(8000)
        return page

    def open(self, route, settle=1500, page=None):
        page = page or self.page
        if page.url == self.inst.base + route:  # going to the same address would not reload it
            page.reload(wait_until='domcontentloaded', timeout=20000)
        else:
            page.goto(self.inst.base + route, wait_until='domcontentloaded', timeout=20000)
        page.wait_for_timeout(settle)
        return self.loaded_text(page)

    def open_again(self, route):
        """A real reload. Another #address alone keeps what the page has in memory, so an answer
        that was never stored would look as if it were."""
        self.page.goto('about:blank')
        return self.open(route)

    def loaded_text(self, page, seconds=10):
        """The text once it stops changing and nothing says it is still being read. A page read
        too early is empty, and an empty page would look as if nothing were wrong."""
        last = self.text(page)
        for _ in range(int(seconds / 0.7)):
            page.wait_for_timeout(700)
            now = self.text(page)
            busy = LOADING.search(now) or page.locator(SPINNER).count()
            if now == last and now.strip() and not busy:
                return now
            last = now
        return last

    def text(self, page=None):
        """What the page says, without the help panel, whose jokes would match anything."""
        page = page or self.page
        main = page.locator('main')
        if not main.count():
            return page.inner_text('body')
        body = main.first.inner_text()
        cut = body.find('Template credits')
        return body[cut + len('Template credits'):] if cut >= 0 else body

    def button(self, words, page=None, scope=None):
        """The first visible, enabled button or link with these words, or None."""
        root = scope or page or self.page
        found = root.locator('button:visible, a:visible, [role=button]:visible, summary:visible'
                             ).filter(has_text=re.compile(words, re.I))
        for i in range(found.count()):
            if found.nth(i).is_enabled():
                return found.nth(i)
        return None

    def shot(self, name, page=None):
        path = self.inst.dir / f'{name}.png'
        (page or self.page).screenshot(path=str(path), full_page=True)
        return path.name

    def sign_in(self, password):
        self.page.fill('input[type=email], input >> nth=0', EMAIL)
        self.page.fill('input[type=password]', password)
        self.page.keyboard.press('Enter')
        self.page.wait_for_timeout(1500)

    def signed_in(self):
        return self.api('GET', '/api/v1/auth/me')[0] == 200

    def first_sign_in(self):
        """First password from the log, then an own password."""
        self.open('/')
        first = self.inst.first_password()
        self.sign_in(first)
        fields = self.page.locator('input[type=password]')
        for i, value in enumerate([first, MY_PASSWORD, MY_PASSWORD][-fields.count():]):
            fields.nth(i).fill(value)
        self.page.keyboard.press('Enter')
        self.page.wait_for_timeout(2500)

    def api(self, method, path, body=None, timeout=60000):
        """The fallback when no screen offers the step. Always marked in the result."""
        r = getattr(self.context.request, method.lower())(
            self.inst.base + path, timeout=timeout,
            **({'data': body} if body is not None else {}),
            headers={'Content-Type': 'application/json', 'Origin': self.inst.base})
        try:
            return r.status, r.json()
        except ValueError:
            return r.status, r.text()[:300]


@contextmanager
def browser(inst, signed_in=True, height=1400):
    with sync_playwright() as pw:
        chromium = pw.chromium.launch()
        ctx = chromium.new_context(viewport={'width': 1366, 'height': height})
        ctx.route('**/*', lambda r: r.continue_() if r.request.url.startswith(
            (inst.base, 'data:', 'blob:')) else r.abort())
        person = Person(inst, ctx)
        if signed_in:
            person.first_sign_in()
        try:
            yield person
        finally:
            chromium.close()


__all__ = ['APP_ROLE', 'BIN', 'HERE', 'HOME', 'MY_PASSWORD', 'PG', 'Cable', 'Instance', 'Person',
           'PlaywrightError', 'Stuck', 'TRY_ENV', 'browser', 'clean_up', 'install', 'pid_of',
           'psql', 'session', 'wait_for']
