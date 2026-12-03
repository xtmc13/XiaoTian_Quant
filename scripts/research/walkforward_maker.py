import json,urllib.request,statistics
B='https://fapi.binance.com/fapi/v1/klines?symbol=SOLUSDT&interval='
def fetch(itv,need):
    out=[];end=None
    while len(out)<need:
        u=f'{B}{itv}&limit=1500'+(f'&endTime={end}' if end else '')
        k=json.load(urllib.request.urlopen(u,timeout=25))
        if not k: break
        out=k+out; end=k[0][0]-1
    return [{'t':int(x[0]),'o':float(x[1]),'h':float(x[2]),'l':float(x[3]),'c':float(x[4]),'v':float(x[5])} for x in out]
def ema(v,p):
    m=2.0/(p+1); o=[v[0]]
    for i in range(1,len(v)): o.append((v[i]-o[-1])*m+o[-1])
    return o
def macd(c):
    ef,es=ema(c,12),ema(c,26); d=[a-b for a,b in zip(ef,es)]; de=ema(d,9); return ef,es,[(x-y)*2 for x,y in zip(d,de)]
m15=fetch('15m',2200); m5=fetch('5m',9000)
c=[x['c'] for x in m15]; ef,es,hist=macd(c)
h5=macd([x['c'] for x in m5])[2]; idx={x['t']:i for i,x in enumerate(m5)}
tr=[m15[i]['h']-m15[i]['l'] for i in range(len(m15))]
atr=[statistics.mean(tr[max(0,i-13):i+1]) for i in range(len(m15))]
volr=[0.0]*len(m15)
for i in range(20,len(m15)):
    volr[i]=m15[i]['v']/statistics.mean([x['v'] for x in m15[i-20:i]])
def gross(i,sd,trig,cb):
    j0=idx.get(m15[i]['t']+900000)
    if j0 is None: return None
    E=c[i]; peak=0
    for j in range(j0,min(j0+220,len(m5))):
        q=m5[j]; fav=(q['l']-E)/E*sd; peak=max(peak,fav)
        if (q['h']-E)/E*sd<=-0.004: return -0.5, j
        if peak>=trig and peak-fav>=cb: return (peak-cb)*100, j
        if j>0:
            rev=(h5[j-1]<=0<h5[j]) if sd==1 else (h5[j-1]>=0>h5[j])
            if rev:
                p=(q['c']-E)/E*sd
                if p>=0.0015: return p*100, j
    return (m5[min(len(m5)-1,j0+219)]['c']-E)/E*sd*100, len(m5)-1
def maker_fill(i,sd):
    j0=idx.get(m15[i]['t']+900000)
    if j0 is None: return None
    E=c[i]
    lim=E*(1-0.0002) if sd==1 else E*(1+0.0002)
    q=m5[j0]
    if (sd==1 and q['l']<=lim) or (sd==-1 and q['h']>=lim): return lim
    return None
ent=[]
for i in range(21,len(c)-1):
    sd=1 if (ef[i]>es[i] and c[i]>es[i]) else (-1 if (ef[i]<es[i] and c[i]<es[i]) else 0)
    if not sd: continue
    seg=m15[i-3:i]
    if (c[i]>max(x['h'] for x in seg)) if sd==1 else (c[i]<min(x['l'] for x in seg)): ent.append((i,sd))
def pf(rows):
    w=[x for x in rows if x>0]; l=[x for x in rows if x<=0]
    return (sum(w)/abs(sum(l))) if w and l else 0.0
GRID=[(t,cb,vf) for t in (0.002,0.003,0.005) for cb in (0.0008,0.001,0.0015) for vf in (0,1)]
def trades_in(i0,i1,maker=False):
    out=[]
    for i,sd in ent:
        if i<i0 or i>=i1: continue
        g=gross(i,sd,0.003,0.001)
        if g is None: continue
        out.append((i,sd))
    return out
def eval_set(i0,i1,t,cb,vf,maker):
    rows=[]
    for i,sd in ent:
        if i<i0 or i>=i1: continue
        if vf and not (volr[i]<1.0): continue
        g=gross(i,sd,t,cb)
        if g is None: continue
        pnl=g[0]
        if maker:
            f=maker_fill(i,sd)
            if f is None: continue
            pnl=( (c[i]+pnl/100*c[i])/f -1)*100*sd
        rows.append(pnl-(0.0002*100*2 if maker else 0.001*100))
    return rows
print('=== A. 两种成本模型（全样本，固定 0.3/0.1，无过滤）===')
for mk in (False,True):
    rows=eval_set(0,len(c),0.003,0.001,0,mk)
    print(f'  {"maker" if mk else "taker"}: n={len(rows)} 胜率={len([x for x in rows if x>0])/max(len(rows),1)*100:.0f}% 均值={statistics.mean(rows) if rows else 0:+.3f}% PF={pf(rows):.2f} 总={sum(rows):+.1f}%')
print('=== B. Walk-forward（训练400根选参 -> 验证200根，滚动）===')
oos=[]
wins=0
for start in range(0,len(c)-600,200):
    tr0,tr1=start,start+400
    te0,te1=start+400,start+600
    best=None
    for t,cb,vf in GRID:
        r=eval_set(tr0,tr1,t,cb,vf,False)
        if len(r)<15: continue
        p=pf(r)
        if best is None or p>best[0]: best=(p,t,cb,vf)
    if not best: continue
    r=eval_set(te0,te1,best[1],best[2],best[3],False)
    if not r: continue
    wins+=1
    oos+=r
print(f'  窗口数={wins} 样本外总笔数={len(oos)} 胜率={len([x for x in oos if x>0])/max(len(oos),1)*100:.0f}% 均值={statistics.mean(oos) if oos else 0:+.3f}% PF={pf(oos):.2f} 总={sum(oos):+.1f}%')
