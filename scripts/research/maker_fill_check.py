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
def sim(i,sd,trig=0.003,cb=0.001):
    j0=idx.get(m15[i]['t']+900000)
    if j0 is None: return None
    E=c[i]; peak=0
    for j in range(j0,min(j0+220,len(m5))):
        q=m5[j]; fav=(q['l']-E)/E*sd; peak=max(peak,fav)
        if (q['h']-E)/E*sd<=-0.004: return E*(1-0.004*sd), j0, j
        if peak>=trig and peak-fav>=cb: return E*(1+(peak-cb)*sd), j0, j
        if j>0:
            rev=(h5[j-1]<=0<h5[j]) if sd==1 else (h5[j-1]>=0>h5[j])
            if rev:
                p=(q['c']-E)/E*sd
                if p>=0.0015: return q['c'], j0, j
    return m5[min(len(m5)-1,j0+219)]['c'], j0, len(m5)-1
ent=[]
for i in range(21,len(c)-1):
    sd=1 if (ef[i]>es[i] and c[i]>es[i]) else (-1 if (ef[i]<es[i] and c[i]<es[i]) else 0)
    if not sd: continue
    seg=m15[i-3:i]
    if (c[i]>max(x['h'] for x in seg)) if sd==1 else (c[i]<min(x['l'] for x in seg)): ent.append((i,sd))
def pf(rows):
    w=[x for x in rows if x>0]; l=[x for x in rows if x<=0]
    return (sum(w)/abs(sum(l))) if w and l else 0.0
def run(mode,off=0.0002):
    rows=[];skip=0;skipret=[]
    for i,sd in ent:
        r=sim(i,sd)
        if r is None: continue
        exitp,j0,j=r
        E=c[i]
        if mode=='taker':
            pnl=(exitp/E-1)*100*sd-0.10
        else:
            lim=E*(1-off*sd)
            q=m5[j0]
            hit = (q['l']<=lim) if sd==1 else (q['h']>=lim)
            if not hit:
                skip+=1; skipret.append((exitp/E-1)*100*sd); continue
            pnl=(exitp/lim-1)*100*sd-0.07
        rows.append(pnl)
    return rows,skip,skipret
for mode in ('taker','maker'):
    rows,skip,sr=run(mode)
    print(f'{mode}: n={len(rows)} 胜率={len([x for x in rows if x>0])/max(len(rows),1)*100:.0f}% 均值={statistics.mean(rows):+.3f}% PF={pf(rows):.2f} 总={sum(rows):+.1f}%')
    if skip: print(f'   未成交 {skip} 笔，这些信号若按市价成交的平均收益={statistics.mean(sr):+.3f}%（判断逆向选择）')
