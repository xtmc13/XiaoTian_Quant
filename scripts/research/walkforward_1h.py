import json,urllib.request,statistics
def fetch(itv,need):
    out=[];end=None
    while len(out)<need:
        u=f"https://fapi.binance.com/fapi/v1/klines?symbol=SOLUSDT&interval={itv}&limit=1500"+(f"&endTime={end}" if end else "")
        k=json.load(urllib.request.urlopen(u,timeout=25))
        if not k: break
        out=k+out; end=k[0][0]-1
    return [{"t":int(x[0]),"h":float(x[2]),"l":float(x[3]),"c":float(x[4])} for x in out]
def ema(v,p):
    m=2.0/(p+1); o=[v[0]]
    for i in range(1,len(v)): o.append((v[i]-o[-1])*m+o[-1])
    return o
def macd(c):
    ef,es=ema(c,12),ema(c,26); d=[a-b for a,b in zip(ef,es)]; de=ema(d,9); return ef,es,[(x-y)*2 for x,y in zip(d,de)]
h1=fetch("1h",2000); m15=fetch("15m",8500)
c=[x["c"] for x in h1]; ef,es,hist=macd(c)
c15=[x["c"] for x in m15]; h15=macd(c15)[2]
idx={x["t"]:i for i,x in enumerate(m15)}
def ents(mode):
    out=[]
    for i in range(4,len(c)-1):
        if mode=="ema_break3":
            sd=1 if (ef[i]>es[i] and c[i]>es[i]) else (-1 if (ef[i]<es[i] and c[i]<es[i]) else 0)
            if not sd: continue
            seg=h1[i-3:i]
            if (c[i]>max(x["h"] for x in seg)) if sd==1 else (c[i]<min(x["l"] for x in seg)): out.append((i,sd))
        else:
            sd=1 if hist[i-1]<=0<hist[i] else (-1 if hist[i-1]>=0>hist[i] else 0)
            if sd and ((ef[i]>es[i] and c[i]>es[i]) if sd==1 else (ef[i]<es[i] and c[i]<es[i])): out.append((i,sd))
    return out
def sim(i,sd,trig,cb):
    j0=idx.get(h1[i]["t"]+3600000)
    if j0 is None: return None
    E=c[i]; peak=0
    for j in range(j0,min(j0+220,len(m15))):
        q=m15[j]; fav=(q["l"]-E)/E*sd; peak=max(peak,fav)
        if (q["h"]-E)/E*sd<=-0.004: return -0.5
        if peak>=trig and peak-fav>=cb: return (peak-cb)*100
        if j>0:
            rev=(h15[j-1]<=0<h15[j]) if sd==1 else (h15[j-1]>=0>h15[j])
            if rev:
                p=(q["c"]-E)/E*sd
                if p>=0.0015: return p*100
    return (m15[min(len(m15)-1,j0+219)]["c"]-E)/E*sd*100
def pf(r):
    w=[x for x in r if x>0]; l=[x for x in r if x<=0]
    return (sum(w)/abs(sum(l))) if w and l else 0.0
GRID=[(m,t,cb) for m in ("ema_break3","macd_trend") for t in (0.003,0.005,0.008) for cb in (0.001,0.002)]
E={m:ents(m) for m in ("ema_break3","macd_trend")}
def ev(m,i0,i1,t,cb,cost=0.10):
    r=[]
    for i,sd in E[m]:
        if i<i0 or i>=i1: continue
        v=sim(i,sd,t,cb)
        if v is not None: r.append(v-cost)
    return r
print("=== 全样本(1h, 2000根≈83天) ===")
for m in ("ema_break3","macd_trend"):
    r=ev(m,0,len(c),0.003,0.001)
    print(f"  {m}: n={len(r)} 胜率={len([x for x in r if x>0])/max(len(r),1)*100:.0f}% 均值={statistics.mean(r) if r else 0:+.3f}% PF={pf(r):.2f} 总={sum(r):+.1f}%")
print("=== Walk-forward (训练400根选参 -> 验证200根) ===")
oos=[];w=0;picks={}
for start in range(0,len(c)-600,200):
    best=None
    for m,t,cb in GRID:
        r=ev(m,start,start+400,t,cb)
        if len(r)<12: continue
        p=pf(r)
        if best is None or p>best[0]: best=(p,m,t,cb)
    if not best: continue
    r=ev(best[1],start+400,start+600,best[2],best[3])
    if not r: continue
    w+=1; oos+=r; picks[best[1]]=picks.get(best[1],0)+1
print(f"  窗口={w} 样本外笔数={len(oos)} 胜率={len([x for x in oos if x>0])/max(len(oos),1)*100:.0f}% 均值={statistics.mean(oos) if oos else 0:+.3f}% PF={pf(oos):.2f} 总={sum(oos):+.1f}% 选中口径={picks}")
