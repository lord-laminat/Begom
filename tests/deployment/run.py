"""Install three real Ubuntu workers through the main web interface.

The private inventory supplies coordinator_host and workers with worker_id, host,
user, port and either password_file or private_key_file. Credentials are excluded
from the report. Run against a fresh standalone profile.
"""
import argparse
import json
import time
from pathlib import Path
from datetime import datetime, timezone

from playwright.sync_api import expect, sync_playwright

parser = argparse.ArgumentParser()
parser.add_argument('--resume', action='store_true')
parser.add_argument('--config', required=True)
parser.add_argument('--inventory', required=True)
parser.add_argument('--executable', required=True)
parser.add_argument('--output', default='artifacts/deployment')
args = parser.parse_args()
config = json.loads(Path(args.config).read_text())
inventory = json.loads(Path(args.inventory).read_text())
output = Path(args.output)
output.mkdir(parents=True, exist_ok=True)
report = {'started_at': datetime.now(timezone.utc).isoformat(), 'checks': []}


def check(name, passed):
    report['checks'].append({'name': name, 'passed': bool(passed)})
    if not passed:
        raise AssertionError(name)


try:
    with sync_playwright() as pw:
        browser = pw.chromium.launch(headless=True, executable_path=args.executable,
                                     args=['--no-sandbox'])
        context = browser.new_context(ignore_https_errors=True, locale='ru-RU')
        page = context.new_page()
        page.on('dialog', lambda dialog: dialog.accept())
        page.goto(config['url'])
        page.locator('#login input[name=username]').fill(config['username'])
        page.locator('#login input[name=password]').fill(
            Path(config['password_file']).read_text().strip())
        page.locator('#login button').click()
        expect(page.locator('#workspace')).to_be_visible(timeout=20000)
        page.locator('[data-tab=workers]').click()
        if not args.resume:
            expect(page.locator('#worker-list .worker')).to_have_count(0)
            check('fresh_pool_is_empty', True)

        def api(path):
            response = context.request.get(config['url']+'/api'+path,
                                           headers={'API-Version': '2'})
            if not response.ok:
                raise AssertionError('API returned '+str(response.status))
            return response.json()

        def install(worker, wrong_password=False):
            card = page.locator('[data-worker-id="'+worker['worker_id']+'"]')
            card.get_by_role('button', name='Установить агента', exact=True).click()
            form = page.locator('#deploy-form')
            for field in ['host', 'user']:
                form.locator('[name='+field+']').fill(worker[field])
            form.locator('[name=port]').fill(str(worker.get('port', 22)))
            form.locator('[name=coordinator_host]').fill(inventory['coordinator_host'])
            if 'private_key_file' in worker and not wrong_password:
                form.locator('[name=method]').select_option('key')
                form.locator('[name=private_key]').fill(Path(worker['private_key_file']).read_text())
                if 'passphrase_file' in worker:
                    form.locator('[name=passphrase]').fill(Path(worker['passphrase_file']).read_text().strip())
            else:
                form.locator('[name=method]').select_option('password')
                password = 'intentionally-wrong-test-password' if wrong_password else Path(worker['password_file']).read_text().strip()
                form.locator('[name=password]').fill(password)
            before = {item['deployment_id'] for item in api('/workers/'+worker['worker_id']+'/deployments')['deployments']}
            form.locator('button').last.click()
            deadline = time.monotonic()+900
            while time.monotonic() < deadline:
                attempts = [item for item in api('/workers/'+worker['worker_id']+'/deployments')['deployments'] if item['deployment_id'] not in before]
                if attempts and attempts[0]['state'] in ['completed', 'failed']:
                    attempt = attempts[0]
                    report.setdefault('deployments', []).append({
                        'worker_id': worker['worker_id'], 'state': attempt['state'],
                        'error_code': attempt['error_code'],
                    })
                    check(worker['worker_id']+('_wrong_password_rejected' if wrong_password else '_installed'),
                          attempt['state'] == ('failed' if wrong_password else 'completed'))
                    if not wrong_password:
                        print(json.dumps({'worker': worker['worker_id'], 'state': attempt['state']}), flush=True)
                    form.get_by_role('button', name='Закрыть', exact=True).click()
                    return
                page.wait_for_timeout(1000)
            raise TimeoutError('installation did not complete')

        for index, worker in enumerate(inventory['workers']):
            if worker['worker_id'] not in {w['worker_id'] for w in api('/snapshot')['workers']}:
                page.locator('#new-worker').click()
                form = page.locator('#worker-form')
                form.locator('[name=worker_id]').fill(worker['worker_id'])
                form.locator('[name=name]').fill(worker['worker_id'])
                form.locator('[name=host]').fill(worker['host'])
                form.locator('button').last.click()
                expect(page.locator('#worker-dialog')).not_to_be_visible(timeout=10000)
            if index == 0:
                install(worker, wrong_password=True)
            install(worker)
            for action, label in ([('check', 'Проверить SSH'), ('restart', 'Перезапустить')]
                                  if index == 0 else [('check', 'Проверить SSH')]):
                route = '/workers/'+worker['worker_id']+'/actions'
                before = {item['action_id'] for item in api(route)['actions']}
                page.locator('[data-worker-id="'+worker['worker_id']+'"]').get_by_role(
                    'button', name=label, exact=True).click()
                deadline = time.monotonic()+60
                while time.monotonic() < deadline:
                    actions = [item for item in api(route)['actions'] if item['action_id'] not in before]
                    if actions and actions[0]['state'] in ['completed', 'failed']:
                        check(worker['worker_id']+'_management_ssh_'+action, actions[0]['state'] == 'completed')
                        break
                    page.wait_for_timeout(500)
                else:
                    raise TimeoutError('management SSH check did not complete')
        snapshot = api('/snapshot')
        check('three_remote_workers_online', len([w for w in snapshot['workers'] if w['online']]) == 3)
        check('all_worker_storage_healthy', all(w['metrics']['storage_healthy'] for w in snapshot['workers']))
        check('retry_restored_enabled_state', all(w['enabled'] for w in snapshot['workers']))
        check('real_kinescope', snapshot['source_profile']['source_id'] == 'kinescope' and not snapshot['source_profile']['mock'])
        page.screenshot(path=str(output/'workers.png'), full_page=True)
        report['status'] = 'passed'
        browser.close()
except Exception as error:
    report['status'] = 'failed'
    report['error_type'] = type(error).__name__
    raise
finally:
    report['finished_at'] = datetime.now(timezone.utc).isoformat()
    (output/'report.json').write_text(json.dumps(report, indent=2)+'\n')
