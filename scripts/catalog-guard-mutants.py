import subprocess, sys
import os
ROOT=os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
R=ROOT+'/internal/provider/routed/'
M=[
('seed listing','catalog_cache.go','w := newCatalogWrite().holds(keyListing, v)\n\tw.hold(c, keyListing','w := newCatalogWrite()\n\tw.hold(c, keyListing'),
('store unstable','catalog_cache.go','w := newCatalogWrite().holds(keyUnstable, v)\n\t\tif len(generation) > 0 {','w := newCatalogWrite()\n\t\tif len(generation) > 0 {'),
('store generation','catalog_cache.go','\t\t\tw.holds(keyGeneration, v)\n','\t\t\t_ = 0\n'),
('store completed','catalog_cache.go','w.below(keyCompleted, generation[1]+1).put(','w.put('),
('revalidate etag','catalog_cache.go','newCatalogWrite().holds(keyEtag, v).put(keyValidated','newCatalogWrite().put(keyValidated'),
('revalidate completed','catalog_cache.go','w.below(keyCompleted, attempt[0]+1).put(','w.put('),
('remember absent','catalog_cache.go','newCatalogWrite().absent(key).holds(keyGeneration, v)','newCatalogWrite().holds(keyGeneration, v)'),
('remember generation','catalog_cache.go','newCatalogWrite().absent(key).holds(keyGeneration, v)','newCatalogWrite().absent(key)'),
('remember owner','catalog_cache.go','w.holds(branchOwners+"."+p.owner.id+".valid", v).holds(branchOwners+"."+p.owner.id+".generation", v).holds(keyUnstable, v)','w.holds(keyUnstable, v)'),
('remember unstable','catalog_cache.go','.holds(branchOwners+"."+p.owner.id+".generation", v).holds(keyUnstable, v)','.holds(branchOwners+"."+p.owner.id+".generation", v)'),
('publishUnstable unstable','catalog_cache.go','newCatalogWrite().holds(keyUnstable, v).put(keyRejected, false)','newCatalogWrite().put(keyRejected, false)'),
('resolve generation','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyAccepted, v)\n\t\tgeneration, credential','w := newCatalogWrite().holds(keyAccepted, v)\n\t\tgeneration, credential'),
('resolve accepted','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyAccepted, v)\n\t\tgeneration, credential','w := newCatalogWrite().holds(keyGeneration, v)\n\t\tgeneration, credential'),
('invalidate generation','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v).\n\t\t\tbelow(','w := newCatalogWrite().holds(keyCredential, v).\n\t\t\tbelow('),
('invalidate credential','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v).\n\t\t\tbelow(','w := newCatalogWrite().holds(keyGeneration, v).\n\t\t\tbelow('),
('invalidate accepted','catalog_owner.go','\t\t\tbelow(keyAccepted, ticket).put(keyAccepted, ticket)','\t\t\tput(keyAccepted, ticket)'),
('check generation','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v)\n\t\tc.markOwner','w := newCatalogWrite().holds(keyCredential, v)\n\t\tc.markOwner'),
('check credential','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v)\n\t\tc.markOwner','w := newCatalogWrite().holds(keyGeneration, v)\n\t\tc.markOwner'),
('rotate generation','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyUnstable, v)\n\t\tcurrent, sources','w := newCatalogWrite().holds(keyUnstable, v)\n\t\tcurrent, sources'),
('rotate unstable','catalog_owner.go','w := newCatalogWrite().holds(keyGeneration, v).holds(keyUnstable, v)\n\t\tcurrent, sources','w := newCatalogWrite().holds(keyGeneration, v)\n\t\tcurrent, sources'),
('fence generation','catalog_failure.go','newCatalogWrite().holds(keyGeneration, v).below(keyCompleted, attempt+1)','newCatalogWrite().below(keyCompleted, attempt+1)'),
('fence completed','catalog_failure.go','newCatalogWrite().holds(keyGeneration, v).below(keyCompleted, attempt+1)','newCatalogWrite().holds(keyGeneration, v)'),
('elided keys','catalog_cache.go','\t\t\tguards = append(guards, viewGuard(v, key))\n\t\t}\n\t}\n\tfor _, key := range w.remove {','\t\t\t_ = key\n\t\t}\n\t}\n\tfor _, key := range w.remove {'),
('evidence listing','catalog_failure.go','w.holds(keyListing, v).put(keyCompleted, attempt)','w.put(keyCompleted, attempt)'),
]
only=sys.argv[1:]
for name,f,a,b in M:
    if only and name not in only: continue
    p=R+f; s=open(p).read()
    if s.count(a)!=1:
        print(name,'NOMATCH',s.count(a),flush=True); continue
    open(p,'w').write(s.replace(a,b))
    try:
        b=subprocess.run(['go','vet','./internal/provider/routed'],cwd=ROOT,capture_output=True)
        if b.returncode:
            print(name,'[build failed]',b.stderr.decode()[-300:],flush=True); continue
        r=subprocess.run(['go','test','-count=1','-v','-timeout','60s','-run','TestEveryCatalogGuard','./internal/provider/routed'],cwd=ROOT,capture_output=True)
        out=r.stdout.decode()
        if r.returncode==0: print(name,'SURVIVED',flush=True)
        elif 'build failed' in out or 'FAIL\tgithub' not in out and '--- FAIL' not in out: print(name,'BROKE', out[-300:],flush=True)
        else:
            rows=[l.strip() for l in out.splitlines() if l.strip().startswith('--- FAIL: TestEveryCatalogGuard') and '/' in l]
            print(name,'KILLED by',[x.split('/',1)[1][:60] for x in rows],flush=True)
    finally:
        open(p,'w').write(s)
