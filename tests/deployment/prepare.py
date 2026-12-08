"""Prepare private browser-test inputs for three Terraform Ubuntu VMs."""
import argparse
import json
import secrets
import subprocess
import time
from pathlib import Path

parser = argparse.ArgumentParser()
parser.add_argument('--private-key', required=True)
parser.add_argument('--coordinator-host', default='192.168.118.1')
parser.add_argument('--output', required=True)
args = parser.parse_args()
output = Path(args.output).resolve()
output.mkdir(parents=True, exist_ok=True)
output.chmod(0o700)
private_key = str(Path(args.private_key).resolve())
ssh = ['ssh', '-F', '/dev/null', '-i', private_key, '-o', 'BatchMode=yes',
       '-o', 'ConnectTimeout=5', '-o', 'StrictHostKeyChecking=accept-new',
       '-o', 'UserKnownHostsFile='+str(output/'known_hosts')]
workers = []
for index in range(1, 4):
    host = '192.168.118.'+str(100+index)
    deadline = time.monotonic()+300
    while True:
        ready = subprocess.run(ssh+['ubuntu@'+host, 'cloud-init status --wait'], capture_output=True)
        if ready.returncode == 0:
            break
        if time.monotonic() > deadline:
            raise TimeoutError('VM cloud-init did not finish')
        time.sleep(3)
    worker = {'worker_id': ['worker-1', 'worker-2', 'remote-third'][index-1],
              'host': host, 'port': 22, 'user': 'ubuntu', 'private_key_file': private_key}
    if index == 1:
        password = secrets.token_urlsafe(24)
        password_file = output/'vm-password'
        password_file.write_text(password)
        password_file.chmod(0o600)
        subprocess.run(ssh+['ubuntu@'+host, 'sudo chpasswd'], input='ubuntu:'+password+'\n',
                       text=True, capture_output=True, check=True)
        subprocess.run(ssh+['ubuntu@'+host, 'sudo sh -c \'printf "PasswordAuthentication yes\\n" > /etc/ssh/sshd_config.d/00-begom-test.conf; systemctl restart ssh\''],
                       capture_output=True, check=True)
        worker.pop('private_key_file')
        worker['password_file'] = str(password_file)
    workers.append(worker)
(output/'inventory.json').write_text(json.dumps({'coordinator_host': args.coordinator_host, 'workers': workers}))
