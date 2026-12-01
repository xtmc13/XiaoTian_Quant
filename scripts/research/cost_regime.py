import json, urllib.request, statistics, sys

B = 'https://fapi.binance.com/fapi/v1/klines?symbol=SOLUSDT&interval='
SYM = 'SOLUSDT'

def fetch(itv, need):
    out = []
    end = None
    while len(out) < need:
        u = f'{B}{itv}&limit=1500' + (f'&endTime={end}' if end else '')
        k = json.load(urllib.request.urlopen(u, timeout=25))
        if not k:
            break
        out = k + out
        end = k[0][0] - 1
    return [{'t': int(x[0]), 'o': float(x[1]), 'h': float(x[2]), 'l': float(x[3]), 'c': float(x[4]), 'v': float(x[5])} for x in out]

def ema(v, p):
    m = 2.0 / (p + 1)
    o = [v[0]]
    for i in range(1, len(v)):
        o.append((v[i] - o[-1]) * m + o[-1])
    return o

def macd_hist(c):
    ef, es = ema(c, 12), ema(c, 26)
    d = [a - b for a, b in zip(ef, es)]
    de = ema(d, 9)
    return [(x - y) * 2 for x, y in zip(d, de)]

TF_MS = {'15m': 900000, '1h': 3600000, '5m': 300000}

def simulate(tf, mon_tf, bars, mon, trig=0.003, cb=0.001, sl=0.004, rev_min=0.0015, lookback=3):
    c = [x['c'] for x in bars]
    ef, es = ema(c, 12), ema(c, 26)
    h = macd_hist([x['c'] for x in mon])
    idx = {x['t']: i for i, x in enumerate(mon)}
    trades = []
    for i in range(max(30, lookback + 1), len(c) - 1):
        sd = 1 if (ef[i] > es[i] and c[i] > es[i]) else (-1 if (ef[i] < es[i] and c[i] < es[i]) else 0)
        if not sd:
            continue
        seg = bars[i - lookback:i]
        if sd == 1:
            if not c[i] > max(x['h'] for x in seg):
                continue
        else:
            if not c[i] < min(x['l'] for x in seg):
                continue
        j0 = idx.get(bars[i]['t'] + TF_MS[tf])
        if j0 is None:
            continue
        E = c[i]
        peak = 0.0
        ret = None
        for j in range(j0, min(j0 + 600, len(mon))):
            q = mon[j]
            fav = (q['l'] - E) / E * sd if sd == 1 else (E - q['h']) / E
            peak = max(peak, fav)
            worst = (q['l'] - E) / E * sd if sd == 1 else (E - q['h']) / E
            if worst <= -sl:
                ret = -sl * 100
                break
            if peak >= trig and peak - fav >= cb:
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
        trades.append(ret)
    return trades

def stats(rows, cost):
    net = [r - cost for r in rows]
    if not net:
        return None
    w = [x for x in net if x > 0]
    l = [x for x in net if x <= 0]
    pf = (sum(w) / abs(sum(l))) if w and l else float('inf')
    return {'n': len(net), 'win': len(w) / len(net) * 100, 'mean': statistics.mean(net),
            'pf': pf, 'total': sum(net)}

def report(label, rows):
    print(f'== {label}  n={len(rows)}')
    for name, cost in (('纯taker 10bp', 0.10), ('maker进+taker出 7bp', 0.07), ('纯maker 4bp', 0.04)):
        s = stats(rows, cost)
        if s:
            print(f'   {name:22s} n={s["n"]:4d} 胜率={s["win"]:5.1f}% 均值={s["mean"]:+.3f}%/笔 PF={s["pf"]:.2f} 累计={s["total"]:+.1f}%')
    # 分段稳定性
    k = max(1, len(rows) // 4)
    parts = [rows[i:i + k] for i in range(0, len(rows), k)][:4]
    out = []
    for p in parts:
        s = stats(p, 0.07)
        out.append(f'{s["pf"]:.2f}/PF n={s["n"]}' if s else 'n/a')
    print('   分段(7bp):', ' | '.join(out))

print('symbol', SYM)
b15 = fetch('15m', 2500)
m5 = fetch('5m', 9000)
b1h = fetch('1h', 2500)
m15 = fetch('15m', 10000)

r15 = simulate('15m', '5m', b15, m5)
report('SOL 15m 趋势EMA+破3（监测5m出场）', r15)

r1h = simulate('1h', '15m', b1h, m15)
report('SOL 1h 趋势EMA+破3（监测15m出场）', r1h)
