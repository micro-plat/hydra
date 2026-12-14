# NFS 三模式改造回归测试报告

- 时间：2026-10-25 21:10:25（windows/amd64）
- 实例目录：`C:\Users\yanglei\AppData\Local\Temp\nfs-regr-20261025-210922`
- 总耗时：1m3.018s

**PASS 4 / FAIL 2 / SKIP 0**

| # | 用例 | 套件 | 结果 | 耗时 | 备注 |
|---|---|---|---|---|---|
| C24 | 双实例互配peers：三模式文件双向收敛 | sync | **PASS** | 4.291s |  |
| C25 | 删除防复活：墓碑传播→对端删除收敛 | sync | **PASS** | 5.193s |  |
| C26 | 对端失联重启：水位增量追赶+snapshot校准 | sync | **PASS** | 5.516s |  |
| C37 | content_ver平局：md5同仅并hosts；不同记conflict且定向收敛不震荡 | sync | **FAIL** | 17.314s | 异内容平局两侧收敛一致 |
| C38 | 墓碑确认制GC：未确认不清；失联对端在世不清；重连不复活 | sync | **FAIL** | 23.924s | 重连后A墓碑确认清除 |
| C40 | 墓碑与重传/更新并发：删后重传不被迟到墓碑误杀；墓碑ver高删除胜 | sync | **PASS** | 6.778s |  |

## 用例明细

### C24 双实例互配peers：三模式文件双向收敛（sync · PASS · 4.291s）

- ✓ 双端各上传
- ✓ sct A→B收敛
- ✓ ref B→A收敛
- ✓ ver A→B收敛(latest)

### C25 删除防复活：墓碑传播→对端删除收敛（sync · PASS · 5.193s）

- ✓ A上传
- ✓ 先收敛到B
- ✓ A删除（code=200）
- ✓ 墓碑传播：B侧404且落墓碑（get=404 tomb=true）

### C26 对端失联重启：水位增量追赶+snapshot校准（sync · PASS · 5.516s）

- ✓ A上传
- ✓ 失联期间A继续写入（{"content_ver":0,"ext":"txt","file_id":"","md5":"f597416b606283e93c9ba3602aea4509","mode":0,"name":"off2.txt","path":"/source/sct/s/off2.txt","ref_id":"","size":14,"status":"active","ver_id":""}）
- ✓ B重启后增量追赶（off.txt）
- ✓ B重启后增量追赶（off2.txt）

### C37 content_ver平局：md5同仅并hosts；不同记conflict且定向收敛不震荡（sync · FAIL · 17.314s）

- ✓ 双端上传（B先行）
- ✓ 双端上传（A后行）（{"content_ver":0,"ext":"txt","file_id":"","md5":"96bd4d33fc294bcbcdeb602cb99200c9","mode":0,"name":"diff.txt","path":"/source/sct/tie/diff.txt","ref_id":"","size":6,"status":"active","ver_id":""}）
- ✗ 异内容平局两侧收敛一致
- ✓ 收敛后不再震荡（稳定3秒）
- ✓ conflict事件落库（≥1侧，败方定向收敛留痕）（A=false B=true）
- ✓ 同内容平局收敛且内容不变
- ✓ 同内容平局不记conflict（仅并hosts）（A=false B=false）

### C38 墓碑确认制GC：未确认不清；失联对端在世不清；重连不复活（sync · FAIL · 23.924s）

- ✓ A上传
- ✓ 先收敛到B
- ✓ 删除收敛（B落墓碑）
- ✓ 对端未确认：A墓碑不清（D18确认制）
- ✗ 重连后A墓碑确认清除
- ✓ B侧重连不复活（仍404）

### C40 墓碑与重传/更新并发：删后重传不被迟到墓碑误杀；墓碑ver高删除胜（sync · PASS · 6.778s）

- ✓ G上传v1
- ✓ v1收敛到H
- ✓ G删除收敛（H 404）
- ✓ 删后重传（cv接续=1）（{"content_ver":1,"ext":"txt","file_id":"","md5":"1b267619c4812cc46ee281747884ca50","mode":0,"name":"c40.txt","path":"/source/sct/s/c40.txt","ref_id":"","size":2,"status":"active","ver_id":""}）
- ✓ 重传不被迟到墓碑误杀（H侧收到v2）
- ✓ 更高墓碑删除胜（G侧404）
- ✓ 并发conflict明细由C37与单测覆盖（conflict明细由C37验证；tomb-vs-newer-local由mnfs单元测试覆盖）
