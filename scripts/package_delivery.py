import hashlib,json,subprocess,zipfile
from pathlib import Path
ROOT=Path(__file__).resolve().parents[1]
OUT=ROOT/'delivery'
def sha(p):
 h=hashlib.sha256()
 with p.open('rb') as f:
  for b in iter(lambda:f.read(4<<20),b''):h.update(b)
 return h.hexdigest()
def git(*args):return subprocess.check_output(['git','-c','safe.directory='+str(ROOT),*args],cwd=ROOT,text=True).strip()
def pack(path,files):
 sums={}
 with zipfile.ZipFile(path,'w',compression=zipfile.ZIP_STORED,allowZip64=True) as z:
  for p,name in files:
   z.write(p,name);sums[name]=sha(p)
  z.writestr('SHA256SUMS',''.join(v+'  '+k+'\n' for k,v in sums.items()))
 with zipfile.ZipFile(path) as z:
  for name,digest in sums.items():
   h=hashlib.sha256()
   with z.open(name) as f:
    for b in iter(lambda:f.read(4<<20),b''):h.update(b)
   if h.hexdigest()!=digest:raise ValueError(name)
 return {'file':path.name,'sha256':sha(path),'bytes':path.stat().st_size,'files_verified':len(sums)}
if __name__=='__main__':
 series=['20261116T132530Z','20261117T071402Z','20261117T160449Z']
 files=[]
 for name in series:
  folder=ROOT/'bench/results'/name
  files.extend((p,str(p.relative_to(ROOT)).replace('\\','/')) for p in folder.rglob('*') if p.is_file())
 files.extend((p,'analysis-tools/'+p.name) for p in [ROOT/'bench/analyze.py',ROOT/'bench/requirements.txt'])
 measurements=pack(OUT/'proxyLight-measurements.zip',files)
 git('bundle','create',str(OUT/'proxyLight.bundle'),'--all')
 git('bundle','verify',str(OUT/'proxyLight.bundle'))
 git('archive','--format=zip','--output='+str(OUT/'proxyLight-source.zip'),'HEAD')
 files=[(OUT/'proxyLight.bundle','proxyLight.bundle'),(OUT/'proxyLight-source.zip','source.zip')]
 for folder in ['report','video','verification']:
  files.extend((p,str(p.relative_to(OUT)).replace('\\','/')) for p in (OUT/folder).rglob('*') if p.is_file() and p.suffix not in ['.webm','.png'])
 main=pack(OUT/'proxyLight-main.zip',files)
 manifest={'final_commit':git('rev-parse','HEAD'),'measured_commit':'6be46ac6b2ac8026223a7920f02396cc476c698e','image_id':'sha256:52730df69e68a04ec3b711fbb6967a2a9cbae30712bc73e4e649dcbef41653fa','runtime_changed_after_measurement':False,'acceptance_series':series[-1],'completed':False,'measurement_quality':'inconclusive','performance':{'h1':'inconclusive','h2':'not_measured'},'archives':[main,measurements]}
 (OUT/'delivery-manifest.json').write_text(json.dumps(manifest,indent=2)+'\n',encoding='utf-8')
 print(json.dumps(manifest,indent=2))
