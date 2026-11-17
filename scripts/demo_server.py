"""Isolated live demonstration. Only synthetic data and loopback ports are used."""
import argparse
import json
import subprocess
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT=Path(__file__).resolve().parents[1]
WORK=ROOT/".cache/demo"
PROJECT="proxylight-delivery-demo"
STATE={"stage":0,"ratio":0,"shadow":"работает","requests":0,"errors":0,"response":{},"examples":[],"metrics":{},"started":time.time()}
LOCK=threading.Lock()

def docker(*args):
    r=subprocess.run(["docker","compose","-p",PROJECT,"-f",str(WORK/"compose.json"),*args],capture_output=True,text=True,timeout=180)
    with (WORK/"commands.log").open("a",encoding="utf-8") as f:f.write(" ".join(args)+"\n"+r.stdout+r.stderr+"\n")
    if r.returncode:raise RuntimeError(r.stderr)
    return r.stdout

def config(ratio):
    cfg={"version":1,"server":{"listen":":8080"},"admin":{"listen":":9090","token_env":"PROXYLIGHT_ADMIN_TOKEN"},"upstreams":{n:{"endpoints":[f"http://{n}:8080"]} for n in ["primary","canary","shadow"]},"routes":[]}
    for index,(name,match) in enumerate([
        ("header",{"headers":[{"name":"X-Release","type":"exact","value":"canary"}]}),
        ("query",{"query":[{"name":"region","type":"exact","value":"eu"}]}),
        ("cookie",{"cookies":[{"name":"experiment","type":"exact","value":"enabled"}]}),
        ("path",{"path":{"type":"prefix","value":"/preview"}})]):
        cfg["routes"].append({"id":name,"priority":100-index,"match":match,"upstream":"canary"})
    cfg["routes"].append({"id":"primary","upstream":"primary","mirror":{"enabled":True,"upstream":"shadow","ratio":ratio,"methods":["GET","POST"],"allowed_headers":["Content-Type"],"timeout":"500ms","max_body_bytes":65536}})
    temp=WORK/"config.tmp";temp.write_text(json.dumps(cfg),encoding="utf-8");temp.replace(WORK/"config.json")

def prepare():
    WORK.mkdir(parents=True,exist_ok=True);config(0)
    image="sha256:52730df69e68a04ec3b711fbb6967a2a9cbae30712bc73e4e649dcbef41653fa"
    services={n:{"image":image,"entrypoint":["/usr/local/bin/fixture"],"environment":{"SERVICE_NAME":n+"-v1"}} for n in ["primary","canary","shadow"]}
    services["proxy"]={"image":image,"command":["-config","/demo/config.json"],"volumes":[str(WORK)+":/demo:ro"],"ports":["127.0.0.1:18080:8080","127.0.0.1:18090:9090"],"environment":{"PROXYLIGHT_ADMIN_TOKEN":"synthetic-local-demo-only"}}
    services["prometheus"]={"image":"prom/prometheus:v3.5.0","volumes":[str(ROOT/"deploy/prometheus/prometheus.yaml")+":/etc/prometheus/prometheus.yml:ro"],"ports":["127.0.0.1:18091:9090"]}
    services["grafana"]={"image":"grafana/grafana:12.1.0","ports":["127.0.0.1:18000:3000"],"environment":{"GF_AUTH_ANONYMOUS_ENABLED":"true","GF_AUTH_ANONYMOUS_ORG_ROLE":"Viewer","GF_AUTH_DISABLE_LOGIN_FORM":"true","GF_SECURITY_ALLOW_EMBEDDING":"true","GF_ANALYTICS_REPORTING_ENABLED":"false"},"volumes":[str(ROOT/"deploy/grafana/provisioning")+":/etc/grafana/provisioning:ro",str(ROOT/"deploy/grafana/dashboards")+":/var/lib/grafana/dashboards:ro"],"tmpfs":["/var/lib/grafana:uid=472,gid=472,mode=0750"]}
    (WORK/"compose.json").write_text(json.dumps({"services":services},indent=2),encoding="utf-8")
    docker("up","-d")

def get(url,headers=None):
    with urllib.request.urlopen(urllib.request.Request(url,headers=headers or {}),timeout=3) as r:return r.status,r.read().decode()

def metric_values():
    _,body=get("http://127.0.0.1:18090/metrics")
    values={"selected":0,"completed":0,"errors":0,"dropped":0,"reload":0,"queue":0,"buffer":0}
    for line in body.splitlines():
        if not line or line.startswith("#"):continue
        key,value=line.rsplit(" ",1)
        if key.startswith("proxylight_mirror_events_total"):
            for event in ("selected","completed","dropped"):
                if f'event="{event}"' in key:values[event]+=float(value)
            if 'event="error"' in key:values["errors"]+=float(value)
        if key.startswith('proxylight_config_reload_total{outcome="success"'):values["reload"]+=float(value)
        if key=="proxylight_mirror_queue_depth":values["queue"]=float(value)
        if key=="proxylight_mirror_buffer_bytes":values["buffer"]=float(value)
    return values

def record(event):
    with (WORK/"events.jsonl").open("a",encoding="utf-8") as f:f.write(json.dumps({"time":time.time(),**event},ensure_ascii=False)+"\n")

def traffic():
    while True:
        try:
            status,body=get("http://127.0.0.1:18080/api/orders?demo=synthetic")
            with LOCK:
                STATE["requests"]+=1;STATE["errors"]+=int(status!=200);STATE["response"]=json.loads(body)
        except Exception as e:
            with LOCK:STATE["errors"]+=1;STATE["last_error"]=str(e)
        time.sleep(.1)

def observe():
    while True:
        try:
            metrics=metric_values()
            with LOCK:STATE["metrics"]=metrics
            record({"metrics":metrics})
        except Exception:pass
        time.sleep(1)

class Handler(BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def send(self,body,typ="application/json"):
        if isinstance(body,str):body=body.encode("utf-8")
        self.send_response(200);self.send_header("Content-Type",typ+"; charset=utf-8");self.send_header("Content-Length",str(len(body)));self.end_headers();self.wfile.write(body)
    def do_GET(self):
        if self.path=="/state":
            with LOCK:body=json.dumps(STATE,ensure_ascii=False)
            self.send(body)
        elif self.path=="/results":self.send((ROOT/"bench/results/20261117T160449Z/analysis.json").read_bytes())
        elif self.path=="/chart.png":self.send((ROOT/"delivery/report/charts/final-calibration.png").read_bytes(),"image/png")
        elif self.path=="/":self.send((ROOT/"scripts/demo.html").read_bytes(),"text/html")
        else:self.send_error(404)
    def do_POST(self):
        if not self.path.startswith("/stage/"):self.send_error(404);return
        stage=int(self.path.rsplit("/",1)[1])
        if stage not in range(6):self.send_error(400);return
        if stage in (0,1,2):
            ratio={0:0,1:1,2:.1}[stage];config(ratio)
            with LOCK:STATE["ratio"]=ratio
        if stage==3:
            docker("stop","--timeout","15","shadow")
            with LOCK:STATE["shadow"]="остановлен"
        if stage==0:
            examples=[]
            for label,path,headers in [("primary","/api/orders",{}),("path","/preview/item",{}),("header","/api/orders",{"X-Release":"canary"}),("query","/api/orders?region=eu",{}),("cookie","/api/orders",{"Cookie":"experiment=enabled"})]:
                code,body=get("http://127.0.0.1:18080"+path,headers);data=json.loads(body)
                examples.append({"condition":label,"status":code,"service":data["service"]})
            with LOCK:STATE["examples"]=examples
        with LOCK:STATE["stage"]=stage
        record({"stage":stage});self.send(json.dumps({"stage":stage}))

if __name__=="__main__":
    parser=argparse.ArgumentParser();parser.add_argument("action",choices=["up","serve","down"]);args=parser.parse_args()
    if args.action=="up":prepare()
    elif args.action=="down":docker("down","--volumes","--remove-orphans","--timeout","60")
    else:
        threading.Thread(target=traffic,daemon=True).start();threading.Thread(target=observe,daemon=True).start()
        ThreadingHTTPServer(("127.0.0.1",18050),Handler).serve_forever()
