# Run after building the client and hub; uses isolated temporary enrollment data.
# DEVBOX_LAN_CLIENT / DEVBOX_LAN_HUB select binaries; DEVBOX_LAN_RESULTS selects
# the evidence JSON. No host clock or production configuration is changed.
import os,pathlib,tempfile,subprocess,socket,time,json,urllib.request,urllib.error,sqlite3,hashlib,shutil,threading,http.server
root=pathlib.Path(tempfile.mkdtemp(prefix='devbox-lan-process-v2-'))
client=os.environ.get('DEVBOX_LAN_CLIENT','/var/tmp/devbox-lan-client'); hub=os.environ.get('DEVBOX_LAN_HUB','/var/tmp/devbox-lan-hub')
children=[]; logs=[]; skew=0; roster_observations=[]; overlap=[]; current_round=''; source_old_base=''
def run(args,who=None):
 env=os.environ.copy()
 if who:env['XDG_CONFIG_HOME']=str(root/who)
 return subprocess.run(args,env=env,text=True,capture_output=True,check=True).stdout.strip()
def spawn(args,name,who=None):
 env=os.environ.copy()
 if who:env['XDG_CONFIG_HOME']=str(root/who)
 f=open(root/(name+'.log'),'w');logs.append(f)
 p=subprocess.Popen(args,env=env,stdout=f,stderr=f);children.append(p);return p
def stop(p):
 if p.poll() is None:p.terminate();p.wait(timeout=10)
def wait_for(fn,timeout=90):
 end=time.monotonic()+timeout;last=None
 while time.monotonic()<end:
  try:
   v=fn()
   if v:return v
  except Exception as e:last=e
  time.sleep(.02)
 raise RuntimeError(f'condition timed out: {last}')
def status(who):return json.loads(run([client,'status','--json'],who))
def sql(query):
 con=sqlite3.connect(data/'devbox-hub.db')
 try:return con.execute(query).fetchall()
 finally:con.close()
def head():return sql("select coalesce(head_snapshot,'') from shares where name='demo'")[0][0]
def hub_bytes():
 txt=urllib.request.urlopen(base+'/metrics').read().decode()
 return int(next(line.split()[1] for line in txt.splitlines() if line.startswith('devbox_blob_bytes_out_total ')))
def peer_bytes():return sql("select coalesce(sum(json_extract(payload,'$.bytes')),0) from dashboard_activity where type='peer'")[0][0]
class Proxy(http.server.BaseHTTPRequestHandler):
 protocol_version='HTTP/1.0'
 def log_message(self,*args):pass
 def do_GET(self):self.forward()
 def do_POST(self):self.forward()
 def do_PUT(self):self.forward()
 def forward(self):
  try:
   body=self.rfile.read(int(self.headers.get('Content-Length','0')))
   req=urllib.request.Request(base+self.path,data=body if self.command!='GET' else None,method=self.command,headers={k:v for k,v in self.headers.items() if k.lower() not in ('host','connection','accept-encoding')})
   try:r=urllib.request.urlopen(req,timeout=120)
   except urllib.error.HTTPError as e:r=e
   if self.path.startswith('/v1/peers') and r.status==200:
    obj=json.loads(r.read());obj['expires']+=skew;roster_observations.append({'skew':skew,'ttl':obj.get('ttl')})
    out=json.dumps(obj).encode();self.send_response(200);self.send_header('Content-Length',str(len(out)));self.end_headers();self.wfile.write(out);return
   if self.path.startswith('/v1/blob/') and current_round and current_round not in overlap:
    # The puller's first hub blob request is its manifest, before chunks can be
    # seeded. Capture the source's live snapshot state at that moment.
    s=status('a');m=s.get('mounts',[{}])[0]
    if m.get('base_snapshot','')==source_old_base and head()!=source_old_base:overlap.append(current_round)
   self.send_response(r.status)
   for k,v in r.headers.items():
    if k.lower() not in ('transfer-encoding','connection','content-length','date','server'):self.send_header(k,v)
   self.end_headers()
   while True:
    chunk=r.read1(65536)
    if not chunk:break
    self.wfile.write(chunk);self.wfile.flush()
  except (BrokenPipeError,ConnectionResetError):pass
  except Exception as e:print('proxy error',type(e).__name__,str(e),flush=True)
try:
 data=root/'hub';tokens=[run([hub,'token','--data',str(data)]) for _ in range(2)]
 sock=socket.socket();sock.bind(('127.0.0.1',0));port=sock.getsockname()[1];sock.close();base=f'http://127.0.0.1:{port}'
 hp=spawn([hub,'serve','--data',str(data),'--listen',f'127.0.0.1:{port}'],'hub')
 wait_for(lambda:urllib.request.urlopen(base+'/healthz').status==200)
 proxy=http.server.ThreadingHTTPServer(('127.0.0.1',0),Proxy);proxy.daemon_threads=True
 threading.Thread(target=proxy.serve_forever,daemon=True).start();url=f'http://127.0.0.1:{proxy.server_port}'
 for who,token in zip(('a','b'),tokens):run([client,'join',url,token],who)
 ar=root/'tree-a';br=root/'tree-b';ar.mkdir()
 run([client,'publish',str(ar),'demo'],'a');run([client,'mount','demo',str(ar)],'a');run([client,'mount','demo',str(br),'--ro'],'b')
 def settings(who,on):(root/who/'devbox'/'config.toml').write_text('[lan]\nenabled='+str(on).lower()+'\n')
 settings('a',True);settings('b',False)
 ap=spawn([client,'start'],'a','a');bp=spawn([client,'start'],'b-off','b')
 for who in ('a','b'):wait_for(lambda who=who:status(who).get('mounts',[{}])[0].get('last_sync_unix',0)>0)
 results=[]
 for label,n,clock in [('off',32,0),('on-large-skew-plus5',96,5),('on-large-skew-minus5',96,-5),('on-after-256MiB',96,0)]:
  if label=='on-large-skew-plus5':
   stop(bp);settings('b',True);bp=spawn([client,'start'],'b-on','b');wait_for(lambda:status('b').get('live'));time.sleep(.3)
  skew=clock;current_round=label;source_old_base=head();run([client,'pause'],'a')
  expected={}
  for i in range(n):
   b=os.urandom(1<<20);name=f'part-{i:03}.bin';(ar/name).write_bytes(b);expected[name]=hashlib.sha256(b).digest()
  (ar/'.env').write_text('MUST_STAY_LOCAL=1')
  before_h,before_p=hub_bytes(),peer_bytes();start=time.monotonic();run([client,'resume'],'a')
  def converged():
   s=status('b');mount=s.get('mounts',[{}])[0]
   return head()!=source_old_base and mount.get('base_snapshot')==head() and all((br/name).exists() and hashlib.sha256((br/name).read_bytes()).digest()==digest for name,digest in expected.items())
  wait_for(converged,120)
  # Wait for source Seed completion and pull telemetry before accounting.
  wait_for(lambda:status('a').get('mounts',[{}])[0].get('base_snapshot')==head())
  assert not (br/'.env').exists()
  result={'mode':label,'tree_bytes':n<<20,'seconds':round(time.monotonic()-start,6),'hub_bytes':hub_bytes()-before_h,'peer_bytes':peer_bytes()-before_p,'pull_started_before_seed_complete':label in overlap}
  results.append(result);print(json.dumps(result),flush=True)
  if label!='off':assert result['peer_bytes']>0,result
 stop(ap);stop(bp);current_round=''
 # Same daemon configuration, missing local tree, unavailable source peer.
 for f in br.glob('*.bin'):f.unlink()
 # Reset the isolated puller's applied snapshot so a fresh daemon must fetch
 # the full tree; local deletions alone intentionally preserve its base.
 (root/'b'/'devbox'/'state.json').unlink()
 before_h,before_p=hub_bytes(),peer_bytes();start=time.monotonic();bp=spawn([client,'start'],'b-peer-gone','b')
 wait_for(lambda:all((br/name).exists() and hashlib.sha256((br/name).read_bytes()).digest()==digest for name,digest in expected.items()),120)
 result={'mode':'peer-gone','tree_bytes':96<<20,'seconds':round(time.monotonic()-start,6),'hub_bytes':hub_bytes()-before_h,'peer_bytes':peer_bytes()-before_p};assert result['peer_bytes']==0;results.append(result);print(json.dumps(result),flush=True)
 assert any(r['pull_started_before_seed_complete'] for r in results if 'pull_started_before_seed_complete' in r)
 report={'processes':'real hub plus two live client daemons; HTTP proxy shifts roster expires by +/-5s, preserves TTL; source daemon uninterrupted across 320 MiB of pushed content','results':results,'roster_skews_observed':sorted(set(x['skew'] for x in roster_observations)),'content_hashes':'every file SHA256 matched each round; .env absent','overlap_evidence':'puller requested new manifest while source daemon still reported predecessor snapshot (Push/Seed not yet completed)'}
 pathlib.Path(os.environ.get('DEVBOX_LAN_RESULTS','/var/tmp/devbox-lan-process-results.json')).write_text(json.dumps(report,indent=2)+'\n');print(json.dumps(report,indent=2),flush=True)
finally:
 for p in reversed(children):stop(p)
 for f in logs:f.close()
 for f in root.glob('*.log'):shutil.copyfile(f,'/var/tmp/devbox-lan-process-v2-'+f.name)
 if 'proxy' in globals():proxy.shutdown();proxy.server_close()
 shutil.rmtree(root)
