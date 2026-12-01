import json,urllib.request,statistics,math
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
print('=== 1. 延迟/滑点实测（15m收盘 vs 之后1m开盘/最高最低）===')
m1=fetch('1m',2880)
idx1={x['t']:i for i,x in enumerate(m1)}
lags=[]
for x in m1:
    pass
# 以 15m 边界为信号时刻：信号价=该15m收盘价，成交价=下一根1m开盘
m15p=fetch('15m',1500)
slip=[]
for b in m15p[:-1]:
    t=b['t']+900000
    j=idx1.get(t)
    if j is None: continue
    c=b['c']; o=m1[j]['o']
    slip.append(abs(o-c)/c*100)
print(f'  信号价->下一分钟开盘价 漂移: n={len(slip)} 均值={statistics.mean(slip):.4f}% 中位={statistics.median(slip):.4f}% 90分位={sorted(slip)[int(len(slip)*0.9)]:.4f}%')
print('=== 2. maker 挂单成交率（限价挂在收盘价内侧 offset，用后续1m高低点判定）===')
res={}
for off in (2,5,10,20,30):
    filled=0;tot=0
    for b in m15p[:-1]:
        t=b['t']+900000; j=idx1.get(t)
        if j is None: continue
        tot+=1
        P=b['c']*(1-off/10000.0)
        win=m1[j:j+5]
        if any(x['l']<=P for x in win): filled+=1
    res[off]=filled/tot*100 if tot else 0
for k,v in res.items(): print(f'  挂单偏移 {k}bp(0.{k:02d}%): 5分钟内成交率={v:.0f}%')
print('=== 3. 成本对比（每笔，往返）===')
print('  纯taker: 0.05%*2 = 0.100% + 滑点约0.02%*2 => 约0.140%')
print('  纯maker: 0.02%*2 = 0.040%（假设100%成交）')
print('  maker成交率惩罚：未成交=错过信号，不算直接成本，但降低信号利用率')
