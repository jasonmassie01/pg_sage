"""Parts restart (J-21) and alerting (J-22): the second start."""
import re

import judges
import steps
from checks import FAIL, PASS
from kit import MY_PASSWORD, Stuck, browser, install, startup_stage, wait_for

REFUSED = re.compile(r'\bno (channel|route)|(needs?|add|choose|connect)\b.{0,30}\b'
                     r'(channel|route)', re.I)
SAVED = re.compile(r'^saved \d+|^saved\.?$', re.I)
NOT_A_KEY = 'journey-not-a-real-key'  # no endpoint is set, so nothing is ever sent


def restart(note, quick):
    with install('restart') as inst:
        with browser(inst) as p:
            steps.ask_first_by_api(p)
            status, body = steps.put_setting(p, 'llm.api_key', NOT_A_KEY)
            if status != 200:
                raise Stuck(f'the model key could not be saved: {status} {body}')
            wait_for(lambda: len(judges.order(p.open(steps.ISSUES, 1500))) >= 3, 45, 3)
            before = memory(p)
        key_file = inst.dir / 'data' / 'encryption.key'
        had_key = key_file.exists()
        inst.stop()
        up, waited = inst.start()
        if not up:
            note.record('J-21', FAIL, f'the second start ends after {waited} s: '
                        + startup_stage(inst.log_text()),
                        [f'pg_sage wrote {key_file.name} on the first start: {had_key}',
                         f'exit code {inst.proc.poll()}', f'before the restart: {before}'],
                        bypass='model key saved by the API')
            return
        with browser(inst, signed_in=False) as p:
            p.open('/')
            p.sign_in(MY_PASSWORD)
            if not p.signed_in():
                note.record('J-21', FAIL, 'it starts, but the password no longer works', [before])
                return
            wait_for(lambda: len(judges.order(p.open(steps.ISSUES, 1500))) >= 3, 45, 3)
            after = memory(p)
        lost = inst.log_lines('key is missing|key_missing|cannot (open|unseal)', 2)
        # More may be found meanwhile; nothing may be gone.
        gone = set(before.pop('issues')) - set(after.pop('issues'))
        ok = after == before and not gone and not lost
        note.record('J-21', PASS if ok else FAIL, 'all kept' if ok else
                    f'before {before}, after {after}; issues gone: {sorted(gone) or "none"} {lost}',
                    [f'before: {before}', f'after: {after}', f'issues gone: {sorted(gone)}',
                     f'key file: {had_key}'], bypass='model key saved by the API')


def memory(p):
    """What must survive: issues, permission, and that a model key is stored."""
    _, config = p.api('GET', '/api/v1/config/global')
    key = str(setting(config, 'llm.api_key') or '')
    status, permission = p.api('GET', f'/api/v1/databases/{p.inst.db}/permission')
    level = permission.get('level') if status == 200 and isinstance(permission, dict) else None
    return {'issues': judges.order(steps.read(p, steps.ISSUES, folds=False)),
            'permission': level or setting(config, 'trust.level'), 'model key stored': bool(key)}


def setting(config, key):
    """A value from GET /config/global, which nests it as {config: {key: {value, source}}}."""
    entry = config.get('config', config).get(key)
    return entry.get('value') if isinstance(entry, dict) else entry


def alerting(note, quick):
    """Without a data directory, so that the key file of J-21 cannot hide this one."""
    with install('alerting', data_dir=False) as inst:
        with browser(inst) as p:
            pass  # sign in once, so that both starts have the same history
        inst.stop()
        up, _ = inst.start()
        if not up:
            raise Stuck(f'even a plain restart fails: {startup_stage(inst.log_text())}')
        with browser(inst, signed_in=False) as p:
            p.open('/')
            p.sign_in(MY_PASSWORD)
            how, said = switch_on(p)
            _, config = p.api('GET', '/api/v1/config/global')
            value = setting(config, 'alerting.enabled')
        inst.stop()
        up, waited = inst.start()
        proof = [f'a plain restart just before: worked; how: {how}; the page said: {said}',
                 f'alerting.enabled afterwards: {value}', *inst.log_lines(r'\[ERROR\]', 2)]
        tried = value in (True, 'true') or bool(REFUSED.search(said))
        ok = up and tried
        note.record('J-22', PASS if ok else FAIL, f'next start {"works" if up else "fails"} '
                    f'after {waited} s' + ('' if up else ': ' + (
                        inst.log_lines('ERROR', 1) or ['no error in the log'])[0]), proof,
                    bypass='' if how == 'dashboard' else how)


def switch_on(p):
    p.open('/#/settings', 2000)
    tab = p.button('alerts')
    if tab:
        tab.click()
        p.page.wait_for_timeout(1000)
    row = p.page.get_by_text('Alerting Enabled', exact=True)
    old = p.page.inner_text('body').splitlines()  # a hint that always stands there is no answer
    if row.count():
        row.first.locator('xpath=ancestor::*[.//button][1]').locator('button').first.click()
        p.page.wait_for_timeout(500)
        p.button('save').click()
        p.page.wait_for_timeout(1200)
        steps.confirm(p)
        p.page.wait_for_timeout(1500)
        words = '\n'.join(x for x in p.page.inner_text('body').splitlines() if x not in old)
        said = judges.first_line(words, REFUSED) or judges.first_line(words, SAVED)
        return 'dashboard', said or 'nothing'
    status, body = steps.put_setting(p, 'alerting.enabled', True)
    return 'PUT /api/v1/config/global', f'{status} {body}'
