import json, urllib.request, statistics

B = 'https://fapi.binance.com/fapi/v1/klines?symbol=SOLUSDT&interval='

def fetch(itv, need):
    out, end = [], None
    while len(out) < need:
        u = f'{B}{itv}&limit=1500' + (f'&endTime={end}' if end else '')
        k = json.load(urllib.request.urlopen(u, timeout=25))
        if not k:
            break
        out = k + out
        end = k[0][0] - 1
    return [{'t': int(x[0]), 'h': float(x[2]), 'l': float(x[3]), 'c': float(x[4]), 'v': float(x[5])} for x in out]

def ema(v, p):
    m = 2.0 / (p + 1)
    o = [v[0]]
    for i in range(1, len(v)):
        o.append((v[i] - o[-1]) * m + o[-1])
    return o

def hist(c):
    ef, es = ema(c, 12), ema(c, 26)
    d = [a - b for a, b in zip(ef, es)]
    de = ema(d, 9)
    return [(x - y) * 2 for x, y in zip(d, de)]

MS = {'15m': 900000, '1h': 3600000, '5m': 300000}

def signals(bars, lookback):
    c = [x['c'] for x in bars]
    ef, es = ema(c, 12), ema(c, 26)
    out = []
    for i in range(30, len(c) - 1):
        sd = 1 if (ef[i] > es[i] and c[i] > es[i]) else (-1 if (ef[i] < es[i] and c[i] < es[i]) else 0)
        if not sd:
            continue
        seg = bars[i - lookback:i]
        if sd == 1 and c[i] > max(x['h'] for x in seg):
            out.append((i, sd, c[i]))
        elif sd == -1 and c[i] < min(x['l'] for x in seg):
            out.append((i, sd, c[i]))
    return out

def run(bars, mon, tf, sig, sl, trig, cb, rev_min=0.0015):
    idx = {x['t']: i for i, x in enumerate(mon)}
    h = hist([x['c'] for x in mon])
    rets = []
    for i, sd, E in sig:
        j0 = idx.get(bars[i]['t'] + MS[tf])
        if j0 is None:
            continue
        peak = 0.0
        ret = None
        for j in range(j0, min(j0 + 600, len(mon))):
            q = mon[j]
            # 有利极值 / 不利极值（多空分开，别写反）
            if sd == 1:
                fav = (q['h'] - E) / E
                adv = (q['l'] - E) / E
            else:
                fav = (E - q['l']) / E
                adv = (E - q['h']) / E
            peak = max(peak, fav)
            if adv <= -sl:                     # 止损先判（保守）
                ret = -sl * 100
                break
            if peak >= trig and (peak - adv) >= cb:
                ret = (peak - cb) * 100
                break
            if j > 0:
                rev = (h[j - 1] <= 0 < h[j]) if sd == 1 else (h[j - 1] >= 0 > h[j])
                if rev:
                    p = (q['c'] - E) / E * sd
                    if p >= rev_min:
                        ret = p * 100
                        break
        if ret is None:
            ret = (mon[min(len(mon) - 1, j0 + 599)]['c'] - E) / E * sd * 100
        rets.append(ret)
    return rets

def stat(rows, cost):
    net = [r - cost for r in rows]
    if len(net) < 30:
        return None
    w = [x for x in net if x > 0]
    l = [x for x in net if x <= 0]
    pf = (sum(w) / abs(sum(l))) if w and l else 0
    return len(net), len(w) / len(net) * 100, statistics.mean(net), pf, sum(net)

b15 = fetch('15m', 2500)
m5 = fetch('5m', 9000)
b1h = fetch('1h', 2500)
m15 = fetch('15m', 10000)

COSTS = (('taker10', 0.10), ('maker7', 0.07), ('maker4', 0.04))

for tf, bars, mon in (('15m', b15, m5), ('1h', b1h, m15)):
    print('#####', tf)
    for lookback in (3,):
        sig = signals(bars, lookback)
        rows = []
        for sl in (0.004, 0.008, 0.015, 0.02):
            for trig, cb in ((0.003, 0.001), (0.006, 0.0015), (0.013, 0.001)):
                rets = run(bars, mon, tf, sig, sl, trig, cb)
                for cname, cost in COSTS:
                    s = stat(rets, cost)
                    if s:
                        rows.append((cname, sl, trig, cb, s))
        for cname, _c in COSTS:
            sel = sorted([r for r in rows if r[0] == cname], key=lambda r: -r[4][3])[:4]
            print(f'-- {cname}')
            for _cn, sl, trig, cb, s in sel:
                print(f'   sl={sl*100:.1f}% trig={trig*100:.1f}%/cb={cb*100:.1f}% n={s[0]:3d} 胜率={s[1]:4.1f}% 均值={s[2]:+.3f}% PF={s[3]:.2f} 累计={s[4]:+.1f}%')
