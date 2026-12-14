import sqlite3, glob, os, hashlib
wds = sorted(glob.glob('C:/Users/yanglei/AppData/Local/Temp/nfs-regr-*'))
wd = [w for w in wds if os.path.isdir(w)][-1]
print('workdir:', wd)
for side in ('syncA37', 'syncB37'):
    d = glob.glob(wd + '/' + side + '-*')
    if not d:
        print(side, 'NO DIR')
        continue
    db = d[0] + '/source/nfs.db'
    root = d[0] + '/source'
    c = sqlite3.connect(db)
    print('===', side)
    for r in c.execute("select path,status,content_ver,md5,atime,stage_time,hosts from files where path like '%tie%'").fetchall():
        print('  row:', r)
    for r in c.execute("select id,kind from sync_log order by id").fetchall():
        print('  sy:', r)
    for r in c.execute("select id,path,kind,detail,at from events where path like '%tie%' order by id").fetchall():
        print('  ev:', r)
    for zone in ('sct/tie', '.archive/s/sct/tie', '.recycle/s/sct/tie'):
        p = root + '/' + zone
        if os.path.isdir(p):
            for f in os.listdir(p):
                data = open(p + '/' + f, 'rb').read()
                print('  phys %s/%s md5=%s %r' % (zone, f, hashlib.md5(data).hexdigest()[:8], data[:20]))
print('ref: A-side=96bd4d33 B-side=95f92593 hello=5d41402a')
