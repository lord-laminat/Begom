"""Exercise deployment exclusion and recovery on the disposable three-VM stand.

Restarts the Compose coordinator and reinstalls the second worker. Run after
run.py; the selected worker must have no active jobs or management actions.
"""
import argparse,http.cookiejar,json,secrets,ssl,time,urllib.request,urllib.error,subprocess
from datetime import datetime,timezone
from pathlib import Path
parser=argparse.ArgumentParser()
parser.add_argument('--config',required=True)
parser.add_argument('--inventory',required=True)
parser.add_argument('--output',default='artifacts/deployment-recovery')
args=parser.parse_args()
cfg=json.loads(Path(args.config).read_text())
inv=json.loads(Path(args.inventory).read_text())
client=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=cfg['ca'])),urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
csrf='';report={'started_at':datetime.now(timezone.utc).isoformat(),'checks':[]}
def api(path,method='GET',body=None):
 req=urllib.request.Request(cfg['url']+'/api'+path,method=method,data=None if body is None else json.dumps(body).encode(),headers={'API-Version':'2','Content-Type':'application/json','X-CSRF-Token':csrf,'Idempotency-Key':secrets.token_hex(16)})
 try:
  with client.open(req,timeout=30) as r:return r.status,json.load(r)
 except urllib.error.HTTPError as e:return e.code,json.load(e)
def get(path):
 status,data=api(path);assert status==200,status;return data
def check(name,passed):
 report['checks'].append({'name':name,'passed':bool(passed)});assert passed,name
keys='terminal_ssh worker_id name host ssh_port ssh_user ssh_secret_ref ssh_host_key threads enabled min_free_bytes storage_path rps connections max_network_bps max_disk_bps'.split()
try:
 _,login=api('/auth/login','POST',{'username':cfg['username'],'password':Path(cfg['password_file']).read_text().strip()});csrf=login['csrf_token']
 worker=inv['workers'][1];wid=worker['worker_id'];route='/workers/'+wid
 conf={k:v for k,v in get(route).items() if k in keys};conf['enabled']=False
 status,_=api(route,'PATCH',conf);check('disable_worker_before_reinstall',status==200)
 creds={k:worker[k] for k in ['host','port','user']};creds['private_key']=Path(worker['private_key_file']).read_text();creds['coordinator_host']=inv['coordinator_host']
 status,pin=api('/ssh/host-key','POST',creds);assert status==200,status;creds['host_key']=pin['host_key']
 status,attempt=api(route+'/deployments','POST',creds);check('deployment_accepted',status==202);did=attempt['deployment_id']
 for name,path,method,body in [('duplicate',route+'/deployments','POST',creds),('configuration',route,'PATCH',conf),('management_action',route+'/actions','POST',{'action':'restart'})]:
  status,data=api(path,method,body);check(name+'_blocked_during_deployment',status==409)
 subprocess.run(['docker','compose','restart','coordinator'],check=True,stdout=subprocess.DEVNULL)
 deadline=time.monotonic()+120
 while time.monotonic()<deadline:
  try:
   attempts=get(route+'/deployments')['deployments'];state=next(x for x in attempts if x['deployment_id']==did)
   if state['state']=='failed':break
  except Exception:pass
  time.sleep(1)
 check('restart_marks_attempt_interrupted',state['state']=='failed' and state['error_code']=='deployment_interrupted')
 status,attempt=api(route+'/deployments','POST',creds);check('retry_after_restart_accepted',status==202);did=attempt['deployment_id']
 deadline=time.monotonic()+900
 while time.monotonic()<deadline:
  state=next(x for x in get(route+'/deployments')['deployments'] if x['deployment_id']==did)
  if state['state'] in ['completed','failed']:break
  time.sleep(1)
 check('retry_after_restart_completed',state['state']=='completed')
 node=get(route);check('disabled_intent_preserved',node['enabled']==False and node['online'] and node['metrics']['storage_healthy'])
 conf={k:v for k,v in node.items() if k in keys};conf['enabled']=True
 status,_=api(route,'PATCH',conf);check('worker_reenabled_after_check',status==200)
 report['status']='passed'
except Exception as error:
 report['status']='failed';report['error_type']=type(error).__name__;raise
finally:
 report['finished_at']=datetime.now(timezone.utc).isoformat()
 output=Path(args.output);output.mkdir(parents=True,exist_ok=True)
 (output/'report.json').write_text(json.dumps(report,indent=2));print(json.dumps(report))
